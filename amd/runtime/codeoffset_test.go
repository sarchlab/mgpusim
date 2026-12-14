package runtime

import (
	"debug/elf"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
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
