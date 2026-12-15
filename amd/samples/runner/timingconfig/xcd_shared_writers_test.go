package timingconfig

import (
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/mem/cache/writeback"
	"github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
)

const (
	sharedLines   = 64
	mallLineBytes = 64
)

// sharedWriters is an MI300X on which the first XCDs have each written one
// byte of a different quarter of the same 64 lines, as the XCDs of a kernel
// whose work-groups write 32 bytes of a row each write the quarters of a line
// of its output. The lines are in L2 slice 0 of every XCD and in eight MALL
// channels, eight lines in each. tops are the L2 slices of the writers and of
// one XCD that wrote nothing.
type sharedWriters struct {
	r       xcdReleaseRig
	writers int
	tops    []messaging.Port
}

func newSharedWriters(t *testing.T, writers int) sharedWriters {
	t.Helper()
	s := sharedWriters{r: newXCDReleaseRig(t), writers: writers}
	for die := range writers + 1 {
		s.tops = append(s.tops, s.r.firstSlice(t, die).Ports.Top)
	}
	channels := map[messaging.RemotePort]int{}
	for i := range sharedLines {
		mall := s.r.cache[0].Spec.Bottom
		addr := s.address(i, 0)
		port := mall.Find(addr)
		// Independent physical address equation for the 4–8 GiB device.
		channel := (addr>>7 ^ addr>>14 ^ addr>>21 ^ addr>>28) & 127
		if want := mall.Destinations[channel]; port != want {
			t.Fatalf("line %d reaches %s, want channel %s", i, port, want)
		}
		channels[port]++
		for die := range writers {
			s.r.requireSliceZero(t, die, s.address(i, die))
			s.r.request(t, s.r.data, s.tops[die],
				memprotocol.WriteReq{Address: s.address(i, die), Data: []byte{s.value(die)}})
		}
	}
	if len(channels) != 8 {
		t.Fatalf("shared lines reached %d MALL channels, want 8", len(channels))
	}
	for port, count := range channels {
		if count != 8 {
			t.Fatalf("%s received %d shared lines, want 8", port, count)
		}
	}
	return s
}

func (r xcdReleaseRig) firstSlice(t *testing.T, die int) *writeback.Comp {
	t.Helper()
	name := fmt.Sprintf("GPU[1].XCD[%d].L2Cache[0]", die)
	for _, component := range r.p.sim.Components() {
		if component.Name() == name {
			return component.(*writeback.Comp)
		}
	}
	t.Fatalf("no %s", name)
	return nil
}

func (s sharedWriters) address(i, die int) uint64 {
	return sliceZeroLine(i) + uint64(die)*32
}

func (s sharedWriters) value(die int) byte { return byte(0xa0 + die) }

// stored counts the written bytes that memory holds.
func (s sharedWriters) stored() int {
	storage, n := s.r.p.driver.Resources.GlobalStorage, 0
	for i := range sharedLines {
		for die := range s.writers {
			if storage.Read(s.address(i, die), 1)[0] == s.value(die) {
				n++
			}
		}
	}
	return n
}

// mustBeVisible reads every line through the L2 of each writer and of the XCD
// that wrote nothing.
func (s sharedWriters) mustBeVisible(t *testing.T) {
	t.Helper()
	for die, top := range s.tops {
		for i := range sharedLines {
			s.r.requireSliceZero(t, die, s.address(i, 0))
			rsp := s.r.request(t, s.r.data, top, memprotocol.ReadReq{Address: s.address(i, 0), AccessByteSize: 128})
			got := rsp.(memprotocol.DataReadyRsp).Data
			for writer := range s.writers {
				if got[writer*32] != s.value(writer) {
					t.Fatalf("XCD %d read %#x in quarter %d of line %d after the release", die, got[writer*32], writer, i)
				}
			}
		}
	}
}

// mallWrites follows the line adapters in front of the MALL while on is set:
// the writebacks that the L2s send them, the writes that they send to the
// MALL, and the answers to both.
type mallWrites struct {
	on bool

	// The unanswered L2 writebacks and writes to the MALL by message, the
	// number of unanswered writes to each 64-byte MALL line, and the writes
	// that the MALL has answered.
	writebacks, lower map[uint64]memprotocol.WriteReq
	inFlight          map[uint64]int
	answered          []memprotocol.WriteReq

	// received and sent count the writebacks and the writes to the MALL.
	// overlapping counts the writes sent to a MALL line that had an
	// unanswered write, and unpublished the dirty bytes of answered
	// writebacks that were in no write that the MALL had answered.
	received, sent, overlapping, unpublished int
}

func watchMALLWrites(p standaloneGPU) *mallWrites {
	w := &mallWrites{
		writebacks: map[uint64]memprotocol.WriteReq{}, lower: map[uint64]memprotocol.WriteReq{},
		inFlight: map[uint64]int{},
	}
	for _, component := range p.sim.Components() {
		if adapter, ok := component.(*lineadapter.Comp); ok && adapter.Resources.XCDDirectory != nil {
			adapter.Ports.Top.AcceptHook(&fenceProbe{w.upperPort})
			adapter.Ports.Bottom.AcceptHook(&fenceProbe{w.lowerPort})
		}
	}
	return w
}

// upperPort sees a writeback reach an adapter and the adapter answer it.
func (w *mallWrites) upperPort(h hooking.HookCtx) {
	msg, ok := h.Item.(messaging.Msg)
	if !ok || !w.on {
		return
	}
	switch payload := msg.Payload.(type) {
	case memprotocol.WriteReq:
		if h.Pos == messaging.HookPosPortMsgRecvd {
			w.writebacks[msg.ID] = payload
			w.received++
		}
	case memprotocol.WriteDoneRsp:
		writeback, pending := w.writebacks[msg.RspTo]
		if h.Pos != messaging.HookPosPortMsgSend || !pending {
			return
		}
		delete(w.writebacks, msg.RspTo)
		for i, value := range writeback.Data {
			dirty := writeback.DirtyMask == nil || writeback.DirtyMask[i]
			if dirty && !w.published(writeback.Address+uint64(i), value) {
				w.unpublished++
			}
		}
	}
}

// lowerPort sees an adapter send a write to the MALL and get its answer.
func (w *mallWrites) lowerPort(h hooking.HookCtx) {
	msg, ok := h.Item.(messaging.Msg)
	if !ok || !w.on {
		return
	}
	switch payload := msg.Payload.(type) {
	case memprotocol.WriteReq:
		if h.Pos != messaging.HookPosPortMsgSend {
			return
		}
		line := payload.Address / mallLineBytes
		if w.inFlight[line] > 0 {
			w.overlapping++
		}
		w.inFlight[line]++
		w.lower[msg.ID] = payload
		w.sent++
	case memprotocol.WriteDoneRsp:
		write, pending := w.lower[msg.RspTo]
		if h.Pos != messaging.HookPosPortMsgRecvd || !pending {
			return
		}
		delete(w.lower, msg.RspTo)
		w.inFlight[write.Address/mallLineBytes]--
		w.answered = append(w.answered, write)
	}
}

// published reports whether a write that the MALL has answered held value as
// a dirty byte at address.
func (w *mallWrites) published(address uint64, value byte) bool {
	for _, write := range w.answered {
		if address < write.Address || address >= write.Address+uint64(len(write.Data)) {
			continue
		}
		if i := address - write.Address; (write.DirtyMask == nil || write.DirtyMask[i]) && write.Data[i] == value {
			return true
		}
	}
	return false
}

// release ends a kernel and returns the time from the start of its L2 fence
// until the L2s are enabled again, what passed the MALL interface meanwhile,
// and the number of written bytes that memory held when the kernel was
// reported complete.
func (s sharedWriters) release(t *testing.T) (timing.VTimeInPicoSec, *mallWrites, int) {
	t.Helper()
	p := s.r.processor
	var enabled timing.VTimeInPicoSec
	p.Ports.ToCaches.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		req, ok := h.Item.(messaging.Msg).Payload.(memcontrolprotocol.Req)
		if h.Pos == messaging.HookPosPortMsgSend && ok && req.Command == memcontrolprotocol.CmdEnable &&
			p.State.CtrlSeq == "kernelRelease" {
			enabled = p.CurrentTime()
		}
	}})
	stored := -1
	p.Ports.ToDriver.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		_, complete := h.Item.(messaging.Msg).Payload.(protocol.LaunchKernelRsp)
		if h.Pos == messaging.HookPosPortMsgSend && complete {
			stored = s.stored()
		}
	}})
	w := watchMALLWrites(s.r.p)
	w.on = true
	s.r.fence(t)
	w.on = false
	return enabled - p.State.FenceStart, w, stored
}

func mallBankVisit(t *testing.T, p standaloneGPU) timing.VTimeInPicoSec {
	t.Helper()
	for _, component := range p.sim.Components() {
		if mall, ok := component.(*writethrough.Comp); ok && mall.Spec.WritePolicy == "write-through" {
			return mall.Spec.Freq.NCyclesLater(mall.Spec.BankLatency, 0)
		}
	}
	t.Fatal("no MALL")
	return 0
}

// One, two and four XCDs write different quarters of the same lines, and the
// kernel ends. Every writing XCD writes each line back, with its own dirty
// bytes. However many XCDs wrote a line:
//
//   - memory holds every written byte when the kernel is reported complete,
//     and every XCD, including one that wrote nothing, reads all of them in
//     the next kernel;
//   - an L2 gets the answer to a writeback only after the MALL has answered a
//     write with the dirty bytes of that writeback;
//   - the MALL interface has one write in flight to a MALL line at a time and
//     sends the later writebacks of a line as one write, so the MALL gets at
//     most two writes for a sector;
//   - the release takes at most three MALL bank visits longer than with one
//     writer for each line. A MALL that takes the writes of a line one visit
//     after another, with its channel waiting, would take 8 x (writers - 1)
//     visits longer for the eight shared lines of a channel.
func TestKernelReleaseOfLinesThatSeveralXCDsWrote(t *testing.T) {
	var single timing.VTimeInPicoSec
	for _, writers := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("writers=%d", writers), func(t *testing.T) {
			s := newSharedWriters(t, writers)
			duration, w, stored := s.release(t)
			t.Logf("release in %d ps: %d writebacks, %d writes to the MALL", duration, w.received, w.sent)
			if want := sharedLines * writers; stored != want || w.received != want || len(w.writebacks) != 0 {
				t.Errorf("at completion memory held %d of %d written bytes; %d writebacks, %d unanswered",
					stored, want, w.received, len(w.writebacks))
			}
			if w.unpublished != 0 {
				t.Errorf("%d dirty bytes of answered writebacks were in no write that the MALL had answered", w.unpublished)
			}
			if w.overlapping != 0 || w.sent > 4*sharedLines {
				t.Errorf("%d writes to the MALL, %d of them to a line with a write in flight", w.sent, w.overlapping)
			}
			s.mustBeVisible(t)
			if writers == 1 {
				single = duration
				return
			}
			if limit := single + 3*mallBankVisit(t, s.r.p); single != 0 && duration > limit {
				t.Errorf("release took %d ps, %d ps with one writer for each line", duration, single)
			}
		})
	}
}
