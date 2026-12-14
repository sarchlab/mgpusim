package vectorcache

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

func (r *rig) sectorMember(line uint64, groups []vectorcacheprotocol.StoreSector, writes map[int]byte) uint64 {
	w := memprotocol.WriteReq{Address: line, Data: make([]byte, 128), DirtyMask: make([]bool, 128)}
	for k, b := range writes {
		w.Data[k] = b
		w.DirtyMask[k] = true
	}
	return r.send(r.c.Ports.Top, vectorcacheprotocol.SectorWriteReq{Write: w, Sectors: groups}, 0)
}

func TestTemporalSectorGatherAndIndependentACK(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	lower := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 2}
	upper := vectorcacheprotocol.StoreSector{ID: r.c.NewID(), Members: 1, Offset: 64}
	first := r.sectorMember(128, []vectorcacheprotocol.StoreSector{lower, upper}, map[int]byte{4: 1, 92: 4})
	hi := r.take(bottom)
	if w := hi.Payload.(memprotocol.WriteReq); w.Address != 192 || len(w.Data) != 64 || w.Data[28] != 4 {
		t.Fatalf("upper sector %+v", w)
	}
	r.send(bottom, memprotocol.WriteDoneRsp{}, hi.ID)
	r.step(1000) // a delay alone must never issue the missing half
	r.empty(bottom)
	r.empty(top)
	second := r.sectorMember(128, []vectorcacheprotocol.StoreSector{lower}, map[int]byte{4: 2, 20: 3})
	lo := r.take(bottom)
	w := lo.Payload.(memprotocol.WriteReq)
	if w.Address != 128 || len(w.Data) != 64 || w.Data[4] != 2 || w.Data[20] != 3 || !w.DirtyMask[4] || !w.DirtyMask[20] {
		t.Fatalf("merged write %+v", w)
	}
	for i, b := range w.DirtyMask {
		if i != 4 && i != 20 && b {
			t.Fatalf("unexpected dirty byte %d", i)
		}
	}
	r.empty(top)
	r.send(bottom, memprotocol.WriteDoneRsp{}, lo.ID)
	if a, b := r.take(top), r.take(top); a.RspTo != first || b.RspTo != second {
		t.Fatalf("ACKs %d %d", a.RspTo, b.RspTo)
	}
	if len(r.c.State.SectorWrites) != 0 || len(r.c.State.SectorMembersSeen) != 0 {
		t.Fatal("sector state did not drain")
	}
}

func TestSectorPressureRelease(t *testing.T) {
	for _, mode := range []string{"capacity", "upstream", "drain", "read hazard", "intervening write"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t)
			top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
			if mode == "capacity" {
				r.c.Spec.MaxInFlightRequests = 1
			}
			s := []vectorcacheprotocol.StoreSector{{ID: r.c.NewID(), Members: 2}}
			first := r.sectorMember(0, s, map[int]byte{0: 1})
			r.step(20)
			r.empty(bottom)
			var second, other uint64
			switch mode {
			case "capacity":
				second = r.sectorMember(0, s, map[int]byte{4: 2})
			case "upstream":
				r.send(top, vectorcacheprotocol.FlushStoreMembers{IDs: []uint64{first}}, 0)
			case "drain":
				r.send(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdDrain}, 0)
			case "read hazard":
				other = r.read(false, 0)
			case "intervening write":
				other = r.sectorMember(0, []vectorcacheprotocol.StoreSector{{ID: r.c.NewID(), Members: 1}}, map[int]byte{0: 8})
			}
			piece := r.take(bottom)
			w := piece.Payload.(memprotocol.WriteReq)
			if w.Data[0] != 1 || w.DirtyMask[4] {
				t.Fatalf("emitted future bytes %+v", w)
			}
			r.empty(top)
			r.send(bottom, memprotocol.WriteDoneRsp{}, piece.ID)
			if got := r.take(top).RspTo; got != first {
				t.Fatalf("first ACK %d", got)
			}
			r.completePressureHazard(mode, other)
			if second == 0 {
				second = r.sectorMember(0, s, map[int]byte{4: 2})
			}
			q := r.take(bottom)
			v := q.Payload.(memprotocol.WriteReq)
			if v.DirtyMask[0] || v.Data[4] != 2 {
				t.Fatalf("resent older bytes %+v", v)
			}
			r.send(bottom, memprotocol.WriteDoneRsp{}, q.ID)
			if r.take(top).RspTo != second {
				t.Fatal("last ACK")
			}
			if len(r.c.State.SectorWrites) != 0 || len(r.c.State.SectorMembersSeen) != 0 {
				t.Fatal("leaked split group")
			}
		})
	}
}

func TestResidentSectorWriteCheckpoint(t *testing.T) {
	r := newRig(t)
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	seed := r.read(false, 0)
	q := r.take(bottom)
	r.data(q.ID, bytes.Repeat([]byte{7}, 128))
	r.dataIs(seed, []byte{7, 7, 7, 7})
	g := []vectorcacheprotocol.StoreSector{{ID: r.c.NewID(), Members: 2}}
	a := r.sectorMember(0, g, map[int]byte{2: 3})
	r.step(20)
	r.empty(bottom)
	var cp bytes.Buffer
	if err := r.c.SaveCheckpoint(&cp); err != nil {
		t.Fatal(err)
	}
	if err := r.c.LoadCheckpoint(&cp); err != nil {
		t.Fatal(err)
	}
	b := r.sectorMember(0, g, map[int]byte{1: 6})
	q = r.take(bottom)
	r.send(bottom, memprotocol.WriteDoneRsp{}, q.ID)
	ids := []uint64{r.take(top).RspTo, r.take(top).RspTo}
	if !slices.Contains(ids, a) || !slices.Contains(ids, b) {
		t.Fatal(ids)
	}
	r.dataIs(r.read(false, 0), []byte{7, 6, 3, 7})
	r.empty(bottom)
}

func (r *rig) completePressureHazard(mode string, other uint64) {
	top, bottom := r.c.Ports.Top, r.c.Ports.Bottom
	switch mode {
	case "drain":
		r.take(r.c.Ports.Control)
		r.send(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdEnable}, 0)
		r.take(r.c.Ports.Control)
	case "read hazard":
		q := r.take(bottom)
		if _, ok := q.Payload.(memprotocol.ReadReq); !ok {
			r.t.Fatal(q)
		}
		r.data(q.ID, make([]byte, 128))
		r.dataIs(other, []byte{0, 0, 0, 0})
	case "intervening write":
		q := r.take(bottom)
		if q.Payload.(memprotocol.WriteReq).Data[0] != 8 {
			r.t.Fatal(q)
		}
		r.send(bottom, memprotocol.WriteDoneRsp{}, q.ID)
		if r.take(top).RspTo != other {
			r.t.Fatal("ordered write ACK")
		}
	}
}

func TestUnmaskedSectorWrite(t *testing.T) {
	r := newStoreBufferRig(t)
	data := make([]byte, 128)
	for i := range data {
		data[i] = byte(i)
	}
	r.send(r.c.Ports.Top, vectorcacheprotocol.SectorWriteReq{
		Write: memprotocol.WriteReq{Address: 128, Data: data},
		Sectors: []vectorcacheprotocol.StoreSector{{
			ID: r.c.NewID(), Offset: 64, Members: 1, Store: r.c.NewID(), StoreMembers: 1,
		}},
	}, 0)
	w := r.take(r.c.Ports.Bottom).Payload.(memprotocol.WriteReq)
	if w.Address != 192 || !bytes.Equal(w.Data, data[64:]) ||
		len(w.DirtyMask) != 64 || slices.Contains(w.DirtyMask, false) {
		t.Fatalf("unmasked upper sector was not fully written: %+v", w)
	}
}

func TestSectorWithoutInstructionMetadataDrains(t *testing.T) {
	r := newStoreBufferRig(t)
	id := r.sectorMember(0, []vectorcacheprotocol.StoreSector{{ID: r.c.NewID(), Members: 1}}, map[int]byte{0: 42})
	msg := r.take(r.c.Ports.Bottom)
	w := msg.Payload.(memprotocol.WriteReq)
	if w.Data[0] != 42 || !w.DirtyMask[0] {
		t.Fatal("missing dirty store byte")
	}
	r.send(r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, msg.ID)
	if ack := r.take(r.c.Ports.Top); ack.RspTo != id {
		t.Fatalf("ACK %d, want %d", ack.RspTo, id)
	}
}
