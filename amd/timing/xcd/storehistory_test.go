package xcd

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

func trackedDirectory() *Directory {
	d := twoDies().WithPresence(64, 8)
	d.AddWriter(0, "V0.Through")
	d.AddWriter(1, "V1.Through")
	d.TrackPublishedStores()
	return d
}

func lineWrite(addr uint64) memprotocol.WriteReq {
	return memprotocol.WriteReq{Address: addr, Data: make([]byte, 128)}
}

func publish(d *Directory, w memprotocol.WriteReq) uint64 {
	epoch := d.BeginStore(w, true)
	d.Record("V0.Through", w.Address)
	d.Record("V0.Through", w.Address+64)
	return epoch
}

func TestPublishedWritebackRequiresBothRepliesAndOneOwner(t *testing.T) {
	d, w := trackedDirectory(), lineWrite(0)
	d.AddSlice(0, "X0.Other", "Other.Control")
	epoch := publish(d, w)
	if d.RetirePublished("X0.Bottom", w) {
		t.Fatal("publication alone cannot confirm the private version")
	}
	d.ConfirmStore(0, epoch)
	for _, src := range []messaging.RemotePort{"X0.Other", "X1.Bottom", "V0.Through", "RDMA"} {
		if d.RetirePublished(src, w) {
			t.Fatalf("accepted %s", src)
		}
	}
	partial := w
	partial.DirtyMask = make([]bool, 128)
	partial.DirtyMask[0] = true
	if d.RetirePublished("X0.Bottom", partial) {
		t.Fatal("accepted a partial writeback")
	}
	if !d.RetirePublished("X0.Bottom", w) || d.RetirePublished("X0.Bottom", w) {
		t.Fatal("the matching writeback must retire exactly once")
	}
	// Once consumed, an independent overwrite can establish a new version.
	d.ConfirmStore(0, publish(d, w))
	if !d.RetirePublished("X0.Bottom", w) {
		t.Fatal("lost the second publication")
	}
	if r := d.Take(); !slices.Equal(r.New, []int{2, 0}) || !slices.Equal(r.Stale["X0.Control"], []uint64{0}) {
		t.Fatalf("lost release accounting: %+v", r)
	}
}

func TestAmbiguousPublicationFallsBackUntilFence(t *testing.T) {
	w := lineWrite(0)
	for name, conflict := range map[string]func(*Directory){
		"ordinary":       func(d *Directory) { d.BeginStore(w, false) },
		"partial":        func(d *Directory) { d.BeginStore(memprotocol.WriteReq{Address: 126, Data: []byte{1}}, true) },
		"concurrent":     func(d *Directory) { d.BeginStore(w, true) },
		"peer":           func(d *Directory) { d.Record("V1.Through", 64) },
		"external":       func(d *Directory) { d.Record("RDMA", 0) },
		"early eviction": func(d *Directory) { d.Record("X0.Bottom", 0) },
		"page reuse":     func(d *Directory) { d.Invalidated(127, 128) },
	} {
		t.Run(name, func(t *testing.T) {
			d := trackedDirectory()
			e := publish(d, w)
			conflict(d)
			d.ConfirmStore(0, e)
			if d.RetirePublished("X0.Bottom", w) {
				t.Fatal("used an ambiguous publication")
			}
			d.ConfirmStore(0, publish(d, w))
			if d.RetirePublished("X0.Bottom", w) {
				t.Fatal("a later publication erased the conflict")
			}
			d.Take()
			d.ConfirmStore(0, publish(d, w))
			d.BeginStore(w, false)
			if d.RetirePublished("X0.Bottom", w) {
				t.Fatal("a later ordinary update kept the marker")
			}
		})
	}
}

func TestStoreHistoryFenceAndCheckpoint(t *testing.T) {
	d := trackedDirectory()
	stale := publish(d, lineWrite(0))
	d.Cleared()
	first := publish(d, lineWrite(0))
	d.ConfirmStore(128, publish(d, lineWrite(128)))
	d.ConfirmStore(256, publish(d, lineWrite(256)))
	d.Invalidated(130, 256)
	var buf bytes.Buffer
	if err := d.SaveCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	d = trackedDirectory()
	if err := d.LoadCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	d.ConfirmStore(0, stale)
	if d.RetirePublished("X0.Bottom", lineWrite(0)) || d.RetirePublished("X0.Bottom", lineWrite(128)) {
		t.Fatal("accepted a late reply or a range-invalidated publication")
	}
	d.ConfirmStore(0, first)
	if !d.RetirePublished("X0.Bottom", lineWrite(0)) || !d.RetirePublished("X0.Bottom", lineWrite(256)) {
		t.Fatal("lost pending or confirmed publication outside the invalidated range")
	}
}

func TestStoreHistoryBoundNeverForgetsConflicts(t *testing.T) {
	d := trackedDirectory()
	for i := range d.stores.limit {
		d.BeginStore(lineWrite(uint64(i)*4096), false)
	}
	extra := lineWrite(uint64(d.stores.limit) * 4096)
	if publish(d, extra) != 0 || d.BeginStore(lineWrite(0), true) != 0 || len(d.stores.pages) != d.stores.limit {
		t.Fatal("accepted a new page at capacity or forgot an ordinary write")
	}
	d.Take()
	if publish(d, extra) == 0 {
		t.Fatal("fence failed to reclaim capacity")
	}
}
