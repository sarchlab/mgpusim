package cdna3

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestPrimitiveBitCounts(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1<<63 | 3)
	w.run(t, 0xbe840d7e, 0) // s_bcnt1_i32_b64 s4, exec
	if w.SRegValue(4) != 3 || w.SCC() != 1 {
		t.Fatal("full EXEC popcount")
	}
	w.run(t, 0xbe840c7f, 0)
	if w.SRegValue(4) != 1 {
		t.Fatal("high EXEC popcount")
	}
	w.SetEXEC(3)
	w.run(t, 0xbe840c7f, 0)
	if w.SRegValue(4) != 0 || w.SCC() != 0 {
		t.Fatal("clear SCC")
	}
	v4 := insts.NewVRegOperand(4, 4, 1)
	w.WriteOperand(v4, 0, 0xffffffff)
	w.WriteOperand(v4, 1, 3)
	w.run(t, 0x680808fa, 0xff08b104) // v_add_u32_dpp with adjacent lanes swapped
	if w.VRegValue(0, 4) != 2 || w.VRegValue(1, 4) != 2 {
		t.Fatal("modulo DPP sum")
	}
	w.WriteOperand(insts.NewVRegOperand(5, 5, 1), 0, 0x80000001)
	w.run(t, 0xd28b0004, 0x00020905)
	if w.VRegValue(0, 4) != 4 {
		t.Fatal("vector popcount plus addend")
	}
}

func TestSDWAEquality(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(1<<39 | 2)
	w.SetVCC(91)
	w.WriteOperand(insts.NewVRegOperand(9, 9, 1), 1, 0xff102345)
	w.WriteOperand(insts.NewVRegOperand(7, 7, 1), 1, 0x10045)
	w.run(t, 0x7d540ef9, 0x06009c09)
	if w.SRegValue(28) != 2 || w.SRegValue(29) != 128 || w.VCC() != 91 {
		t.Fatal("U16 SGPR-pair equality")
	}
	w.run(t, 0x7d9a0ef9, 0x06009c09)
	if w.SRegValue(28) != 2 || w.SRegValue(29) != 0 || w.VCC() != 91 {
		t.Fatal("U32 SGPR-pair inequality")
	}
}

type primitiveStorage []byte

func (m primitiveStorage) Read(_ vm.PID, addr, size uint64) []byte  { return m[addr : addr+size] }
func (m primitiveStorage) Write(_ vm.PID, addr uint64, data []byte) { copy(m[addr:], data) }

func TestPrimitiveLaneAdds(t *testing.T) {
	w := newMatrixWave()
	w.SetEXEC(5)
	mem := make(primitiveStorage, 16)
	w.alu = NewALU(mem)
	w.alu.SetLDS(make([]byte, 8))
	w.WriteOperand(insts.NewSRegOperand(12, 12, 2), 0, 8)
	for lane := range 3 {
		for _, index := range []int{3, 4, 23} {
			w.WriteOperand(insts.NewVRegOperand(index, index, 1), lane, uint64(lane+1))
		}
	}
	w.run(t, 0xd8000000, 0x0000171d)
	if binary.LittleEndian.Uint32(w.alu.LDS()) != 4 {
		t.Fatal("LDS add")
	}
	w.run(t, 0xdd098000, 0x020c0302)
	if w.VRegValue(0, 2) != 0 || w.VRegValue(2, 2) != 1 || binary.LittleEndian.Uint32(mem[8:]) != 4 {
		t.Fatal("fetch add")
	}
	w.run(t, 0xdd088000, 0x007f0400)
	if w.Inst().Dst != nil || binary.LittleEndian.Uint32(mem) != 4 {
		t.Fatal("non-returning add")
	}
}
