package runtime

import (
	"bytes"
	"testing"
)

func TestRecycledDeviceRing(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) {
		s.Allocator, s.AQLSlots, s.CacheLineBytes = AllocatorBuddy, 64, 128
	})
	r := f.r
	old := r.AllocateMemory(f.ctx, f.pageSize)
	frame := f.frame(old)
	f.free(old)
	// The queue still belongs to GPU 1 after the context switches devices.
	r.SelectGPU(f.ctx, 2)
	base := r.ringSlot(f.q, 1)
	if f.frame(base) != frame {
		t.Fatal("expected a recycled page on the queue's GPU")
	}
	for i := range r.AQLSlots() {
		if !r.NeedsFlush(f.ctx, base+Ptr(i*64), 64) {
			t.Fatalf("slot %d did not inherit stale cache state", i)
		}
	}
	r.CompletePacketFlush(f.q, Command{Internal: true, Dst: base, ByteSize: 64})
	var state bytes.Buffer
	if err := r.SaveCheckpoint(&state); err != nil {
		t.Fatal(err)
	}
	if err := r.LoadCheckpoint(&state); err != nil {
		t.Fatal(err)
	}
	if r.NeedsFlush(f.ctx, base, 64) || !r.NeedsFlush(f.ctx, base+64, 64) {
		t.Fatal("lost per-slot cache state")
	}
}
