package insts

import (
	"encoding/binary"
	"fmt"
)

// BufferLoadDWord is the gfx942 MUBUF opcode for a 32-bit load.
const BufferLoadDWord Opcode = 20

func decodeIndexedBufferLoad(inst *Inst, buf []byte) error {
	lo, hi := binary.LittleEndian.Uint32(buf), binary.LittleEndian.Uint32(buf[4:])
	if lo&0x1f000 != 0x2000 || hi&0xe00000 != 0 {
		return fmt.Errorf("unsupported buffer_load_dword address or status flags %#x/%#x", lo, hi)
	}
	if offset := lo & 0xfff; offset != 0 {
		return fmt.Errorf("unsupported buffer_load_dword immediate offset %d: indexed loads require zero", offset)
	}
	vaddr, vdst, sbase := int(hi&255), int(hi>>8&255), int(hi>>16&31)*4
	inst.Addr = NewVRegOperand(vaddr, vaddr, 1)
	inst.Dst = NewVRegOperand(vdst, vdst, 1)
	inst.Base = NewSRegOperand(sbase, sbase, 4)
	inst.NonTemporal = lo&(1<<17) != 0
	var err error
	inst.Offset, err = getOperand(uint16(hi >> 24))
	return err
}

type bufferOperands interface {
	ReadOperand(*Operand, int) uint64
	ReadOperandBytes(*Operand, int, int) []byte
}

// BufferDescriptor contains the four gfx942 buffer resource SGPRs.
type BufferDescriptor [4]uint32

// ReadBufferDescriptor fetches the resource selected by the MUBUF instruction.
func ReadBufferDescriptor(w bufferOperands, base *Operand) BufferDescriptor {
	b := w.ReadOperandBytes(base, 0, 16)
	return BufferDescriptor{
		binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:]),
		binary.LittleEndian.Uint32(b[8:]), binary.LittleEndian.Uint32(b[12:]),
	}
}

// IndexedAddress resolves an indexed dword load with zero instruction offset and reports record bounds.
func (d BufferDescriptor) IndexedAddress(w bufferOperands, inst *Inst, lane int) (uint64, bool) {
	idx := uint64(uint32(w.ReadOperand(inst.Addr, lane)))
	if d[3]&((1<<23)|(3<<19)) != 0 {
		panic("unsupported MUBUF descriptor using ADD_TID or user VM")
	}
	if idx >= uint64(d[2]) {
		return 0, false
	}
	stride := uint64(d[1] >> 16 & 0x3fff)
	rel := idx * stride
	if d[1]>>31 != 0 {
		group := uint64(8) << ((d[3] >> 21) & 3)
		// A structured dword buffer uses a four-byte swizzle element.
		const elem uint64 = 4
		rel = idx/group*group*stride + idx%group*elem
	}
	base := uint64(d[0]) | uint64(d[1]&0xffff)<<32
	return (base + uint64(uint32(w.ReadOperand(inst.Offset, 0))) + rel) &^ 3, true
}
