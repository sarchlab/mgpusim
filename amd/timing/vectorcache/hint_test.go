package vectorcache

import (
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
