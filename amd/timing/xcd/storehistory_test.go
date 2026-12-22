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

func publish(d *Directory, w memprotocol.WriteReq, id uint64) uint64 {
	epoch := d.BeginStore(w, "V0.Through", id, id+1)
	d.RecordReply("V0.Through", w.Address, id+1)
	d.RecordReply("V0.Through", w.Address+64, id+1)
	return epoch
}

func TestPublishedWritebackRequiresBothRepliesAndOneOwner(t *testing.T) {
	d, w := trackedDirectory(), lineWrite(0)
	d.AddSlice(0, "X0.Other", "Other.Control")
	epoch := publish(d, w, 1)
	if d.RetirePublished("X0.Bottom", w) {
		t.Fatal("publication alone cannot confirm the private version")
	}
	d.ConfirmStore(0, epoch, 1)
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
	d.ConfirmStore(0, publish(d, w, 3), 3)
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
		"ordinary": func(d *Directory) { d.BlockStore(w.Address) },
		"partial": func(d *Directory) {
			d.BeginStore(memprotocol.WriteReq{Address: 126, Data: []byte{1}}, "V0.Through", 3, 4)
		},
		"concurrent":     func(d *Directory) { d.BeginStore(w, "V0.Through", 3, 4) },
		"peer":           func(d *Directory) { d.Record("V1.Through", 64) },
		"external":       func(d *Directory) { d.Record("RDMA", 0) },
		"early eviction": func(d *Directory) { d.Record("X0.Bottom", 0) },
		"page reuse":     func(d *Directory) { d.Invalidated(127, 128) },
	} {
		t.Run(name, func(t *testing.T) {
			d := trackedDirectory()
			e := publish(d, w, 1)
			conflict(d)
			d.ConfirmStore(0, e, 1)
			if d.RetirePublished("X0.Bottom", w) {
				t.Fatal("used an ambiguous publication")
			}
			d.ConfirmStore(0, publish(d, w, 5), 5)
			if d.RetirePublished("X0.Bottom", w) {
				t.Fatal("a later publication erased the conflict")
			}
			d.Take()
			d.ConfirmStore(0, publish(d, w, 7), 7)
			d.BlockStore(w.Address)
			if d.RetirePublished("X0.Bottom", w) {
				t.Fatal("a later ordinary update kept the marker")
			}
		})
	}
}

func TestStoreHistoryFenceAndCheckpoint(t *testing.T) {
	d := trackedDirectory()
	stale := publish(d, lineWrite(0), 1)
	d.Cleared()
	first := publish(d, lineWrite(0), 3)
	d.ConfirmStore(128, publish(d, lineWrite(128), 5), 5)
	d.ConfirmStore(256, publish(d, lineWrite(256), 7), 7)
	d.Invalidated(130, 256)
	var buf bytes.Buffer
	if err := d.SaveCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	d = trackedDirectory()
	if err := d.LoadCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	d.ConfirmStore(0, stale, 3)
	if d.RetirePublished("X0.Bottom", lineWrite(0)) || d.RetirePublished("X0.Bottom", lineWrite(128)) {
		t.Fatal("accepted a late reply or a range-invalidated publication")
	}
	d.ConfirmStore(0, first, 3)
	if !d.RetirePublished("X0.Bottom", lineWrite(0)) || !d.RetirePublished("X0.Bottom", lineWrite(256)) {
		t.Fatal("lost pending or confirmed publication outside the invalidated range")
	}
}

func TestStoreHistoryBoundNeverForgetsConflicts(t *testing.T) {
	d := trackedDirectory()
	for i := range d.stores.limit {
		d.BlockStore(uint64(i) * 4096)
	}
	extra := lineWrite(uint64(d.stores.limit) * 4096)
	if publish(d, extra, 1) != 0 || d.BeginStore(lineWrite(0), "V0.Through", 3, 4) != 0 ||
		len(d.stores.pages) != d.stores.limit {
		t.Fatal("accepted a new page at capacity or forgot an ordinary write")
	}
	d.Take()
	if publish(d, extra, 5) == 0 {
		t.Fatal("fence failed to reclaim capacity")
	}
}

func TestRepeatedPublicationRestoresOnlyPendingIdentities(t *testing.T) {
	d, w := trackedDirectory(), lineWrite(0)
	d.ConfirmStore(0, publish(d, w, 1), 1)
	if len(d.stores.waiting) != 0 {
		t.Fatal("kept request IDs after confirmation")
	}
	w.Data[5] = 73
	epoch := d.BeginStore(w, "V0.Through", 3, 4)
	d.RecordReply("V0.Through", 64, 4)
	if epoch == 0 || d.RetirePublished("X0.Bottom", w) {
		t.Fatal("new version must wait for both replies")
	}
	var buf bytes.Buffer
	if err := d.SaveCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	other := twoDies().WithPresence(64, 8)
	other.AddWriter(1, "V1.Through")
	other.AddWriter(0, "V0.Through")
	other.TrackPublishedStores()
	if other.LoadCheckpoint(bytes.NewReader(buf.Bytes())) == nil {
		t.Fatal("restored source IDs against different port registrations")
	}
	d = trackedDirectory()
	if err := d.LoadCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	d.RecordReply("V0.Through", 0, 4)
	if d.RetirePublished("X0.Bottom", w) {
		t.Fatal("retired before the new local acknowledgement")
	}
	d.ConfirmStore(0, epoch, 3)
	d.RecordFill("X1.Bottom", 0)
	if len(d.stores.waiting) != 0 || !d.RetirePublished("X0.Bottom", w) || d.RetirePublished("X0.Bottom", w) {
		t.Fatal("restored publication must retire exactly once")
	}
	if r := d.Take(); r.Peer[1] != 0 || r.New[0] != 2 {
		t.Fatalf("lost publication readers or writer: %+v", r)
	}
}

func TestRepeatedPublicationRequiresSameThroughPort(t *testing.T) {
	for _, src := range []messaging.RemotePort{"V1.Through", "Other.Through", "X0.Bottom", "unknown"} {
		t.Run(string(src), func(t *testing.T) {
			d, w := trackedDirectory(), lineWrite(0)
			d.AddWriter(0, "Other.Through")
			d.ConfirmStore(0, publish(d, w, 1), 1)
			if d.BeginStore(w, src, 3, 4) != 0 || d.stores.state(0) != blocked || d.RetirePublished("X0.Bottom", w) {
				t.Fatal("accepted an unrelated source")
			}
		})
	}
}

func TestRepeatedPublicationRejectsStaleOrOverlappingUpdates(t *testing.T) {
	w := lineWrite(0)
	for name, interleave := range map[string]func(*Directory, uint64){
		"ordinary":     func(d *Directory, _ uint64) { d.BlockStore(64) },
		"overlap":      func(d *Directory, _ uint64) { d.BeginStore(w, "V0.Through", 5, 6) },
		"invalidation": func(d *Directory, _ uint64) { d.Invalidated(127, 128) },
		"old local completion": func(d *Directory, e uint64) {
			d.RecordReply("V0.Through", 64, 4)
			d.ConfirmStore(0, e, 1)
		},
		"old shared sector":   func(d *Directory, _ uint64) { d.RecordReply("V0.Through", 64, 2) },
		"wrong shared source": func(d *Directory, _ uint64) { d.RecordReply("Other.Through", 64, 4) },
		"duplicate sector":    func(d *Directory, _ uint64) { d.RecordReply("V0.Through", 0, 4) },
		"missing sector":      func(d *Directory, e uint64) { d.ConfirmStore(0, e, 3) },
	} {
		t.Run(name, func(t *testing.T) {
			d := trackedDirectory()
			d.AddWriter(0, "Other.Through")
			d.ConfirmStore(0, publish(d, w, 1), 1)
			e := d.BeginStore(w, "V0.Through", 3, 4)
			d.RecordReply("V0.Through", 0, 4)
			interleave(d, e)
			if len(d.stores.waiting) != 0 || d.stores.state(0) != blocked {
				t.Fatal("ambiguous store still pending")
			}
			d.RecordReply("V0.Through", 64, 4)
			d.ConfirmStore(0, e, 3)
			if d.RetirePublished("X0.Bottom", w) || d.BeginStore(w, "V0.Through", 7, 8) != 0 {
				t.Fatal("late reply restored an eligibility lost before the fence")
			}
		})
	}
}

func TestPendingStoreLimitFallsBackUntilFence(t *testing.T) {
	d := trackedDirectory()
	for i := range d.stores.limit {
		if d.BeginStore(lineWrite(uint64(i)*128), "V0.Through", uint64(2*i+1), uint64(2*i+2)) == 0 {
			t.Fatal("rejected a store before reaching capacity")
		}
	}
	extra := lineWrite(uint64(d.stores.limit) * 128)
	if d.BeginStore(extra, "V0.Through", 101, 102) != 0 || len(d.stores.waiting) != d.stores.limit {
		t.Fatal("exceeded pending limit")
	}
	d.BlockStore(0)
	if d.BeginStore(extra, "V0.Through", 103, 104) != 0 ||
		d.BeginStore(lineWrite(extra.Address+128), "V0.Through", 105, 106) == 0 {
		t.Fatal("capacity recovery forgot an earlier conflict or failed to free space")
	}
	d.Take()
	if len(d.stores.waiting) != 0 || d.BeginStore(extra, "V0.Through", 107, 108) == 0 {
		t.Fatal("fence did not release history")
	}
}
