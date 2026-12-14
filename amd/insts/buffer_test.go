package insts_test

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

type bufferTestOperands struct {
	index      uint64
	descriptor [4]uint32
}

func (w bufferTestOperands) ReadOperand(op *insts.Operand, lane int) uint64 {
	if op.OperandType == insts.IntOperand {
		return uint64(op.IntValue)
	}
	return w.index
}

func (w bufferTestOperands) ReadOperandBytes(op *insts.Operand, lane, count int) []byte {
	b := make([]byte, count)
	for i, value := range w.descriptor {
		binary.LittleEndian.PutUint32(b[4*i:], value)
	}
	return b
}

func TestCDNA3IndexedBufferLoad(t *testing.T) {
	for _, nt := range []bool{false, true} {
		buf := []byte{0, 0x20, 0x50, 0xe0, 1, 3, 3, 0x80}
		expected := "buffer_load_dword v3, v1, s[12:15], 0 idxen"
		if nt {
			buf[2] |= 2
			expected += " nt"
		}
		decoder := insts.NewDisassembler()
		if _, err := decoder.Decode(buf); err == nil {
			t.Fatal("GCN3 accepted gfx942 MUBUF opcode")
		}
		decoder.IsCDNA3 = true
		inst, err := decoder.Decode(buf)
		if err != nil {
			t.Fatal(err)
		}
		if got := insts.NewInstPrinter(nil).Print(inst); got != expected {
			t.Fatalf("got %q, want %q", got, expected)
		}
		for _, c := range []struct {
			idx     uint64
			swizzle bool
			want    uint64
			valid   bool
		}{
			{0, false, 0, true}, {62, false, 62 * 8192, true}, {62, true, 62 * 4, true},
			{64, true, 64 * 8192, true}, {126, true, 64*8192 + 62*4, true}, {127, true, 0, false},
		} {
			for _, cache := range []uint32{0, 1 << 30} {
				w := bufferTestOperands{index: c.idx, descriptor: [4]uint32{0x2000, 0x11 | 8192<<16 | cache, 127, 3<<21 | 4<<15}}
				if c.swizzle {
					w.descriptor[1] |= 1 << 31
				}
				addr, valid := insts.ReadBufferDescriptor(w, inst.Base).IndexedAddress(w, inst, 0)
				if valid != c.valid || valid && addr != 0x1100002000+c.want {
					t.Fatalf("index %d swizzle %t: address %#x valid %t", c.idx, c.swizzle, addr, valid)
				}
			}
		}
	}
}

func TestCDNA3IndexedBufferLoadRejectsImmediateOffset(t *testing.T) {
	decoder := insts.NewDisassembler()
	decoder.IsCDNA3 = true
	for _, opcode := range []uint32{0xe0502000, 0xe0522000} {
		for _, offset := range []uint32{1, 4, 256, 4095} {
			buf := []byte{0, 0, 0, 0, 1, 3, 3, 0x80}
			binary.LittleEndian.PutUint32(buf, opcode|offset)
			_, err := decoder.Decode(buf)
			want := fmt.Sprintf("unsupported buffer_load_dword immediate offset %d:", offset)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("encoding %#x, offset %d: got %v", opcode, offset, err)
			}
		}
	}
}

func TestGFX942RejectUnsupportedForms(t *testing.T) {
	d := insts.NewDisassembler()
	d.IsCDNA3 = true
	for _, tc := range []struct {
		name   string
		lo, hi uint32
	}{
		{"MFMA BLGP", 0xd3cd8000, 0x24020d0e},
		{"MFMA VGPR overflow", 0xd3cd00fd, 0x04020d0e},
		{"ACCVGPR read constant", 0xd3d8400c, 0x18000080},
		{"SDWA half source", 0x7e1014f9, 0x00041408},
		{"D16 indexed", 0xe0902000, 0x80030401},
		{"store indexed and offset", 0xe0683000, 0x80030401},
	} {
		buf := binary.LittleEndian.AppendUint32(nil, tc.lo)
		if _, err := d.Decode(binary.LittleEndian.AppendUint32(buf, tc.hi)); err == nil {
			t.Errorf("accepted %s", tc.name)
		}
	}
}

func TestCDNA3BufferLoadUShort(t *testing.T) {
	d := insts.NewDisassembler()
	d.IsCDNA3 = true
	inst, err := d.Decode([]byte{0, 0x10, 0x48, 0xe0, 10, 12, 5, 0x80})
	if err != nil {
		t.Fatal(err)
	}
	if got := insts.NewInstPrinter(nil).Print(inst); got != "buffer_load_ushort v12, v10, s[20:23], 0 offen" {
		t.Fatal(got)
	}
	r := insts.BufferDescriptor{0x1000, 0, 64, 0}
	addr, size := r.BufferAccess(bufferTestOperands{index: 62}, inst, 0)
	if addr != 0x103e || size != 2 || inst.BufferHalfword([]byte{0x34, 0xab}) != 0xab34 {
		t.Fatalf("incorrect unsigned short load at %#x, size %d", addr, size)
	}
	if _, n := r.BufferAccess(bufferTestOperands{index: 64}, inst, 0); n != 0 {
		t.Fatalf("out-of-range access of %d bytes", n)
	}
}

func TestRawBufferWithStride(t *testing.T) {
	d := insts.NewDisassembler()
	d.IsCDNA3 = true
	inst, err := d.Decode([]byte{0, 0x10, 0x50, 0xe0, 1, 16, 6, 0x80})
	if err != nil {
		t.Fatal(err)
	}
	desc := insts.BufferDescriptor{0x1000, 4 << 16, 8, 0x20000}
	addr, n := desc.BufferAccess(bufferTestOperands{index: 4}, inst, 0)
	if addr != 0x1004 || n != 4 {
		t.Fatal(addr, n)
	}
	if _, n = desc.BufferAccess(bufferTestOperands{index: 8}, inst, 0); n != 0 {
		t.Fatal(n)
	}
}
