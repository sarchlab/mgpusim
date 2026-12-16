package memorybandwidth

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestDeviceCopyImageAndGrid(t *testing.T) {
	for _, tc := range []struct {
		target  arch.Type
		image   []byte
		maxGrid uint32
	}{
		{arch.CDNA3, cdna3HSACOBytes, 155648},
		{arch.CDNA4, cdna4HSACOBytes, 131072},
	} {
		b := &Benchmark{State: &State{Arch: tc.target}}
		b.loadProgram()
		want := insts.LoadKernelCodeObjectFromBytes(tc.image, "__amd_rocclr_copyBuffer")
		if !bytes.Equal(b.hsaco.Data, want.Data) || int(b.hsaco.KernargSegmentByteSize) != binary.Size(KernelArgs{}) {
			t.Fatalf("%v copy kernel has the wrong image or argument layout", tc.target)
		}
		for mib := 1; mib <= 4096; mib *= 2 {
			b.NumElements = mib * 1024 * 1024 / 4
			args := b.copyArgs()
			grid := min(uint32(mib)*65536, tc.maxGrid)
			if args.NextChunk != grid || args.WorkgroupSize != 512 || args.Size != uint64(mib)<<20 {
				t.Fatalf("%v %d MiB copy: got %+v, want grid %d and group 512", tc.target, mib, args, grid)
			}
		}
	}
}
