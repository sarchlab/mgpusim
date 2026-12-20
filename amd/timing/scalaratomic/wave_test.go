package scalaratomic

import (
	"encoding/binary"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
)

func waveFixture(t *testing.T) (*sim.Simulation, *Comp) {
	t.Helper()
	return scalarSectorFixture(t, false)
}

func scalarSectorFixture(t *testing.T, independent bool) (*sim.Simulation, *Comp) {
	t.Helper()
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Fatal(err)
		}
	})
	spec := DefaultSpec()
	spec.Memory = "AT.Top"
	spec.Translators.Destinations = []messaging.RemotePort{spec.Memory}
	spec.Wave = WaveSpec{Width: 4, MaxPending: 16, LineBytes: 64, Capacity: 128, MemoryWidth: 4, Channels: 128,
		IntegerCycles: 16, FloatCycles: 18, ReturnCycles: 500, IssueCycles: 16,
		PostedFloatPercent: 125, PostedSaturation: 16,
		ReturnQueuePerChannel: 16, ReturnSaturation: 24,
		SectorCycles: 7, FloatSectorCycles: 9, ReturnSectorCycles: 30}
	spec.Wave.IndependentScalarSectors = independent
	d := NewDirectory(s, "Sectors", spec.Wave.LineBytes)
	c := modeling.MakeBuilder[*Comp](spec).WithSimulation(s).WithResources(Resources{Directory: d}).Build("Atomic")
	link := direct.NewConnection("Link", s, spec.Freq)
	for _, name := range []string{"Top", "Bottom", "Control[0]"} {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 8, OutgoingCapacity: 8}).Build()
		c.BindPort(name, p)
		link.BindPort(p)
	}
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestWaveAtomicsAcrossCheckpoint(t *testing.T) {
	s, c := waveFixture(t)
	r := WaveRequest{PID: 1, Op: Add, Mask: 5, Returns: true,
		Lanes: []Operand{{Address: 32, Value: 1}, {Address: 32, Value: 2}}}
	cas := WaveRequest{PID: 1, Op: CompareSwap, Mask: 1, Returns: true,
		Lanes: []Operand{{Address: 32, Value: 12, High: 8}}}
	for _, payload := range []WaveRequest{r, cas} {
		c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: payload})
	}
	modelingtest.Tick(c)
	fill, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok || fill.Payload != (memprotocol.ReadReq{Address: 0, PID: 1, AccessByteSize: 64}) {
		t.Fatal("expected one line fill", fill)
	}
	if _, ok = c.Ports.Bottom.RetrieveOutgoing(); ok {
		t.Fatal("second request missed pending line")
	}
	file := filepath.Join(t.TempDir(), "pending.zip")
	if err := s.SaveCheckpoint(file); err != nil {
		t.Fatal(err)
	}
	s, c = waveFixture(t)
	if err := s.LoadCheckpoint(file); err != nil {
		t.Fatal(err)
	}
	d := c.Resources.Directory
	if !d.Overlaps(1, 32, 4) || d.Overlaps(2, 32, 4) || d.Overlaps(1, 64, 4) {
		t.Fatal("directory lost address space or range")
	}
	data := make([]byte, 64)
	data[32] = 5
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: fill.ID, Payload: memprotocol.DataReadyRsp{Data: data}})
	modelingtest.Tick(c)
	if data[32] != 5 {
		t.Fatal("atomic update mutated the original read response", data[32])
	}
	q := c.State.Waves.Completed
	if len(q) != 2 || !slices.Equal(q[0].Reply.Old, []uint32{5, 6}) || !slices.Equal(q[1].Reply.Old, []uint32{8}) {
		t.Fatalf("old values %+v", q)
	}
	checkPublication(t, c)
}

func checkPublication(t *testing.T, c *Comp) {
	t.Helper()
	d := c.Resources.Directory
	q := c.State.Waves.Completed
	publish := messaging.Msg{ID: c.NewID(), Src: "CU", Payload: Publish{}}
	c.Ports.Top.Deliver(publish)
	modelingtest.Tick(c)
	if _, ok := c.Ports.Bottom.RetrieveOutgoing(); ok {
		t.Fatal("write overtook pending completions")
	}
	for i := range q {
		q[i].At = c.CurrentTime()
	}
	modelingtest.Tick(c)
	out, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok {
		t.Fatal("no writeback before ordinary access")
	}
	wr := out.Payload.(memprotocol.WriteReq)
	if binary.LittleEndian.Uint32(wr.Data[32:]) != 12 || wr.PID != 1 || wr.Address != 0 {
		t.Fatal("lost CAS update", wr)
	}
	for i, b := range wr.DirtyMask {
		if b != (i >= 32 && i < 36) {
			t.Fatal("dirty mask", i)
		}
	}

	modelingtest.Tick(c)
	if !d.Overlaps(1, 32, 4) {
		t.Fatal("forgot line before write acknowledgment")
	}
	for range 2 {
		if _, ok := c.Ports.Top.RetrieveOutgoing(); !ok {
			t.Fatal("no response")
		}
	}
	if _, ok := c.Ports.Top.RetrieveOutgoing(); ok {
		t.Fatal("early publication")
	}
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: out.ID, Payload: memprotocol.WriteDoneRsp{}})
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	ack, ok := c.Ports.Top.RetrieveOutgoing()
	if !ok || ack.RspTo != publish.ID || d.Overlaps(1, 32, 4) {
		t.Fatal("publication not complete", ack)
	}
}

func TestAtomicFenceWaitsForWriteAcknowledgment(t *testing.T) {
	_, c := waveFixture(t)
	req := WaveRequest{PID: 2, Op: UnsignedMin, Mask: 1, Lanes: []Operand{{Address: 64, Value: 7}}}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: req})
	modelingtest.Tick(c)
	fill, _ := c.Ports.Bottom.RetrieveOutgoing()
	control := c.Ports.Control[0]
	drain := messaging.Msg{ID: c.NewID(), Src: "CP", Payload: memcontrolprotocol.Req{Command: memcontrolprotocol.CmdDrain}}
	control.Deliver(drain)
	data := make([]byte, 64)
	data[0] = 9
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: fill.ID, Payload: memprotocol.DataReadyRsp{Data: data}})
	modelingtest.Tick(c)
	c.State.Waves.Completed[0].At = c.CurrentTime()
	modelingtest.Tick(c)
	write, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok || write.Payload.(memprotocol.WriteReq).Data[0] != 7 {
		t.Fatal("no dirty update")
	}

	if _, ok := control.RetrieveOutgoing(); ok {
		t.Fatal("drain overtook write")
	}
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: write.ID, Payload: memprotocol.WriteDoneRsp{}})
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	ack, ok := control.RetrieveOutgoing()
	if !ok || ack.RspTo != drain.ID || !c.State.Waves.Paused {
		t.Fatal("no drain", ack)
	}
	for _, cmd := range []memcontrolprotocol.Command{memcontrolprotocol.CmdFlush, memcontrolprotocol.CmdEnable} {
		control.Deliver(messaging.Msg{ID: c.NewID(), Src: "CP", Payload: memcontrolprotocol.Req{Command: cmd}})
		modelingtest.Tick(c)
		if _, ok := control.RetrieveOutgoing(); !ok {
			t.Fatal("no ack", cmd)
		}
	}
	if c.State.Waves.Paused {
		t.Fatal("atomic unit did not resume")
	}
}

func TestDisjointScalarAndWaveRequestsOverlap(t *testing.T) {
	_, c := waveFixture(t)
	req := WaveRequest{Wave: 1, PID: 2, Op: Add, Mask: 1, Lanes: []Operand{{Address: 64, Value: 7}}}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: req})
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: Request{PID: 2, Op: Load, Address: 0}})
	modelingtest.Tick(c)
	scalar, first := c.Ports.Bottom.RetrieveOutgoing()
	wave, second := c.Ports.Bottom.RetrieveOutgoing()
	if !first || !second || scalar.Payload.(memprotocol.ReadReq).Address != 0 ||
		wave.Payload.(memprotocol.ReadReq).Address != 64 {
		t.Fatal("disjoint requests were serialized")
	}
	for _, id := range []uint64{wave.ID, scalar.ID} {
		c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: id,
			Payload: memprotocol.DataReadyRsp{Data: make([]byte, 64)}})
		modelingtest.Tick(c)
	}
	if len(c.State.Waves.Completed) != 1 || len(c.State.Pending) != 0 {
		t.Fatal("lost an independent response")
	}
}

func TestWordDependenciesAndIssueSlots(t *testing.T) {
	cfg := WaveSpec{LineBytes: 64, IntegerCycles: 16, FloatCycles: 18, IssueCycles: 16,
		AddressHalfCycles: 5, AddressOverlap: 3}
	s := waveService{Lines: []sector{{Data: make([]byte, 64), Dirty: make([]bool, 64), Ready: make([]uint64, 16)}}}
	r := WaveRequest{Op: Add, Lanes: []Operand{{Address: 0, Value: 3}, {Address: 4, Value: 2}}}
	var p packetLayout
	if got := s.updateWords(&cfg, 100, r, &p, nil); got != 116 || p.Repeats != 1 {
		t.Fatal("independent dwords", got, p.Repeats)
	}
	r.Lanes[1].Address = 0
	if got := s.updateWords(&cfg, 101, r, &p, nil); got != 148 || p.Repeats != 2 {
		t.Fatal("same dword", got, p.Repeats)
	}
	p.Stripes = 1
	if got := cfg.issueCycles(r, &p); got != 32 {
		t.Fatal("repeated address cost", got)
	}
	p.Stripes = 32
	if got := cfg.issueCycles(r, &p); got != 77 {
		t.Fatal("address issue width", got)
	}
}

func TestRangedCopyFlushPublishesWithoutPausing(t *testing.T) {
	_, c := waveFixture(t)
	req := WaveRequest{Wave: 1, PID: 1, Op: Add, Mask: 1, Lanes: []Operand{{Address: 0, Value: 3}}}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: req})
	modelingtest.Tick(c)
	fill, _ := c.Ports.Bottom.RetrieveOutgoing()
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: fill.ID,
		Payload: memprotocol.DataReadyRsp{Data: make([]byte, 64)}})
	modelingtest.Tick(c)
	c.State.Waves.Completed[0].At = c.CurrentTime()
	port := c.Ports.Control[0]
	flush := messaging.Msg{ID: c.NewID(), Src: "CP",
		Payload: memcontrolprotocol.Req{Command: memcontrolprotocol.CmdFlush, HasRange: true,
			Range: memcontrolprotocol.AddressRange{Start: 1000, End: 1004}}}
	port.Deliver(flush)
	modelingtest.Tick(c)
	if _, ok := port.RetrieveOutgoing(); ok {
		t.Fatal("copy before publication")
	}
	write, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok || write.Payload.(memprotocol.WriteReq).Data[0] != 3 {
		t.Fatal("missing dirty bytes")
	}
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: write.ID, Payload: memprotocol.WriteDoneRsp{}})
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	if ack, ok := port.RetrieveOutgoing(); !ok || ack.RspTo != flush.ID || c.State.Waves.Paused {
		t.Fatal("copy did not resume", ack)
	}
}

func TestPostedFloatFactorRoundsUpToWholeChannelCycles(t *testing.T) {
	cfg := WaveSpec{Channels: 4, ReturnQueuePerChannel: 2, ReturnSaturation: 4, PostedPacketCost: 37,
		PostedFloatPercent: 125}
	s := waveService{Lines: make([]sector, 16)}
	var p packetLayout
	if n := s.postedCost(&cfg, WaveRequest{Op: Add}, &p); n != 37 {
		t.Fatalf("integer service %d", n)
	}
	if n := s.postedCost(&cfg, WaveRequest{Op: AddF32}, &p); n != 47 {
		t.Fatalf("floating-point service %d", n)
	}
}

func TestPublishEndsAdmissionBeforeNextPacket(t *testing.T) {
	_, c := waveFixture(t)
	req := WaveRequest{Wave: 1, PID: 2, Op: Add, Mask: 1, Lanes: []Operand{{Address: 64, Value: 1}}}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU0", Payload: Publish{}})
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU1", Payload: req})
	modelingtest.Tick(c)
	if _, ok := c.Ports.Top.RetrieveOutgoing(); !ok || len(c.State.Waves.Lines) != 0 {
		t.Fatal("same-tick refill after Publish")
	}
	modelingtest.Tick(c)
	if !c.Resources.Directory.Overlaps(2, 64, 4) {
		t.Fatal("packet did not resume")
	}
}

func TestScalarTrafficDoesNotThrottleIndependentWaveFills(t *testing.T) {
	_, c := waveFixture(t)
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: Request{PID: 1, Op: Load}})
	modelingtest.Tick(c)
	c.Ports.Bottom.RetrieveOutgoing()
	for i := 1; i <= 2; i++ {
		req := WaveRequest{Wave: uint64(i), PID: 1, Op: Add, Mask: 1, Lanes: []Operand{{Address: uint64(i) * 64, Value: 1}}}
		c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: req})
	}
	modelingtest.Tick(c)
	for range 2 {
		req, ok := c.Ports.Bottom.RetrieveOutgoing()
		if !ok {
			t.Fatal("serialized wave fills")
		}
		c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: req.ID,
			Payload: memprotocol.DataReadyRsp{Data: make([]byte, 64)}})
	}
	modelingtest.Tick(c)
	if len(c.State.Waves.Completed) != 2 || len(c.State.Pending) != 1 {
		t.Fatal("unrelated scalar request reduced wave bandwidth")
	}
}

func TestBufferedSectorExclusionAndCapacity(t *testing.T) {
	_, c := waveFixture(t)
	req := WaveRequest{Wave: 1, PID: 1, Op: Add, Mask: 1, Lanes: []Operand{{Address: 64, Value: 1}}}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: req})
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: Request{PID: 1, Op: LoadPair, Address: 64}})
	modelingtest.Tick(c)
	if !c.State.Waves.Draining || len(c.State.Pending) != 0 {
		t.Fatal("pair passed a buffered atomic")
	}
	a := access{c}
	for i := 2; i <= c.Spec.Wave.Capacity; i++ {
		a.reserve(WaveRequest{PID: 1, Lanes: []Operand{{Address: uint64(i) * 64}}})
	}
	if a.exceedsCapacity(req) {
		t.Fatal("a hit forced eviction")
	}
	req.Lanes = []Operand{{Address: 0}, {Address: 0}}
	if !a.exceedsCapacity(req) {
		t.Fatal("a miss exceeded capacity")
	}
}

func TestServicePressureAndSectorBoundaries(t *testing.T) {
	cfg := WaveSpec{LineBytes: 64, Channels: 2, ReturnQueuePerChannel: 2, ReturnSaturation: 2,
		PostedSaturation: 16, PostedBurstCost: 30, PostedPacketCost: 40,
		ReturnPacketCost: 48, HotReturnCost: 76, PackedSectorCost: 11, BusySectorCost: 27,
		SectorCycles: 7, ReturnSectorCycles: 30}
	s := waveService{Lines: make([]sector, 8), Clients: make(map[uint64]int)}
	r := WaveRequest{Lanes: make([]Operand, 64), Op: Add, Returns: true}
	p := packetLayout{Sectors: 4}
	for _, tc := range []struct{ depth, want int }{{4, 48}, {6, 62}, {8, 76}} {
		s.Completed = make(replies, tc.depth)
		if got := s.fabricCost(&cfg, r, &p); got != tc.want {
			t.Fatalf("return depth %d got %d", tc.depth, got)
		}
	}
	p.Sectors = 64
	if got := s.fabricCost(&cfg, r, &p); got != 1920 {
		t.Fatalf("sparse return cost %d", got)
	}
	for i := range 5 {
		s.Clients[uint64(i)] = 1
	}
	r.Returns, p.Sectors = false, 4
	for _, tc := range []struct{ depth, want int }{{12, 30}, {14, 35}, {16, 40}} {
		s.Completed = make(replies, tc.depth)
		if got := s.fabricCost(&cfg, r, &p); got != tc.want {
			t.Fatalf("posted depth %d got %d", tc.depth, got)
		}
	}
	p.Sectors = 16
	if got := s.fabricCost(&cfg, r, &p); got != 124 {
		t.Fatalf("sparse posted cost %d", got)
	}
}
