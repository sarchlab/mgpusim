package instructionstartup

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestLinkedStartupEntries(t *testing.T) {
	for condition := range conditionerSymbols {
		t.Run(condition, func(t *testing.T) {
			first, target, err := loadEntries(condition)
			if err != nil {
				t.Fatal(err)
			}
			if first.KernargSegmentByteSize != 0 || target.KernargSegmentByteSize != 0 ||
				!bytes.Equal(first.Data, target.Data) {
				t.Fatal("the conditioner and target must share one image and have zero-byte kernargs")
			}
			a, b := first.KernelCodeEntryByteOffset, target.KernelCodeEntryByteOffset
			const sEndPgm = 0xbf810000
			if got := binary.LittleEndian.Uint32(target.Data[b:]); got != sEndPgm || target.Symbol.Size != 4 {
				t.Fatalf("target must be exactly s_endpgm, got entry %#x and size %d", got, target.Symbol.Size)
			}
			switch condition {
			case "same_pc":
				if a != b {
					t.Fatalf("conditioner and target PCs differ: %#x, %#x", a, b)
				}
			case "same_region":
				if a/regionBytes != b/regionBytes || a/128 == b/128 {
					t.Fatalf("conditioner and target are not on distinct lines in one region: %#x, %#x", a, b)
				}
			case "different_region":
				if a/regionBytes == b/regionBytes {
					t.Fatalf("conditioner and target occupy the same region: %#x, %#x", a, b)
				}
			}
		})
	}
}
