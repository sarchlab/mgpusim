package vectorcache

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

func newStoreBufferRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.c.Spec.StoreBufferEntries, r.c.Spec.SectorIssueInterval, r.c.Spec.StoreAcksPerCycle = 8, 2, 2
	return r
}

// leaves steps until a message is on the port and returns the cycle it left in.
func (r *rig) leaves(p messaging.Port) (messaging.Msg, uint64) {
	r.t.Helper()
	for range 60 {
		if msg, ok := p.RetrieveOutgoing(); ok {
			return msg, r.cycle - 1
		}
		r.step(1)
	}
	r.t.Fatalf("no outgoing message on %s", p.Name())
	return messaging.Msg{}, 0
}

// A buffered store leaves only when all of it has arrived. Its sectors then
// stream one beat per contributing member plus a closing beat.
func TestStoreBufferReleasesWholeStoreAndStreamsByFragment(t *testing.T) {
	r := newStoreBufferRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	store := r.c.NewID()
	a := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 2, Store: store, StoreMembers: 3}
	b := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 1, Store: store, StoreMembers: 3}
	m1 := r.sectorMember(0, []vectorcacheprotocol.StoreSector{a}, map[int]byte{0: 1})
	m2 := r.sectorMember(0, []vectorcacheprotocol.StoreSector{a}, map[int]byte{4: 2})
	r.step(50) // sector a is complete, but the store is not
	r.empty(bottom)
	m3 := r.sectorMember(128, []vectorcacheprotocol.StoreSector{b}, map[int]byte{8: 3})
	first, at := r.leaves(bottom)
	if w := first.Payload.(memprotocol.WriteReq); w.Address != 0 || w.Data[0] != 1 || w.Data[4] != 2 {
		t.Fatalf("first sector %+v", w)
	}
	second, next := r.leaves(bottom)
	if w := second.Payload.(memprotocol.WriteReq); w.Address != 128 || w.Data[8] != 3 {
		t.Fatalf("second sector %+v", w)
	}
	// Two members' bytes and the closing beat; the other line parity is free.
	if next-at != 3 {
		t.Fatalf("second sector left %d cycles after the first, want 3", next-at)
	}
	r.send(bottom, memprotocol.WriteDoneRsp{}, first.ID)
	r.send(bottom, memprotocol.WriteDoneRsp{}, second.ID)
	ack1, c1 := r.leaves(top)
	ack2, c2 := r.leaves(top)
	ack3, c3 := r.leaves(top)
	if ack1.RspTo != m1 || ack2.RspTo != m2 || ack3.RspTo != m3 {
		t.Fatalf("ACK order %d %d %d", ack1.RspTo, ack2.RspTo, ack3.RspTo)
	}
	// Two member sectors are acknowledged per cycle.
	if c1 != c2 || c3 != c2+1 {
		t.Fatalf("ACK cycles %d %d %d", c1, c2, c3)
	}
	if len(r.c.State.SectorWrites) != 0 || len(r.c.State.StoreMembersSeen) != 0 {
		t.Fatal("store buffer did not drain")
	}
}

// Lines of one parity share an egress lane, also between stores.
func TestStoreBufferLineParityLane(t *testing.T) {
	r := newStoreBufferRig(t)
	bottom := r.c.Ports.Bottom
	for _, line := range []uint64{0, 256} {
		s := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 1, Store: r.c.NewID(), StoreMembers: 1}
		r.sectorMember(line, []vectorcacheprotocol.StoreSector{s}, map[int]byte{0: 1})
	}
	_, at := r.leaves(bottom)
	_, next := r.leaves(bottom)
	if next-at != 2 {
		t.Fatalf("same-parity sectors left %d cycles apart, want 2", next-at)
	}
}

// A full buffer does not flush the store still arriving while an older store
// drains: draining frees the entries, and a flush would split its sectors.
func TestStoreBufferFullWaitsForDrainingStore(t *testing.T) {
	r := newStoreBufferRig(t)
	r.c.Spec.StoreBufferEntries = 2
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	old := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 1, Store: r.c.NewID(), StoreMembers: 1}
	r.sectorMember(0, []vectorcacheprotocol.StoreSector{old}, map[int]byte{0: 1})
	store := r.c.NewID()
	s := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 2, Store: store, StoreMembers: 2}
	r.sectorMember(128, []vectorcacheprotocol.StoreSector{s}, map[int]byte{0: 2})
	second := r.sectorMember(128, []vectorcacheprotocol.StoreSector{s}, map[int]byte{4: 3})
	first := r.take(bottom)
	if first.Payload.(memprotocol.WriteReq).Address != 0 {
		t.Fatal("older store did not drain first")
	}
	merged := r.take(bottom)
	w := merged.Payload.(memprotocol.WriteReq)
	if w.Address != 128 || w.Data[0] != 2 || w.Data[4] != 3 {
		t.Fatalf("store was split: %+v", w)
	}
	r.send(bottom, memprotocol.WriteDoneRsp{}, first.ID)
	r.send(bottom, memprotocol.WriteDoneRsp{}, merged.ID)
	r.take(top)
	r.take(top)
	if got := r.take(top).RspTo; got != second {
		t.Fatalf("last ACK %d, want %d", got, second)
	}
}

func TestStoreBufferOrdersOverlappingWritesAcrossStores(t *testing.T) {
	r := newStoreBufferRig(t)
	a, b := r.c.NewID(), r.c.NewID()
	for i, v := range []struct {
		store, address uint64
		members        int
	}{{a, 0, 2}, {a, 128, 2}, {b, 128, 1}} {
		sector := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 1, Store: v.store, StoreMembers: v.members}
		r.sectorMember(v.address, []vectorcacheprotocol.StoreSector{sector}, map[int]byte{0: byte(i + 1)})
	}
	for _, want := range []byte{1, 2, 3} {
		msg, _ := r.leaves(r.c.Ports.Bottom)
		if got := msg.Payload.(memprotocol.WriteReq).Data[0]; got != want {
			t.Fatalf("write byte %d, want %d", got, want)
		}
	}
}

func TestStoreBufferKeepsOrdinaryAdmissionLimit(t *testing.T) {
	r := newStoreBufferRig(t)
	r.c.Spec.MaxInFlightRequests = 1
	m := pipeline{c: r.c}
	read := messaging.Msg{Payload: memprotocol.ReadReq{}}
	store := messaging.Msg{Payload: vectorcacheprotocol.SectorWriteReq{}}
	r.c.State.Active = []transaction{{Request: read}}
	if !m.full(read) || m.full(store) {
		t.Fatal("ordinary requests and store members must use their own capacities")
	}
}
