package rocprim

import (
	"slices"
	"testing"
)

func TestPrimitives(t *testing.T) {
	reduce := Parameters{32, "reduce"}
	if err := reduce.verify([]uint32{2945322889}); err != nil {
		t.Fatal(err)
	}
	scan := Parameters{32, "inclusive_scan"}
	sums := scan.reference()
	if !slices.Equal(sums[:4], []uint32{1753845952, 966570561, 2374933534, 1728903919}) || sums[31] != 2945322889 {
		t.Fatal(sums)
	}
	sums[31]++
	if scan.verify(sums) == nil {
		t.Fatal("accepted wrong last prefix")
	}
	keys := Parameters{32, "radix_sort_keys"}.reference()
	if !slices.IsSorted(keys) || keys[0] != 69794299 || keys[31] != 4193662023 {
		t.Fatal(keys)
	}
	bins := Parameters{32, "histogram_even"}.reference()
	var count uint32
	for _, n := range bins {
		count += n
	}
	if len(bins) != 256 || count != 32 || bins[9] != 1 || bins[0] != 0 {
		t.Fatal(bins)
	}
}
