package runtime

import (
	"bytes"
	"math/rand"
	"testing"
)

// liveObject is an allocation of the stress test with the pattern that fills
// its bytes in the storage.
type liveObject struct {
	ptr  Ptr
	size uint64
	tag  byte
}

// Small allocations and frees in a random order, with kernels dirtying the
// buffers now and then and whole pages taken and returned in between, never
// hand out bytes twice: every live object keeps the pattern it was filled
// with, and the objects of a page are exactly the spans the page records.
func TestRandomSmallAllocationsNeverOverlap(t *testing.T) {
	for _, log2PageSize := range []uint64{12, 16} {
		t.Run(map[uint64]string{12: "4 KiB pages", 16: "64 KiB pages"}[log2PageSize], func(t *testing.T) {
			f := newPageFixture(t, log2PageSize, func(s *RuntimeSpec) { s.Devices[0].DRAMSize = 1024 << log2PageSize })
			rng := rand.New(rand.NewSource(int64(log2PageSize)))

			var live []liveObject
			tag := byte(1)

			for step := 0; step < 4000; step++ {
				switch n := rng.Intn(10); {
				case n < 4 && len(live) < 400:
					size := uint64(1 + rng.Intn(int(f.pageSize)-1))
					ptr := f.r.AllocateMemory(f.ctx, size)
					f.r.storage.Write(f.frame(ptr), bytes.Repeat([]byte{tag}, int(size)))
					live = append(live, liveObject{ptr, size, tag})
					tag = tag%250 + 1
				case n < 7 && len(live) > 0:
					i := rng.Intn(len(live))
					f.mustHold(live[i])
					f.free(live[i].ptr)
					live = append(live[:i], live[i+1:]...)
				case n == 7:
					f.r.MarkBuffersDirty(f.ctx)
				default:
					// A whole-page allocation that is freed at once leaves a
					// recycled frame for the next page of the pool.
					whole := f.r.AllocateMemory(f.ctx, f.pageSize*uint64(1+rng.Intn(3)))
					f.free(whole)
				}

				if step%500 == 0 {
					f.mustBeConsistent(live)
				}
			}

			f.mustBeConsistent(live)

			for _, object := range live {
				f.free(object.ptr)
			}

			if len(f.r.state.ObjectPages) != 0 || f.mappedPages(1) != 0 {
				t.Fatalf("%d shared pages remain after every object was freed", len(f.r.state.ObjectPages))
			}
		})
	}
}

// mustHold checks that an object still has its pattern.
func (f *pageFixture) mustHold(object liveObject) {
	f.t.Helper()

	got := f.r.storage.Read(f.frame(object.ptr), object.size)
	if !bytes.Equal(got, bytes.Repeat([]byte{object.tag}, int(object.size))) {
		f.t.Fatalf("object at %#x of %d bytes lost its pattern %d: %v...", object.ptr, object.size, object.tag, got[:4])
	}
}

// mustBeConsistent checks every live object and that the used spans of the
// shared pages are exactly the live objects, rounded to the object granule.
func (f *pageFixture) mustBeConsistent(live []liveObject) {
	f.t.Helper()

	used := map[uint64]uint64{} // page VAddr -> bytes of live objects
	for _, object := range live {
		f.mustHold(object)

		page := f.page(object.ptr)
		used[page.VAddr] += f.r.roundUpSlot(object.size)
	}

	recorded := map[uint64]uint64{}
	for _, p := range f.r.state.ObjectPages {
		for _, s := range p.Used {
			recorded[p.VAddr] += s.End - s.Start
		}

		for i := 1; i < len(p.Used); i++ {
			if p.Used[i].Start < p.Used[i-1].End {
				f.t.Fatalf("page %#x records overlapping spans %v", p.VAddr, p.Used)
			}
		}
	}

	for page, bytes := range used {
		if recorded[page] != bytes {
			f.t.Fatalf("page %#x records %d used bytes, the live objects take %d", page, recorded[page], bytes)
		}
	}

	if len(recorded) != len(used) {
		f.t.Fatalf("%d shared pages are recorded, %d have live objects", len(recorded), len(used))
	}
}
