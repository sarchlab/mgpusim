package xcd

import (
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"slices"
	"testing"
)

func TestInvalidationUsesReadStripeSelector(t *testing.T) {
	d := NewDirectory(sim.MakeBuilder().Build(), "directory", 1, 128, 128)
	masks := []uint64{2 | 8}
	d.SetSliceXORMasks(masks)
	masks[0] = 1
	d.AddSlice(0, "a", "ca")
	d.AddSlice(0, "b", "cb")
	if err := d.ValidateControlPorts([]messaging.RemotePort{"ca", "cb"}); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []uint64{0, 128, 256, 384, 1024} {
		d.Record("a", addr)
	}
	got := d.Take().Stale
	if !slices.Equal(got["ca"], []uint64{0, 128}) || !slices.Equal(got["cb"], []uint64{256, 384, 1024}) {
		t.Fatalf("unexpected invalidation routing: %v", got)
	}
}
