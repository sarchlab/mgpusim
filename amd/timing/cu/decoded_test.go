package cu

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestDecodeNextReadsTheInstructionAtTheStartOfTheBuffer(t *testing.T) {
	c := checkpointCU(t)
	nop := []byte{0, 0, 0x80, 0xbf}
	move := []byte{0xff, 0x00, 0x00, 0x7e, 42, 0, 0, 0} // v_mov_b32 v0, 42 with a literal

	first, err := c.decodeNext(append(append([]byte(nil), nop...), move...))
	if err != nil || first.ByteSize != 4 {
		t.Fatalf("s_nop before a move: %+v, %v", first, err)
	}

	// Twice: an unfinished instruction must not hide the whole one.
	for range 2 {
		if _, err := c.decodeNext(move[:4]); err == nil {
			t.Fatal("a move without its literal was decoded")
		}
		whole, err := c.decodeNext(append(append([]byte(nil), move...), nop...))
		if err != nil || whole.ByteSize != 8 || whole.Src0.LiteralConstant != 42 {
			t.Fatalf("v_mov_b32 with a literal: %+v, %v", whole, err)
		}
	}

	// A known instruction is not decoded again, whatever follows it.
	if again, _ := c.decodeNext(append(append([]byte(nil), nop...), nop...)); again != first {
		t.Fatal("the same encoding has two descriptions")
	}
	for _, known := range [][]byte{nop, move} {
		buf := append(append([]byte(nil), known...), nop...)
		if n := testing.AllocsPerRun(1000, func() { _, _ = c.decodeNext(buf) }); n != 0 {
			t.Fatalf("decoding the known instruction %x allocated %g times", known, n)
		}
	}

	other := []byte{1, 0, 0x80, 0xbf}
	if inst, err := c.decodeNext(other); err != nil || inst == first || inst.SImm16.IntValue != 1 {
		t.Fatalf("another encoding returned %+v, %v", inst, err)
	}
}

func TestComputeUnitsWithOneDecoderShareDescriptions(t *testing.T) {
	a, b := checkpointCU(t), checkpointCU(t)
	nop := []byte{0, 0, 0x80, 0xbf}
	describe := func(c *ComputeUnit) *insts.Inst {
		inst, err := c.decodeDescription(nop, 64)
		if err != nil {
			t.Fatal(err)
		}
		return inst
	}

	if describe(a) == describe(b) {
		t.Fatal("two decoders returned one description")
	}
	b.Decoder = a.Decoder
	if describe(a) != describe(b) {
		t.Fatal("the compute units have their own descriptions")
	}
}
