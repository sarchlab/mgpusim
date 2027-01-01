package runtime

import (
	"debug/elf"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

// With CodeAtImageOffset a kernel starts as far into its page as its image
// puts it, in pages of its own, and its first upload is still tracked by its
// allocation: the launch does not take the code for written memory.
func TestCodeStartsAtItsImageOffset(t *testing.T) {
	f := newRuntimeFixture(t)
	f.r.config.CodeAtImageOffset = true
	page := f.r.pageSize()
	const imageAddress = 0x1b2040
	kernel := &insts.KernelCodeObject{Data: make([]byte, 3*4096),
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{},
		Symbol:               &elf.Symbol{Name: "k", Value: imageAddress, Size: 3 * 4096}}

	id := f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, nil)
	pending := f.r.queue(f.q).Pending
	code := pending[len(pending)-1].Packets[0].Packet.KernelObject
	if code%page != imageAddress%page {
		t.Fatalf("code at %#x is %#x into its page, want %#x", code, code%page, imageAddress%page)
	}

	var upload Command
	for _, c := range pending {
		if c.Kind == CopyH2D && uint64(c.Dst) == code {
			upload = c
		}
	}
	allocation := Ptr(code - code%page)
	ctx := f.r.context(f.ctx)
	if upload.ID == 0 || ctx.PendingMetadata[allocation] != upload.ID {
		t.Fatalf("the code upload %d is not the first upload of the allocation at %#x: %v",
			upload.ID, allocation, ctx.PendingMetadata)
	}
	f.r.MarkBuffersDirty(f.ctx)
	if f.r.NeedsFlush(f.ctx, Ptr(code), uint64(len(kernel.Data))) {
		t.Fatal("code that waits for its first upload was taken for written memory")
	}

	// The same kernel again names the same code, and nothing is uploaded twice.
	again := f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, nil)
	pending = f.r.queue(f.q).Pending
	if got := pending[len(pending)-1].Packets[0].Packet.KernelObject; got != code || again == id {
		t.Fatalf("the second launch names %#x, want %#x", got, code)
	}

	// Without the option the code starts its page, as does a code object
	// that is not a symbol of an image.
	f.r.config.CodeAtImageOffset = false
	other := &insts.KernelCodeObject{Data: make([]byte, 64),
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{},
		Symbol:               &elf.Symbol{Name: "o", Value: imageAddress, Size: 64}}
	f.r.EnqueueLaunchKernel(f.q, other, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, nil)
	pending = f.r.queue(f.q).Pending
	if got := pending[len(pending)-1].Packets[0].Packet.KernelObject; got%page != 0 {
		t.Fatalf("code at %#x does not start its page", got)
	}
}

func TestLinkedImagePlacement(t *testing.T) {
	const entry, prefix = 0x2400, 0x1280
	co := &insts.KernelCodeObject{
		Data:               make([]byte, prefix+64),
		LinkedReadOnlyData: true,
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			KernelCodeEntryByteOffset: prefix, ImageEnd: 0x3000,
		},
		Symbol: &elf.Symbol{Name: "k", Value: entry, Size: 64},
	}
	for _, tc := range []struct {
		placeAtBase bool
		want        uint64
	}{
		{false, entry},
		{true, entry - prefix},
	} {
		f := newPageFixture(t, 12, func(s *RuntimeSpec) {
			s.CodeAtImageOffset, s.PlaceLinkedImageAtBase = true, tc.placeAtBase
		})
		f.r.EnqueueLaunchKernel(f.q, co, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, nil)
		pending := f.r.queue(f.q).Pending
		cmd := pending[len(pending)-1]
		meta := cmd.Code.Meta
		code := cmd.Packets[0].Packet.KernelObject
		if meta.ImageOffset != tc.want || meta.ImageEnd != co.ImageEnd || meta.KernelCodeEntryByteOffset != prefix ||
			code%f.r.pageSize() != tc.want%f.r.pageSize() {
			t.Fatalf("placeAtBase=%t: image %#x..%#x, entry +%#x, object %#x, want base %#x",
				tc.placeAtBase, meta.ImageOffset, meta.ImageEnd, meta.KernelCodeEntryByteOffset, code, tc.want)
		}
	}
}

func TestLinkedImagePlacementRejectsUnderflow(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) {
		s.CodeAtImageOffset, s.PlaceLinkedImageAtBase = true, true
	})
	co := &insts.KernelCodeObject{
		Data:                 make([]byte, 512),
		LinkedReadOnlyData:   true,
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernelCodeEntryByteOffset: 256, ImageEnd: 0x3000},
		Symbol:               &elf.Symbol{Name: "k", Value: 128, Size: 64},
	}
	mustPanic(t, "linked kernel entry offset", func() {
		f.r.EnqueueLaunchKernel(f.q, co, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, nil)
	})
}

func TestImageGeometryBelongsToTheDispatch(t *testing.T) {
	f := newRuntimeFixture(t)
	f.r.config.CodeAtImageOffset = true
	const offset = 0x1040
	co := &insts.KernelCodeObject{
		Data:                 make([]byte, 64),
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{ImageEnd: 0x3000, ImageOffset: 0x2040},
		Symbol:               &elf.Symbol{Name: "k", Value: offset, Size: 64},
	}
	grid, group := [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}
	last := func() Command {
		pending := f.r.queue(f.q).Pending
		return pending[len(pending)-1]
	}
	f.r.EnqueueLaunchKernel(f.q, co, grid, group, nil)
	first := last()
	co.ImageEnd = 0x4000
	f.r.EnqueueLaunchKernel(f.q, co, grid, group, nil)
	second := last()
	if first.Code.Meta.ImageEnd != 0x3000 || second.Code.Meta.ImageEnd != 0x4000 ||
		first.Code.Meta.ImageOffset != offset || second.Code.Meta.ImageOffset != offset {
		t.Fatal("dispatch lost its image geometry")
	}
	if first.Packets[0].Packet.KernelObject != second.Packets[0].Packet.KernelObject || len(f.r.state.Codes) != 1 {
		t.Fatal("changing the image extent caused a second upload")
	}
	f.r.EnqueueLaunchKernelWithSharedImage(f.q, co, grid, group, nil, kernels.FenceScopeAgent, kernels.FenceScopeAgent)
	shared := last()
	f.r.config.CodeAtImageOffset = false
	f.r.EnqueueLaunchKernel(f.q, co, grid, group, nil)
	for _, cmd := range []Command{shared, last()} {
		if cmd.Code.Meta.ImageEnd != 0 || cmd.Code.Meta.ImageOffset != 0 {
			t.Fatalf("dispatch %d inherited image geometry without offset placement", cmd.ID)
		}
	}
}
