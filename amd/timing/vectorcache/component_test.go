package vectorcache

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

func TestModelingContract(t *testing.T) { modelingtest.CheckTicking(t, (*Comp)(nil), DefaultSpec()) }

type rig struct {
	t     *testing.T
	c     *Comp
	s     *sim.Simulation
	cycle uint64
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigWithWays(t, DefaultSpec().NumWays)
}

func newRigWithWays(t *testing.T, ways int) *rig {
	t.Helper()
	return newCacheRig(t, ways, false)
}

func newCacheRig(t *testing.T, ways int, through bool) *rig {
	t.Helper()
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	cfg := DefaultSpec()
	var directory *xcd.Directory
	cfg.Bottom.Destinations = []messaging.RemotePort{"L2.Top"}
	ports := []string{"Top", "Bottom", "Control"}
	if through {
		directory = xcd.NewDirectory(s, "Directory", 1, 128, 128).WithPresence(64, 64)
		directory.AddSlice(0, "L2.Bottom", "L2.Control")
		directory.AddWriter(0, "L1.Through[0]")
		directory.TrackPublishedStores()
		cfg.PackStoreLines = true
		cfg.ThroughEntries = 1
		cfg.ThroughMemory.Destinations = []messaging.RemotePort{"Shared.Top"}
		ports = append(ports, "Through[0]")
	}
	cfg.BankLatency = 2
	cfg.DirLatency = 2
	cfg.NumReqPerCycle = 2
	cfg.NumSets = 4
	cfg.NumWays = ways
	c := modeling.MakeBuilder[*Comp](cfg).WithSimulation(s).
		WithResources(Resources{XCDDirectory: directory, Storage: mem.MakeStorageBuilder().WithSimulation(s).
			WithCapacity(cfg.ByteSize()).Build("L1.Storage")}).Build("L1")
	link := direct.NewConnection("Link", s, cfg.Freq)
	for _, n := range ports {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 16, OutgoingCapacity: 16}).Build()
		c.BindPort(n, p)
		link.BindPort(p)
	}
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, c: c, s: s}
}
func (r *rig) step(n int) {
	for range n {
		r.c.Middlewares.Pipeline.step(r.cycle)
		r.cycle++
	}
}
func (r *rig) send(p messaging.Port, body any, to uint64) uint64 {
	msg := messaging.Msg{ID: r.c.NewID(), RspTo: to, Src: "Peer.Top", Dst: p.AsRemote(), Payload: body}
	p.Deliver(msg)
	return msg.ID
}
func (r *rig) take(p messaging.Port) messaging.Msg {
	r.t.Helper()
	for range 60 {
		if msg, ok := p.RetrieveOutgoing(); ok {
			return msg
		}
		r.step(1)
	}
	r.t.Fatalf("no outgoing message on %s (state %+v)", p.Name(), r.c.State.Active)
	return messaging.Msg{}
}
func (r *rig) empty(p messaging.Port) {
	r.t.Helper()
	if m, ok := p.PeekOutgoing(); ok {
		r.t.Fatalf("unexpected output on %s: %T", p.Name(), m.Payload)
	}
}
func (r *rig) read(nt bool, addr uint64) uint64 {
	p := memprotocol.ReadReq{Address: addr, AccessByteSize: 4}
	if nt {
		return r.send(r.c.Ports.Top, vectorcacheprotocol.NTReadReq(p), 0)
	}
	return r.send(r.c.Ports.Top, p, 0)
}
func (r *rig) data(id uint64, b []byte) {
	r.send(r.c.Ports.Bottom, memprotocol.DataReadyRsp{Data: b}, id)
}
func (r *rig) dataIs(id uint64, want []byte) {
	r.t.Helper()
	msg := r.take(r.c.Ports.Top)
	if msg.RspTo != id || !bytes.Equal(msg.Payload.(memprotocol.DataReadyRsp).Data, want) {
		r.t.Fatalf("response %+v, want %d %v", msg, id, want)
	}
}

func TestTemporalFillAndNonTemporalEviction(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	a := r.read(false, 0)
	b := r.read(false, 4)
	fill := r.take(bottom)
	if fill.Payload.(memprotocol.ReadReq).AccessByteSize != 128 {
		t.Fatal("wrong fill size")
	}
	r.empty(bottom)
	line := bytes.Repeat([]byte{1}, 128)
	r.data(fill.ID, line)
	r.dataIs(b, line[:4])
	r.dataIs(a, line[:4])
	hit := r.read(false, 0)
	r.dataIs(hit, line[:4])
	r.empty(bottom)
	nt := r.read(true, 4)
	bypass := r.take(bottom)
	lower := bypass.Payload.(memprotocol.ReadReq)
	if lower.Address != 4 || lower.AccessByteSize != 4 {
		t.Fatalf("NT downstream %+v", lower)
	}
	r.data(bypass.ID, []byte{2, 3, 4, 5})
	r.dataIs(nt, []byte{2, 3, 4, 5})
	r.read(false, 0)
	if q := r.take(bottom); q.Payload.(memprotocol.ReadReq).AccessByteSize != 128 {
		t.Fatal("NT read refilled evicted line")
	}
	r.empty(top)
}

func TestPendingFillMaskedStoreAndYoungerRead(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	r.read(false, 0)
	fill := r.take(bottom)
	wr := memprotocol.WriteReq{Address: 2, Data: []byte{7, 9}, DirtyMask: []bool{true, false}}
	store := r.send(top, vectorcacheprotocol.NTWriteReq(wr), 0)
	young := r.read(false, 0)
	r.step(8)
	r.empty(bottom)
	r.data(fill.ID, make([]byte, 128))
	_ = r.take(top)
	q := r.take(bottom)
	w := q.Payload.(memprotocol.WriteReq)
	if w.Address != 2 || !bytes.Equal(w.Data, wr.Data) || !w.DirtyMask[0] || w.DirtyMask[1] {
		t.Fatalf("wrong masked write %+v", w)
	}
	r.step(10)
	r.empty(top)
	r.empty(bottom)
	r.send(bottom, memprotocol.WriteDoneRsp{}, q.ID)
	if ack := r.take(top); ack.RspTo != store {
		t.Fatal("lost lower acknowledgement")
	}
	reload := r.take(bottom)
	fresh := make([]byte, 128)
	fresh[2] = 7
	r.data(reload.ID, fresh)
	r.dataIs(young, fresh[:4])
}

func TestConcurrentBypassReadsMatchOutOfOrderAfterCheckpoint(t *testing.T) {
	r := newRig(t)
	a := r.read(true, 0)
	b := r.read(true, 4)
	first, second := r.take(r.c.Ports.Bottom), r.take(r.c.Ports.Bottom)
	if first.Payload.(memprotocol.ReadReq).Address != 0 || second.Payload.(memprotocol.ReadReq).Address != 4 {
		t.Fatal("bad addresses")
	}
	path := filepath.Join(t.TempDir(), "bypass.zip")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	next := newRig(t)
	if err := next.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	next.cycle = r.cycle
	next.data(second.ID, []byte{2, 2, 2, 2})
	next.dataIs(b, []byte{2, 2, 2, 2})
	next.data(first.ID, []byte{1, 1, 1, 1})
	next.dataIs(a, []byte{1, 1, 1, 1})
}

func TestRangeInvalidateOrdersAndChargesDirectory(t *testing.T) {
	r := newRig(t)
	c := r.c
	first := r.read(false, 0)
	q := r.take(c.Ports.Bottom)
	cmd := memcontrolprotocol.Req{Command: memcontrolprotocol.CmdInvalidate, HasRange: true,
		Range: memcontrolprotocol.AddressRange{End: 512}}
	ackID := r.send(c.Ports.Control, cmd, 0)
	r.step(2)
	r.read(false, 0)
	other := r.read(true, 1024)
	outside := r.take(c.Ports.Bottom)
	if outside.Payload.(memprotocol.ReadReq).Address != 1024 {
		t.Fatal("invalidate failed to gate younger access")
	}
	r.data(outside.ID, []byte{1, 2, 3, 4})
	r.dataIs(other, []byte{1, 2, 3, 4})
	r.empty(c.Ports.Control)
	data := make([]byte, 128)
	r.data(q.ID, data)
	r.dataIs(first, data[:4])
	// Four affected sets, width two and a two-cycle directory pipeline.
	r.step(1)
	r.empty(c.Ports.Control)
	if a := r.take(c.Ports.Control); a.RspTo != ackID || !a.Payload.(memcontrolprotocol.Rsp).Success {
		t.Fatal("bad invalidation acknowledgement")
	}
	if q := r.take(c.Ports.Bottom); q.Payload.(memprotocol.ReadReq).Address != 0 {
		t.Fatal("younger read did not refetch")
	}
}

func TestTemporalWriteUpdatesHitAndWaitsForLower(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	first := r.read(false, 0)
	fill := r.take(bottom)
	line := bytes.Repeat([]byte{3}, 128)
	r.data(fill.ID, line)
	r.dataIs(first, line[:4])
	w := memprotocol.WriteReq{Address: 0, Data: []byte{9, 8, 7, 6}, DirtyMask: []bool{true, false, false, true}}
	id := r.send(top, w, 0)
	forward := r.take(bottom)
	r.step(12)
	r.empty(top)
	// Wait for the lower-level write acknowledgement even after the bank update.
	r.send(bottom, memprotocol.WriteDoneRsp{}, forward.ID)
	if r.take(top).RspTo != id {
		t.Fatal("wrong write response")
	}
	hit := r.read(false, 0)
	r.dataIs(hit, []byte{9, 3, 3, 6})
	r.empty(bottom)
}

func TestBypassStoresStreamAndYoungerReadWaitsForBothAcks(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	w := vectorcacheprotocol.NTWriteReq{Address: 8, Data: []byte{1}}
	a := r.send(top, w, 0)
	w.Data = []byte{2}
	b := r.send(top, w, 0)
	r.read(false, 8)
	first, second := r.take(bottom), r.take(bottom)
	if first.Payload.(memprotocol.WriteReq).Data[0] != 1 || second.Payload.(memprotocol.WriteReq).Data[0] != 2 {
		t.Fatal("stores reached L2 out of issue order")
	}
	r.send(bottom, memprotocol.WriteDoneRsp{}, second.ID)
	if r.take(top).RspTo != b {
		t.Fatal("wrong ACK")
	}
	r.step(8)
	r.empty(bottom)
	r.send(bottom, memprotocol.WriteDoneRsp{}, first.ID)
	if r.take(top).RspTo != a {
		t.Fatal("wrong ACK")
	}
	if q := r.take(bottom); q.Payload.(memprotocol.ReadReq).AccessByteSize != 128 {
		t.Fatal("expected temporal miss")
	}
}

func TestResetDiscardsLateReply(t *testing.T) {
	r := newRig(t)
	r.read(true, 0)
	q := r.take(r.c.Ports.Bottom)
	r.send(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdReset}, 0)
	_ = r.take(r.c.Ports.Control)
	r.data(q.ID, []byte{0, 0, 0, 0})
	r.step(4)
	r.empty(r.c.Ports.Top)
	current := r.read(true, 0)
	next := r.take(r.c.Ports.Bottom)
	r.data(next.ID, []byte{4, 5, 6, 7})
	r.dataIs(current, []byte{4, 5, 6, 7})
}

func TestPauseFreezesFillBankUntilEnabled(t *testing.T) {
	r := newRig(t)
	id := r.read(false, 0)
	q := r.take(r.c.Ports.Bottom)
	data := bytes.Repeat([]byte{6}, 128)
	r.data(q.ID, data)
	r.step(1)
	stop := r.cycle
	ready := r.c.State.Active[0].ReadyAt
	if ready <= stop {
		t.Fatal("expected an in-flight bank fill")
	}
	r.send(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdPause}, 0)
	_ = r.take(r.c.Ports.Control)
	r.step(20)
	r.empty(r.c.Ports.Top)
	resume := r.cycle
	r.send(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdEnable}, 0)
	_ = r.take(r.c.Ports.Control)
	if got := r.c.State.Active[0].ReadyAt; got != ready+(resume-stop) {
		t.Fatalf("bank completion moved to cycle %d", got)
	}
	r.dataIs(id, data[:4])
}

func TestBypassRetriesFullLowerPortWithoutEarlyEviction(t *testing.T) {
	r := newRig(t)
	c := r.c
	first := r.read(false, 0)
	q := r.take(c.Ports.Bottom)
	initial := make([]byte, 128)
	r.data(q.ID, initial)
	r.dataIs(first, initial[:4])
	var occupied int
	for c.Ports.Bottom.CanSend() {
		c.Ports.Bottom.Send(messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: "L2.Top",
			Payload: memprotocol.ReadReq{AccessByteSize: 4}})
		occupied++
	}
	nt := r.read(true, 0)
	r.step(8)
	_, _, hit := c.Spec.SetIndexing.Lookup(&c.State.Directory, c.Spec.NumSets, 1<<c.Spec.Log2BlockSize, 0, 0)
	if !hit {
		t.Fatal("blocked NT request evicted the resident copy before issue")
	}
	for range occupied {
		r.take(c.Ports.Bottom)
	}
	bypass := r.take(c.Ports.Bottom)
	r.step(5)
	r.empty(c.Ports.Bottom)
	r.data(bypass.ID, []byte{1, 2, 3, 4})
	r.dataIs(nt, []byte{1, 2, 3, 4})
}

func (r *rig) command(cmd memcontrolprotocol.Command) {
	r.t.Helper()
	id := r.send(r.c.Ports.Control, memcontrolprotocol.Req{Command: cmd}, 0)
	rsp := r.take(r.c.Ports.Control)
	if rsp.RspTo != id || !rsp.Payload.(memcontrolprotocol.Rsp).Success {
		r.t.Fatalf("command %v failed: %+v", cmd, rsp)
	}
}

func TestRefillUsesEmptyWayLeftByNT(t *testing.T) {
	r := newRigWithWays(t, 2)
	// All three addresses map to set zero. The first two fill both ways.
	firstFour := []byte{1, 1, 1, 1}
	for _, addr := range []uint64{0, 512} {
		id := r.read(false, addr)
		q := r.take(r.c.Ports.Bottom)
		r.data(q.ID, bytes.Repeat([]byte{1}, 128))
		r.dataIs(id, firstFour)
	}
	id := r.read(true, 512)
	q := r.take(r.c.Ports.Bottom)
	r.data(q.ID, firstFour)
	r.dataIs(id, firstFour)
	// The NT access evicted the MRU way. Its hole must be used for the new tag.
	id = r.read(false, 1024)
	q = r.take(r.c.Ports.Bottom)
	r.data(q.ID, bytes.Repeat([]byte{2}, 128))
	r.dataIs(id, []byte{2, 2, 2, 2})
	id = r.read(false, 0)
	r.dataIs(id, firstFour)
	r.empty(r.c.Ports.Bottom)
}

func TestInvalidatedFillCannotServeReadAfterWriteAround(t *testing.T) {
	r := newRigWithWays(t, 2)
	bottom, top := r.c.Ports.Bottom, r.c.Ports.Top
	before := r.read(false, 0)
	staleFill := r.take(bottom)
	r.command(memcontrolprotocol.CmdPause)
	r.command(memcontrolprotocol.CmdInvalidate)
	r.command(memcontrolprotocol.CmdEnable)

	updated := []byte{1, 2, 3, 4}
	store := r.send(top, memprotocol.WriteReq{Address: 0, Data: updated}, 0)
	after := r.read(false, 0)
	write := r.take(bottom)
	if _, ok := write.Payload.(memprotocol.WriteReq); !ok {
		t.Fatalf("expected write-around, got %T", write.Payload)
	}
	r.step(5)
	r.empty(bottom)
	r.empty(top)

	// The store completes while the invalidated, pre-store read is still in flight.
	r.send(bottom, memprotocol.WriteDoneRsp{}, write.ID)
	if r.take(top).RspTo != store {
		t.Fatal("wrong write acknowledgement")
	}
	freshFill := r.take(bottom)
	if _, ok := freshFill.Payload.(memprotocol.ReadReq); !ok {
		t.Fatalf("expected a fresh fill, got %T", freshFill.Payload)
	}
	fresh := make([]byte, 128)
	copy(fresh, updated)
	r.data(freshFill.ID, fresh)
	r.dataIs(after, updated)
	stale := make([]byte, 128)
	r.data(staleFill.ID, stale)
	r.dataIs(before, stale[:4])
	r.dataIs(r.read(false, 0), updated)
	r.empty(bottom)
}

func TestCPDrainInvalidateEnableWaitsForBypass(t *testing.T) {
	r := newRig(t)
	bottom, ctrl := r.c.Ports.Bottom, r.c.Ports.Control
	id := r.read(true, 0)
	q := r.take(bottom)
	drain := r.send(ctrl, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdDrain}, 0)
	r.step(4)
	r.empty(ctrl)
	queued := r.read(false, 0)
	r.data(q.ID, []byte{9, 8, 7, 6})
	r.dataIs(id, []byte{9, 8, 7, 6})
	if ack := r.take(ctrl); ack.RspTo != drain || !ack.Payload.(memcontrolprotocol.Rsp).Success {
		t.Fatal("bad drain ACK")
	}
	r.step(3)
	r.empty(bottom)
	r.command(memcontrolprotocol.CmdInvalidate)
	r.command(memcontrolprotocol.CmdEnable)
	fetch := r.take(bottom)
	line := bytes.Repeat([]byte{4}, 128)
	r.data(fetch.ID, line)
	r.dataIs(queued, line[:4])
}

func TestScopeReadCombinesOnlyWithinOneInstruction(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	scope := func(id, addr uint64) uint64 {
		return r.send(top, vectorcacheprotocol.ScopeReadReq{Inst: id,
			Read: memprotocol.ReadReq{Address: addr, AccessByteSize: 4}}, 0)
	}
	a, b, c := scope(1, 0), scope(1, 64), scope(2, 0)
	first, second := r.take(bottom), r.take(bottom)
	r.empty(bottom)
	line := make([]byte, 128)
	line[64] = 1
	r.data(first.ID, line)
	r.dataIs(a, line[:4])
	r.dataIs(b, line[64:68])
	r.data(second.ID, line)
	r.dataIs(c, line[:4])
	r.read(false, 0)
	r.take(bottom)
}

func TestScopeReadsCountMembersEvenWhenTheyShareALine(t *testing.T) {
	r := newStoreBufferRig(t)
	r.c.Spec.MaxInFlightRequests = 3
	r.c.Spec.NumMSHREntries = 1
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	scope := func(inst, addr uint64) uint64 {
		return r.send(top, vectorcacheprotocol.ScopeReadReq{Inst: inst,
			Read: memprotocol.ReadReq{Address: addr, AccessByteSize: 64}}, 0)
	}
	a, b := scope(1, 0), scope(1, 64)
	c, d := scope(2, 128), scope(3, 256)
	// Two independent bypass requests can coexist with only one fill MSHR.
	first, second := r.take(bottom), r.take(bottom)
	r.step(4)
	r.empty(bottom)
	if next, ok := top.PeekIncoming(); !ok || next.ID != d {
		t.Fatal("the fourth member must wait for a read slot")
	}
	line := bytes.Repeat([]byte{1}, 128)
	r.data(first.ID, line)
	r.dataIs(a, line[:64])
	r.dataIs(b, line[64:])
	third := r.take(bottom)
	r.data(second.ID, line)
	r.data(third.ID, line)
	r.dataIs(c, line[:64])
	r.dataIs(d, line[:64])
}

func TestScopedWriteWaitsForBothCopiesAcrossRestore(t *testing.T) {
	for _, sharedFirst := range []bool{false, true} {
		r := newCacheRig(t, 4, true)
		data, dirty := make([]byte, 128), make([]bool, 128)
		data[74], dirty[74] = 9, true
		id := r.send(r.c.Ports.Top, vectorcacheprotocol.SectorWriteReq{
			Write: memprotocol.WriteReq{Data: data, DirtyMask: dirty}, ScopeInst: 7,
			Sectors: []vectorcacheprotocol.StoreSector{{ID: 5, Offset: 64, Members: 1}},
		}, 0)
		local, shared := r.take(r.c.Ports.Bottom), r.take(r.c.Ports.Through[0])
		for _, msg := range []messaging.Msg{local, shared} {
			w := msg.Payload.(memprotocol.WriteReq)
			if w.Address != 64 || len(w.Data) != 64 || w.Data[10] != 9 || !w.DirtyMask[10] || w.DirtyMask[11] {
				t.Fatalf("wrong sector %+v", w)
			}
		}
		ack := func(r *rig, through bool) {
			if through {
				r.send(r.c.Ports.Through[0], memprotocol.WriteDoneRsp{}, shared.ID)
			} else {
				r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, local.ID)
			}
		}
		ack(r, sharedFirst)
		r.step(4)
		r.empty(r.c.Ports.Top)
		path := filepath.Join(t.TempDir(), "through.zip")
		if err := r.s.SaveCheckpoint(path); err != nil {
			t.Fatal(err)
		}
		next := newCacheRig(t, 4, true)
		if err := next.s.LoadCheckpoint(path); err != nil {
			t.Fatal(err)
		}
		next.cycle = r.cycle
		ack(next, !sharedFirst)
		if next.take(next.c.Ports.Top).RspTo != id {
			t.Fatal("wrong store acknowledgement")
		}
		next.empty(next.c.Ports.Bottom)
		next.empty(next.c.Ports.Through[0])
	}
}

func TestOnlyDeviceStoreCanRetireAfterBothAcknowledgements(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		device, ungrouped, ordinary bool
	}{
		{"device", true, false, false},
		{"system", false, false, false},
		{"ungrouped", true, true, false},
		{"packed ordinary", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCacheRig(t, 4, true)
			w := memprotocol.WriteReq{Data: make([]byte, 128)}
			gathered := vectorcacheprotocol.SectorWriteReq{Write: w, ScopeInst: 7,
				Sectors: []vectorcacheprotocol.StoreSector{
					{ID: 3, Store: 8, StoreMembers: 1, Members: 1, DeviceScope: tc.device},
					{ID: 4, Store: 8, StoreMembers: 1, Members: 1, Offset: 64, DeviceScope: tc.device},
				}}
			id := r.send(r.c.Ports.Top, gathered, 0)
			local, shared := r.take(r.c.Ports.Bottom), r.take(r.c.Ports.Through[0])
			d := r.c.Resources.XCDDirectory
			d.RecordReply(shared.Src, 0, shared.ID)
			d.RecordReply(shared.Src, 64, shared.ID)
			r.send(r.c.Ports.Through[0], memprotocol.WriteDoneRsp{}, shared.ID)
			r.step(4)
			if d.RetirePublished("L2.Bottom", w) {
				t.Fatal("publication without a local reply")
			}
			r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, local.ID)
			if r.take(r.c.Ports.Top).RspTo != id {
				t.Fatal("missing store completion")
			}
			if tc.ungrouped {
				r.send(r.c.Ports.Top, w, 0)
				r.take(r.c.Ports.Bottom)
			} else if tc.ordinary {
				gathered.ScopeInst = 0
				r.send(r.c.Ports.Top, gathered, 0)
				r.take(r.c.Ports.Bottom)
			}
			if d.RetirePublished("L2.Bottom", w) != (tc.device && !tc.ungrouped && !tc.ordinary) {
				t.Fatal("wrong publication eligibility")
			}
		})
	}
}

func TestGatheredStorePacksOnlyCompleteOverwrites(t *testing.T) {
	for _, complete := range []bool{true, false} {
		r := newCacheRig(t, 4, true)
		data, dirty := make([]byte, 128), make([]bool, 128)
		for i := range data {
			data[i], dirty[i] = byte(i), i != 90 || complete
		}
		id := r.send(r.c.Ports.Top, vectorcacheprotocol.SectorWriteReq{
			Write: memprotocol.WriteReq{Data: data, DirtyMask: dirty},
			Sectors: []vectorcacheprotocol.StoreSector{
				{ID: 3, Store: 8, StoreMembers: 1, Offset: 0, Members: 1},
				{ID: 4, Store: 8, StoreMembers: 1, Offset: 64, Members: 1},
			},
		}, 0)
		first := r.take(r.c.Ports.Bottom)
		w := first.Payload.(memprotocol.WriteReq)
		if complete {
			if !bytes.Equal(w.Data, data) || w.DirtyMask != nil {
				t.Fatal("expected one full-line write")
			}
		} else {
			second := r.take(r.c.Ports.Bottom)
			other := second.Payload.(memprotocol.WriteReq)
			if len(w.Data) != 64 || other.Address != 64 || other.DirtyMask[26] {
				t.Fatal("a partial overwrite must keep its sector masks")
			}
			r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, second.ID)
			r.step(2)
			r.empty(r.c.Ports.Top)
		}
		r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, first.ID)
		if r.take(r.c.Ports.Top).RspTo != id {
			t.Fatal("wrong store completion")
		}
		r.empty(r.c.Ports.Bottom)
	}
}

func TestThroughCreditSurvivesLocalCompletion(t *testing.T) {
	r := newCacheRig(t, 4, true)
	shared, local := r.c.Ports.Through[0], r.c.Ports.Bottom
	for i := range uint64(2) {
		r.send(r.c.Ports.Top, vectorcacheprotocol.SectorWriteReq{
			Write: memprotocol.WriteReq{Address: i * 128, Data: make([]byte, 64)}, ScopeInst: i + 1,
			Sectors: []vectorcacheprotocol.StoreSector{{ID: 3 + i, Members: 1}},
		}, 0)
	}
	a, b := r.take(shared), r.take(local)
	r.send(local, memprotocol.WriteDoneRsp{}, b.ID)
	r.step(5)
	r.empty(shared)
	r.empty(local)
	if r.c.State.ThroughInFlight != 1 {
		t.Fatal("local response freed the shared credit")
	}
	r.send(shared, memprotocol.WriteDoneRsp{}, a.ID)
	next := r.take(shared)
	if next.Payload.(memprotocol.WriteReq).Address != 128 {
		t.Fatal("shared response did not unblock second write")
	}
	r.send(shared, memprotocol.WriteDoneRsp{}, next.ID)
	r.step(3)
	if r.c.State.ThroughInFlight != 0 {
		t.Fatal("publication credit leaked")
	}
}

func TestRepeatedDeviceStoreWaitsForBothReplies(t *testing.T) {
	for _, sharedFirst := range []bool{true, false} {
		r := newCacheRig(t, 4, true)
		d := r.c.Resources.XCDDirectory
		w := memprotocol.WriteReq{Data: make([]byte, 128)}
		for _, n := range []uint64{10, 20} {
			w.Data[0] = byte(n)
			id := r.send(r.c.Ports.Top, vectorcacheprotocol.SectorWriteReq{Write: w, ScopeInst: n,
				Sectors: []vectorcacheprotocol.StoreSector{
					{ID: n + 1, Store: n, StoreMembers: 1, Members: 1, DeviceScope: true},
					{ID: n + 2, Store: n, StoreMembers: 1, Members: 1, DeviceScope: true, Offset: 64},
				}}, 0)
			local, shared := r.take(r.c.Ports.Bottom), r.take(r.c.Ports.Through[0])
			ack := func(through bool) {
				if through {
					d.RecordReply(shared.Src, 0, shared.ID)
					d.RecordReply(shared.Src, 64, shared.ID)
					r.send(r.c.Ports.Through[0], memprotocol.WriteDoneRsp{}, shared.ID)
				} else {
					r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, local.ID)
				}
			}
			ack(sharedFirst)
			r.step(4)
			r.empty(r.c.Ports.Top)
			if d.RetirePublished("L2.Bottom", w) {
				t.Fatal("eligible after one reply")
			}
			ack(!sharedFirst)
			if r.take(r.c.Ports.Top).RspTo != id {
				t.Fatal("wrong store completion")
			}
		}
		if !d.RetirePublished("L2.Bottom", w) {
			t.Fatal("missing newest confirmed version")
		}
	}
}
