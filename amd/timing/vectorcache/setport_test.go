package vectorcache

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// storeLine sends a store member that alone writes the first sector of a line.
func (r *rig) storeLine(line uint64) uint64 {
	s := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 1}
	return r.sectorMember(line, []vectorcacheprotocol.StoreSector{s}, map[int]byte{0: 1})
}

// answered maps each upward response to the cycle it left in.
func (r *rig) answered(n int) map[uint64]uint64 {
	r.t.Helper()
	at := make(map[uint64]uint64, n)
	for range n {
		msg, cycle := r.leaves(r.c.Ports.Top)
		at[msg.RspTo] = cycle
	}
	return at
}

// Lines 0 and 4 share a set and line 1 has another: the port of a set takes
// its store lines one after another, and the sets work side by side.
func TestSetPortTakesStoreLinesOfOneSetInTurn(t *testing.T) {
	r := newRig(t)
	r.c.Spec.SetPortStoreCycles = 4
	bottom := r.c.Ports.Bottom
	first, second, other := r.storeLine(0), r.storeLine(4*128), r.storeLine(128)
	for range 3 {
		r.send(bottom, memprotocol.WriteDoneRsp{}, r.take(bottom).ID)
	}
	at := r.answered(3)
	if at[second]-at[first] != 4 {
		t.Fatalf("lines of one set answered %d cycles apart, want 4", at[second]-at[first])
	}
	if at[other] >= at[second] {
		t.Fatalf("a line of another set waited for this set: cycles %v", at)
	}
}

// The port works on a line while the lower cache does. A lower answer that
// arrives after the port has finished is passed on as without the port.
func TestSetPortWorksWhileTheLowerCacheDoes(t *testing.T) {
	var answered [2]uint64
	for i, cycles := range []int{0, 4} {
		r := newRig(t)
		r.c.Spec.SetPortStoreCycles = cycles
		id := r.storeLine(0)
		w := r.take(r.c.Ports.Bottom)
		r.step(20)
		r.empty(r.c.Ports.Top)
		r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, w.ID)
		answered[i] = r.answered(1)[id]
	}
	if answered[0] != answered[1] {
		t.Fatalf("answered in cycle %d with the port and %d without", answered[1], answered[0])
	}
}

// Two members of one store instruction carry bytes of the same line. The
// port takes the line once, so a line of the next store waits one turn.
func TestSetPortTakesALineOfOneStoreOnce(t *testing.T) {
	r := newStoreBufferRig(t)
	r.c.Spec.SetPortStoreCycles = 4
	store := r.c.NewID()
	s := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 2, Store: store, StoreMembers: 2}
	r.sectorMember(0, []vectorcacheprotocol.StoreSector{s}, map[int]byte{0: 1})
	r.sectorMember(0, []vectorcacheprotocol.StoreSector{s}, map[int]byte{4: 2})
	r.take(r.c.Ports.Bottom)
	a, b := r.c.State.Active[0], r.c.State.Active[1]
	if a.PortDoneAt == 0 || a.PortDoneAt != b.PortDoneAt || r.c.State.SetPortFreeAt[0] != a.PortDoneAt {
		t.Fatalf("members done at %d and %d, port free at %d", a.PortDoneAt, b.PortDoneAt, r.c.State.SetPortFreeAt[0])
	}
	if len(r.c.State.StorePorts) != 0 {
		t.Fatalf("the turns of a store whose members have all arrived are kept: %+v", r.c.State.StorePorts)
	}
}

// The port takes a line of one store once also when a release under pressure
// has sent, acknowledged and answered the first member of the line before the
// second arrives.
func TestSetPortTakesALineOnceAcrossAnEarlyRelease(t *testing.T) {
	r := newStoreBufferRig(t)
	r.c.Spec.SetPortStoreCycles = 4
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	s := []vectorcacheprotocol.StoreSector{{ID: r.c.NewID(), Members: 2, Store: r.c.NewID(), StoreMembers: 2}}
	first := r.sectorMember(0, s, map[int]byte{0: 1})
	r.send(top, vectorcacheprotocol.FlushStoreMembers{IDs: []uint64{first}}, 0)
	r.send(bottom, memprotocol.WriteDoneRsp{}, r.take(bottom).ID)
	if got := r.take(top).RspTo; got != first || len(r.c.State.Active) != 0 {
		t.Fatalf("answered %d with %d members left, want the first member alone", got, len(r.c.State.Active))
	}
	turn := r.c.State.SetPortFreeAt[0]
	second := r.sectorMember(0, s, map[int]byte{4: 2})
	r.send(bottom, memprotocol.WriteDoneRsp{}, r.take(bottom).ID)
	if got := r.take(top).RspTo; got != second {
		t.Fatalf("answered %d, want the second member", got)
	}
	if after := r.c.State.SetPortFreeAt[0]; after != turn || len(r.c.State.StorePorts) != 0 {
		t.Fatalf("port free at %d after the first member and %d after the second; turns kept: %+v",
			turn, after, r.c.State.StorePorts)
	}
}

// A checkpoint taken while a store waits for its port restores the wait, the
// tick that ends it and the turn of its line: the member that arrives after
// the restore shares that turn, and both are answered as without a checkpoint.
func TestSetPortWaitSurvivesACheckpoint(t *testing.T) {
	build := func() *rig {
		r := newStoreBufferRig(t)
		r.c.Spec.SetPortStoreCycles = 45
		return r
	}
	r := build()
	s := []vectorcacheprotocol.StoreSector{{ID: r.c.NewID(), Members: 2, Store: r.c.NewID(), StoreMembers: 2}}
	first := r.sectorMember(0, s, map[int]byte{0: 1})
	r.send(r.c.Ports.Top, vectorcacheprotocol.FlushStoreMembers{IDs: []uint64{first}}, 0)
	r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, r.take(r.c.Ports.Bottom).ID)
	r.step(3)
	due := r.c.State.Active[0].PortDoneAt
	path := filepath.Join(t.TempDir(), "port-wait")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	next := build()
	if err := next.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	next.cycle = r.cycle
	if !next.wakesAt(due) || next.c.State.SetPortFreeAt[0] != due {
		t.Fatalf("restored port free at %d, want %d with its tick", next.c.State.SetPortFreeAt[0], due)
	}
	var answers [2]map[uint64]uint64
	for i, v := range []*rig{r, next} {
		second := v.sectorMember(0, s, map[int]byte{4: 2})
		v.send(v.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, v.take(v.c.Ports.Bottom).ID)
		at := v.answered(2)
		if at[first] != due || v.c.State.SetPortFreeAt[0] != due {
			t.Fatalf("run %d: first member answered in cycle %d, port free at %d, want %d", i, at[first],
				v.c.State.SetPortFreeAt[0], due)
		}
		answers[i] = map[uint64]uint64{first: at[first], 0: at[second]}
	}
	if answers[0][0] != answers[1][0] {
		t.Fatalf("second member answered in cycle %d without and %d with the checkpoint", answers[0][0], answers[1][0])
	}
}

// A non-temporal read uses the port of its set; a temporal fill does not.
func TestSetPortTakesBypassReadsOfOneSetInTurn(t *testing.T) {
	r := newRig(t)
	r.c.Spec.SetPortReadCycles = 2
	bottom := r.c.Ports.Bottom
	first, second := r.read(true, 0), r.read(true, 4*128)
	for range 2 {
		r.data(r.take(bottom).ID, []byte{1, 2, 3, 4})
	}
	at := r.answered(2)
	if at[second]-at[first] != 2 {
		t.Fatalf("bypass reads of one set answered %d cycles apart, want 2", at[second]-at[first])
	}
	if free := r.c.State.SetPortFreeAt[0]; free == 0 {
		t.Fatal("bypass reads did not use the set port")
	}
	before := r.c.State.SetPortFreeAt[0]
	fill := r.read(false, 8*128)
	r.data(r.take(bottom).ID, bytes.Repeat([]byte{7}, 128))
	r.dataIs(fill, []byte{7, 7, 7, 7})
	if r.c.State.SetPortFreeAt[0] != before {
		t.Fatal("a temporal fill used the set port")
	}
}

// A non-temporal store takes the store path: its sector is gathered and sent
// as one lower write, and it evicts the resident copy instead of updating it.
func TestNonTemporalSectorStoreEvictsAndGathers(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	line := bytes.Repeat([]byte{9}, 128)
	warm := r.read(false, 0)
	r.data(r.take(bottom).ID, line)
	r.dataIs(warm, line[:4])

	s := []vectorcacheprotocol.StoreSector{{ID: r.c.NewID(), Members: 2}}
	member := func(offset int, v byte) uint64 {
		w := memprotocol.WriteReq{Address: 0, Data: make([]byte, 128), DirtyMask: make([]bool, 128)}
		w.Data[offset], w.DirtyMask[offset] = v, true
		return r.send(top, vectorcacheprotocol.SectorWriteReq{Write: w, Sectors: s, NonTemporal: true}, 0)
	}
	a := member(0, 1)
	r.step(10)
	r.empty(bottom) // the sector waits for its second member
	b := member(4, 2)
	lower := r.take(bottom)
	w := lower.Payload.(memprotocol.WriteReq)
	if w.Address != 0 || len(w.Data) != 64 || w.Data[0] != 1 || w.Data[4] != 2 {
		t.Fatalf("lower write %+v", w)
	}
	r.send(bottom, memprotocol.WriteDoneRsp{}, lower.ID)
	if x, y := r.take(top), r.take(top); x.RspTo != a || y.RspTo != b {
		t.Fatalf("ACKs %d %d", x.RspTo, y.RspTo)
	}
	r.read(false, 0)
	if q := r.take(bottom); q.Payload.(memprotocol.ReadReq).AccessByteSize != 128 {
		t.Fatal("the resident copy survived a non-temporal store")
	}
}

// wakesAt reports whether the L1 has asked the engine for a tick in a cycle.
// The rig steps the pipeline by hand, so a request shows only in the engine's
// saved events.
func (r *rig) wakesAt(cycle uint64) bool {
	r.t.Helper()
	var saved struct {
		Primary []struct {
			Payload struct {
				Time    uint64 `json:"time"`
				Handler string `json:"handler_id"`
			} `json:"payload"`
		} `json:"primary"`
	}
	var b bytes.Buffer
	if err := r.s.Engine().(*timing.SerialEngine).SaveCheckpoint(&b); err != nil {
		r.t.Fatal(err)
	}
	if err := json.Unmarshal(b.Bytes(), &saved); err != nil || len(saved.Primary) == 0 {
		r.t.Fatalf("engine events: %v in %s", err, b.String())
	}
	for _, e := range saved.Primary {
		if e.Payload.Handler == r.c.Name() && e.Payload.Time == cycle*uint64(r.c.Spec.Freq.Period()) {
			return true
		}
	}
	return false
}

// Nothing else ticks the L1 when the port finishes after the lower answer, so
// it asks for that tick itself: for a store and for a bypass read.
func TestSetPortWakesTheL1WhenItIsDone(t *testing.T) {
	r := newRig(t)
	r.c.Spec.SetPortStoreCycles, r.c.Spec.SetPortReadCycles = 40, 30
	r.storeLine(0)
	r.take(r.c.Ports.Bottom)
	r.read(true, 128)
	r.take(r.c.Ports.Bottom)
	for i, a := range r.c.State.Active {
		if a.PortDoneAt <= r.cycle || !r.wakesAt(a.PortDoneAt) {
			t.Fatalf("access %d: port done at %d, now %d, no tick requested", i, a.PortDoneAt, r.cycle)
		}
	}
}

// A pause stops the port too. Its remaining work resumes afterwards, and the
// L1 asks for a tick at the new time.
func TestSetPortResumesAfterPause(t *testing.T) {
	r := newRig(t)
	r.c.Spec.SetPortStoreCycles = 40
	id := r.storeLine(0)
	r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, r.take(r.c.Ports.Bottom).ID)
	r.step(3)
	done := r.c.State.Active[0].PortDoneAt
	r.command(memcontrolprotocol.CmdPause)
	paused := r.c.State.PausedAt
	r.step(100)
	r.empty(r.c.Ports.Top)
	r.command(memcontrolprotocol.CmdEnable)
	resumed := r.c.State.Active[0].PortDoneAt
	if resumed < done+100 || r.c.State.SetPortFreeAt[0] != resumed || !r.wakesAt(resumed) {
		t.Fatalf("port done at %d before a pause at %d and at %d after it, free at %d, tick requested: %v",
			done, paused, resumed, r.c.State.SetPortFreeAt[0], r.wakesAt(resumed))
	}
	msg, at := r.leaves(r.c.Ports.Top)
	if msg.RspTo != id || at != resumed {
		t.Fatalf("answered %d in cycle %d, want %d in cycle %d", msg.RspTo, at, id, resumed)
	}
}

// A member that has sent its sectors and waits only for the port of its set
// holds no store buffer entry: a store to another set enters as without the
// port, and nothing is released early.
func TestStoreBufferEntryIsFreeWhileItsMemberWaitsForTheSetPort(t *testing.T) {
	var left [2]uint64
	for i, cycles := range []int{0, 40} {
		r := newStoreBufferRig(t)
		r.c.Spec.StoreBufferEntries, r.c.Spec.SetPortStoreCycles = 2, cycles
		bottom := r.c.Ports.Bottom
		store := func(line uint64) {
			s := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 1, Store: r.c.NewID(), StoreMembers: 1}
			r.sectorMember(line, []vectorcacheprotocol.StoreSector{s}, map[int]byte{0: 1})
		}
		store(0)
		store(4 * 128)
		for range 2 {
			r.send(bottom, memprotocol.WriteDoneRsp{}, r.take(bottom).ID)
		}
		r.step(3)
		sent := r.cycle
		store(128)
		_, at := r.leaves(bottom)
		left[i] = at - sent
	}
	if left[0] != left[1] {
		t.Fatalf("the lower write left %d cycles after its store with the port and %d without", left[1], left[0])
	}
}
