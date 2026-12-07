package runtime

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// tinyObjects are the objects of the 128-byte-page scenario of the standalone
// probe /private/tmp/mgpusim-object-allocator-page128.go: 64-byte host
// buffers and 64-byte device allocations, numbered, with a payload each.
type tinyObjects struct {
	f    *pageFixture
	host []HostBuffer
	gpu  []Ptr
}

func (o *tinyObjects) payload(i int) [8]uint64 {
	var d [8]uint64
	d[7] = uint64(i + 123)

	return d
}

func (o *tinyObjects) allocate(i int) {
	o.f.t.Helper()

	o.host[i] = o.f.r.AllocateHostBuffer(o.f.q, 64)
	o.gpu[i] = o.f.r.AllocateMemory(o.f.ctx, 64)

	d := o.payload(i)
	if err := o.f.r.WriteHost(o.host[i], &d); err != nil {
		o.f.t.Fatal(err)
	}
}

func (o *tinyObjects) free(i int) {
	o.f.free(o.gpu[i])
	o.f.free(o.host[i].Address)
}

// frames counts the distinct frames mapped at the addresses of the objects.
func (o *tinyObjects) frames() int {
	seen := map[uint64]bool{}
	for i := range o.host {
		for _, ptr := range []Ptr{o.host[i].Address, o.gpu[i]} {
			if page, ok := o.f.table.Find(o.f.pid(), uint64(ptr)); ok {
				seen[page.PAddr] = true
			}
		}
	}

	return len(seen)
}

func (o *tinyObjects) mustHoldPayloads() {
	o.f.t.Helper()

	for i := range o.host {
		var d [8]uint64
		if err := o.f.r.ReadHost(o.host[i], &d); err != nil || d != o.payload(i) {
			o.f.t.Fatalf("host buffer %d holds %v, error %v", i, d, err)
		}
	}
}

// With pages of 128 bytes, smaller than a slot, every allocation has a page
// of its own, as every allocation had before pages were shared: four 64-byte
// host buffers and four 64-byte device allocations take a frame each, keep
// their payloads while alternate ones are freed and allocated again, and
// return every frame.
func TestPagesSmallerThanASlotAreNotShared(t *testing.T) {
	const n = 4

	f := newPageFixture(t, 7, func(s *RuntimeSpec) {
		s.HostMemoryBytes = mem.MB
		s.Devices = s.Devices[:1]
		s.Devices[0].DRAMSize = mem.MB
	})
	o := &tinyObjects{f: f, host: make([]HostBuffer, n), gpu: make([]Ptr, n)}

	for i := range n {
		o.allocate(i)
	}

	if o.frames() != 2*n || len(f.r.state.ObjectPages) != 0 {
		t.Fatalf("%d live 64-byte objects map %d frames and %d shared pages, want a frame each and no shared page",
			2*n, o.frames(), len(f.r.state.ObjectPages))
	}

	for i := 0; i < n; i += 2 {
		o.free(i)
		o.allocate(i)
	}

	o.mustHoldPayloads()

	for i := range n {
		o.free(i)
	}

	if o.frames() != 0 {
		t.Fatalf("%d frames remain mapped at the addresses of freed objects", o.frames())
	}
}

// The allocations that share a page are a cache line apart at least: with
// lines of 512 or 1024 bytes the slots grow to match, so that no line holds
// bytes of two allocations, and the stock platforms, whose lines are 64 and
// 128 bytes, keep slots of 256 bytes. A line of a page or more leaves no room
// for two slots, and every allocation has whole pages; a line that is not a
// power of two is refused.
func TestSlotsAreAtLeastACacheLine(t *testing.T) {
	for _, tc := range []struct{ line, slot uint64 }{{0, 256}, {64, 256}, {128, 256}, {512, 512}, {1024, 1024}} {
		t.Run(fmt.Sprintf("%d-byte lines", tc.line), func(t *testing.T) {
			f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.CacheLineBytes = tc.line })

			a := f.r.AllocateMemory(f.ctx, 8)
			b := f.r.AllocateMemory(f.ctx, 8)
			c := f.r.AllocateHostBuffer(f.q, 8)
			d := f.r.AllocateHostBuffer(f.q, 8)

			if b != a+Ptr(tc.slot) || d.Address != c.Address+Ptr(tc.slot) || f.page(a).VAddr != f.page(b).VAddr {
				t.Fatalf("objects at %#x and %#x, host buffers at %#x and %#x; want them %d bytes apart in one page",
					a, b, c.Address, d.Address, tc.slot)
			}
		})
	}

	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.CacheLineBytes = 4096 })
	a := f.r.AllocateMemory(f.ctx, 8)
	b := f.r.AllocateMemory(f.ctx, 8)

	if f.page(a).VAddr == f.page(b).VAddr || a%Ptr(f.pageSize) != 0 || len(f.r.state.ObjectPages) != 0 {
		t.Fatalf("with lines of a page, objects at %#x and %#x share a page", a, b)
	}

	mustPanic(t, "power of two", func() { newPageFixture(t, 12, func(s *RuntimeSpec) { s.CacheLineBytes = 100 }) })
}

// A device whose frames do not start a cache line, because a custom host
// memory size puts its physical base 256 bytes into a 512-byte line, keeps
// whole pages for every allocation, and so does a unified GPU over it: slots
// of its pages would start lines of the page but not of the frame, and two
// objects would share a physical line. The host, whose base is 0, still packs.
func TestADeviceWhoseFramesStraddleLinesKeepsWholePages(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) {
		s.HostMemoryBytes = mem.MB + 256
		s.CacheLineBytes = 512
		s.Devices = s.Devices[:1]
		s.Devices[0].DRAMSize = mem.MB
	})

	x := f.r.AllocateMemory(f.ctx, 512)
	y := f.r.AllocateMemory(f.ctx, 512)

	if x%Ptr(f.pageSize) != 0 || f.page(x).VAddr == f.page(y).VAddr {
		t.Fatalf("objects at %#x and %#x share a page of a device whose frames straddle cache lines", x, y)
	}

	if lastOfX, firstOfY := (f.frame(x)+511)/512, f.frame(y)/512; lastOfX == firstOfY {
		t.Fatalf("objects at physical %#x and %#x share a cache line", f.frame(x), f.frame(y))
	}

	unified := f.r.CreateUnifiedGPU(f.ctx, []int{1})
	f.r.SelectGPU(f.ctx, unified)

	if z := f.r.AllocateMemory(f.ctx, 512); z%Ptr(f.pageSize) != 0 || len(f.r.state.ObjectPages) != 0 {
		t.Fatalf("an object at %#x of a unified GPU over that device shares a page", z)
	}

	a := f.r.AllocateHostBuffer(f.q, 8)
	b := f.r.AllocateHostBuffer(f.q, 8)

	if b.Address != a.Address+512 || f.frame(b.Address)%512 != 0 {
		t.Fatalf("host buffers at %#x and %#x, want them a line apart in one page", a.Address, b.Address)
	}
}

// The code of a kernel has a page of its own, however small it is and however
// full the page that small allocations share, as it had before pages were
// shared: the emulator reads eight bytes at every instruction, the final
// s_endpgm included, and the timing fetch of a V2 or V3 kernel reads up to
// 256 bytes past the code, so code in the last slot of a shared page would be
// read past the page. In its own page a small image starts the page, no small
// allocation joins it, and both reads fall in the slack of the page.
func TestKernelCodeHasItsOwnPage(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)

	// Fill the shared page but for its last slot, where the code would land.
	for range f.pageSize/objectAlign - 1 {
		f.r.AllocateMemory(f.ctx, 8)
	}

	image := bytes.Repeat([]byte{0, 0, 0x80, 0xbf}, int(objectAlign)/4-1) // s_nop
	image = append(image, 0, 0, 0x81, 0xbf)                               // s_endpgm
	kernel := &insts.KernelCodeObject{Data: image, KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{}}
	f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, nil)

	pending := f.r.queue(f.q).Pending
	code := Ptr(pending[len(pending)-1].Packets[0].Packet.KernelObject)
	next := f.r.AllocateMemory(f.ctx, 8)

	if _, shared := f.r.objectPageAt(f.pid(), uint64(code)); shared || code%Ptr(f.pageSize) != 0 ||
		f.page(next).VAddr == f.page(code).VAddr {
		t.Fatalf("the code at %#x shares a page, or the allocation at %#x joined it", code, next)
	}

	// The upload lands; the emulator fetches the final instruction.
	f.r.storage.Write(f.frame(code), image)
	accessor := emu.NewStorageAccessor(f.r.storage, f.table, 12, nil)
	last := uint64(code) + uint64(len(image)) - 4

	if got := accessor.Read(f.pid(), last, 8); !bytes.Equal(got, []byte{0, 0, 0x81, 0xbf, 0, 0, 0, 0}) {
		t.Fatalf("the fetch of the final instruction read %x", got)
	}

	if !f.mapped(code + Ptr(len(image)) + 255) {
		t.Fatal("the lines that the timing fetch reads past a V2 or V3 kernel are not mapped")
	}
}
