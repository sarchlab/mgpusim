package insts

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/internal/testelf"
)

// Reproduce the properties of the gfx942 Tensile MT16x16x128 code object
// without checking an entire vendor library into the repository.
func TestTensileAssemblyEntry(t *testing.T) {
	k := testelf.Kernel{Symbol: "entry", KernargSize: 192, KernargAlign: 8}
	raw := testelf.V5CodeObject(k, gfx942Mach, testelf.HSAMetadataNote(gfx942Target, k))
	img, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	sym := img.Section(".symtab")
	binary.LittleEndian.PutUint64(raw[sym.Offset+sym.Entsize+16:], 0)
	kd := raw[img.Section(".rodata").Offset:]
	binary.LittleEndian.PutUint32(kd[8:], 0)
	binary.LittleEndian.PutUint32(kd[44:], 11)
	binary.LittleEndian.PutUint32(kd[48:], 0xaf02c6)
	binary.LittleEndian.PutUint32(kd[52:], 0x39a)
	binary.LittleEndian.PutUint16(kd[56:], 8)
	binary.LittleEndian.PutUint16(kd[58:], 11)
	co := LoadKernelCodeObjectFromBytes(raw, "entry")
	if len(co.Data) != 4 || co.Symbol.Size != 4 || co.KernargSegmentByteSize != 192 || !co.EnableSgprKernargSegmentPtr ||
		co.ComputePgmRsrc3 != 11 || co.WIVgprCount != 56 || co.UserSgprCount() != 13 ||
		co.KernargPreloadLength != 11 || co.KernargPreloadOffset != 0 ||
		co.KernelCodeEntryByteOffset != 0 {
		t.Fatalf("wrong text (%d bytes) or metadata %+v", len(co.Data), co.KernelCodeObjectMeta)
	}
}

func TestInferEntrySizeIgnoresLabels(t *testing.T) {
	syms := []elf.Symbol{
		{Name: "a", Section: 1, Value: 4096, Info: 0x12},
		{Name: "label", Section: 1, Value: 4112, Info: 0x00},
		{Name: "b", Section: 1, Value: 8192, Info: 0x12},
		{Name: "c", Section: 2, Value: 4200, Info: 0x12},
	}
	section := &elf.Section{SectionHeader: elf.SectionHeader{Addr: 4096, Size: 8192}}
	inferEntrySize(syms, "a", section)
	if syms[0].Size != 4096 || syms[2].Size != 0 {
		t.Fatal(syms)
	}
}

func TestPackedWorkGroupIDs(t *testing.T) {
	for _, rsrc := range []uint32{0x284, 0xa84} {
		var kd [64]byte
		binary.LittleEndian.PutUint32(kd[8:], 140)
		binary.LittleEndian.PutUint32(kd[52:], rsrc)
		co := parseV5KernelDescriptor(kd[:], efAMDGPUMachGFX942)
		if !co.EnableSgprWorkGroupIDX() || co.EnableSgprWorkGroupIDY() ||
			!co.EnableSgprWorkGroupIDZ() || co.UserSgprCount() != 2 {
			t.Fatalf("rocBLAS requires X in s2 and Z in s3, got %#x", co.ComputePgmRsrc2)
		}
	}
}
