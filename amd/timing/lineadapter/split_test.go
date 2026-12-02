package lineadapter

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
)

func TestSplitAlignedFillAndMaskedWriteback(t *testing.T) {
	data, mask := make([]byte, 128), make([]bool, 128)
	for i := range data {
		data[i] = byte(i)
		mask[i] = i%3 == 0
	}
	for _, offset := range []int{0, 64} {
		raw, total, size := split(memprotocol.ReadReq{Address: 256, AccessByteSize: 128, PID: 7}, offset, 64)
		read := raw.(memprotocol.ReadReq)
		if total != 128 || size != 64 || read.Address != uint64(256+offset) || read.AccessByteSize != 64 || read.PID != 7 {
			t.Fatal(read, total, size)
		}
		raw, _, _ = split(memprotocol.WriteReq{Address: 256, Data: data, DirtyMask: mask, PID: 7}, offset, 64)
		write := raw.(memprotocol.WriteReq)
		if write.Address != read.Address || write.PID != 7 || !bytes.Equal(write.Data, data[offset:offset+64]) ||
			!slices.Equal(write.DirtyMask, mask[offset:offset+64]) {
			t.Fatalf("invalid fragment at %d", offset)
		}
	}
}
