package vectorcache

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
)

func TestReadReuseHintAndTemporalSetTurn(t *testing.T) {
	for _, nt := range []bool{false, true} {
		r := newRig(t)
		r.c.Spec.SetPortReadCycles = 8
		r.c.Spec.SetPortTemporalMiss = true
		r.c.Spec.NTReadReturnPipeline = true
		x := r.read(nt, 0)
		lower := r.take(r.c.Ports.Bottom)
		req := lower.Payload.(memprotocol.ReadReq)
		if req.NonTemporal != nt || r.c.State.SetPortFreeAt[0] == 0 {
			t.Fatalf("hint %v, request %+v", nt, req)
		}
		r.data(lower.ID, make([]byte, req.AccessByteSize))
		r.dataIs(x, make([]byte, 4))
		if !nt {
			free := r.c.State.SetPortFreeAt[0]
			y := r.read(false, 0)
			r.dataIs(y, make([]byte, 4))
			r.empty(r.c.Ports.Bottom)
			if free != r.c.State.SetPortFreeAt[0] {
				t.Fatal("resident hit consumed a set turn")
			}
		}
	}
}

// A lower response can arrive before the set has finished its one read turn.
// Neither the fill nor a merged reader may answer early.
func TestTemporalMissAndMergedReadShareOneSetTurn(t *testing.T) {
	r := newRig(t)
	r.c.Spec.SetPortReadCycles = 16
	r.c.Spec.SetPortTemporalMiss = true
	first, second := r.read(false, 0), r.read(false, 4)
	req, issued := r.leaves(r.c.Ports.Bottom)
	due := issued + uint64(r.c.Spec.SetPortReadCycles)
	data := make([]byte, 128)
	data[0], data[4] = 1, 2
	r.data(req.ID, data)
	r.step(1)
	r.empty(r.c.Ports.Bottom)
	if v := r.c.State.Active; len(v) != 2 || v[0].PortDoneAt != due || v[1].PortDoneAt != due ||
		r.c.State.SetPortFreeAt[0] != due {
		t.Fatalf("want one turn ending at %d, got %+v", due, v)
	}
	r.step(int(due - r.cycle))
	r.empty(r.c.Ports.Top)
	for i, id := range []uint64{first, second} {
		msg, at := r.leaves(r.c.Ports.Top)
		got := msg.Payload.(memprotocol.DataReadyRsp).Data
		if at != due || msg.RspTo != id || !bytes.Equal(got, data[i*4:i*4+4]) {
			t.Fatalf("reader %d: response to %d at %d with %v, want %d at %d", i, msg.RspTo, at, got, id, due)
		}
	}
	r.empty(r.c.Ports.Bottom)
}
