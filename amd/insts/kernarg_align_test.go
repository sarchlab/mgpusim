package insts

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/internal/testelf"
)

const (
	gfx942Mach   = 0x4c
	gfx803Mach   = 0x2a
	gfx942Target = "amdgcn-amd-amdhsa--gfx942"
	gfx803Target = "amdgcn-amd-amdhsa--gfx803"
)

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
		{"gfx942", gfx942Mach, gfx942Target, 16},
		{"gfx803", gfx803Mach, gfx803Target, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := testelf.Kernel{Symbol: "k", KernargSize: 528, KernargAlign: 512}
			co := LoadKernelCodeObjectFromBytes(testelf.V5CodeObject(k, tc.mach, testelf.HSAMetadataNote(tc.target, k)), "k")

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
		k := testelf.Kernel{Symbol: "k", KernargSize: 8, KernargAlign: align}
		image := testelf.V5CodeObject(k, gfx942Mach, testelf.HSAMetadataNote(gfx942Target, k))

		if co := LoadKernelCodeObjectFromBytes(image, "k"); co.KernargSegmentAlign != 0 {
			t.Fatalf("a note declaring an alignment of %d gave %d", align, co.KernargSegmentAlign)
		}
	}
}

// The metadata of a kernel is found by its descriptor symbol, .symbol, which
// is the ELF symbol of the kernel with ".kd": the source name in .name can
// differ from the symbol, as in a linked image. A note that omits .symbol is
// matched by .name. A note whose .symbol names another descriptor does not
// describe the kernel, whatever its .name.
func TestKernelMetadataIsFoundByItsDescriptorSymbol(t *testing.T) {
	cases := []struct {
		name string
		k    testelf.Kernel
		want uint64
	}{
		{"source name differs", testelf.Kernel{Symbol: "k", Name: "source_k", NoteSymbol: "k.kd", KernargAlign: 512}, 512},
		{"no .symbol, same name", testelf.Kernel{Symbol: "k", KernargAlign: 512}, 512},
		{"no .symbol, other name", testelf.Kernel{Symbol: "k", Name: "other", KernargAlign: 512}, 0},
		{"other .symbol, same name", testelf.Kernel{Symbol: "k", NoteSymbol: "other.kd", KernargAlign: 512}, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.k.KernargSize = 528
			co := LoadKernelCodeObjectFromBytes(
				testelf.V5CodeObject(tc.k, gfx942Mach, testelf.HSAMetadataNote(gfx942Target, tc.k)), "k")

			if co.KernargSegmentAlign != tc.want {
				t.Fatalf("kernarg alignment %d, want %d", co.KernargSegmentAlign, tc.want)
			}
		})
	}
}

// A note section of a linked image can hold several metadata records; the
// kernel is found in whichever of them describes it, the second here.
func TestKernelMetadataIsFoundInALaterRecord(t *testing.T) {
	other := testelf.Kernel{Symbol: "other", NoteSymbol: "other.kd", KernargAlign: 8}
	k := testelf.Kernel{Symbol: "k", NoteSymbol: "k.kd", KernargSize: 528, KernargAlign: 512}
	notes := append(testelf.HSAMetadataNote(gfx942Target, other), testelf.HSAMetadataNote(gfx942Target, k)...)

	co := LoadKernelCodeObjectFromBytes(testelf.V5CodeObject(k, gfx942Mach, notes), "k")
	if co.KernargSegmentAlign != 512 || co.WFSgprCount != 16 {
		t.Fatalf("kernarg alignment %d and SGPR count %d from the second record, want 512 and 16",
			co.KernargSegmentAlign, co.WFSgprCount)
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
