package aes

import (
	"bytes"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestReadonlyCodeObjectPreservesTableDisplacement(t *testing.T) {
	for _, tc := range []struct {
		target arch.Type
		image  []byte
		symbol string
	}{
		{arch.CDNA3, cdna3HSACOBytes, "aes256_encrypt_kernel"},
		{arch.CDNA4, cdna4HSACOBytes, "_Z21aes256_encrypt_kernelPhPKhi"},
	} {
		b := &Benchmark{State: &State{Arch: tc.target, Gpus: []int{1}}}
		b.loadProgram()
		plain := insts.LoadKernelCodeObjectFromBytes(tc.image, tc.symbol)
		code := insts.CodeObjectSnapshot(b.hsaco).Restore()
		if entry := code.KernelCodeEntryByteOffset; entry == 0 || !bytes.Equal(code.Data[entry:], plain.Data) {
			t.Fatalf("%v restored image lost the entry offset or instruction bytes", tc.target)
		}
		table := bytes.Index(code.Data, s)
		if table < 0 || uint64(table) >= code.KernelCodeEntryByteOffset {
			t.Fatalf("%v linked S-box was not preserved before the entry point", tc.target)
		}
	}
}
