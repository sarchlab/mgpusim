package cu

import (
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorrob"
)

func makeTAHandoff(t *testing.T) (*sim.Simulation, textureFixture, *vectorrob.Comp, *direct.Connection) {
	t.Helper()
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() { _ = s.Terminate() })
	ports := twowaybuffered.MakeBuilder().WithSimulation(s)
	rs := vectorrob.DefaultSpec()
	rs.Bottom = "AT.Top"
	rob := modeling.MakeBuilder[*vectorrob.Comp](rs).WithSimulation(s).Build("ROB")
	for _, name := range []string{"Top", "Bottom", "Control"} {
		rob.BindPort(name, ports.Build())
	}
	spec := DefaultSpec()
	spec.Texture = TextureSpec{TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 4}
	spec.VectorMemModules = mem.AddressMapper{Destinations: []messaging.RemotePort{rob.Ports.Top.AsRemote()}}
	c := MakeBuilder().WithSimulation(s).WithSpec(spec).Build("CU")
	for _, name := range []string{DispatchPortName, InstMemPortName, ScalarMemPortName, VectorMemPortName} {
		c.BindPort(name, ports.Build())
	}
	c.BindPort(VectorBatchPortName, NewTAOutputPort(s, 4))
	link := direct.NewConnection("Link", s, spec.Freq)
	link.BindPort(c.Ports.VectorBatch[0])
	link.BindPort(rob.Ports.Top)
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	f := textureFixture{t: t, u: MiddlewareOf(c).VectorMemUnit.(*textureUnit), clock: &fakeEngine{}}
	return s, f, rob, link
}

func TestTAHoldsBatchUntilROBPortAccepts(t *testing.T) {
	s, f, rob, link := makeTAHandoff(t)
	st := f.u.state()
	st.TA.BindClock(f.clock)
	st.TD.BindClock(f.clock)
	f.u.AcceptWave(f.wave(20, ^uint64(0), 0, 128))
	for cycle := 0; cycle <= 25; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	link.Handle(nil)
	if st.TA.Size() != 15 || len(st.Outstanding) != 1 || st.InFlight != 4 {
		t.Fatalf("first handoff: TA=%d outstanding=%d slots=%d", st.TA.Size(), len(st.Outstanding), st.InFlight)
	}
	for cycle := 26; cycle <= 32; cycle++ {
		f.at(cycle)
		f.u.Run()
		link.Handle(nil)
	}
	// The second batch is on the link, out of TA's last stage, and not handed off.
	if st.TA.Size() != 14 || !st.OfferHeld || len(st.Outstanding) != 1 || st.InFlight != 4 {
		t.Fatalf("ROB full: TA=%d offered=%t outstanding=%d slots=%d",
			st.TA.Size(), st.OfferHeld, len(st.Outstanding), st.InFlight)
	}
	archive := filepath.Join(t.TempDir(), "held-batch")
	if err := s.SaveCheckpoint(archive); err != nil {
		t.Fatal(err)
	}
	checkTransfer := func() uint64 {
		t.Helper()
		first, _ := rob.Ports.Top.RetrieveIncoming()
		link.Handle(nil)
		second, ok := rob.Ports.Top.PeekIncoming()
		if !ok || st.TA.Size() != 14 || st.OfferHeld || len(st.Outstanding) != 2 || st.InFlight != 8 {
			t.Fatal("releasing a ROB slot must transfer exactly the offered batch")
		}
		if first.ID != st.Outstanding[0].ID || second.ID != st.Outstanding[1].ID || first.ID == second.ID {
			t.Fatal("handoff changed batch identity or order")
		}
		return second.ID
	}
	want := checkTransfer()
	s, f, rob, link = makeTAHandoff(t)
	if err := s.LoadCheckpoint(archive); err != nil {
		t.Fatal(err)
	}
	st = f.u.state()
	f.at(32)
	st.TA.BindClock(f.clock)
	st.TD.BindClock(f.clock)
	if got := checkTransfer(); got != want {
		t.Fatalf("restored a different pending envelope: got %d want %d", got, want)
	}
}

func TestTAOnlyTracesActualLinkWait(t *testing.T) {
	s, f, rob, link := makeTAHandoff(t)
	c := f.u.cu.comp
	rec := new(cuMilestoneRecorder)
	started := new(textureTaskLog)
	c.TaskTracker().Subscribe(rec, c)
	c.TaskTracker().Subscribe(started, c)
	// Keep the first delivered batch at the ROB input, blocking the second.
	rob.State.Used = rob.Spec.BufferSize
	f.u.AcceptWave(f.wave(20, ^uint64(0), 0, 128))
	f.u.Run()
	first := started.ta
	c.TickLater()
	if err := s.Engine().(*timing.SerialEngine).RunUntil(36 * c.Spec.Freq.Period()); err != nil {
		t.Fatal(err)
	}
	head, ok := f.u.state().Offered, f.u.state().OfferHeld
	if !ok || first == 0 || head.Task == first || len(f.u.state().Outstanding) != 1 {
		t.Fatal("expected the second batch to be held on the link")
	}
	rob.Ports.Top.RetrieveIncoming()
	link.Handle(nil)
	var immediate, held int
	for _, m := range rec.milestones {
		if m.Kind == tasks.MilestoneKindNetworkBusy {
			switch m.TaskID {
			case first:
				immediate++
			case head.Task:
				held++
			}
		}
	}
	if immediate != 0 || held != 1 {
		t.Fatalf("TA network waits: immediate=%d held=%d, want 0 and 1", immediate, held)
	}
}
