package driver

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// copyUnlessMigrating starts a memory copy and reports that it did, unless a
// page that it uses is migrating: a copy uses physical addresses, so it
// waits until the page is idle. A copy that finishes at once has left the
// execution list when this returns. A copy of no bytes uses no page: it is
// done, whatever happens to the page of its address.
func (m *executionMW) copyUnlessMigrating(i int) bool {
	c := m.comp
	e := &c.State.Executing[i]

	start, size, ok := copyRange(e.Command)
	if !ok {
		m.finish(i)
		return true
	}

	if m.comp.Middlewares.Migration.migrating(
		c.Resources.Runtime.QueuePID(e.Queue), start, size) {
		e.WaitsForMigration = true
		return false
	}

	e.WaitsForMigration = false
	m.copy(i)

	return true
}

// startWaitingCopies starts the first memory copy that waited for a
// migration and may start now. A copy whose pages still migrate keeps
// waiting and does not hold back the copies of the other queues behind it.
// One copy is started per tick, because a copy that finishes at once leaves
// the execution list; the progress that is reported ticks the driver again
// for the copies that are left.
func (m *executionMW) startWaitingCopies() bool {
	for i := range m.comp.State.Executing {
		if m.comp.State.Executing[i].WaitsForMigration && m.copyUnlessMigrating(i) {
			return true
		}
	}

	return false
}

// hostCopyPiece is the part of a host copy that stays within one host page
// and one device page. GPU owns the device page.
type hostCopyPiece struct {
	GPU int
	Req protocol.HostCopyReq
}

// copy starts a memory copy. A magic copy reads and writes the global storage
// itself, in no time and around the GPUs, whatever their caches hold: it
// never flushes them. Internal uploads to cached allocations still go through
// the mover so a reused kernel packet cannot leave stale instructions or data.
func (m *executionMW) copy(i int) {
	c := m.comp
	e := &c.State.Executing[i]
	r := c.Resources.Runtime
	pieces := m.hostCopyPieces(e)
	if len(e.Command.Packets) != 0 {
		// GPU accesses use the original virtual addresses. Only a local GPU
		// dispatch can resolve every mapped device page through its private L2.
		if len(e.Command.GPUs) == 1 && localCopy(pieces, e.Command.GPUs[0]) {
			m.launch(e)
			return
		}
	}

	start, size, _ := copyRange(e.Command)
	flush := (!c.Spec.UseMagicMemoryCopy || e.Command.Internal && !c.Spec.UncachedGPUs) &&
		r.NeedsFlush(r.QueueContext(e.Queue), gpuruntime.Ptr(start), size)
	if c.Spec.UseMagicMemoryCopy && !flush {
		for _, p := range pieces {
			src, dst := p.Req.HostAddress, p.Req.DeviceAddress
			if p.Req.Direction == protocol.DeviceToHost {
				src, dst = dst, src
			}
			c.Resources.GlobalStorage.Write(dst, c.Resources.GlobalStorage.Read(src, p.Req.ByteSize))
		}
		m.finish(i)
		return
	}
	if flush {
		e.PendingPieces, e.WaitsForFlush = pieces, true
		for len(pieces) > 0 {
			first := pieces[0].Req
			n := first.ByteSize
			pieces = pieces[1:]
			for len(pieces) > 0 && pieces[0].Req.DeviceAddress == first.DeviceAddress+n {
				n += pieces[0].Req.ByteSize
				pieces = pieces[1:]
			}
			for gpu := range c.Spec.GPUs {
				m.request(e, gpu+1, protocol.FlushReq{
					Address: first.DeviceAddress, ByteSize: n, ReadOnly: first.Direction == protocol.DeviceToHost})
			}
		}
		return
	}

	e.PendingPieces = pieces
	m.sendCopyPieces(e)
}

// sendCopyPieces sends the pieces of a copy, in order, while their GPU can
// take more, and reports whether it sent any.
func (m *executionMW) sendCopyPieces(e *Execution) bool {
	c := m.comp
	sent := 0

	for _, p := range e.PendingPieces {
		dst := c.Spec.GPUs[p.GPU-1]
		if c.State.HostCopiesInFlight[dst] >= c.Spec.MaxHostCopyPiecesPerGPU {
			break
		}

		c.State.HostCopiesInFlight[dst]++
		m.request(e, p.GPU, p.Req)
		sent++
	}

	e.PendingPieces = e.PendingPieces[sent:]

	return sent > 0
}

// sendWaitingCopyPieces continues the copies whose pieces wait for a GPU.
func (m *executionMW) sendWaitingCopyPieces() bool {
	progress := false

	for i := range m.comp.State.Executing {
		if e := &m.comp.State.Executing[i]; !e.WaitsForFlush && len(e.PendingPieces) > 0 {
			progress = m.sendCopyPieces(e) || progress
		}
	}

	return progress
}

// hostCopyPieces translates both sides of a copy and splits it at the page
// boundaries of both. It panics if a side is unmapped or physically on the
// wrong kind of device, before any byte moves.
func (m *executionMW) hostCopyPieces(e *Execution) []hostCopyPiece {
	c := m.comp
	r := c.Resources.Runtime
	cmd := &e.Command
	pid := r.QueuePID(e.Queue)

	direction, hostVA, deviceVA := protocol.HostToDevice, uint64(cmd.Src), uint64(cmd.Dst)
	if cmd.Kind == gpuruntime.CopyD2H {
		direction, hostVA, deviceVA = protocol.DeviceToHost, uint64(cmd.Dst), uint64(cmd.Src)
	}

	var (
		pieces               []hostCopyPiece
		hostPage, devicePage vm.Page
	)
	for offset, size := uint64(0), uint64(cmd.ByteSize); offset < size; {
		// A page is looked up once, when the copy enters it.
		if offset == 0 || hostVA+offset >= hostPage.VAddr+hostPage.PageSize {
			hostPage = m.copyPage(pid, direction, "host", hostVA+offset)
		}
		if offset == 0 || deviceVA+offset >= devicePage.VAddr+devicePage.PageSize {
			devicePage = m.copyPage(pid, direction, "device", deviceVA+offset)
		}
		hostInPage := hostVA + offset - hostPage.VAddr
		deviceInPage := deviceVA + offset - devicePage.VAddr
		n := min(hostPage.PageSize-hostInPage, devicePage.PageSize-deviceInPage, size-offset)
		hostPA := hostPage.PAddr + hostInPage
		devicePA := devicePage.PAddr + deviceInPage

		if !r.IsHostPAddr(hostPA) {
			panic(fmt.Sprintf("driver: %s copy: host address %#x is at physical %#x on device %d, not on the CPU",
				direction, hostVA+offset, hostPA, r.DeviceIDByPAddr(hostPA)))
		}
		if r.IsHostPAddr(devicePA) {
			panic(fmt.Sprintf("driver: %s copy: device address %#x is at physical %#x on device %d (the CPU), not on a GPU",
				direction, deviceVA+offset, devicePA, r.DeviceIDByPAddr(devicePA)))
		}

		pieces = append(pieces, hostCopyPiece{
			GPU: r.DeviceIDByPAddr(devicePA),
			Req: protocol.HostCopyReq{
				Direction: direction, HostAddress: hostPA, DeviceAddress: devicePA, ByteSize: n,
			},
		})
		offset += n
	}

	return pieces
}

func (m *executionMW) copyPage(pid vm.PID, direction protocol.HostCopyDirection, side string, addr uint64) vm.Page {
	page, ok := m.comp.Resources.PageTable.Find(pid, addr)
	if !ok {
		panic(fmt.Sprintf("driver: %s copy: %s address %#x is not mapped", direction, side, addr))
	}

	return page
}

func localCopy(pieces []hostCopyPiece, gpu int) bool {
	for _, piece := range pieces {
		if piece.GPU != gpu {
			return false
		}
	}
	return true
}
