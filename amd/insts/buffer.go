package insts

import (
	"encoding/binary"
	"fmt"
)

// Supported gfx942 MUBUF opcodes.
const (
	BufferLoadUShort     Opcode = 18
	BufferLoadDWord      Opcode = 20
	BufferLoadDWordX2    Opcode = 21
	BufferLoadDWordX4    Opcode = 23
	BufferStoreByte      Opcode = 24
	BufferStoreDWord     Opcode = 28
	BufferStoreDWordX2   Opcode = 29
	BufferStoreDWordX4   Opcode = 31
	BufferLoadUByteD16   Opcode = 32
	BufferLoadUByteD16Hi Opcode = 33
	BufferStoreShort     Opcode = 26
	BufferLoadShortD16   Opcode = 36
	BufferLoadShortD16Hi Opcode = 37
)

func decodeBuffer(inst *Inst, buf []byte) error {
	lo, hi := binary.LittleEndian.Uint32(buf), binary.LittleEndian.Uint32(buf[4:])
	inst.BufferLDS = lo&(1<<16) != 0
	if inst.BufferLDS && (inst.Opcode != BufferLoadDWord || lo&0x3fff != 0x1000 || hi&0xff00 != 0) {
		return fmt.Errorf("unsupported direct LDS load %#x/%#x", lo, hi)
	}
	inst.BufferOffen = lo&0x3000 == 0x1000
	if !inst.BufferOffen && (inst.Opcode != BufferLoadDWord || lo&0x1f000 != 0x2000) || hi&0xe00000 != 0 {
		return fmt.Errorf("unsupported %s address or status flags %#x/%#x", inst.InstName, lo, hi)
	}
	if offset := lo & 0xfff; offset != 0 && !inst.BufferOffen {
		return fmt.Errorf("unsupported buffer_load_dword immediate offset %d: indexed loads require zero", offset)
	}
	vaddr, vdst, sbase := int(hi&255), int(hi>>8&255), int(hi>>16&31)*4
	inst.Addr = NewVRegOperand(vaddr, vaddr, 1)
	words := max(1, inst.BufferBytes()/4)
	if vdst+words > 256 || sbase+4 > 102 || hi>>24 > 101 && (hi>>24 < 128 || hi>>24 > 208) {
		return fmt.Errorf("unsupported %s register or scalar offset %#x", inst.InstName, hi)
	}
	if inst.BufferLDS {
		inst.Src0 = NewRegOperand(124, M0, 1)
	} else if inst.DSTWidth == 0 {
		inst.Data = NewVRegOperand(vdst, vdst, words)
	} else {
		inst.Dst = NewVRegOperand(vdst, vdst, words)
	}
	inst.Offset0 = lo & 0xfff
	inst.GlobalLevelCoherent = lo&(1<<14) != 0
	inst.SC1 = lo&(1<<15) != 0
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

// BufferBytes returns the number of bytes in one lane's MUBUF access.
func (i *Inst) BufferBytes() int {
	switch i.Opcode {
	case BufferLoadUByteD16, BufferLoadUByteD16Hi, BufferStoreByte:
		return 1
	case BufferLoadUShort, BufferStoreShort, BufferLoadShortD16, BufferLoadShortD16Hi:
		return 2
	case BufferLoadDWordX2, BufferStoreDWordX2:
		return 8
	case BufferLoadDWordX4, BufferStoreDWordX4:
		return 16
	case BufferLoadDWord, BufferStoreDWord:
		return 4
	default:
		panic("unsupported buffer opcode")
	}
}

// BufferAddress resolves the first component of a lane.
func (d BufferDescriptor) BufferAddress(w bufferOperands, inst *Inst, lane int) (uint64, bool) {
	addr, n := d.BufferAccess(w, inst, lane)
	return addr, n != 0
}

// BufferAccess returns the address and valid byte count. CDNA3 checks
// the starting offset of each dword of a wide operation separately. SOFFSET
// advances the resource base independently of the vector bounds check.
func (d BufferDescriptor) BufferAccess(w bufferOperands, inst *Inst, lane int) (uint64, int) {
	if !inst.BufferOffen {
		addr, valid := d.IndexedAddress(w, inst, lane)
		if !valid {
			return 0, 0
		}
		return addr, 4
	}
	// MI300 ISA, raw buffer range checking: with IDXEN, ADD_TID and
	// swizzling clear the offset and record count are bytes, even if
	// the resource also specifies a nonzero stride.
	if d[1]&(1<<31) != 0 || d[3]&((1<<23)|(3<<19)) != 0 {
		panic("unsupported swizzled, ADD_TID or user VM OFFEN resource")
	}
	off := uint64(uint32(w.ReadOperand(inst.Addr, lane))) + uint64(inst.Offset0)
	if off >= uint64(d[2]) {
		return 0, 0
	}
	base := uint64(d[0]) | uint64(d[1]&0xffff)<<32
	addr := base + uint64(uint32(w.ReadOperand(inst.Offset, 0))) + off
	if addr%uint64(min(4, inst.BufferBytes())) != 0 {
		panic("unsupported unaligned buffer access")
	}
	return addr, min(inst.BufferBytes(), int((uint64(d[2])-off+3)&^3))
}

// BufferHalfword expands a gfx942 unsigned short or D16 load. MI300X is modeled with SRAM ECC
// enabled, so the unused half is zero (including for LDS D16 loads).
func (i *Inst) BufferHalfword(data []byte) uint64 {
	value := uint64(data[0])
	if i.BufferBytes() == 2 {
		value = uint64(binary.LittleEndian.Uint16(data))
	}
	if i.Opcode == BufferLoadShortD16Hi || i.Opcode == BufferLoadUByteD16Hi {
		return value << 16
	}
	return value
}

// WriteBufferLDS deposits a direct dword load in its issuing workgroup.
// The lane index is physical, unaffected by masking or request coalescing.
func WriteBufferLDS(lds []byte, m0 uint32, lane int, data []byte) {
	start := int(m0&0xffff) + 4*lane
	if start+4 <= len(lds) {
		copy(lds[start:start+4], data[:4])
	}
}
