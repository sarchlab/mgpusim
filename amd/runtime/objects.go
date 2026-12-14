package runtime

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/runtime/internal"
)

// objectAlign is the least granule of the objects that share a page: an
// object starts at a multiple of the slot size and takes a whole number of
// slots. A slot is objectAlign bytes, the alignment that hipMalloc gives and
// a cache line of every stock platform, or the largest cache line of the GPUs
// when that is larger (RuntimeSpec.CacheLineBytes), so that no line holds
// bytes of two objects.
const objectAlign = 256

// slotSize is the granule of the objects that share a page.
func (r *Runtime) slotSize() uint64 { return max(objectAlign, r.config.CacheLineBytes) }

// shares reports whether an allocation of size bytes on a device shares a
// page: it is smaller than a page, and the device packs small allocations.
func (r *Runtime) shares(size uint64, device int) bool {
	return size < r.pageSize() && r.packs(device)
}

// packs reports whether the small allocations of a device share pages. They
// do when a page holds more than one slot and every frame of the device is
// a whole page that starts a cache line, so that the slots of a page, which
// start cache lines of the page, start cache lines of the frame too: the
// physical base of the device, and of every GPU behind a unified GPU, must be
// a multiple of the slot size, and a device of the buddy allocator must have
// a span that is a power of two, the only spans the buddy allocator divides
// into whole pages (see devicebuddymemstate.go). A platform whose devices do
// not meet that, as a custom host memory size can make them, keeps whole
// pages for every allocation on them. Whole pages of such a device can still
// straddle a line at their ends, as they always could: that is the geometry
// of the platform, not of the shared pages.
func (r *Runtime) packs(device int) bool {
	slot := r.slotSize()
	if slot >= r.pageSize() {
		return false
	}

	d := r.devices[device]
	if d.Type == internal.DeviceTypeUnifiedGPU {
		for _, member := range d.ActualGPUs {
			if !r.framesAreWholeLines(member, slot) {
				return false
			}
		}

		return true
	}

	return r.framesAreWholeLines(d, slot)
}

// framesAreWholeLines reports whether every frame of a device is a whole
// page that starts a cache line of the given size.
func (r *Runtime) framesAreWholeLines(d *internal.Device, slot uint64) bool {
	if span := d.Properties.DRAMSize; r.config.Allocator == AllocatorBuddy && span&(span-1) != 0 {
		return false
	}

	return d.PhysicalBase()%slot == 0
}

func (r *Runtime) roundUpSlot(size uint64) uint64 {
	slot := r.slotSize()
	return (size + slot - 1) &^ (slot - 1)
}

// span is a half-open range of offsets, [Start, End), in a page.
type span struct {
	Start, End uint64
}

// objectPage is a page that holds the small allocations of an address space
// on a device, each at a multiple of objectAlign. Used has the objects. Dirty
// has the regions whose lines the caches of a GPU may still hold: the regions
// of freed objects that were dirty, and the whole page when its frame was
// recycled. Both are sorted and merged.
type objectPage struct {
	PID    vm.PID
	Device int
	VAddr  uint64
	Used   []span
	Dirty  []span
}

// objectPool names the pages that the small allocations of an address space
// on a device share.
type objectPool struct {
	PID    vm.PID
	Device int
}

type objectPageKey struct {
	PID   vm.PID
	VAddr uint64
}

// objectIndex finds the object pages of the state. It is rebuilt from the
// state when it is nil, after a restore or after a page is released.
type objectIndex struct {
	pools  map[objectPool][]int // indices into ObjectPages, in creation order
	byPage map[objectPageKey]int
}

func (idx *objectIndex) add(i int, p *objectPage) {
	pool := objectPool{p.PID, p.Device}
	idx.pools[pool] = append(idx.pools[pool], i)
	idx.byPage[objectPageKey{p.PID, p.VAddr}] = i
}

func (r *Runtime) objects() *objectIndex {
	if r.objectIndex == nil {
		r.objectIndex = &objectIndex{pools: make(map[objectPool][]int), byPage: make(map[objectPageKey]int)}
		for i := range r.state.ObjectPages {
			r.objectIndex.add(i, &r.state.ObjectPages[i])
		}
	}

	return r.objectIndex
}

// pageSize is the size of the pages that the runtime maps and migrates: the
// size below which an allocation shares a page, and the granule of Remap and
// Distribute.
func (r *Runtime) pageSize() uint64 { return uint64(1) << r.config.Log2PageSize }

// pageExtent is the number of bytes that whole pages for size bytes take.
func (r *Runtime) pageExtent(size uint64) uint64 {
	pageSize := r.pageSize()
	return (size + pageSize - 1) &^ (pageSize - 1)
}

// objectPageAt returns the index of the object page that has an address of
// an address space, if the address is in one.
func (r *Runtime) objectPageAt(pid vm.PID, addr uint64) (int, bool) {
	i, ok := r.objects().byPage[objectPageKey{pid, addr &^ (r.pageSize() - 1)}]
	return i, ok
}

// allocateObject gives an object of size bytes to an address space on a
// device, in a page that other objects of the address space on that device
// share, and reports whether the object is born dirty: the caches of a GPU
// may hold lines of its memory, from an object that was freed there or from
// the last user of a recycled frame.
//
// The object takes a hole in the pages that the pool already has before the
// pool grows: the first clean gap, so that the first upload into the object
// needs no flush, or else the first gap of any kind, dirty. The pool takes a
// new page only when no page has room, so that small objects never take a
// frame each, not even when every frame of the device was used and freed
// before and every new page is dirty throughout. A page returns to the
// device when its last object is freed, so the pages follow the live
// objects.
func (r *Runtime) allocateObject(pid vm.PID, device int, size uint64) (Ptr, bool) {
	if size == 0 {
		panic("runtime: cannot allocate 0 bytes")
	}

	n := r.roundUpSlot(size)
	pageSize := r.pageSize()
	idx := r.objects()
	pool := objectPool{pid, device}

	for _, allowDirty := range []bool{false, true} {
		for _, i := range idx.pools[pool] {
			p := &r.state.ObjectPages[i]
			if offset, ok := p.gap(n, pageSize, allowDirty); ok {
				dirty := allowDirty && overlapsSpans(p.Dirty, span{offset, offset + n})
				return p.take(offset, n), dirty
			}
		}
	}

	vAddr := r.allocator.Allocate(pid, pageSize, device)
	r.recordMappingChanges(pid, vAddr, pageSize, nil, true)

	page := objectPage{PID: pid, Device: device, VAddr: vAddr, Used: []span{{0, n}}}
	recycled := r.recycles(pid, Ptr(vAddr), pageSize)
	if recycled {
		page.Dirty = []span{{0, pageSize}}
	}

	idx.add(len(r.state.ObjectPages), &page)
	r.state.ObjectPages = append(r.state.ObjectPages, page)

	return Ptr(vAddr), recycled
}

// freeObject takes an object out of its page and records whether its memory
// is dirty. The page returns to the device with its last object.
func (r *Runtime) freeObject(pid vm.PID, ptr Ptr, size uint64, dirty bool) {
	i, ok := r.objectPageAt(pid, uint64(ptr))
	if !ok {
		panic("runtime: freeing an object that is not in an object page")
	}

	p := &r.state.ObjectPages[i]
	offset := uint64(ptr) - p.VAddr
	s := span{offset, offset + r.roundUpSlot(size)}
	p.Used = removeSpan(p.Used, s)

	if dirty {
		p.Dirty = insertSpan(p.Dirty, s)
	}

	if len(p.Used) == 0 {
		r.releaseObjectPage(i)
	}
}

// releaseObjectPage returns an empty object page to its device, as
// FreeMemory returns the pages of an allocation.
func (r *Runtime) releaseObjectPage(i int) {
	p := r.state.ObjectPages[i]
	pageSize := r.pageSize()

	r.recordFreedFrames(p.PID, Ptr(p.VAddr), pageSize)
	r.recordMappingChanges(p.PID, p.VAddr, pageSize, r.mappingSnapshot(p.PID, p.VAddr, pageSize), false)
	r.allocator.Free(p.PID, p.VAddr, pageSize)

	r.state.ObjectPages = slices.Delete(r.state.ObjectPages, i, i+1)
	r.objectIndex = nil
}

func (p *objectPage) take(offset, n uint64) Ptr {
	p.Used = insertSpan(p.Used, span{offset, offset + n})
	return Ptr(p.VAddr + offset)
}

// gap returns the offset of the first gap of n bytes between the objects of
// the page. Unless dirty gaps are allowed, no byte of the n may be in a dirty
// region.
func (p *objectPage) gap(n, pageSize uint64, allowDirty bool) (uint64, bool) {
	start := uint64(0)

	for i := 0; i <= len(p.Used); i++ {
		end := pageSize
		if i < len(p.Used) {
			end = p.Used[i].Start
		}

		if end-start >= n {
			if allowDirty {
				return start, true
			}

			if offset, ok := firstClean(p.Dirty, start, end, n); ok {
				return offset, true
			}
		}

		if i < len(p.Used) {
			start = p.Used[i].End
		}
	}

	return 0, false
}

// firstClean returns the first offset in [start, end) where n bytes lie
// outside every dirty span.
func firstClean(dirty []span, start, end, n uint64) (uint64, bool) {
	at := start

	for _, d := range dirty {
		if d.End <= at {
			continue
		}

		if d.Start >= end {
			break
		}

		if d.Start > at && d.Start-at >= n {
			return at, true
		}

		at = max(at, d.End)
		if at >= end {
			return 0, false
		}
	}

	if end-at >= n {
		return at, true
	}

	return 0, false
}

// insertSpan adds a span to a sorted list of disjoint spans, merging it with
// the spans it overlaps or touches.
func insertSpan(list []span, s span) []span {
	out := make([]span, 0, len(list)+1)
	inserted := false

	for _, x := range list {
		switch {
		case x.End < s.Start:
			out = append(out, x)
		case x.Start > s.End:
			if !inserted {
				out = append(out, s)
				inserted = true
			}

			out = append(out, x)
		default:
			s.Start = min(s.Start, x.Start)
			s.End = max(s.End, x.End)
		}
	}

	if !inserted {
		out = append(out, s)
	}

	return out
}

// removeSpan takes a span out of a sorted list of disjoint spans.
func removeSpan(list []span, s span) []span {
	var out []span

	for _, x := range list {
		if x.End <= s.Start || x.Start >= s.End {
			out = append(out, x)
			continue
		}

		if x.Start < s.Start {
			out = append(out, span{x.Start, s.Start})
		}

		if x.End > s.End {
			out = append(out, span{s.End, x.End})
		}
	}

	return out
}

func overlapsSpans(list []span, s span) bool {
	for _, x := range list {
		if x.Start < s.End && s.Start < x.End {
			return true
		}
	}

	return false
}
