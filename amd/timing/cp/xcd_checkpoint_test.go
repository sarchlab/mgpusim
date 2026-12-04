package cp

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

type fenceRig struct {
	t  *testing.T
	s  *sim.Simulation
	cp *Comp
}

func newFenceRig(t *testing.T) fenceRig {
	t.Helper()
	s, c := checkpointCP(t, "per-die", func(spec *Spec) {
		spec.WritebackL2OnKernelCompletion = true
		spec.L2Caches = []messaging.RemotePort{"XCD0.Control", "XCD1.Control"}
		spec.MinWorkGroupDispatchCycles = 100
	})
	return fenceRig{t, s, c}
}

func (r fenceRig) tick() {
	r.t.Helper()
	if err := r.s.Engine().(*timing.SerialEngine).RunUntil(r.cp.CurrentTime() + 1000); err != nil {
		r.t.Fatal(err)
	}
}

func (r fenceRig) launch() uint64 {
	id := r.cp.NewID()
	r.cp.Ports.ToDriver.Deliver(messaging.Msg{ID: id, Src: r.cp.Spec.Driver, Dst: r.cp.Ports.ToDriver.AsRemote(),
		Payload: protocol.LaunchKernelReq{CodeObject: insts.CodeObjectMetadataSnapshot(&insts.KernelCodeObject{
			KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{WFSgprCount: 16, WIVgprCount: 4}}),
			Packet: kernels.HsaKernelDispatchPacket{
				GridSizeX: 64, GridSizeY: 1, GridSizeZ: 1, WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1}}})
	return id
}

func (r fenceRig) ack(req messaging.Msg) {
	cmd := req.Payload.(memcontrolprotocol.Req).Command
	r.cp.Ports.ToCaches.Deliver(messaging.Msg{ID: r.cp.NewID(), Src: req.Dst, Dst: req.Src, RspTo: req.ID,
		Payload: memcontrolprotocol.Rsp{Command: cmd, Success: true}})
}

// Complete the only WG of each launch in the same cycle. The first XCD's
// physical issue gate is still occupied by the second dispatch.
func (r fenceRig) completeBothWorkGroups() {
	r.t.Helper()
	port := r.cp.Ports.XCDDispatch[0]
	var issued []messaging.Msg
	var times []timing.VTimeInPicoSec
	for i := 0; i < 300 && len(issued) < 2; i++ {
		r.tick()
		if req, ok := port.RetrieveOutgoing(); ok {
			issued = append(issued, req)
			times = append(times, r.cp.CurrentTime())
		}
	}
	if len(issued) != 2 || times[1]-times[0] != 100000 {
		r.t.Fatalf("shared XCD issue times: %v", times)
	}
	for _, req := range issued {
		port.Deliver(messaging.Msg{ID: r.cp.NewID(), Src: req.Dst, Dst: req.Src,
			Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{req.ID}}})
	}
}

func (r fenceRig) holdLastFlush() messaging.Msg {
	r.t.Helper()
	for i := 0; i < 40; i++ {
		r.tick()
		if req, ok := r.cp.Ports.ToCaches.RetrieveOutgoing(); ok {
			if req.Payload.(memcontrolprotocol.Req).Command == memcontrolprotocol.CmdFlush && req.Dst == "XCD1.Control" {
				r.tick()
				if r.cp.State.PendingAcks != 1 || r.cp.State.XCDIssueCycles[0] <= 0 {
					r.t.Fatal("missing live release or shared issue gate at checkpoint")
				}
				return req
			}
			r.ack(req)
		}
	}
	r.t.Fatal("did not reach the last outstanding Flush")
	return messaging.Msg{}
}

func (r fenceRig) finishReleases(held messaging.Msg, launches []uint64) []dispatchObservation {
	r.t.Helper()
	for range 6 {
		r.tick()
		_, cacheAdvanced := r.cp.Ports.ToCaches.PeekOutgoing()
		_, signalled := r.cp.Ports.ToDriver.PeekOutgoing()
		if cacheAdvanced || signalled || r.cp.State.PendingAcks != 1 {
			r.t.Fatal("CP advanced before the last private writeback ACK")
		}
	}
	r.ack(held)
	var events []dispatchObservation
	var enabled, completed int
	for i := 0; i < 100 && completed < len(launches); i++ {
		r.tick()
		// Observe launch signals before issuing ACKs from this tick.
		if rsp, ok := r.cp.Ports.ToDriver.RetrieveOutgoing(); ok {
			if enabled != (completed+1)*2 || rsp.RspTo != launches[completed] {
				r.t.Fatalf("bad release order, %d enabled slices for kernel %d", enabled, rsp.RspTo)
			}
			events = append(events, dispatchObservation{r.cp.CurrentTime(), rsp})
			completed++
		}
		if req, ok := r.cp.Ports.ToCaches.RetrieveOutgoing(); ok {
			events = append(events, dispatchObservation{r.cp.CurrentTime(), req})
			if req.Payload.(memcontrolprotocol.Req).Command == memcontrolprotocol.CmdEnable {
				enabled++
			}
			r.ack(req)
		}
	}
	if completed != 2 {
		r.t.Fatal("concurrent kernels did not both complete")
	}
	return events
}

func TestConcurrentXCDKernelReleasesResumeInFlight(t *testing.T) {
	r := newFenceRig(t)
	launches := []uint64{r.launch(), r.launch()}
	r.completeBothWorkGroups()
	held := r.holdLastFlush()
	path := filepath.Join(t.TempDir(), "fence.zip")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	gate := r.cp.State.XCDIssueCycles[0]
	want := r.finishReleases(held, launches)
	replay := newFenceRig(t)
	if err := replay.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	if replay.cp.State.XCDIssueCycles[0] != gate || replay.cp.State.ReleaseKernelID != launches[0] {
		t.Fatal("restore lost a live issue gate or the release owner")
	}
	if got := replay.finishReleases(held, launches); !reflect.DeepEqual(got, want) {
		t.Fatalf("event IDs or times diverged after restore: got %v, want %v", got, want)
	}
}

func (r fenceRig) page(address uint64) {
	p := r.cp.Ports.PageMigration
	p.Deliver(messaging.Msg{ID: r.cp.NewID(), Src: "Driver.Page", Dst: p.AsRemote(),
		Payload: protocol.PageInvalidateReq{PAddr: address, PageSize: 4096}})
}

func (r fenceRig) await(predicate func() bool) {
	r.t.Helper()
	for range 200 {
		r.tick()
		if predicate() {
			return
		}
	}
	r.t.Fatal("CP did not reach the expected state")
}

func TestWaitingXCDFencePrecedesYoungerPageOperations(t *testing.T) {
	for _, acquire := range []bool{true, false} {
		name := "release"
		if acquire {
			name = "external acquire"
		}
		t.Run(name, func(t *testing.T) {
			r := newFenceRig(t)
			r.page(0x1000)
			r.await(func() bool { return r.cp.Middlewares.Control.l2OpsStarted() })
			r.startWaitingFence(acquire)
			// Keep disjoint page jobs arriving while the oldest job is held.
			for _, page := range []uint64{0x2000, 0x3000, 0x4000} {
				r.page(page)
				r.tick()
			}
			if len(r.cp.State.L2Ops) != 4 {
				t.Fatalf("queued %d frames", len(r.cp.State.L2Ops))
			}
			for _, op := range r.cp.State.L2Ops[1:] {
				if op.Started {
					t.Fatal("a newer page operation overtook the pending fence")
				}
			}
			r.finishOlderPageBeforeFence()
		})
	}
}

func (r fenceRig) startWaitingFence(acquire bool) {
	if acquire {
		r.cp.Resources.XCDDirectory.Record("RDMA", 0)
	}
	id := r.launch()
	if acquire {
		r.await(func() bool { return r.cp.State.WaitingForL2Acquire })
		if r.cp.State.AcquireRemoteWrites {
			r.t.Fatal("acquire marked active before the earlier page finished")
		}
		return
	}
	p := r.cp.Ports.XCDDispatch[0]
	r.await(func() bool { _, ok := p.PeekOutgoing(); return ok })
	wg, _ := p.RetrieveOutgoing()
	p.Deliver(messaging.Msg{ID: r.cp.NewID(), Src: wg.Dst, Dst: wg.Src,
		Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{wg.ID}}})
	r.await(func() bool { return r.cp.State.ReleaseKernelID == id })
}

func (r fenceRig) finishOlderPageBeforeFence() {
	r.t.Helper()
	seenFence := false
	for range 80 {
		r.tick()
		msg, ok := r.cp.Ports.ToCaches.RetrieveOutgoing()
		if !ok {
			continue
		}
		req := msg.Payload.(memcontrolprotocol.Req)
		switch {
		case !req.HasRange && req.Command == memcontrolprotocol.CmdEnable:
			seenFence = true
		case req.HasRange && req.Range.Start != 0x1000:
			if !seenFence {
				r.t.Fatal("page started before pending XCD fence")
			}
			return
		}
		r.ack(msg)
	}
	r.t.Fatal("older page, fence and queued pages did not all make progress")
}

func TestKernelReleaseRejectsMissingPrivateL2ControlPort(t *testing.T) {
	s := sim.MakeBuilder().Build()
	d := xcd.NewDirectory(s, "Directory", 2, 128, 128)
	d.AddSlice(0, "XCD0.Bottom", "XCD0.Control")
	d.AddSlice(1, "XCD1.Bottom", "XCD1.Control")
	spec := DefaultSpec()
	spec.WritebackL2OnKernelCompletion = true
	spec.L2Caches = []messaging.RemotePort{"XCD0.Control"}
	c := MakeBuilder().WithSimulation(s).WithSpec(spec).WithXCDDirectory(d).Build("CP")
	defer func() {
		if msg := fmt.Sprint(recover()); !strings.Contains(msg, `XCD 1 L2 control port "XCD1.Control"`) {
			t.Fatalf("initialization did not identify the missing private L2: %s", msg)
		}
	}()
	c.State.Initialize(c)
}
