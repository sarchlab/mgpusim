package insts_test

import (
	"sync"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// Compute units that run in parallel share one disassembler. They must all get
// the same description, whichever of them asks first.
func TestDecodeSharedReturnsOneDescriptionToParallelCallers(t *testing.T) {
	d := insts.NewDisassembler()
	nops := make([][]byte, 64)
	for i := range nops {
		nops[i] = []byte{byte(i), 0, 0x80, 0xbf} // s_nop i
	}

	got := make([][]*insts.Inst, 8)
	var group sync.WaitGroup
	for caller := range got {
		group.Add(1)
		go func() {
			defer group.Done()
			for _, encoding := range nops {
				inst, err := d.DecodeShared(encoding, 128)
				if err != nil {
					t.Error(err)
					return
				}
				got[caller] = append(got[caller], inst)
			}
		}()
	}
	group.Wait()
	if t.Failed() {
		return
	}

	for i := range nops {
		first := got[0][i]
		if first.PC != 128 || first.SImm16.IntValue != int64(i) {
			t.Fatalf("s_nop %d was decoded as %+v", i, first)
		}
		for caller := range got {
			if got[caller][i] != first {
				t.Fatalf("caller %d has its own description of s_nop %d", caller, i)
			}
		}
	}
}

func TestDecodeSharedSeparatesPCsAndISAs(t *testing.T) {
	d := insts.NewDisassembler()
	nop := []byte{0, 0, 0x80, 0xbf}
	decode := func(pc uint64) *insts.Inst {
		inst, err := d.DecodeShared(nop, pc)
		if err != nil {
			t.Fatal(err)
		}
		return inst
	}

	first := decode(128)
	if other := decode(256); other == first || other.PC != 256 || first.PC != 128 {
		t.Fatal("descriptions at two PCs are one object")
	}
	d.IsCDNA3 = true
	if decode(128) == first {
		t.Fatal("the description survived a change of ISA")
	}
	d.IsCDNA3 = false
	if decode(128) != first {
		t.Fatal("the description was not kept")
	}

	if _, err := d.DecodeShared([]byte{0xff, 0x00, 0x00, 0x7e}, 0); err == nil {
		t.Fatal("a move without its literal was decoded")
	}
	whole := []byte{0xff, 0x00, 0x00, 0x7e, 42, 0, 0, 0}
	if inst, err := d.DecodeShared(whole, 0); err != nil || inst.ByteSize != 8 {
		t.Fatalf("the whole move failed after its first word did: %+v, %v", inst, err)
	}
}
