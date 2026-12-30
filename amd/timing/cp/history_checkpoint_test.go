package cp

import (
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func historyRig(t *testing.T) fenceRig {
	t.Helper()
	s, c := checkpointCP(t, "per-die", func(spec *Spec) {
		spec.HWS = []messaging.RemotePort{"XCD0.HWS", "XCD1.HWS"}
		spec.QueueStartXCD = 1
		spec.XCDTiming = XCDTiming{Pipes: 1, GlobalIdle: 130000000, LocalIdle: 125000000}
		spec.ConstantKernelLaunchOverhead = 1
		spec.SubsequentKernelLaunchOverhead = 1
	})
	return fenceRig{t, s, c}
}

func TestQueueHistoryCheckpoint(t *testing.T) {
	r := historyRig(t)
	launch := func(q uint64, groups uint32) {
		code := &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			WFSgprCount: 16, WIVgprCount: 4}}
		req := protocol.LaunchKernelReq{
			QueueID: q, YoungerQueues: 1, CodeObject: insts.CodeObjectMetadataSnapshot(code),
			Packet: kernels.HsaKernelDispatchPacket{
				GridSizeX: 64 * groups, GridSizeY: 1, GridSizeZ: 1,
				WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1},
		}
		r.cp.Ports.ToDriver.Deliver(messaging.Msg{ID: r.cp.NewID(), Src: r.cp.Spec.Driver,
			Dst: r.cp.Ports.ToDriver.AsRemote(), Payload: req})
	}
	receive := func(die int, want protocol.XCDStartup) messaging.Msg {
		for range 50 {
			r.tick()
			if msg, ok := r.cp.Ports.XCDDispatch[die].RetrieveOutgoing(); ok {
				if got := msg.Payload.(protocol.XCDLaunch).Startup; got != want {
					t.Fatalf("got %d, want %d", got, want)
				}
				return msg
			}
		}
		t.Fatal("no partition")
		return messaging.Msg{}
	}
	// One younger queue rotates the first stripe to XCD 0.
	launch(1, 1)
	first := receive(0, protocol.XCDCold)
	path := filepath.Join(t.TempDir(), "active")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	r = historyRig(t)
	if err := r.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	now := r.cp.CurrentTime()
	r.cp.Ports.XCDDispatch[0].Deliver(messaging.Msg{ID: r.cp.NewID(), RspTo: first.ID, Src: first.Dst, Dst: first.Src,
		Payload: protocol.XCDDone{First: now, Last: now}})
	for range 20 {
		r.tick()
		if _, ok := r.cp.Ports.ToDriver.RetrieveOutgoing(); ok {
			break
		}
	}
	dies := r.cp.State.XCDHistory.Dies
	if dies[0].Active != 0 || dies[0].Last != now || dies[1].Active != 0 || dies[1].Last != 0 {
		t.Fatalf("bad restore: %+v", dies)
	}
	launch(1, 2)
	receive(0, protocol.XCDReuse)
	receive(1, protocol.XCDCold)
	launch(2, 1)
	receive(0, protocol.XCDSwitch)
}
