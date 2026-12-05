package xcd

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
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

func TestControlPortsMustMatchRegisteredSlicesExactlyOnce(t *testing.T) {
	d := NewDirectory(sim.MakeBuilder().Build(), "Directory", 2, 128, 128)
	d.AddSlice(0, "a.Bottom", "a.Control")
	d.AddSlice(1, "b.Bottom", "b.Control")
	if err := d.ValidateControlPorts([]messaging.RemotePort{"b.Control", "a.Control"}); err != nil {
		t.Fatal(err)
	}
	for _, ports := range [][]messaging.RemotePort{
		{"a.Control", "a.Control"}, {"a.Control", "b.Control", "extra.Control"},
	} {
		if err := d.ValidateControlPorts(ports); err == nil {
			t.Fatalf("accepted %v", ports)
		}
	}
	d.AddSlice(0, "another.Bottom", "a.Control")
	if err := d.ValidateControlPorts([]messaging.RemotePort{"a.Control", "b.Control"}); err == nil {
		t.Fatal("accepted duplicate control port in the directory")
	}
}
