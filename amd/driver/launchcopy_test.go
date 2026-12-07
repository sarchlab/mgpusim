package driver

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// runDry completes the commands of the queue of the fixture, answering the
// requests of the GPUs as the GPUs would.
func (f *fixture) runDry(t *testing.T) {
	t.Helper()

	for round := 0; f.r.Unfinished()[0] != 0; round++ {
		if round > 1000 {
			t.Fatal("the queue did not run dry")
		}

		tickDriver(f.c)
		f.answerFirstRequest()
	}
}

// lastKernarg returns the address of the kernel arguments of the launch
// queued last.
func (f *fixture) lastKernarg() gpuruntime.Ptr {
	pending := f.snapshot().Queues[f.q-1].Pending
	return gpuruntime.Ptr(pending[len(pending)-1].Packets[0].Packet.KernargAddress)
}

// launchIntoAReusedSlot queues a launch of a one-word kernel with the
// argument 1 in a shared page that has room for exactly its arguments and
// its packet, runs it to completion, and queues a second launch with the
// argument 2, whose arguments take the slot of the first, which the kernel of
// the first read. It returns the address of that slot and its frame.
func (f *fixture) launchIntoAReusedSlot(t *testing.T) (gpuruntime.Ptr, uint64) {
	t.Helper()

	code := &insts.KernelCodeObject{
		Data:                 []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 4},
	}

	// A 4 KiB page has 16 slots of 256 bytes; the code has a page of its own.
	for range 14 {
		f.r.AllocateMemory(f.ctx, 8)
	}

	first := uint32(1)
	f.r.EnqueueLaunchKernel(f.q, code, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &first)
	kernarg := f.lastKernarg()
	f.runDry(t)

	second := uint32(2)
	f.r.EnqueueLaunchKernel(f.q, code, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &second)

	if again := f.lastKernarg(); again != kernarg {
		t.Fatalf("the arguments of the second launch are at %#x, want the slot %#x of the first", again, kernarg)
	}

	page, ok := f.p.Find(f.r.QueuePID(f.q), uint64(kernarg))
	if !ok {
		t.Fatalf("no page at %#x", kernarg)
	}

	return kernarg, page.PAddr + uint64(kernarg) - page.VAddr
}

// With magic copies, the runtime's upload of the arguments of a launch into
// the slot that an earlier launch's kernel read flushes the caches and goes
// through the GPU, like a timed copy, so that the kernel reads its own
// arguments and not the lines of the earlier ones that a cache still holds.
// That is what a driver built from the default specification with magic
// copies does, with no further setting, as the GPUs of every timing platform
// have caches. The copies of the user stay magic, dirty memory or not.
func TestDirtyLaunchArgumentsGoThroughTheGPUsDespiteMagicCopies(t *testing.T) {
	f := newConfiguredFixture(t, false, func(s *Spec) { s.UseMagicMemoryCopy = true })
	storage := f.c.Resources.GlobalStorage
	_, frame := f.launchIntoAReusedSlot(t)

	// The first launch's arguments were copied directly, as the slot was new.
	if got := storage.Read(frame, 4); !bytes.Equal(got, []byte{1, 0, 0, 0}) {
		t.Fatalf("the slot holds %x after the first launch, want its arguments", got)
	}

	tickDriver(f.c)

	if len(f.c.State.Executing) == 0 {
		t.Fatal("the upload of the second launch's arguments is not executing")
	}

	want := []string{"Flush>1", "Flush>2", "MemCopyH2D>1"}
	if got := describe(f.c.State.Executing[0].Requests); !slices.Equal(got, want) {
		t.Fatalf("the upload into the reused slot requests %v, want a flush of each GPU and a copy through GPU 1", got)
	}

	if got := storage.Read(frame, 4); !bytes.Equal(got, []byte{1, 0, 0, 0}) {
		t.Fatalf("the upload into the reused slot wrote %x around the GPUs", got)
	}

	// A copy of the user into dirty memory, on another queue, is still magic.
	user := f.r.AllocateMemory(f.ctx, 4096)
	f.r.MarkBuffersDirty(f.ctx)
	other := f.r.CreateCommandQueue(f.ctx)
	host := f.r.AllocateHostBuffer(other, 4)

	if err := f.r.WriteHost(host, uint32(7)); err != nil {
		t.Fatal(err)
	}

	f.r.EnqueueMemCopyH2D(other, user, host.Address, 4)
	tickDriver(f.c)

	page, _ := f.p.Find(f.r.QueuePID(other), uint64(user))
	if got := storage.Read(page.PAddr, 4); !bytes.Equal(got, []byte{7, 0, 0, 0}) || f.r.Unfinished()[other-1] != 0 {
		t.Fatalf("the user's magic copy into dirty memory left %x and %d unfinished commands",
			got, f.r.Unfinished()[other-1])
	}
}

// Where the driver is told that the GPUs have no caches, as the emulation
// platform tells it, the upload of the arguments of a launch into a reused
// slot is a magic copy like any other: direct, in no time.
func TestDirtyLaunchArgumentsStayMagicWithoutGPUCaches(t *testing.T) {
	f := newConfiguredFixture(t, false, func(s *Spec) {
		s.UseMagicMemoryCopy = true
		s.UncachedGPUs = true
	})
	storage := f.c.Resources.GlobalStorage
	_, frame := f.launchIntoAReusedSlot(t)

	tickDriver(f.c)

	if got := storage.Read(frame, 4); !bytes.Equal(got, []byte{2, 0, 0, 0}) {
		t.Fatalf("the slot holds %x after the upload of the second launch's arguments, want them", got)
	}

	for _, e := range f.c.State.Executing {
		if e.Command.Kind == gpuruntime.CopyH2D {
			t.Fatalf("a magic upload is still executing with requests %v", describe(e.Requests))
		}
	}
}
