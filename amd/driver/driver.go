package driver

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// executionMW keeps only its component reference. Every tick reads the current
// State, including after a checkpoint replaces that State.
type executionMW struct{ comp *Comp }

func (m *executionMW) Tick() bool {
	c := m.comp
	progress := m.send()
	progress = m.receive() || progress
	progress = m.sendWaitingCopyPieces() || progress
	progress = m.startWaitingCopies() || progress
	r := c.Resources.Runtime
	for i := range r.QueueCount() {
		q := gpuruntime.CommandQueue(i + 1)
		if m.blocked(q) {
			continue
		}
		m.markers(q)
		if !c.Middlewares.PageTable.ready(q) {
			continue
		}
		cmd, ok := r.TakeCommand(q)
		if !ok {
			continue
		}
		c.State.Executing = append(c.State.Executing, Execution{Queue: q, Command: cmd})
		e := &c.State.Executing[len(c.State.Executing)-1]
		m.startTask(e)
		switch cmd.Kind {
		case gpuruntime.LaunchKernel:
			m.launch(e)
		case gpuruntime.CopyH2D, gpuruntime.CopyD2H:
			m.copyUnlessMigrating(len(c.State.Executing) - 1)
		case gpuruntime.Noop:
			m.finish(len(c.State.Executing) - 1)
		default:
			panic("driver: unknown command")
		}
		progress = true
	}
	return progress
}

// A queue may prepare private, clean runtime uploads while earlier work
// runs. Dispatch still waits for the writes to complete. Copies visible to
// the caller, dirty allocations, and events always drain the stream first.
// Hold the credit through kernel completion, even after the CP has fetched
// the packet, since a kernel may read the slot via its dispatch pointer.
func (m *executionMW) blocked(q gpuruntime.CommandQueue) bool {
	c := m.comp
	r := c.Resources.Runtime
	if m.waitingForEvent(q) {
		return true
	}
	launches, uploads := 0, 0
	for i := range m.comp.State.Executing {
		e := &m.comp.State.Executing[i]
		if e.Queue != q {
			continue
		}
		switch {
		case e.Command.EventSync && c.Spec.EventSyncDelay > 0:
			// A stop-event wait holds even the next launch's private uploads.
			return true
		case e.Command.AQLIndex != 0:
			launches++
		case e.Command.Internal && !e.WaitsForMigration && !e.WaitsForFlush:
			uploads++
		default:
			return true
		}
	}
	if launches+uploads == 0 {
		return false
	}
	// Direct submission allows no overlap, even between private uploads.
	if r.AQLSlots() == 0 || launches >= r.AQLSlots() {
		return true
	}
	cmd, ok := r.PeekCommand(q)
	if !ok {
		return true
	}
	if cmd.Internal && cmd.Kind == gpuruntime.CopyH2D {
		return r.NeedsFlush(r.QueueContext(q), cmd.Dst, uint64(cmd.ByteSize))
	}
	return cmd.AQLIndex == 0 || uploads != 0
}

// Ask for one wakeup only when work is pending. A final event with
// nothing behind it does not keep the simulation running.
func (m *executionMW) waitingForEvent(q gpuruntime.CommandQueue) bool {
	c := m.comp
	wait, ok := c.State.EventWaits[q]
	if !ok {
		return false
	}
	if c.CurrentTime() >= wait.Until {
		delete(c.State.EventWaits, q)
		return false
	}
	if !wait.Scheduled {
		if _, pending := c.Resources.Runtime.PeekCommand(q); pending {
			c.TickAt(wait.Until)
			wait.Scheduled = true
			c.State.EventWaits[q] = wait
		}
	}
	return true
}

func (m *executionMW) markers(q gpuruntime.CommandQueue) {
	r := m.comp.Resources.Runtime
	r.CompleteEvents(q, m.comp.CurrentTime())
}
func (m *executionMW) send() bool {
	c := m.comp
	if len(c.State.RequestsToSend) == 0 || !c.Ports.GPU.CanSend() {
		return false
	}
	c.Ports.GPU.Send(c.State.RequestsToSend[0])
	c.State.RequestsToSend[0] = messaging.Msg{}
	c.State.RequestsToSend = c.State.RequestsToSend[1:]
	return true
}
func (m *executionMW) startTask(e *Execution) {
	c := m.comp
	if tracker := c.TaskTracker(); tracker != nil {
		what := []string{
			"*driver.MemCopyH2DCommand",
			"*driver.MemCopyD2HCommand",
			"*driver.LaunchKernelCommand",
			"Event",
			"*driver.NoopCommand",
		}[e.Command.Kind]
		c.State.CommandTasks[uint64(e.Command.ID)] = tracker.StartTask(
			c,
			tasks.StartInfo{Kind: "Driver Command", What: what, ParentID: c.Resources.Runtime.SimulationTask()},
		)
	}
}
func (m *executionMW) request(e *Execution, gpu int, payload any) {
	c := m.comp
	req := messaging.Msg{ID: c.NewID(), Src: c.Ports.GPU.AsRemote(), Dst: c.Spec.GPUs[gpu-1], Payload: payload}
	req.TrafficBytes = requestTrafficBytes(payload)
	e.Requests = append(e.Requests, req)
	c.State.RequestsToSend = append(c.State.RequestsToSend, req)
	if tracker := c.TaskTracker(); tracker != nil {
		c.State.RequestTasks[req.ID] = tracker.StartReqOut(c, req, c.State.CommandTasks[uint64(e.Command.ID)])
	}
}

// requestTrafficBytes is the size of a host copy descriptor on the network.
func requestTrafficBytes(payload any) int {
	if req, ok := payload.(protocol.LaunchKernelReq); ok && req.Doorbell != 0 {
		return 8
	}
	if _, ok := payload.(protocol.HostCopyReq); ok {
		return protocol.HostCopyReqBytes
	}

	return 0
}
func (m *executionMW) launch(e *Execution) {
	c := m.comp
	r := c.Resources.Runtime
	pid := r.QueuePID(e.Queue)
	cmd := &e.Command
	if len(c.Spec.PageTables) != 0 {
		c.State.PageTables.Dispatched[pid] = true
	}
	totalCU := 0
	for _, gpu := range cmd.GPUs {
		totalCU += r.DeviceCUCount(gpu)
	}
	first := uint64(0)
	p := cmd.Packets[0].Packet
	totalWG := uint64((p.GridSizeX-1)/uint32(p.WorkgroupSizeX)+1) *
		uint64((p.GridSizeY-1)/uint32(p.WorkgroupSizeY)+1) *
		uint64((p.GridSizeZ-1)/uint32(p.WorkgroupSizeZ)+1)
	for i, gpu := range cmd.GPUs {
		req := protocol.LaunchKernelReq{
			QueueID: uint64(e.Queue), PID: pid, InternalCopy: cmd.Kind != gpuruntime.LaunchKernel,
			CodeObject:    cmd.Code.Metadata(),
			Packet:        cmd.Packets[i].Packet,
			Preload:       cmd.Packets[i].Preload,
			PacketAddress: uint64(cmd.PacketAddresses[i]),
			CodeRanges:    m.codeRanges(pid, cmd.Packets[i].Packet.KernelObject, uint64(len(cmd.Code.Data))),
		}
		if cmd.AQLIndex != 0 {
			r.PublishPacket(e.Queue, *cmd)
			page, ok := c.Resources.PageTable.Find(pid, req.PacketAddress)
			if !ok {
				panic("driver: missing AQL ring mapping")
			}
			req.PacketPA = page.PAddr + (req.PacketAddress - page.VAddr)
			req.Doorbell = cmd.AQLIndex
			req.Packet = kernels.HsaKernelDispatchPacket{}
		}
		if len(cmd.GPUs) > 1 {
			end := min(totalWG, first+((totalWG-1)/uint64(totalCU)+1)*uint64(r.DeviceCUCount(gpu)))
			if end <= first {
				continue
			}
			// Only a Unified GPU dispatch expands a queue device into multiple GPUs.
			req.Selection = kernels.WGSelection{
				Partitioned: true, First: first, End: end, MultiMemberUnifiedGPU: true,
			}
			first = end
		}
		m.request(e, gpu, req)
	}
	r.MarkBuffersDirty(r.QueueContext(e.Queue))
}
func (m *executionMW) receive() bool {
	c := m.comp
	rsp, ok := c.Ports.GPU.PeekIncoming()
	if !ok {
		return false
	}
	switch rsp.Payload.(type) {
	case protocol.LaunchKernelRsp, protocol.GeneralRsp:
	default:
		return false
	}
	for i := range c.State.Executing {
		e := &c.State.Executing[i]
		for j, req := range e.Requests {
			if req.ID != rsp.RspTo {
				continue
			}
			c.Ports.GPU.RetrieveIncoming()
			if _, ok := req.Payload.(protocol.HostCopyReq); ok {
				c.State.HostCopiesInFlight[req.Dst]--
			}
			if tracker := c.TaskTracker(); tracker != nil {
				tracker.EndReqOut(c.State.RequestTasks[req.ID])
			}
			delete(c.State.RequestTasks, req.ID)
			e.Requests = append(e.Requests[:j], e.Requests[j+1:]...)
			if len(e.Requests) == 0 {
				m.requestsDone(i)
			}
			return true
		}
	}
	panic(fmt.Sprintf("driver: unmatched response %d", rsp.RspTo))
}

// requestsDone continues a command whose requests have all been answered: a
// copy with pieces left sends them, once its flushes are done, and anything
// else finishes.
func (m *executionMW) requestsDone(i int) {
	e := &m.comp.State.Executing[i]
	if e.WaitsForFlush {
		if e.FlushEnd < len(e.PendingPieces) {
			m.flushNextRange(e)
			return
		}
		e.WaitsForFlush = false
		m.comp.Resources.Runtime.CompletePacketFlush(e.Queue, e.Command)
		m.startPreparedCopy(e)
		return
	}
	if len(e.PendingPieces) > 0 {
		m.sendCopyPieces(e)
		return
	}
	m.finish(i)
}

func (m *executionMW) finish(i int) {
	c := m.comp
	e := c.State.Executing[i]
	if tracker := c.TaskTracker(); tracker != nil {
		tracker.EndTask(c.State.CommandTasks[uint64(e.Command.ID)])
	}
	delete(c.State.CommandTasks, uint64(e.Command.ID))
	c.Resources.Runtime.CompleteCommand(e.Queue, e.Command, c.CurrentTime())
	if e.Command.EventSync && c.Spec.EventSyncDelay > 0 {
		c.State.EventWaits[e.Queue] = eventWait{Until: c.CurrentTime() + c.Spec.EventSyncDelay}
	}
	c.State.Executing = append(c.State.Executing[:i], c.State.Executing[i+1:]...)
	if !m.blocked(e.Queue) {
		m.markers(e.Queue)
	}
}

func (m *executionMW) Handle(timing.Event) bool { return m.Tick() }

// codeRanges returns the physical byte ranges of the size bytes of code at the
// virtual address in the address space of the process, one range for each run
// of physically contiguous pages. Pages that are not mapped are left out.
func (m *executionMW) codeRanges(pid vm.PID, addr, size uint64) []memcontrolprotocol.AddressRange {
	pageTable := m.comp.Resources.PageTable
	var ranges []memcontrolprotocol.AddressRange
	for end := addr + size; addr < end; {
		page, ok := pageTable.Find(pid, addr)
		if !ok {
			addr = (addr | (1<<pageTable.Log2PageSize() - 1)) + 1
			continue
		}

		start := page.PAddr + addr - page.VAddr
		n := min(page.VAddr+page.PageSize, end) - addr
		if last := len(ranges) - 1; last >= 0 && ranges[last].End == start {
			ranges[last].End += n
		} else {
			ranges = append(ranges, memcontrolprotocol.AddressRange{Start: start, End: start + n})
		}
		addr += n
	}

	return ranges
}
