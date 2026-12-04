package xcd

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
)

func TestRestoreWriteSetAcrossPrivateAndExternalWrites(t *testing.T) {
	makeDirectory := func() *Directory {
		s := sim.MakeBuilder().Build()
		d := NewDirectory(s, "XCDs", 2, 128, 128)
		d.AddSlice(0, "X0.Bottom", "X0.Control")
		d.AddSlice(1, "X1.Bottom", "X1.Control")
		return d
	}
	d := makeDirectory()
	d.Record("X0.Bottom", 8)
	d.Record("X0.Bottom", 145)
	d.Record("X1.Bottom", 147)
	d.Record("RDMA", 256)
	var b bytes.Buffer
	if err := d.SaveCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	d = makeDirectory()
	if err := d.LoadCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	if !d.HasExternalWrites() {
		t.Fatal("restore lost the pending external acquire")
	}
	stale := d.Take()
	if !slices.Equal(stale["X0.Control"], []uint64{128, 256}) ||
		!slices.Equal(stale["X1.Control"], []uint64{0, 128, 256}) || d.HasExternalWrites() {
		t.Fatalf("restored stale lines: %v", stale)
	}
}
