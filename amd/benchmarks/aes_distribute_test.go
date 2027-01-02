package benchmarks_test

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/heteromark/aes"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// The AES benchmark allocates its input with AllocateMemory and spreads it
// over its GPUs with Distribute, by the input's address and size, as it
// always has. A 3 MiB input on the 2 MiB pages of MI300X lands with a page
// on each of two GPUs, the half-used second page included; a small input
// shares a page on the first GPU and stays there. Both go through the
// launches of the benchmark and the drain of its queues.
func TestAESDistributesItsInputThroughItsOwnSteps(t *testing.T) {
	cases := []struct {
		name   string
		length int
		gpus   []uint64 // the GPU of each page of the input
	}{
		{"a page and a half", 3 << 20, []uint64{1, 2}},
		{"a small input", 4096, []uint64{1}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt, table := hugePageRuntime(t, 2)
			b := aes.NewBenchmark(rt)
			b.Length = tc.length
			b.SelectGPU([]int{1, 2})
			b.SetVerification(false)

			// The first Step allocates, distributes and queues the uploads.
			if err := b.Step(); err != nil {
				t.Fatal(err)
			}

			pid := rt.QueuePID(b.Queue)
			for i, gpu := range tc.gpus {
				page, ok := table.Find(pid, uint64(b.GInput)+uint64(i)*hugePageSize)
				if !ok || page.DeviceID != gpu {
					t.Fatalf("page %d of the input is on GPU %d (mapped: %v), want GPU %d", i, page.DeviceID, ok, gpu)
				}
			}

			// The driver completes the uploads before the next Step.
			for q := range rt.Unfinished() {
				drain(rt, gpuruntime.CommandQueue(q+1))
			}

			// The second Step queues a launch on a queue per GPU; the drain
			// completes every queue as the driver would.
			if err := b.Step(); err != nil {
				t.Fatal(err)
			}

			launches := 0
			for q := range rt.Unfinished() {
				launches += drain(rt, gpuruntime.CommandQueue(q+1))
			}

			if launches != 2 {
				t.Fatalf("%d launches drained, want one per GPU", launches)
			}

			if err := b.Step(); err != nil || !b.Ended {
				t.Fatalf("the benchmark did not end after its launches: %v", err)
			}
		})
	}
}
