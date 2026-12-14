package instructionpointerchase

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestSweepCodeObjects(t *testing.T) {
	for _, order := range []string{"sequential", "shuffled"} {
		for _, blocks := range targetBlockCounts {
			name := kernelName(blocks, order)

			t.Run(name, func(t *testing.T) {
				kernel := insts.LoadKernelCodeObjectFromBytes(codeObject, name)
				if kernel == nil {
					t.Fatal("kernel is missing from the shared code object")
				}
				if kernel.Version != insts.CodeObjectV5 || kernel.KernargSegmentByteSize != uint64(binary.Size(kernelArgs{})) {
					t.Fatalf("unexpected kernel ABI: version %v, kernarg size %d",
						kernel.Version, kernel.KernargSegmentByteSize)
				}
			})
		}
	}
}

func TestPageSweepCodeObjects(t *testing.T) {
	for _, spacing := range []int{4096, 65536} {
		for _, regions := range pageRegionCounts {
			name := pageKernelName(regions, spacing)
			t.Run(name, func(t *testing.T) {
				kernel := insts.LoadKernelCodeObjectFromBytes(pageChaseCodeObject, name)
				if kernel == nil || kernel.Version != insts.CodeObjectV5 ||
					kernel.KernargSegmentByteSize != uint64(binary.Size(kernelArgs{})) {
					t.Fatal("missing or incompatible page-chase kernel")
				}
			})
		}
	}
}
