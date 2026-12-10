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
