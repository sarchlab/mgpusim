package insts

import (
	"debug/elf"
	"encoding/binary"
	"testing"

	"github.com/vmihailenco/msgpack/v5"
)

// hsaMetadataNote encodes an HSA metadata note for one kernel of a target.
func hsaMetadataNote(t *testing.T, target, kernel string, kernargAlign uint64) []byte {
	t.Helper()

	descriptor, err := msgpack.Marshal(map[string]any{
		"amdhsa.target": target,
		"amdhsa.kernels": []map[string]any{{
			".name": kernel, ".sgpr_count": 14, ".vgpr_count": 5, ".kernarg_segment_align": kernargAlign,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	const owner = "AMDGPU\x00"
	note := make([]byte, 12+8+((len(descriptor)+3)&^3))
	binary.LittleEndian.PutUint32(note, uint32(len(owner)))
	binary.LittleEndian.PutUint32(note[4:], uint32(len(descriptor)))
	binary.LittleEndian.PutUint32(note[8:], amdGPUMetadataNote)
	copy(note[12:], owner)
	copy(note[20:], descriptor)

	return note
}

// v5CodeObject builds the smallest code object V5 ELF that the loader reads:
// a kernel of one s_endpgm in .text, its 64-byte descriptor in .rodata, the
// HSA metadata note, and the symbols that name them. mach is the
// EF_AMDGPU_MACH of the ELF header.
//
//nolint:funlen // The sections and headers of an ELF are listed in one place.
func v5CodeObject(t *testing.T, kernel string, kernargSize uint32, mach uint32, note []byte) []byte {
	t.Helper()

	const textAddr, rodataAddr = 0x1000, 0x2000

	text := []byte{0, 0, 0x81, 0xbf}
	descriptor := make([]byte, 64)
	binary.LittleEndian.PutUint32(descriptor[8:], kernargSize)
	entryOffset := int64(textAddr) - int64(rodataAddr) // signed, from the descriptor to the entry
	binary.LittleEndian.PutUint64(descriptor[16:], uint64(entryOffset))

	symbolNames := []byte("\x00" + kernel + "\x00" + kernel + ".kd\x00")
	symbols := make([]byte, 3*24)
	for i, sym := range []struct {
		name, info uint32
		section    uint16
		value      uint64
		size       uint64
	}{
		{1, 0x12, 1, textAddr, uint64(len(text))},                               // the kernel: a global function
		{uint32(2 + len(kernel)), 0x11, 2, rodataAddr, uint64(len(descriptor))}, // its descriptor: a global object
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

// A code object V5 records the alignment of its kernarg segment in the HSA
// metadata note, and the loader takes it for every machine: a gfx942 kernel
// also takes its register counts from the note, a gfx803 kernel keeps the
// counts of its descriptor.
func TestKernargAlignmentComesFromTheMetadataNote(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mach          uint32
		target        string
		wantSgprCount uint16
	}{
		{"gfx942", 0x4c, "amdgcn-amd-amdhsa--gfx942", 16},
		{"gfx803", 0x2a, "amdgcn-amd-amdhsa--gfx803", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			note := hsaMetadataNote(t, tc.target, "k", 512)
			co := LoadKernelCodeObjectFromBytes(v5CodeObject(t, "k", 528, tc.mach, note), "k")

			if co.Version != CodeObjectV5 || co.KernargSegmentByteSize != 528 || co.KernargSegmentAlign != 512 {
				t.Fatalf("decoded version %d, kernarg segment of %d bytes aligned to %d; want V5, 528 and 512",
					co.Version, co.KernargSegmentByteSize, co.KernargSegmentAlign)
			}

			if co.WFSgprCount != tc.wantSgprCount {
				t.Fatalf("SGPR count %d, want %d", co.WFSgprCount, tc.wantSgprCount)
			}
		})
	}

	// A note without the alignment, or with one that is not a power of two,
	// leaves it unknown.
	for _, align := range []uint64{0, 384} {
		note := hsaMetadataNote(t, "amdgcn-amd-amdhsa--gfx942", "k", align)
		if co := LoadKernelCodeObjectFromBytes(v5CodeObject(t, "k", 8, 0x4c, note), "k"); co.KernargSegmentAlign != 0 {
			t.Fatalf("a note declaring an alignment of %d gave %d", align, co.KernargSegmentAlign)
		}
	}
}

// A V2/V3 header records the alignment of the kernarg segment as its log2,
// at byte 100 of the amd_kernel_code_t.
func TestKernargAlignmentComesFromTheLegacyHeader(t *testing.T) {
	data := make([]byte, 512)
	binary.LittleEndian.PutUint32(data[0:4], 1)
	binary.LittleEndian.PutUint32(data[4:8], 1)
	binary.LittleEndian.PutUint16(data[8:10], 1)
	binary.LittleEndian.PutUint16(data[10:12], 8)
	binary.LittleEndian.PutUint64(data[16:24], 256)
	binary.LittleEndian.PutUint64(data[72:80], 48)
	data[100] = 9

	co := newKernelCodeObjectFromEntireTextSection(data)
	if co.Version != CodeObjectV3 || co.KernargSegmentByteSize != 48 || co.KernargSegmentAlign != 512 {
		t.Fatalf("decoded version %d, kernarg segment of %d bytes aligned to %d; want V3, 48 and 512",
			co.Version, co.KernargSegmentByteSize, co.KernargSegmentAlign)
	}
}

// The kernels of the stock benchmarks, GCN3 and gfx942 alike, declare the
// ordinary alignment of a kernarg segment, which a 256-byte slot gives.
func TestStockKernelsDeclareOrdinaryKernargAlignment(t *testing.T) {
	for _, file := range []string{"kernels.hsaco", "kernels_gfx942.hsaco"} {
		co := LoadKernelCodeObjectFromFS("../../amd/benchmarks/heteromark/fir/"+file, "FIR")
		align := co.KernargSegmentAlign

		if align < 8 || align > 256 || align&(align-1) != 0 {
			t.Fatalf("%s declares a kernarg alignment of %d", file, align)
		}
	}
}
