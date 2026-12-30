package cp

import (
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func historyRig(t *testing.T) fenceRig {
	t.Helper()
	s, c := checkpointCP(t, "per-die", func(spec *Spec) {
		spec.HWS = []messaging.RemotePort{"XCD0.HWS", "XCD1.HWS"}
		spec.QueueStartXCD = 1
		spec.XCDTiming = XCDTiming{Pipes: 1, GlobalIdle: 130_000_000, LocalIdle: 125_000_000,
			Exit: []timing.VTimeInPicoSec{3_000_000, 9_000_000}}
		spec.ConstantKernelLaunchOverhead = 1
		spec.SubsequentKernelLaunchOverhead = 1
	})
	return fenceRig{t, s, c}
}

func (r fenceRig) launchHistory(q uint64, groups uint32, younger int) {
	code := &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
		WFSgprCount: 16, WIVgprCount: 4}}
	req := protocol.LaunchKernelReq{
		QueueID: q, YoungerQueues: younger, CodeObject: insts.CodeObjectMetadataSnapshot(code),
		Packet: kernels.HsaKernelDispatchPacket{
			GridSizeX: 64 * groups, GridSizeY: 1, GridSizeZ: 1,
			WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1},
	}
	r.cp.Ports.ToDriver.Deliver(messaging.Msg{ID: r.cp.NewID(), Src: r.cp.Spec.Driver,
		Dst: r.cp.Ports.ToDriver.AsRemote(), Payload: req})
}

func (r fenceRig) receiveHistory(die int, want protocol.XCDStartup) messaging.Msg {
	t := r.t
	t.Helper()
	for range 50 {
		r.tick()
		if msg, ok := r.cp.Ports.XCDDispatch[die].RetrieveOutgoing(); ok {
			if got := msg.Payload.(protocol.XCDLaunch).Startup; got != want {
				t.Fatalf("XCD %d: startup=%d, want %d", die, got, want)
			}
			return msg
		}
	}
	t.Fatal("no partition")
	return messaging.Msg{}
}

func TestQueueHistoryCheckpoint(t *testing.T) {
	r := historyRig(t)
	// One younger queue rotates the first stripe to XCD 0.
	r.launchHistory(1, 1, 1)
	first := r.receiveHistory(0, protocol.XCDCold)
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
	r.launchHistory(1, 2, 1)
	r.receiveHistory(0, protocol.XCDReuse)
	r.receiveHistory(1, protocol.XCDCold)
	r.launchHistory(2, 1, 1)
	r.receiveHistory(0, protocol.XCDSwitch)
}

func restoreExitProbe(t *testing.T, idle timing.VTimeInPicoSec) (fenceRig, timing.VTimeInPicoSec) {
	t.Helper()
	r := historyRig(t)
	r.launchHistory(1, 2, 0)
	msgs := []messaging.Msg{r.receiveHistory(0, protocol.XCDCold), r.receiveHistory(1, protocol.XCDCold)}
	last := r.cp.CurrentTime()
	for die, msg := range msgs {
		r.cp.Ports.XCDDispatch[die].Deliver(messaging.Msg{ID: r.cp.NewID(), RspTo: msg.ID,
			Src: msg.Dst, Dst: msg.Src, Payload: protocol.XCDDone{First: last, Last: last}})
	}
	// Keep a scheduled event so the idle engine advances to the probe time.
	r.cp.TickAt(last + idle)
	if err := r.s.Engine().(*timing.SerialEngine).RunUntil(last + idle); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.cp.Ports.ToDriver.RetrieveOutgoing(); !ok || r.cp.CurrentTime() < last+idle {
		t.Fatal("first dispatch did not complete")
	}

	// Stripe 0 belongs to XCD 1. Save after admission, before either port sends.
	r.launchHistory(1, 2, 0)
	for range 20 {
		r.tick()
		if r.cp.State.XCDHistory.Global.Active == 2 {
			break
		}
	}
	if r.cp.State.XCDHistory.Global.Active != 2 || r.cp.State.Dispatchers[0].NumDispatchedWGs != 0 {
		t.Fatal("missed admission checkpoint")
	}
	path := filepath.Join(t.TempDir(), "admitted")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	r = historyRig(t)
	if err := r.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	return r, last
}

func TestQueueHistoryExitAcrossDispatchCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name     string
		idle     timing.VTimeInPicoSec
		modes    [2]protocol.XCDStartup
		deadline [2]timing.VTimeInPicoSec
	}{
		{
			name: "local", idle: 126_000_000,
			modes:    [2]protocol.XCDStartup{protocol.XCDReuse, protocol.XCDWake},
			deadline: [2]timing.VTimeInPicoSec{0, 134_000_000},
		},
		{
			name: "both", idle: 131_000_000,
			modes:    [2]protocol.XCDStartup{protocol.XCDCold, protocol.XCDCold},
			deadline: [2]timing.VTimeInPicoSec{133_000_000, 134_000_000},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, last := restoreExitProbe(t, tc.idle)
			for die, mode := range tc.modes {
				msg := r.receiveHistory(die, mode)
				got := msg.Payload.(protocol.XCDLaunch)
				want := tc.deadline[die]
				if want != 0 {
					want += last
				}
				if got.FirstXCD != 1 || got.NotBefore != want {
					t.Fatalf("XCD %d: first=%d, deadline=%d, want first=1, deadline=%d", die, got.FirstXCD, got.NotBefore, want)
				}
			}
		})
	}
}
