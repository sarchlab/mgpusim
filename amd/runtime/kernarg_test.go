package runtime

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	goruntime "runtime"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/internal/testelf"
)

// copyArgs are the explicit arguments of the runtime's copy kernel, whose
// code object declares a kernarg segment of 80 bytes: the 24 bytes of the
// explicit arguments and 56 bytes of hidden arguments that the kernel expects
// to be zero.
type copyArgs struct {
	Src, Dst Ptr
	N        int64
}

// stagedKernarg queues a launch and returns the address of its kernel
// arguments and the staged upload into them: the queued copy, and the bytes
// it will write. The commands stay queued.
func (f *pageFixture) stagedKernarg(kernel *insts.KernelCodeObject, args any) (Ptr, Command, []byte) {
	f.t.Helper()

	f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, args)

	pending := f.r.queue(f.q).Pending
	launch := pending[len(pending)-1]
	kernarg := Ptr(launch.Packets[0].Packet.KernargAddress)

	for _, cmd := range pending {
		if cmd.Kind == CopyH2D && cmd.Dst == kernarg {
			return kernarg, cmd, f.r.readBytes(f.ctx, cmd.Src, uint64(cmd.ByteSize))
		}
	}

	f.t.Fatalf("no upload into the kernel arguments at %#x", kernarg)

	return 0, Command{}, nil
}

// The kernel arguments of a launch are the whole declared kernarg segment,
// not only the Go value of the explicit arguments: the hidden arguments after
// them are written as zeros. The arguments take a slot that a freed
// allocation left in a shared page, full of its bytes, and the upload covers
// every byte of the slot that the kernel reads.
func TestKernelArgumentsFillTheDeclaredSegment(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	kernel := &insts.KernelCodeObject{
		Data:                 []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 80},
	}

	// The first launch stages the code, so that the arguments of the second
	// take the first free slot. A freed allocation leaves its bytes in that
	// slot.
	f.stagedKernarg(kernel, &copyArgs{})
	slot := f.r.AllocateMemory(f.ctx, 80)
	f.r.storage.Write(f.frame(slot), bytes.Repeat([]byte{0xee}, 80))
	f.free(slot)

	args := copyArgs{Src: 0x1000, Dst: 0x2000, N: 1024}
	kernarg, upload, staged := f.stagedKernarg(kernel, &args)

	if kernarg != slot {
		t.Fatalf("the arguments are at %#x, want the freed slot at %#x", kernarg, slot)
	}

	if upload.ByteSize != 80 || len(staged) != 80 {
		t.Fatalf("the upload writes %d bytes of a segment of %d, want the declared 80", upload.ByteSize, len(staged))
	}

	var explicit bytes.Buffer
	if err := binary.Write(&explicit, binary.LittleEndian, args); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(staged[:24], explicit.Bytes()) || !bytes.Equal(staged[24:], make([]byte, 56)) {
		t.Fatalf("staged segment %x, want the arguments and 56 zero bytes", staged)
	}

	// Once the upload lands, no byte of the freed allocation remains where the
	// kernel reads its hidden arguments.
	f.r.storage.Write(f.frame(kernarg), staged)

	if got := f.r.storage.Read(f.frame(kernarg), 80); !bytes.Equal(got, staged) {
		t.Fatalf("the segment holds %x after the upload", got)
	}
}

// A code object may require its kernarg segment aligned beyond a slot, 512
// bytes say, and the slots of a shared page with its first slot taken cannot
// give that. The arguments of such a launch get a page of their own, page
// aligned as every allocation was before pages were shared, and the page
// returns when the launch completes; the arguments of an ordinary kernel keep
// their slot. The runtime's own copy kernel, decoded from its ELF, is such an
// ordinary kernel.
func TestKernelArgumentsKeepTheirDeclaredAlignment(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	taken := f.r.AllocateMemory(f.ctx, 8)

	aligned := &insts.KernelCodeObject{
		Data:                 []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 512, KernargSegmentAlign: 512},
	}
	args := [128]uint32{1, 2, 3}
	kernarg, upload, _ := f.stagedKernarg(aligned, &args)

	if kernarg%Ptr(f.pageSize) != 0 || upload.ByteSize != 512 || f.page(kernarg).VAddr == f.page(taken).VAddr {
		t.Fatalf("arguments aligned to 512 at %#x with a %d-byte upload; want a page of their own", kernarg, upload.ByteSize)
	}

	if next := f.r.AllocateMemory(f.ctx, 8); f.page(next).VAddr == f.page(kernarg).VAddr {
		t.Fatalf("the allocation at %#x joined the page of the aligned arguments", next)
	}

	copyKernel := insts.LoadKernelCodeObjectFromBytes(kernelBytes, "copyKernel")
	if copyKernel.KernargSegmentAlign == 0 || copyKernel.KernargSegmentAlign > objectAlign {
		t.Fatalf("the copy kernel declares a kernarg alignment of %d", copyKernel.KernargSegmentAlign)
	}

	ordinary, _, _ := f.stagedKernarg(copyKernel, &copyArgs{})
	if f.page(ordinary).VAddr != f.page(taken).VAddr || ordinary%objectAlign != 0 {
		t.Fatalf("the arguments of the copy kernel at %#x do not share the page at %#x", ordinary, taken)
	}

	for {
		cmd, ok := f.r.TakeCommand(f.q)
		if !ok {
			break
		}

		f.r.CompleteCommand(f.q, cmd, 0)
	}

	if f.mapped(kernarg) {
		t.Fatal("the page of the aligned arguments did not return with the launch")
	}
}

// A linked kernel whose metadata note names its descriptor symbol and a
// different source name, in the second of two metadata records of the note
// section, declares a 512-byte kernarg alignment through the loader, and its
// launch honors it with the first slot of the shared page taken: the
// dispatched kernarg address is page aligned.
func TestALinkedKernelsArgumentsStayAlignedWithTheFirstSlotTaken(t *testing.T) {
	const target = "amdgcn-amd-amdhsa--gfx942"

	f := newPageFixture(t, 12, keepSpec)
	taken := f.r.AllocateMemory(f.ctx, 8)

	other := testelf.Kernel{Symbol: "other", NoteSymbol: "other.kd", KernargAlign: 8}
	k := testelf.Kernel{Symbol: "k", Name: "source_k", NoteSymbol: "k.kd", KernargSize: 512, KernargAlign: 512}
	notes := append(testelf.HSAMetadataNote(target, other), testelf.HSAMetadataNote(target, k)...)
	kernel := insts.LoadKernelCodeObjectFromBytes(testelf.V5CodeObject(k, 0x4c, notes), "k")

	if kernel.KernargSegmentAlign != 512 {
		t.Fatalf("the loader decoded a kernarg alignment of %d, want 512", kernel.KernargSegmentAlign)
	}

	args := [128]uint32{1, 2, 3}
	kernarg, upload, _ := f.stagedKernarg(kernel, &args)

	pending := f.r.queue(f.q).Pending
	dispatched := pending[len(pending)-1].Packets[0].Packet.KernargAddress

	if dispatched != uint64(kernarg) || dispatched%512 != 0 || kernarg%Ptr(f.pageSize) != 0 ||
		upload.ByteSize != 512 || f.page(kernarg).VAddr == f.page(taken).VAddr {
		t.Fatalf("the dispatch reads its arguments at %#x (upload of %d bytes) beside the slot at %#x; want a page",
			dispatched, upload.ByteSize, taken)
	}
}

func TestPreloadUsesEachStagedKernargSegment(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	kernel := &insts.KernelCodeObject{
		Version: insts.CodeObjectV5, Data: make([]byte, 260),
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			KernargSegmentByteSize: 32, KernargPreloadOffset: 4, KernargPreloadLength: 4,
		},
	}
	args := copyArgs{N: 42}
	for _, n := range []int64{42, 93} {
		args.N = n
		f.stagedKernarg(kernel, &args)
	}
	args.N = -1
	launches := 0
	var code uint64
	for _, cmd := range f.r.queue(f.q).Pending {
		if cmd.Kind != LaunchKernel {
			continue
		}
		p := cmd.Packets[0]
		if launches > 0 && code != p.Packet.KernelObject {
			t.Fatal("argument change invalidated code cache")
		}
		code = p.Packet.KernelObject
		want := []int64{42, 93}[launches]
		if p.Preload.Dwords != 4 || binary.LittleEndian.Uint64(p.Preload.Data[:]) != uint64(want) ||
			binary.LittleEndian.Uint64(p.Preload.Data[8:]) != 0 || binary.Size(p.Packet) != 64 {
			t.Fatalf("launch %d: bad preload or AQL size: %+v", launches, p)
		}
		launches++
	}
	if launches != 2 {
		t.Fatalf("got %d launches", launches)
	}
	kernel.KernargPreloadOffset++
	if preloadKernargs(kernel, make([]byte, 64)).Dwords != 0 {
		t.Fatal("preload outside declared segment")
	}
	kernel.KernargPreloadOffset--
	kernel.Data = kernel.Data[:256]
	if preloadKernargs(kernel, make([]byte, 32)).Dwords != 0 {
		t.Fatal("skipped past end of kernel")
	}
	kernel.Data = make([]byte, 1024)
	kernel.Symbol = &elf.Symbol{Size: 256}
	if preloadKernargs(kernel, make([]byte, 32)).Dwords != 0 {
		t.Fatal("used adjacent image bytes past the function symbol")
	}
}

// A code object may declare a kernarg segment larger than the simulated
// memory. The launch then fails as an allocation of the simulation, on the
// GPU or in the host staging, as it did before pages were shared, and not as
// an allocation of the host process: the segment is built only once both
// have room for it.
func TestAKernargSegmentBeyondTheSimulatedMemoryFailsThere(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared uint64
		gpu      uint64
		host     uint64
	}{
		{"on the GPU", 1 << 30, mem.MB, 4 * mem.GB},
		{"in the host staging", 64 * mem.MB, 4 * mem.GB, mem.MB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPageFixture(t, 12, func(s *RuntimeSpec) {
				s.HostMemoryBytes = tc.host
				s.Devices = s.Devices[:1]
				s.Devices[0].DRAMSize = tc.gpu
			})
			kernel := &insts.KernelCodeObject{
				Data:                 []byte{0, 0, 0x81, 0xbf},
				KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: tc.declared},
			}
			args := uint32(7)

			var before, after goruntime.MemStats
			goruntime.ReadMemStats(&before)
			mustPanic(t, "out of memory", func() {
				f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, &args)
			})
			goruntime.ReadMemStats(&after)

			if grown := after.TotalAlloc - before.TotalAlloc; grown >= tc.declared/2 {
				t.Fatalf("the launch allocated %d bytes of the host process for a %d-byte segment the simulation refused",
					grown, tc.declared)
			}
		})
	}
}

// A Go value that is longer than the declared kernarg segment is staged
// whole, and its allocation holds all of it: the next allocation in the page
// starts after the value, not after the declared segment.
func TestKernelArgumentsLongerThanTheDeclaredSegmentStayInTheirAllocation(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	kernel := &insts.KernelCodeObject{
		Data:                 []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 8},
	}

	args := [75]uint32{1, 2, 3}
	kernarg, upload, staged := f.stagedKernarg(kernel, &args)

	var want bytes.Buffer
	if err := binary.Write(&want, binary.LittleEndian, args); err != nil {
		t.Fatal(err)
	}

	if upload.ByteSize != 300 || !bytes.Equal(staged, want.Bytes()) {
		t.Fatalf("the upload writes %d bytes, want the whole 300-byte value", upload.ByteSize)
	}

	next := f.r.AllocateMemory(f.ctx, 8)
	if next < kernarg+Ptr(f.r.roundUpSlot(300)) {
		t.Fatalf("the next allocation at %#x overlaps the arguments at %#x", next, kernarg)
	}
}
