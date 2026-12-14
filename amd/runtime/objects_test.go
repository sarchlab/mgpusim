package runtime

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
)

// pageFixture is a Runtime of two GPUs with pages of a chosen size. The
// tests of the shared pages use it with the 4 KiB pages of R9 Nano and the
// 2 MiB pages of MI300X.
type pageFixture struct {
	t        *testing.T
	r        *Runtime
	table    *vm.PageTable
	ctx      Context
	q        CommandQueue
	pageSize uint64
}

func newPageFixture(t *testing.T, log2PageSize uint64, configure func(*RuntimeSpec)) *pageFixture {
	t.Helper()

	s := sim.MakeBuilder().Build()
	storage := mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(12 * mem.GB).Build("GlobalStorage")
	spec := DefaultRuntimeSpec()
	spec.Log2PageSize = log2PageSize
	spec.Devices = []DeviceProperties{{CUCount: 4, DRAMSize: 4 * mem.GB}, {CUCount: 4, DRAMSize: 4 * mem.GB}}
	configure(&spec)
	table := vm.NewPageTable(log2PageSize)
	r := NewRuntime(s, "Runtime", spec, table, storage)
	ctx := r.Init()

	return &pageFixture{t: t, r: r, table: table, ctx: ctx, q: r.CreateCommandQueue(ctx),
		pageSize: uint64(1) << log2PageSize}
}

func keepSpec(*RuntimeSpec) {}

func (f *pageFixture) pid() vm.PID { return f.r.context(f.ctx).PID }

func (f *pageFixture) page(ptr Ptr) vm.Page {
	f.t.Helper()

	page, ok := f.table.Find(f.pid(), uint64(ptr))
	if !ok {
		f.t.Fatalf("no page at %#x", ptr)
	}

	return page
}

func (f *pageFixture) mapped(ptr Ptr) bool {
	_, ok := f.table.Find(f.pid(), uint64(ptr))
	return ok
}

// frame returns the physical address of an address.
func (f *pageFixture) frame(ptr Ptr) uint64 {
	page := f.page(ptr)
	return page.PAddr + uint64(ptr) - page.VAddr
}

func (f *pageFixture) free(ptr Ptr) {
	f.t.Helper()

	if err := f.r.FreeMemory(f.ctx, ptr); err != nil {
		f.t.Fatal(err)
	}
}

// mappedPages counts the pages of a device that the address space of the
// fixture has mapped, up to the highest address of its allocations.
func (f *pageFixture) mappedPages(device uint64) int {
	limit := f.pageSize
	for _, c := range f.r.state.Contexts {
		for _, b := range c.Buffers {
			limit = max(limit, uint64(b.Address)+b.Size)
		}
	}

	for _, p := range f.r.state.ObjectPages {
		limit = max(limit, p.VAddr+f.pageSize)
	}

	n := 0
	for va := f.pageSize; va < limit; va += f.pageSize {
		if page, ok := f.table.Find(f.pid(), va); ok && page.DeviceID == device {
			n++
		}
	}

	return n
}

func mustPanic(t *testing.T, want string, run func()) {
	t.Helper()

	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic; want one about %q", want)
		}

		if message := fmt.Sprint(r); !strings.Contains(message, want) {
			t.Fatalf("panic %q, want one about %q", message, want)
		}
	}()

	run()
}

// Allocations smaller than a page share a page, each at a multiple of 256
// bytes. They have independent lifetimes: freeing one leaves the data of the
// others in place, a freed clean region is reused, and the page returns to
// the GPU with its last allocation.
func TestSmallAllocationsShareAPageWithIndependentLifetimes(t *testing.T) {
	for _, log2PageSize := range []uint64{12, 21} {
		t.Run(fmt.Sprintf("2^%d-byte pages", log2PageSize), func(t *testing.T) {
			checkSharedPageLifetimes(newPageFixture(t, log2PageSize, keepSpec))
		})
	}
}

// checkSharedPageLifetimes follows three small objects of a page through
// the free of the middle one, the reuse of its region and the free of the
// rest.
//
//nolint:funlen // Keep the whole lifetime of the shared page in one check.
func checkSharedPageLifetimes(f *pageFixture) {
	t := f.t
	t.Helper()

	a := f.r.AllocateMemory(f.ctx, 100)
	b := f.r.AllocateMemory(f.ctx, 300)
	c := f.r.AllocateMemory(f.ctx, 1)

	if b != a+objectAlign || c != b+2*objectAlign {
		t.Fatalf("objects at %#x, %#x, %#x; want them packed at multiples of %d bytes", a, b, c, objectAlign)
	}

	if f.page(a).VAddr != f.page(c).VAddr || f.page(a).DeviceID != 1 || f.mappedPages(1) != 1 {
		t.Fatalf("the objects do not share one page of GPU 1: %d pages", f.mappedPages(1))
	}

	for i, ptr := range []Ptr{a, b, c} {
		f.r.storage.Write(f.frame(ptr), bytes.Repeat([]byte{byte(i + 1)}, 100))
	}

	f.free(b)

	if !f.mapped(a) || !f.mapped(c) {
		t.Fatal("freeing one object unmapped the page of the others")
	}

	for i, ptr := range []Ptr{a, c} {
		want := bytes.Repeat([]byte{byte(2*i + 1)}, 100)
		if got := f.r.storage.Read(f.frame(ptr), 100); !bytes.Equal(got, want) {
			t.Fatalf("object %d lost its data: %v", i, got[:4])
		}
	}

	// The clean region of b is reused, clean.
	d := f.r.AllocateMemory(f.ctx, 200)
	if d != b || f.r.NeedsFlush(f.ctx, d, 200) {
		t.Fatalf("the freed region at %#x was not reused clean: got %#x", b, d)
	}

	frame := f.page(a).PAddr
	f.free(a)
	f.free(c)
	f.free(d)

	if f.mapped(a) || len(f.r.state.ObjectPages) != 0 || !f.r.state.FreedFrames[frame] {
		t.Fatal("the last object did not return the page to the GPU")
	}

	if len(f.r.context(f.ctx).Buffers) != 0 {
		t.Fatalf("allocation metadata remains: %+v", f.r.context(f.ctx).Buffers)
	}
}

// Host buffers smaller than a page share a CPU page. Each is written and
// read on its own, and the host records no freed frames.
func TestSmallHostBuffersShareAPage(t *testing.T) {
	f := newPageFixture(t, 21, keepSpec)

	buffers := make([]HostBuffer, 3)
	for i := range buffers {
		buffers[i] = f.r.AllocateHostBuffer(f.q, 8)
		if err := f.r.WriteHost(buffers[i], []uint32{uint32(i), 7}); err != nil {
			t.Fatal(err)
		}
	}

	if f.mappedPages(0) != 1 || f.page(buffers[0].Address).VAddr != f.page(buffers[2].Address).VAddr {
		t.Fatalf("host buffers in %d pages, want one shared page", f.mappedPages(0))
	}

	for i, b := range buffers {
		got := make([]uint32, 2)
		if err := f.r.ReadHost(b, got); err != nil {
			t.Fatal(err)
		}

		if got[0] != uint32(i) || got[1] != 7 {
			t.Fatalf("host buffer %d holds %v", i, got)
		}

		f.free(b.Address)
	}

	if f.mappedPages(0) != 0 || len(f.r.state.FreedFrames) != 0 {
		t.Fatal("the host page was not returned, or a host frame was recorded as freed")
	}
}

// An allocation of a page or more takes whole pages of its own, and another
// small allocation never lands in them.
func TestLargeAllocationsKeepTheirPagesToThemselves(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)

	large := f.r.AllocateMemory(f.ctx, f.pageSize+1)
	small := f.r.AllocateMemory(f.ctx, 8)
	whole := f.r.AllocateMemory(f.ctx, f.pageSize)

	if large%Ptr(f.pageSize) != 0 || whole%Ptr(f.pageSize) != 0 {
		t.Fatalf("large allocations at %#x and %#x do not start a page", large, whole)
	}

	if page := f.page(small).VAddr; page == f.page(large).VAddr || page == f.page(large+Ptr(f.pageSize)).VAddr ||
		page == f.page(whole).VAddr {
		t.Fatal("a small allocation shares a page of a large one")
	}

	if f.mappedPages(1) != 4 {
		t.Fatalf("%d pages mapped, want 2 of the large, 1 of the whole page and 1 shared", f.mappedPages(1))
	}
}

// The region of an object that a kernel may have written is dirty after the
// object is freed. A new object takes a hole in the pages the pool has before
// the pool grows: a clean gap if there is one, else a dirty gap, in which it
// is born dirty so that the first upload into it flushes the caches. Only a
// pool without room takes a new page.
func TestADirtyGapIsReusedBeforeANewPageAndIsBornDirty(t *testing.T) {
	// GPU 1 has two pages, GPU 2 is large.
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.Devices[0].DRAMSize = 2 * 4096 })

	perPage := int(f.pageSize / objectAlign)
	first := make([]Ptr, perPage)
	for i := range first {
		first[i] = f.r.AllocateMemory(f.ctx, objectAlign)
	}

	f.r.MarkBuffersDirty(f.ctx)
	f.free(first[3])

	if gap := f.r.state.ObjectPages[0].Dirty; !slices.Equal(gap, []span{{3 * objectAlign, 4 * objectAlign}}) {
		t.Fatalf("dirty regions %v, want the freed object", gap)
	}

	// The dirty gap is reused before a second page is taken, and the object
	// in it is dirty.
	reused := f.r.AllocateMemory(f.ctx, objectAlign)
	if reused != first[3] || !f.r.NeedsFlush(f.ctx, reused, objectAlign) || f.mappedPages(1) != 1 {
		t.Fatalf("object at %#x, dirty %v, %d pages; want the dirty gap %#x reused dirty in the one page",
			reused, f.r.NeedsFlush(f.ctx, reused, objectAlign), f.mappedPages(1), first[3])
	}

	// With the first page full, the next objects take the second page, clean.
	second := make([]Ptr, perPage)
	for i := range second {
		second[i] = f.r.AllocateMemory(f.ctx, objectAlign)
		if f.page(second[i]).VAddr == f.page(first[0]).VAddr || f.r.NeedsFlush(f.ctx, second[i], objectAlign) {
			t.Fatal("an object of the second page is dirty or in the first page")
		}
	}

	if f.mappedPages(1) != 2 {
		t.Fatalf("%d pages mapped, want both pages of the GPU", f.mappedPages(1))
	}

	mustPanic(t, "out of memory", func() { f.r.AllocateMemory(f.ctx, objectAlign) })
}

// After every frame of a GPU was used and freed, every page the pool takes is
// dirty throughout. The small allocations still share one such page, dirty,
// instead of taking a frame each, and whole pages are left for the next
// allocations. The standalone probe
// /private/tmp/mgpusim-object-allocator-recycled.go reproduces the scenario.
func TestRecycledFramesDoNotStarveSmallAllocations(t *testing.T) {
	const frames = 8

	f := newPageFixture(t, 21, func(s *RuntimeSpec) {
		s.HostMemoryBytes = frames << 21
		s.Devices = s.Devices[:1]
		s.Devices[0].DRAMSize = frames << 21
	})

	all := f.r.AllocateMemory(f.ctx, frames*f.pageSize)
	f.free(all)

	if len(f.r.state.FreedFrames) != frames {
		t.Fatalf("%d frames recorded as freed, want all %d", len(f.r.state.FreedFrames), frames)
	}

	objects := make([]Ptr, frames)
	for i := range objects {
		objects[i] = f.r.AllocateMemory(f.ctx, 64)
		if f.page(objects[i]).VAddr != f.page(objects[0]).VAddr || !f.r.NeedsFlush(f.ctx, objects[i], 64) {
			t.Fatalf("object %d at %#x does not share the recycled page, dirty", i, objects[i])
		}
	}

	if f.mappedPages(1) != 1 {
		t.Fatalf("%d live small objects take %d frames, want one", frames, f.mappedPages(1))
	}

	whole := f.r.AllocateMemory(f.ctx, f.pageSize)
	if !f.mapped(whole) || f.mappedPages(1) != 2 {
		t.Fatal("a whole page is not available after the small objects")
	}

	for range frames - 2 {
		f.r.AllocateMemory(f.ctx, f.pageSize)
	}

	mustPanic(t, "out of memory", func() { f.r.AllocateMemory(f.ctx, f.pageSize) })
}

// An allocation of a page and a byte takes two whole pages of its own: the
// slack of its second page is never lent to a small allocation made next.
// Whichever is freed first, the two frames of the large one return together
// and the small one keeps its page.
func TestAPageAndAByteKeepsItsSecondPageFromANeighbor(t *testing.T) {
	for _, order := range []string{"large first", "small first"} {
		t.Run(order, func(t *testing.T) {
			checkPageAndAByteWithANeighbor(newPageFixture(t, 12, keepSpec), order == "small first")
		})
	}
}

// checkPageAndAByteWithANeighbor allocates a page and a byte and then a
// small allocation, and frees them in the given order.
func checkPageAndAByteWithANeighbor(f *pageFixture, smallFirst bool) {
	t := f.t
	t.Helper()

	large := f.r.AllocateMemory(f.ctx, f.pageSize+1)
	small := f.r.AllocateMemory(f.ctx, 8)
	secondPage := large + Ptr(f.pageSize)

	if f.page(small).VAddr == f.page(large).VAddr || f.page(small).VAddr == f.page(secondPage).VAddr {
		t.Fatal("the small allocation took the slack of the large one")
	}

	if b := f.r.context(f.ctx).Buffers[0]; b.Address != large || b.Size != f.pageSize+1 {
		t.Fatalf("the large allocation is recorded as %+v, want its requested size", b)
	}

	frames := []uint64{f.page(large).PAddr, f.page(secondPage).PAddr}
	first, second := large, small
	if smallFirst {
		first, second = small, large
	}

	f.free(first)

	if f.mapped(first) || !f.mapped(second) || (first == large && f.mapped(secondPage)) {
		t.Fatalf("after freeing %#x, %#x is mapped: %v, and %#x: %v",
			first, first, f.mapped(first), second, f.mapped(second))
	}

	f.free(second)

	if f.mapped(large) || f.mapped(secondPage) || f.mapped(small) || len(f.r.state.ObjectPages) != 0 {
		t.Fatal("a page remains after both allocations were freed")
	}

	for _, frame := range frames {
		if !f.r.state.FreedFrames[frame] {
			t.Fatalf("frame %#x of the large allocation was not returned", frame)
		}
	}

	if len(f.r.state.FreedFrames) != 3 {
		t.Fatalf("%d frames returned, want the two of the large and the one of the small allocation",
			len(f.r.state.FreedFrames))
	}
}

// Distribute does not move an allocation whose recorded size is smaller than
// a page, whatever range it is given for it: a whole page from the start of
// the allocation, no bytes, several pages, or an address inside it. That
// holds for an allocation that shares its page and for a small unified
// allocation that has a page to itself. Nothing changes, for the allocation
// or for its neighbors in the page, no mapping change is journaled, and the
// result names what each GPU has of the allocation.
func TestDistributeLeavesASmallAllocationAndItsNeighborsWhereTheyAre(t *testing.T) {
	for _, log2PageSize := range []uint64{12, 21} {
		t.Run(fmt.Sprintf("2^%d-byte pages", log2PageSize), func(t *testing.T) {
			// The page-table reservations turn the mapping journal on.
			f := newPageFixture(t, log2PageSize, func(s *RuntimeSpec) {
				s.CPUPageTableBytes, s.GPUPageTableBytes = 4<<log2PageSize, 4<<log2PageSize
			})
			checkDistributeLeavesSmallAllocations(f)
		})
	}
}

// checkDistributeLeavesSmallAllocations lays out small allocations of two
// contexts in a shared page, beside a host buffer and a small unified
// allocation, and checks that every Distribute of them changes nothing.
//
//nolint:funlen // Keep the ranges, the contexts and the unchanged state together.
func checkDistributeLeavesSmallAllocations(f *pageFixture) {
	t := f.t
	t.Helper()

	sibling := f.r.InitWithExistingPID(f.ctx)
	first := f.r.AllocateMemory(f.ctx, 64)
	second := f.r.AllocateMemory(f.ctx, 100)
	third := f.r.AllocateMemory(sibling, 64)
	host := f.r.AllocateHostBuffer(f.q, 64)
	alone := f.r.AllocateUnifiedMemory(f.ctx, 64)
	unified := f.r.CreateUnifiedGPU(f.ctx, []int{2, 1})

	if first%Ptr(f.pageSize) != 0 || f.page(third).VAddr != f.page(first).VAddr || alone%Ptr(f.pageSize) != 0 {
		t.Fatalf("fixture: objects at %#x, %#x and %#x; want one page that the first starts, and %#x a page",
			first, second, third, alone)
	}

	objects := []Ptr{first, second, third, alone}
	for i, ptr := range objects {
		f.r.storage.Write(f.frame(ptr), bytes.Repeat([]byte{byte(i + 1)}, 64))
	}

	before := map[Ptr]vm.Page{}
	for _, ptr := range []Ptr{first, second, third, host.Address, alone} {
		before[ptr] = f.page(ptr)
	}

	f.r.TakeMappingChanges()
	freed := len(f.r.state.FreedFrames)

	moves := []struct {
		name string
		ctx  Context
		ptr  Ptr
		size uint64
		gpus []int
		want []uint64
	}{
		{"a whole page from the first object", f.ctx, first, f.pageSize, []int{1, 2}, []uint64{64, 0}},
		{"two pages from the second", f.ctx, second, 2 * f.pageSize, []int{2, 1}, []uint64{0, 100}},
		{"no bytes, through the sibling", sibling, third, 0, []int{1}, []uint64{64}},
		{"seven bytes", f.ctx, third, 7, []int{2}, []uint64{0}},
		{"an address inside the second", f.ctx, second + 8, f.pageSize, []int{1}, []uint64{100}},
		{"a host buffer", f.ctx, host.Address, f.pageSize, []int{1, 2}, []uint64{0, 0}},
		{"a unified GPU that has GPU 1", f.ctx, first, f.pageSize, []int{unified, 2}, []uint64{64, 0}},
		{"a small unified allocation with its own page", f.ctx, alone, 64, []int{2, 1}, []uint64{0, 64}},
		{"the whole page of the small unified allocation", sibling, alone, f.pageSize, []int{2, 1}, []uint64{0, 64}},
	}

	for _, m := range moves {
		if got := f.r.Distribute(m.ctx, m.ptr, m.size, m.gpus); !slices.Equal(got, m.want) {
			t.Fatalf("%s: Distribute reports %v bytes on the GPUs, want %v", m.name, got, m.want)
		}
	}

	for ptr, page := range before {
		if got := f.page(ptr); got != page {
			t.Fatalf("Distribute changed the page of %#x: %+v", ptr, got)
		}
	}

	if changes := f.r.TakeMappingChanges(); len(changes) != 0 || len(f.r.state.FreedFrames) != freed {
		t.Fatalf("Distribute journaled %d mapping changes or freed frames", len(changes))
	}

	for i, ptr := range objects {
		if f.r.NeedsFlush(f.ctx, ptr, 64) || f.r.NeedsFlush(sibling, ptr, 64) {
			t.Fatalf("Distribute dirtied the object at %#x", ptr)
		}

		if got := f.r.storage.Read(f.frame(ptr), 64); !bytes.Equal(got, bytes.Repeat([]byte{byte(i + 1)}, 64)) {
			t.Fatalf("the object at %#x lost its data", ptr)
		}
	}

	// Remap stays page granular: the page of the small unified allocation
	// is not within its recorded size.
	mustPanic(t, "recorded size", func() { f.r.Remap(f.ctx, uint64(alone), f.pageSize, 2) })

	// A dirty small allocation is left alone too, dirty, and a clean one
	// beside it stays clean.
	f.r.MarkBuffersDirty(f.ctx)
	clean := f.r.AllocateMemory(f.ctx, 64)

	if got := f.r.Distribute(f.ctx, second, f.pageSize, []int{1, 2}); !slices.Equal(got, []uint64{100, 0}) ||
		!f.r.NeedsFlush(f.ctx, second, 100) || f.r.NeedsFlush(f.ctx, clean, 64) || f.page(second) != before[second] {
		t.Fatalf("Distribute of a dirty small allocation reports %v, or changed it or its clean neighbor", got)
	}

	// An address that no live allocation has is not a small allocation,
	// in a shared page or elsewhere: the range is checked like any other.
	f.free(first)
	mustPanic(t, "shared by small allocations", func() { f.r.Distribute(f.ctx, first, f.pageSize, []int{1, 2}) })
	mustPanic(t, "recorded size", func() {
		f.r.Distribute(f.ctx, Ptr(1000*f.pageSize), f.pageSize, []int{1, 2})
	})
	mustPanic(t, "whole pages", func() { f.r.Distribute(f.ctx, first+8, 8, []int{1, 2}) })
}

// A pointer that no allocation has is not an allocation, wherever it points:
// one at the top of the address space does not wrap around into a live tiny
// allocation at the bottom, so Distribute does not take it for a small
// allocation to leave alone and Remap does not take it for a range to move.
// The recorded size of an allocation contains exactly its bytes.
func TestATopOfAddressSpacePointerIsNotATinyAllocation(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	tiny := f.r.AllocateMemory(f.ctx, 64)
	before := f.page(tiny)
	top := ^uint64(0)

	mustPanic(t, "whole pages", func() { f.r.Distribute(f.ctx, Ptr(top), 64, []int{1, 2}) })
	mustPanic(t, "whole pages", func() { f.r.Distribute(f.ctx, Ptr(top), 1, []int{1}) })
	mustPanic(t, "whole pages", func() { f.r.Remap(f.ctx, top, 1, 2) })
	mustPanic(t, "whole pages", func() { f.r.Distribute(f.ctx, Ptr(top&^(f.pageSize-1)), f.pageSize, []int{1, 2}) })

	if f.page(tiny) != before {
		t.Fatalf("the tiny allocation moved: %+v", f.page(tiny))
	}

	ranges := []struct {
		name  string
		addr  uint64
		size  uint64
		owned bool
	}{
		{"the top of the address space", top, 1, false},
		{"two bytes at the top", top, 2, false},
		{"the whole address space", 0, top, false},
		{"the tiny allocation", uint64(tiny), 64, true},
		{"its last byte", uint64(tiny) + 63, 1, true},
		{"its first byte", uint64(tiny), 1, true},
		{"the byte after it", uint64(tiny) + 64, 1, false},
		{"a byte more than it", uint64(tiny), 65, false},
		{"a byte before it", uint64(tiny) - 1, 1, false},
		{"its bytes shifted by one", uint64(tiny) + 1, 64, false},
	}

	for _, tc := range ranges {
		if owner := f.r.rangeOwner(f.pid(), tc.addr, tc.size); (owner != nil) != tc.owned {
			t.Errorf("%s: owned by %+v, want owned %v", tc.name, owner, tc.owned)
		}
	}
}

// Remap and Distribute move whole pages within the recorded size of one
// allocation. They panic, before they move anything, for a range that is not
// page aligned, not whole pages, or that overflows, for a range that spans
// two allocations, runs past the last one, or reaches into the slack of the
// last page of an allocation, and Remap for a page that small allocations
// share. The slack is no allocation: an address in it is not a small
// allocation that Distribute leaves alone.
//
//nolint:funlen // Keep the refused ranges and the moves that are allowed together.
func TestRemapAndDistributeRefuseRangesThatWouldMoveNeighbors(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	pageSize := f.pageSize

	small := f.r.AllocateMemory(f.ctx, 64)
	neighbor := f.r.AllocateMemory(f.ctx, 64)
	first := f.r.AllocateMemory(f.ctx, pageSize)
	second := f.r.AllocateMemory(f.ctx, pageSize)
	unified := f.r.AllocateUnifiedMemory(f.ctx, pageSize)
	andAByte := f.r.AllocateMemory(f.ctx, pageSize+1)
	slack := andAByte + Ptr(pageSize) + objectAlign

	if second != first+Ptr(pageSize) || f.page(small).VAddr != f.page(neighbor).VAddr {
		t.Fatalf("fixture: pages at %#x and %#x, small objects at %#x and %#x", first, second, small, neighbor)
	}

	before := map[Ptr]vm.Page{}
	for _, ptr := range []Ptr{small, first, second, unified, andAByte, andAByte + Ptr(pageSize)} {
		before[ptr] = f.page(ptr)
	}

	f.r.TakeMappingChanges()

	refused := []struct {
		name, want string
		move       func()
	}{
		{"unaligned address", "whole pages", func() { f.r.Remap(f.ctx, uint64(first)+8, pageSize, 2) }},
		{"partial page", "whole pages", func() { f.r.Distribute(f.ctx, first, pageSize-1, []int{1, 2}) }},
		{"no bytes", "whole pages", func() { f.r.Distribute(f.ctx, first, 0, []int{1, 2}) }},
		{"a page and a half", "whole pages", func() { f.r.Remap(f.ctx, uint64(first), pageSize+pageSize/2, 2) }},
		{"an overflowing range", "whole pages", func() {
			f.r.Distribute(f.ctx, first, ^uint64(0)&^(pageSize-1), []int{1, 2})
		}},
		{"a shared page by remap", "shared by small allocations", func() {
			f.r.Remap(f.ctx, f.page(small).VAddr, pageSize, 2)
		}},
		{"a shared page by remap through the sibling", "shared by small allocations", func() {
			f.r.Remap(f.r.InitWithExistingPID(f.ctx), f.page(small).VAddr, pageSize, 2)
		}},
		{"two allocations", "recorded size", func() { f.r.Distribute(f.ctx, first, 2*pageSize, []int{1, 2}) }},
		{"two allocations with one GPU", "recorded size", func() {
			f.r.Distribute(f.ctx, first, 2*pageSize, []int{1})
		}},
		{"two allocations by remap", "recorded size", func() { f.r.Remap(f.ctx, uint64(first), 2*pageSize, 2) }},
		{"beyond the last allocation", "recorded size", func() {
			f.r.Remap(f.ctx, uint64(unified), 2*pageSize, 2)
		}},
		{"both pages of a page and a byte", "recorded size", func() {
			f.r.Distribute(f.ctx, andAByte, 2*pageSize, []int{2, 1})
		}},
		{"both pages of a page and a byte by remap", "recorded size", func() {
			f.r.Remap(f.ctx, uint64(andAByte), 2*pageSize, 2)
		}},
		{"the second page of a page and a byte", "recorded size", func() {
			f.r.Distribute(f.ctx, andAByte+Ptr(pageSize), pageSize, []int{2, 1})
		}},
		{"an address in the slack", "whole pages", func() { f.r.Distribute(f.ctx, slack, 64, []int{2, 1}) }},
	}

	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			mustPanic(t, tc.want, tc.move)

			for ptr, page := range before {
				if got := f.page(ptr); got != page {
					t.Fatalf("the refused move changed the page of %#x: %+v", ptr, got)
				}
			}

			if changes := f.r.TakeMappingChanges(); len(changes) != 0 {
				t.Fatalf("the refused move journaled %d mapping changes", len(changes))
			}
		})
	}

	// Whole pages within the recorded size of one allocation move, through
	// any context of the address space, and nothing else does: the first page
	// of a page and a byte moves on its own, and its second page stays.
	f.r.Remap(f.r.InitWithExistingPID(f.ctx), uint64(second), pageSize, 2)
	f.r.Distribute(f.ctx, unified, pageSize, []int{1, 2})

	if got := f.r.Distribute(f.ctx, andAByte, pageSize, []int{2, 1}); !slices.Equal(got, []uint64{pageSize, 0}) {
		t.Fatalf("Distribute of the first page of a page and a byte gave the GPUs %v bytes", got)
	}

	if f.page(second).DeviceID != 2 || f.page(andAByte).DeviceID != 2 ||
		f.page(andAByte+Ptr(pageSize)) != before[andAByte+Ptr(pageSize)] ||
		f.page(first) != before[first] || f.page(small) != before[small] {
		t.Fatal("Remap and Distribute moved the wrong pages")
	}

	// The whole allocation, by its address and its recorded size, moves both
	// of its pages, the half-used second one included.
	if got := f.r.Distribute(f.ctx, andAByte, pageSize+1, []int{1, 2}); !slices.Equal(got, []uint64{pageSize, pageSize}) {
		t.Fatalf("Distribute of the whole page and a byte gave the GPUs %v bytes", got)
	}

	if f.page(andAByte).DeviceID != 1 || f.page(andAByte+Ptr(pageSize)).DeviceID != 2 || f.page(small) != before[small] {
		t.Fatal("Distribute of the whole allocation did not move exactly its two pages")
	}
}

// Distribute of a whole allocation, by its address and its recorded size,
// moves every page the allocation has, the last page included when the size
// fills it only in part, and reports the whole pages that each GPU gets. The
// neighbors of the allocation stay where they are, and the mapping journal
// has exactly the pages that moved. Any other range is checked against the
// recorded size, so that a range that runs into the slack of the last page
// or past the allocation panics before anything moves, and with one GPU
// nothing moves at all.
//
//nolint:funlen // Keep the whole move, the refused ranges and the neighbors together.
func TestDistributeOfAWholeAllocationMovesEveryPageItHas(t *testing.T) {
	const mib = 1 << 20

	// The page-table reservations turn the mapping journal on.
	f := newPageFixture(t, 21, func(s *RuntimeSpec) { s.CPUPageTableBytes, s.GPUPageTableBytes = 8*mib, 8*mib })
	pageSize := f.pageSize

	left := f.r.AllocateMemory(f.ctx, 16)
	buffer := f.r.AllocateMemory(f.ctx, 3*mib)
	next := f.r.AllocateMemory(f.ctx, pageSize)
	right := f.r.AllocateMemory(f.ctx, 16)
	pages := []Ptr{buffer, buffer + Ptr(pageSize)}

	if buffer%Ptr(pageSize) != 0 || next != buffer+2*Ptr(pageSize) || f.page(left).VAddr != f.page(right).VAddr {
		t.Fatalf("fixture: buffer at %#x, the next allocation at %#x, small objects at %#x and %#x",
			buffer, next, left, right)
	}

	before := map[Ptr]vm.Page{}
	for _, ptr := range []Ptr{left, pages[0], pages[1], next, right} {
		before[ptr] = f.page(ptr)
	}

	f.r.TakeMappingChanges()

	// A range other than the whole allocation is checked against its
	// recorded size: 4 MiB is more than it has, and its second page is half
	// slack.
	refused := []struct {
		name string
		ptr  Ptr
		size uint64
	}{
		{"four MiB of a 3 MiB allocation", buffer, 4 * mib},
		{"the second page, half of it slack", pages[1], pageSize},
		{"an address no allocation has", Ptr(1000 * pageSize), pageSize},
	}

	for _, tc := range refused {
		mustPanic(t, "recorded size", func() { f.r.Distribute(f.ctx, tc.ptr, tc.size, []int{2, 1}) })
	}

	// With one GPU nothing moves, and the result is the size given.
	if got := f.r.Distribute(f.ctx, buffer, 3*mib, []int{2}); !slices.Equal(got, []uint64{3 * mib}) {
		t.Fatalf("Distribute to one GPU reports %v, want the 3 MiB given", got)
	}

	for ptr, page := range before {
		if got := f.page(ptr); got != page {
			t.Fatalf("a refused or one-GPU Distribute changed the page of %#x: %+v", ptr, got)
		}
	}

	if changes := f.r.TakeMappingChanges(); len(changes) != 0 || f.r.NeedsFlush(f.ctx, buffer, 3*mib) {
		t.Fatalf("a refused or one-GPU Distribute journaled %d mapping changes or dirtied the buffer", len(changes))
	}

	// The whole allocation: its first page goes to GPU 2 and its second,
	// half used, to GPU 1, and the result is a page per GPU.
	if got := f.r.Distribute(f.ctx, buffer, 3*mib, []int{2, 1}); !slices.Equal(got, []uint64{pageSize, pageSize}) {
		t.Fatalf("Distribute over two GPUs reports %v, want a page each", got)
	}

	if f.page(pages[0]).DeviceID != 2 || f.page(pages[1]).DeviceID != 1 {
		t.Fatalf("the pages are on GPUs %d and %d, want 2 and 1", f.page(pages[0]).DeviceID, f.page(pages[1]).DeviceID)
	}

	for _, ptr := range []Ptr{left, next, right} {
		if f.page(ptr) != before[ptr] {
			t.Fatalf("Distribute moved the neighbor at %#x", ptr)
		}
	}

	changes := f.r.TakeMappingChanges()
	if len(changes) != 2 || changes[0].Before != before[pages[0]] || changes[1].Before != before[pages[1]] ||
		changes[0].After != f.page(pages[0]) || changes[1].After != f.page(pages[1]) {
		t.Fatalf("the journal has %+v, want the two pages of the allocation", changes)
	}

	// A page-aligned range within the recorded size still moves on its own:
	// the first page back to GPU 1, the second staying where it is.
	if got := f.r.Distribute(f.ctx, buffer, pageSize, []int{1, 2}); !slices.Equal(got, []uint64{pageSize, 0}) {
		t.Fatalf("Distribute of the first page reports %v, want the page on GPU 1", got)
	}

	if f.page(pages[0]).DeviceID != 1 || f.page(pages[1]).DeviceID != 1 || len(f.r.TakeMappingChanges()) != 1 {
		t.Fatal("the range of one page moved the wrong pages")
	}
}

// The shared pages are part of the state of the runtime: after a restore,
// the objects of a page are where they were, with their dirty regions, and
// allocation continues as it would have.
//
//nolint:funlen // Keep the save, the restore and the continuation together.
func TestSharedPagesSurviveACheckpoint(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)

	a := f.r.AllocateMemory(f.ctx, 64)
	b := f.r.AllocateMemory(f.ctx, 64)
	c := f.r.AllocateMemory(f.ctx, 64)
	host := f.r.AllocateHostBuffer(f.q, 64)
	f.r.MarkBuffersDirty(f.ctx)
	f.free(b)

	var saved, savedTable bytes.Buffer
	if err := f.r.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}

	if err := f.table.SaveCheckpoint(&savedTable); err != nil {
		t.Fatal(err)
	}

	restored := newPageFixture(t, 12, keepSpec)
	if err := restored.table.LoadCheckpoint(&savedTable); err != nil {
		t.Fatal(err)
	}

	if err := restored.r.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}

	for _, g := range []*pageFixture{f, restored} {
		d := g.r.AllocateMemory(g.ctx, 64)
		e := g.r.AllocateHostBuffer(g.q, 64)

		// The dirty region of b is skipped; the next clean offset follows c.
		if d != c+objectAlign || e.Address != host.Address+objectAlign || g.r.NeedsFlush(g.ctx, d, 64) {
			t.Fatalf("after the restore, objects at %#x and %#x, want %#x and %#x",
				d, e.Address, c+objectAlign, host.Address+objectAlign)
		}

		if !g.r.NeedsFlush(g.ctx, a, 64) || g.mappedPages(1) != 1 {
			t.Fatal("the restore lost the dirty objects or the shared page")
		}

		g.free(a)
		g.free(c)
		g.free(d)

		if g.mapped(a) || len(g.r.state.ObjectPages) != 1 {
			t.Fatal("the GPU page did not return when its last object was freed after the restore")
		}
	}
}

// Within a page, the first gap that is clean is taken, and a dirty gap only
// when dirty gaps are allowed.
func TestGapsOfAPage(t *testing.T) {
	p := objectPage{Used: []span{{0, 256}, {1024, 1280}}, Dirty: []span{{256, 512}, {1280, 2048}}}

	if offset, ok := p.gap(256, 4096, false); !ok || offset != 512 {
		t.Fatalf("clean gap of 256 bytes at %d (%v), want 512", offset, ok)
	}

	if offset, ok := p.gap(1024, 4096, false); !ok || offset != 2048 {
		t.Fatalf("clean gap of 1024 bytes at %d (%v), want 2048", offset, ok)
	}

	if offset, ok := p.gap(256, 4096, true); !ok || offset != 256 {
		t.Fatalf("any gap of 256 bytes at %d (%v), want 256", offset, ok)
	}

	if _, ok := p.gap(4096, 4096, true); ok {
		t.Fatal("found a gap of a whole page in a page with objects")
	}

	full := objectPage{Used: []span{{0, 4096}}}
	if _, ok := full.gap(256, 4096, true); ok {
		t.Fatal("found a gap in a full page")
	}

	merged := insertSpan(insertSpan([]span{{0, 256}, {512, 768}}, span{256, 512}), span{1024, 1280})
	if !slices.Equal(merged, []span{{0, 768}, {1024, 1280}}) {
		t.Fatalf("merged spans %v", merged)
	}

	carved := removeSpan([]span{{0, 768}}, span{256, 512})
	if !slices.Equal(carved, []span{{0, 256}, {512, 768}}) {
		t.Fatalf("carved spans %v", carved)
	}
}
