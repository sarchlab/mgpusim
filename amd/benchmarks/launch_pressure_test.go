package benchmarks_test

import (
	"encoding/json"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/rodinia/gaussian"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/rodinia/pathfinder"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// The MI300X platform maps and migrates memory in pages of 2 MiB and gives
// each device 4 GiB. The benchmarks here queue hundreds or thousands of
// launches before the first completes; each launch stages its kernel
// arguments and its packet on the GPU and on the host. A page per staged
// block, as the runtime used to take, would need more memory than the GPU
// has: 6 GiB for Gaussian 768 and 39 GiB for the tall Pathfinder wall.
const (
	hugeLog2PageSize = 21
	hugePageSize     = uint64(1) << hugeLog2PageSize
)

// hugePageRuntime builds a runtime alone, with the pages and the devices of
// MI300X and no GPU behind it. A test queues the work of a benchmark and takes
// it off the queue as the driver would, without running kernels.
func hugePageRuntime(t *testing.T, gpus int) (*gpuruntime.Runtime, *vm.PageTable) {
	t.Helper()

	s := sim.MakeBuilder().Build()
	storage := mem.MakeStorageBuilder().WithSimulation(s).
		WithCapacity(uint64(4*gpus+4) * mem.GB).Build("GlobalStorage")
	spec := gpuruntime.DefaultRuntimeSpec()
	spec.Log2PageSize = hugeLog2PageSize
	for range gpus {
		spec.Devices = append(spec.Devices, gpuruntime.DeviceProperties{CUCount: 240, DRAMSize: 4 * mem.GB})
	}
	table := vm.NewPageTable(hugeLog2PageSize)

	return gpuruntime.NewRuntime(s, "Runtime", spec, table, storage), table
}

// mappedPages counts the pages of a device that the address space of a queue
// has mapped, up to the highest address of its allocations.
func mappedPages(
	t *testing.T, rt *gpuruntime.Runtime, table *vm.PageTable, q gpuruntime.CommandQueue, device uint64,
) int {
	t.Helper()

	var state struct {
		Contexts []struct {
			Buffers []struct {
				Address uint64 `json:"Address"`
				Size    uint64 `json:"Size"`
			} `json:"Buffers"`
		} `json:"Contexts"`
		ObjectPages []struct {
			VAddr uint64 `json:"VAddr"`
		} `json:"ObjectPages"`
	}
	if err := json.Unmarshal(savedState(t, rt)["State"], &state); err != nil {
		t.Fatal(err)
	}

	limit := hugePageSize
	for _, c := range state.Contexts {
		for _, b := range c.Buffers {
			limit = max(limit, b.Address+b.Size)
		}
	}

	for _, p := range state.ObjectPages {
		limit = max(limit, p.VAddr+hugePageSize)
	}

	pid := rt.QueuePID(q)
	n := 0
	for va := hugePageSize; va < limit; va += hugePageSize {
		if page, ok := table.Find(pid, va); ok && page.DeviceID == device {
			n++
		}
	}

	return n
}

// drain takes every queued command, as the driver does when it runs them, and
// returns the number of launches among them.
func drain(rt *gpuruntime.Runtime, q gpuruntime.CommandQueue) int {
	launches := 0

	for {
		cmd, ok := rt.TakeCommand(q)
		if !ok {
			return launches
		}

		if cmd.Kind == gpuruntime.LaunchKernel {
			launches++
			rt.MarkBuffersDirty(rt.QueueContext(q))
		}

		rt.CompleteCommand(q, cmd, 0)
	}
}

func mustMapPages(t *testing.T, what string, gpu, host, wantGPU, wantHost int) {
	t.Helper()

	if gpu != wantGPU || host != wantHost {
		t.Fatalf("%s: %d GPU pages and %d host pages of 2 MiB are mapped, want %d and %d",
			what, gpu, host, wantGPU, wantHost)
	}
}

// Gaussian elimination of a 768x768 system queues 1534 launches in one Step.
// Its three buffers take four pages and a shared one; the arguments and
// packets of all the launches fit in that shared page, the code of its two
// kernels has a page each, and the staging of the launches fits in one host
// page beside the staging of the buffers: seven GPU pages and five host pages.
func TestGaussian768QueuesItsLaunchesInAFewPages(t *testing.T) {
	rt, table := hugePageRuntime(t, 1)
	b := gaussian.NewBenchmark(rt)
	b.N = 768
	b.Arch = arch.CDNA3
	b.SelectGPU([]int{1})
	b.SetVerification(false)

	if err := b.Step(); err != nil {
		t.Fatal(err)
	}

	const launches = 2 * 767

	// Three uploads, the code of fan1 and fan2, and the arguments, the packet
	// and the dispatch of every launch.
	if got := rt.Unfinished()[0]; got != 3+2+3*launches {
		t.Fatalf("%d commands queued, want %d", got, 3+2+3*launches)
	}

	mustMapPages(t, "with every launch queued",
		mappedPages(t, rt, table, b.Queue, 1), mappedPages(t, rt, table, b.Queue, 0), 7, 5)

	if got := drain(rt, b.Queue); got != launches {
		t.Fatalf("%d launches drained, want %d", got, launches)
	}

	// The buffers, the code and the staging of the three uploads, which the
	// next Step releases, remain.
	mustMapPages(t, "after the drain",
		mappedPages(t, rt, table, b.Queue, 1), mappedPages(t, rt, table, b.Queue, 0), 7, 5)
}

// A Pathfinder wall of 10000 rows and 1000 columns, swept one row per launch,
// queues 9999 launches in one Step. The wall takes 20 pages on the GPU and 20
// on the host; the two row buffers and the arguments and packets of all the
// launches take three more on each side, and the code one more on the GPU.
func TestTallPathfinderQueuesItsLaunchesInAFewPages(t *testing.T) {
	rt, table := hugePageRuntime(t, 1)
	b := pathfinder.NewBenchmark(rt)
	b.Rows, b.Cols, b.PyramidHeight = 10000, 1000, 1
	b.Arch = arch.CDNA3
	b.SelectGPU([]int{1})
	b.SetVerification(false)

	if err := b.Step(); err != nil {
		t.Fatal(err)
	}

	const launches = 9999

	if got := rt.Unfinished()[0]; got != 2+1+3*launches {
		t.Fatalf("%d commands queued, want %d", got, 2+1+3*launches)
	}

	mustMapPages(t, "with every launch queued",
		mappedPages(t, rt, table, b.Queue, 1), mappedPages(t, rt, table, b.Queue, 0), 24, 23)

	if got := drain(rt, b.Queue); got != launches {
		t.Fatalf("%d launches drained, want %d", got, launches)
	}

	// The wall, the row buffers, the code and the staging of the two uploads
	// remain: the pages of the arguments and packets are gone.
	mustMapPages(t, "after the drain",
		mappedPages(t, rt, table, b.Queue, 1), mappedPages(t, rt, table, b.Queue, 0), 22, 21)
}
