package mi300x

import "testing"

func TestDefaultAndExplicitSystemPageSize(t *testing.T) {
	b := MakeBuilder()
	if b.log2PageSize != 21 {
		t.Fatalf("default log2 page size = %d", b.log2PageSize)
	}
	if b.WithLog2PageSize(12).log2PageSize != 12 {
		t.Fatal("caller could not select 4 KiB pages")
	}
}
