package runtime

import (
	"fmt"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// launchArgs are the arguments of the kernel of the pressure tests: the
// number of the launch, which the tests read back from the staged arguments.
type launchArgs struct {
	Launch uint32
	Pad    [7]uint32
}

func pressureKernel() *insts.KernelCodeObject {
	return &insts.KernelCodeObject{
		Data:                 []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 32},
	}
}

// completeLaunch takes the commands of one launch off a queue in order, as the
// driver does, checks the staged arguments against the number of the launch,
// and completes them. It returns the address of the kernel arguments and of
// the packet of the launch.
func (f *pageFixture) completeLaunch(q CommandQueue, want uint32) (kernarg, packet Ptr) {
	f.t.Helper()

	for {
		cmd, ok := f.r.TakeCommand(q)
		if !ok {
			f.t.Fatalf("launch %d: the queue ran dry before the dispatch", want)
		}

		switch {
		case cmd.Kind == CopyH2D && cmd.ByteSize == 32:
			var args launchArgs
			if err := f.r.ReadHost(HostBuffer{f.ctx, cmd.Src, cmd.ByteSize}, &args); err != nil || args.Launch != want {
				f.t.Fatalf("launch %d: staged arguments %+v, error %v", want, args, err)
			}

			kernarg = cmd.Dst
		case cmd.Kind == CopyH2D && cmd.ByteSize == 64:
			packet = cmd.Dst
		case cmd.Kind == LaunchKernel:
			if cmd.PacketAddresses[0] != packet || Ptr(cmd.Packets[0].Packet.KernargAddress) != kernarg {
				f.t.Fatalf("launch %d dispatches packet %#x with arguments %#x, staged at %#x and %#x",
					want, cmd.PacketAddresses[0], cmd.Packets[0].Packet.KernargAddress, packet, kernarg)
			}

			f.r.MarkBuffersDirty(f.ctx)
			f.r.CompleteCommand(q, cmd, 0)

			return kernarg, packet
		}

		f.r.CompleteCommand(q, cmd, 0)
	}
}

// enqueueLaunches queues launches numbered from base on a queue.
func (f *pageFixture) enqueueLaunches(q CommandQueue, base, count uint32) {
	kernel := pressureKernel()
	for i := uint32(0); i < count; i++ {
		args := launchArgs{Launch: base + i}
		f.r.EnqueueLaunchKernel(q, kernel, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &args)
	}
}

// mustBeReleased checks that the kernel arguments and the packet of a
// completed launch are gone and that only the code of the kernel remains.
func (f *pageFixture) mustBeReleased(kernarg, packet Ptr, codes int) {
	f.t.Helper()

	buffers := f.r.context(f.ctx).Buffers
	if len(buffers) != codes {
		f.t.Fatalf("%d allocations remain after the launch, want the %d code objects: %+v", len(buffers), codes, buffers)
	}

	for _, b := range buffers {
		if b.Address == kernarg || b.Address == packet {
			f.t.Fatalf("the metadata at %#x was not released with the launch", b.Address)
		}
	}
}

// A long sequence of launches on an MI300X-sized page, each completed before
// the next is queued, releases the kernel arguments and the packet of every
// launch and keeps the code: the GPU holds the page of the code the whole
// time and the shared page of the arguments and the packet only while a
// launch is queued, and the host staging page is gone whenever nothing is
// queued.
func TestLongSequentialLaunchesReleaseTheirMetadata(t *testing.T) {
	f := newPageFixture(t, 21, keepSpec)
	kernel := pressureKernel()

	const launches = 2000

	var code Ptr
	for i := uint32(0); i < launches; i++ {
		args := launchArgs{Launch: i}
		f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &args)

		if f.mappedPages(1) != 2 || f.mappedPages(0) != 1 {
			t.Fatalf("launch %d queued: %d GPU pages and %d host pages, want the code and the shared page, and one",
				i, f.mappedPages(1), f.mappedPages(0))
		}

		kernarg, packet := f.completeLaunch(f.q, i)
		f.mustBeReleased(kernarg, packet, 1)

		if f.mappedPages(1) != 1 || f.mappedPages(0) != 0 {
			t.Fatalf("launch %d done: %d GPU pages and %d host pages, want the code page and none",
				i, f.mappedPages(1), f.mappedPages(0))
		}

		if i == 0 {
			code = f.r.context(f.ctx).Buffers[0].Address
		} else if f.r.context(f.ctx).Buffers[0].Address != code || len(f.r.state.Codes) != 1 {
			t.Fatalf("launch %d did not reuse the cached code at %#x", i, code)
		}
	}
}

// Thousands of launches queued at once, before any completes, pack their
// kernel arguments, packets and staging into a few pages. Every launch keeps
// its own arguments until it completes, and after the drain only the code
// remains.
func TestQueuedLaunchesPackTheirMetadata(t *testing.T) {
	f := newPageFixture(t, 21, keepSpec)
	kernel := pressureKernel()

	const launches = 3000

	for i := uint32(0); i < launches; i++ {
		args := launchArgs{Launch: i}
		f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &args)
	}

	// 3000 kernargs and 3000 packets of 256 bytes each fit in a page of
	// 2 MiB beside the page of the code; so does the host staging of all.
	if gpu, host := f.mappedPages(1), f.mappedPages(0); gpu != 2 || host != 1 {
		t.Fatalf("%d launches queued take %d GPU pages and %d host pages, want the code and the shared page, and one",
			launches, gpu, host)
	}

	if unfinished := f.r.Unfinished()[0]; unfinished != 3*launches+1 {
		t.Fatalf("%d unfinished commands, want the code upload and three commands per launch", unfinished)
	}

	live := map[Ptr]bool{}
	for _, b := range f.r.context(f.ctx).Buffers {
		if live[b.Address] {
			t.Fatalf("two allocations at %#x", b.Address)
		}

		live[b.Address] = true
	}

	for i := uint32(0); i < launches; i++ {
		kernarg, packet := f.completeLaunch(f.q, i)
		if !live[kernarg] || !live[packet] {
			t.Fatalf("launch %d used metadata at %#x and %#x that was not allocated", i, kernarg, packet)
		}
	}

	f.mustBeReleased(0, 0, 1)

	if gpu, host := f.mappedPages(1), f.mappedPages(0); gpu != 1 || host != 0 {
		t.Fatalf("after the drain %d GPU pages and %d host pages remain, want the code page only", gpu, host)
	}
}

// Two queues of one address space launch at the same time, and their
// arguments and packets share pages. Draining one queue releases only its own
// metadata: the other queue still dispatches the arguments that were staged
// for it. A second round, drained alternately, reuses the released space
// without mixing the queues up, and only the code of each queue remains.
func TestLaunchesOfTwoQueuesKeepTheirMetadataUntilEachCompletes(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	other := f.r.CreateCommandQueue(f.ctx)

	const launches = 40

	f.enqueueLaunches(f.q, 0, launches)
	f.enqueueLaunches(other, 1000, launches)

	for i := uint32(0); i < launches; i++ {
		f.completeLaunch(f.q, i)
	}

	// The second queue has not started: its arguments and packets, their
	// staging, its code staging and the code of both queues are live.
	if got, want := len(f.r.context(f.ctx).Buffers), 4*launches+3; got != want {
		t.Fatalf("%d allocations remain after the first queue drained, want %d", got, want)
	}

	for i := uint32(0); i < launches; i++ {
		f.completeLaunch(other, 1000+i)
	}

	f.mustBeReleased(0, 0, 2)

	f.enqueueLaunches(f.q, 5000, launches)
	f.enqueueLaunches(other, 7000, launches)

	for i := uint32(0); i < launches; i++ {
		f.completeLaunch(f.q, 5000+i)
		f.completeLaunch(other, 7000+i)
	}

	f.mustBeReleased(0, 0, 2)

	// Only the pages that hold the code of the two queues remain.
	codePages := map[uint64]bool{}
	for _, b := range f.r.context(f.ctx).Buffers {
		codePages[f.page(b.Address).VAddr] = true
	}

	if f.mappedPages(1) != len(codePages) || f.mappedPages(0) != 0 {
		t.Fatalf("%d GPU pages and %d host pages remain, want the %d pages of the code and none",
			f.mappedPages(1), f.mappedPages(0), len(codePages))
	}
}

// A launch on a unified GPU stages its arguments and packet on every member
// and releases them from every member when it completes.
func TestAUnifiedLaunchReleasesTheMetadataOfEveryMember(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	unified := f.r.CreateUnifiedGPU(f.ctx, []int{1, 2})
	f.r.SelectGPU(f.ctx, unified)
	q := f.r.CreateCommandQueue(f.ctx)

	args := launchArgs{Launch: 1}
	f.r.EnqueueLaunchKernel(q, pressureKernel(), [3]uint32{128, 1, 1}, [3]uint16{64, 1, 1}, &args)

	var launch Command
	for {
		cmd, ok := f.r.TakeCommand(q)
		if !ok {
			t.Fatal("the queue ran dry before the dispatch")
		}

		f.r.CompleteCommand(q, cmd, 0)

		if cmd.Kind == LaunchKernel {
			launch = cmd
			break
		}
	}

	if len(launch.Owned) != 4 || len(launch.GPUs) != 2 {
		t.Fatalf("the launch on two GPUs owns %v and dispatches to %v", launch.Owned, launch.GPUs)
	}

	for _, b := range f.r.context(f.ctx).Buffers {
		for _, owned := range launch.Owned {
			if b.Address == owned {
				t.Fatalf("the metadata at %#x of GPU %d remains", owned, f.page(owned).DeviceID)
			}
		}
	}

	if len(f.r.context(f.ctx).Buffers) != 2 {
		t.Fatalf("%d allocations remain, want the code of both GPUs", len(f.r.context(f.ctx).Buffers))
	}

	owners := map[uint64]bool{}
	for _, b := range f.r.context(f.ctx).Buffers {
		owners[f.page(b.Address).DeviceID] = true
	}

	if !owners[1] || !owners[2] {
		t.Fatalf("the code is on GPUs %v, want both", owners)
	}
}

// The staged arguments of a launch are what the host passed, at every
// position of a shared page.
func TestStagedArgumentsAreExactAtEveryOffsetOfAPage(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	kernel := pressureKernel()

	perPage := f.pageSize / objectAlign
	for i := uint32(0); i < uint32(3*perPage); i++ {
		args := launchArgs{Launch: i, Pad: [7]uint32{i + 1, i + 2, i + 3}}
		f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &args)
	}

	for i := uint32(0); i < uint32(3*perPage); i++ {
		for {
			cmd, _ := f.r.TakeCommand(f.q)
			if cmd.Kind == CopyH2D && cmd.ByteSize == 32 {
				var args launchArgs
				if err := f.r.ReadHost(HostBuffer{f.ctx, cmd.Src, 32}, &args); err != nil {
					t.Fatal(err)
				}

				if want := (launchArgs{Launch: i, Pad: [7]uint32{i + 1, i + 2, i + 3}}); args != want {
					t.Fatalf("launch %d staged %+v, want %+v", i, args, want)
				}
			}

			f.r.CompleteCommand(f.q, cmd, 0)

			if cmd.Kind == LaunchKernel {
				break
			}
		}
	}

	if got := fmt.Sprint(f.mappedPages(0), f.mappedPages(1)); got != "0 1" {
		t.Fatalf("host and GPU pages after the drain: %s, want none and the code page", got)
	}
}
