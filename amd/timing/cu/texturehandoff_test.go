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
	return configuredTAHandoff(t, TextureSpec{TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 4})
}

func configuredTAHandoff(
	t *testing.T, texture TextureSpec,
) (*sim.Simulation, textureFixture, *vectorrob.Comp, *direct.Connection) {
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
	spec.Texture = texture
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
	if st.TA.Size() != 15 || len(st.Outstanding) != 1 || st.InFlight != 4 {
		t.Fatalf("ROB full: TA=%d outstanding=%d slots=%d", st.TA.Size(), len(st.Outstanding), st.InFlight)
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
		if !ok || st.TA.Size() != 14 || len(st.Outstanding) != 2 || st.InFlight != 8 {
			t.Fatal("releasing a ROB slot must transfer exactly one TA batch")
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
	head, ok := f.u.state().TA.Peek()
	if !ok || first == 0 || head.Task == first || len(f.u.state().Outstanding) != 1 {
		t.Fatal("expected the second batch to be held at TA")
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

func TestStorePayloadCheckpointAndHandoff(t *testing.T) {
	s, f, rob := storeDataSystem(t)
	rec := new(cuMilestoneRecorder)
	c := f.u.cu.comp
	c.TaskTracker().Subscribe(rec, c)
	rob.State.Used = rob.Spec.BufferSize // retain the first packet at ROB.Top
	f.u.AcceptWave(f.wave(28, ^uint64(0), 0, 32))
	f.u.Run()
	f.u.cu.comp.TickLater()
	runTo := func(cycles int) {
		t.Helper()
		until := timing.VTimeInPicoSec(cycles) * f.u.cu.comp.Spec.Freq.Period()
		if err := s.Engine().(*timing.SerialEngine).RunUntil(until); err != nil {
			t.Fatal(err)
		}
	}
	runTo(26) // TA addresses are ready; the first data round packet is due at cycle 34.
	if len(f.u.state().Outstanding) != 0 || f.u.state().TA.Size() != 16 {
		t.Fatal("address handoff occurred before store data was accepted")
	}
	archive := filepath.Join(t.TempDir(), "store-data")
	if err := s.SaveCheckpoint(archive); err != nil {
		t.Fatal(err)
	}
	check := func() uint64 {
		runTo(38)
		if len(f.u.state().Outstanding) != 1 || f.u.state().TA.Size() != 15 ||
			f.u.state().StoreDataFreeQuarter[0] != 16*13 {
			t.Fatal("data service or ROB backpressure lost after checkpoint")
		}
		if f.u.state().InFlight != 4 || f.u.IsIdle() {
			t.Fatal("payload acceptance retired a store before its memory reply")
		}
		return f.u.state().Outstanding[0].ID
	}
	head, ok := f.u.state().TA.Peek()
	if !ok {
		t.Fatal("address head must be present")
	}
	want := check()
	assertStoreDataWait(t, rec, head.Task, c.Name()+".TA.store-data")
	s, f, rob = storeDataSystem(t)
	if err := s.LoadCheckpoint(archive); err != nil {
		t.Fatal(err)
	}
	if got := check(); got != want {
		t.Fatalf("restored handoff ID %d, expected %d", got, want)
	}
	c = f.u.cu.comp
	c.State.Initialize(c)
	if len(c.State.Texture.StoreDataFreeQuarter) != 0 || !f.u.IsIdle() {
		t.Fatal("fresh CU retained old write-data reservations")
	}
}

func assertStoreDataWait(t *testing.T, rec *cuMilestoneRecorder, task uint64, what string) {
	t.Helper()
	cnt := 0
	for _, m := range rec.milestones {
		if m.TaskID == task && m.Kind == tasks.MilestoneKindHardwareResource && m.What == what {
			cnt++
		}
	}
	if cnt != 1 {
		t.Fatalf("got %d payload wait milestones, expected one", cnt)
	}
}

func storeDataSystem(t *testing.T) (*sim.Simulation, textureFixture, *vectorrob.Comp) {
	t.Helper()
	s, f, rob, _ := configuredTAHandoff(t, TextureSpec{TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 4,
		AddressTagBanks: 4, StoreDataContexts: 2, StoreDataLatency: 30, StoreIssueQuarters: 7, StoreReplayQuarters: 2})
	return s, f, rob
}

func TestTwoStorePayloadIssuersPreserveTAOrder(t *testing.T) {
	s, f, rob := storeDataSystem(t)
	rob.State.Used = rob.Spec.BufferSize
	c := f.u.cu.comp
	w := f.wave(28, ^uint64(0), 0, 32)
	first := w.InstID()
	f.u.AcceptWave(w)
	f.u.Run()
	c.TickLater()
	engine := s.Engine().(*timing.SerialEngine)
	var second uint64
	for cycle := 1; cycle <= 110; cycle++ {
		if err := engine.RunUntil(timing.VTimeInPicoSec(cycle) * c.Spec.Freq.Period()); err != nil {
			t.Fatal(err)
		}
		rob.Ports.Top.RetrieveIncoming() // let the address link accept a packet per cycle
		if cycle == 17 || cycle == 20 {
			w = f.wave(28, 1, cycle*128, 0)
			if cycle == 17 {
				second = w.InstID()
			}
			f.u.AcceptWave(w)
			f.u.Run()
			c.TickLater()
		}
	}
	st := f.u.state()
	if len(st.StoreDataFreeQuarter) != 2 || len(st.Outstanding) != 18 {
		t.Fatalf("got %d issuers and %d handoffs", len(st.StoreDataFreeQuarter), len(st.Outstanding))
	}
	for _, b := range st.Outstanding[:16] {
		if b.Inst != first {
			t.Fatal("a younger store batch passed the first instruction")
		}
	}
	older, younger := st.Outstanding[15], st.Outstanding[16]
	if younger.Inst != second || younger.StoreDataReadyAt >= older.StoreDataReadyAt ||
		st.Outstanding[17].Inst != w.InstID() {
		t.Fatal("independent issuers did not overlap their payloads or lost address order")
	}
}
