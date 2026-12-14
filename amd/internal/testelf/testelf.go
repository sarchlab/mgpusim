// Package testelf builds the smallest AMDGPU code objects that the loader of
// package insts reads, for tests of the loader and of the launches that use
// what it decodes. Nothing in it runs on a GPU.
package testelf

import (
	"debug/elf"
	"encoding/binary"
	"fmt"

	"github.com/vmihailenco/msgpack/v5"
)

// MetadataNote is the AMDGPU metadata note type, NT_AMDGPU_METADATA.
const MetadataNote = 32

// Kernel describes one kernel of a code object: the ELF symbol of its code,
// the size and the alignment of its kernarg segment, and what its metadata
// note says about it. An empty Name leaves .name at the symbol; an empty
// NoteSymbol leaves .symbol out of the note.
type Kernel struct {
	Symbol       string
	Name         string
	NoteSymbol   string
	KernargSize  uint32
	KernargAlign uint64
}

// HSAMetadataNote encodes the metadata note of one kernel of a target as an
// ELF note: .name, .symbol when NoteSymbol is set, the register counts 14
// and 5, and .kernarg_segment_align when KernargAlign is not 0.
func HSAMetadataNote(target string, k Kernel) []byte {
	entry := map[string]any{".name": k.noteName(), ".sgpr_count": 14, ".vgpr_count": 5}
	if k.KernargSize != 0 {
		entry[".kernarg_segment_size"] = k.KernargSize
	}
	if k.NoteSymbol != "" {
		entry[".symbol"] = k.NoteSymbol
	}

	if k.KernargAlign != 0 {
		entry[".kernarg_segment_align"] = k.KernargAlign
	}

	descriptor, err := msgpack.Marshal(map[string]any{"amdhsa.target": target, "amdhsa.kernels": []map[string]any{entry}})
	if err != nil {
		panic(fmt.Sprintf("testelf: encode metadata: %v", err))
	}

	const owner = "AMDGPU\x00"
	note := make([]byte, 12+8+((len(descriptor)+3)&^3))
	binary.LittleEndian.PutUint32(note, uint32(len(owner)))
	binary.LittleEndian.PutUint32(note[4:], uint32(len(descriptor)))
	binary.LittleEndian.PutUint32(note[8:], MetadataNote)
	copy(note[12:], owner)
	copy(note[20:], descriptor)

	return note
}

func (k Kernel) noteName() string {
	if k.Name != "" {
		return k.Name
	}

	return k.Symbol
}

// V5CodeObject builds a code object V5 ELF with one kernel: one s_endpgm in
// .text, the kernel's 64-byte descriptor in .rodata, the metadata note, and
// the symbols that name the code and the descriptor. mach is the
// EF_AMDGPU_MACH of the ELF header, 0x4c for gfx942.
//
//nolint:funlen // The sections and headers of an ELF are listed in one place.
func V5CodeObject(k Kernel, mach uint32, note []byte) []byte {
	const textAddr, rodataAddr = 0x1000, 0x2000

	text := []byte{0, 0, 0x81, 0xbf}
	descriptor := make([]byte, 64)
	binary.LittleEndian.PutUint32(descriptor[8:], k.KernargSize)
	entryOffset := int64(textAddr) - int64(rodataAddr) // signed, from the descriptor to the entry
	binary.LittleEndian.PutUint64(descriptor[16:], uint64(entryOffset))

	symbolNames := []byte("\x00" + k.Symbol + "\x00" + k.Symbol + ".kd\x00")
	symbols := make([]byte, 3*24)
	for i, sym := range []struct {
		name, info uint32
		section    uint16
		value      uint64
		size       uint64
	}{
		{1, 0x12, 1, textAddr, uint64(len(text))},                                 // the kernel: a global function
		{uint32(2 + len(k.Symbol)), 0x11, 2, rodataAddr, uint64(len(descriptor))}, // its descriptor: a global object
	} {
		entry := symbols[(i+1)*24:]
		binary.LittleEndian.PutUint32(entry, sym.name)
		entry[4] = byte(sym.info)
		binary.LittleEndian.PutUint16(entry[6:], sym.section)
		binary.LittleEndian.PutUint64(entry[8:], sym.value)
		binary.LittleEndian.PutUint64(entry[16:], sym.size)
	}

	sectionNames := []byte("\x00.text\x00.rodata\x00.note\x00.symtab\x00.strtab\x00.shstrtab\x00")

	type section struct {
		name, kind     uint32
		flags, addr    uint64
		link, info     uint32
		align, entsize uint64
		data           []byte
	}

	sections := []section{
		{},
		{name: 1, kind: uint32(elf.SHT_PROGBITS), flags: uint64(elf.SHF_ALLOC | elf.SHF_EXECINSTR),
			addr: textAddr, align: 256, data: text},
		{name: 7, kind: uint32(elf.SHT_PROGBITS), flags: uint64(elf.SHF_ALLOC), addr: rodataAddr, align: 64,
			data: descriptor},
		{name: 15, kind: uint32(elf.SHT_NOTE), flags: uint64(elf.SHF_ALLOC), align: 4, data: note},
		{name: 21, kind: uint32(elf.SHT_SYMTAB), link: 5, info: 1, align: 8, entsize: 24, data: symbols},
		{name: 29, kind: uint32(elf.SHT_STRTAB), align: 1, data: symbolNames},
		{name: 37, kind: uint32(elf.SHT_STRTAB), align: 1, data: sectionNames},
	}

	var elfHeader [64]byte // filled in below, once the section offsets are known
	image := append([]byte{}, elfHeader[:]...)
	offsets := make([]uint64, len(sections))
	for i, s := range sections {
		for len(image)%8 != 0 {
			image = append(image, 0)
		}

		offsets[i] = uint64(len(image))
		image = append(image, s.data...)
	}

	for len(image)%8 != 0 {
		image = append(image, 0)
	}

	shoff := uint64(len(image))
	for i, s := range sections {
		header := make([]byte, 64)
		binary.LittleEndian.PutUint32(header, s.name)
		binary.LittleEndian.PutUint32(header[4:], s.kind)
		binary.LittleEndian.PutUint64(header[8:], s.flags)
		binary.LittleEndian.PutUint64(header[16:], s.addr)
		binary.LittleEndian.PutUint64(header[24:], offsets[i])
		binary.LittleEndian.PutUint64(header[32:], uint64(len(s.data)))
		binary.LittleEndian.PutUint32(header[40:], s.link)
		binary.LittleEndian.PutUint32(header[44:], s.info)
		binary.LittleEndian.PutUint64(header[48:], s.align)
		binary.LittleEndian.PutUint64(header[56:], s.entsize)
		image = append(image, header...)
	}

	copy(image, []byte{0x7f, 'E', 'L', 'F', byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), 1, 64, 2})
	binary.LittleEndian.PutUint16(image[16:], uint16(elf.ET_DYN))
	binary.LittleEndian.PutUint16(image[18:], uint16(elf.EM_AMDGPU))
	binary.LittleEndian.PutUint32(image[20:], 1)
	binary.LittleEndian.PutUint64(image[40:], shoff)
	binary.LittleEndian.PutUint32(image[48:], mach)
	binary.LittleEndian.PutUint16(image[52:], 64)
	binary.LittleEndian.PutUint16(image[54:], 56)
	binary.LittleEndian.PutUint16(image[58:], 64)
	binary.LittleEndian.PutUint16(image[60:], uint16(len(sections)))
	binary.LittleEndian.PutUint16(image[62:], uint16(len(sections)-1))

	return image
}
