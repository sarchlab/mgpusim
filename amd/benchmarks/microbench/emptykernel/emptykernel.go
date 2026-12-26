// Package emptykernel implements the empty_kernel launch-overhead microbenchmark,
// ported from sarchlab/gpu_benchmarks (tier1/empty_kernel) for the MGPUSim MI300X and MI355X models.
//
// The kernel does no application work. Fixed-stream calibration compares
// the span of wave clock readings. Legacy references use dispatch intervals.
package emptykernel

import (
	// embed hsaco files
	_ "embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/cdnakernel"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// Benchmark defines the empty_kernel benchmark.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	kernels [2]*insts.KernelCodeObject
}

//go:embed kernels_gfx942.hsaco
var cdna3HSACOBytes []byte

//go:embed kernels_gfx950.hsaco
var cdna4HSACOBytes []byte

//go:embed kernels_sequence_gfx942.hsaco
var cdna3SequenceHSACOBytes []byte

var releaseFences = map[string]kernels.FenceScope{
	"none":   kernels.FenceScopeNone,
	"agent":  kernels.FenceScopeAgent,
	"system": kernels.FenceScopeSystem,
}

// NewBenchmark returns a new empty_kernel benchmark.
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{LaunchCount: 1, SyncMode: "each"}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = b.rt.Init()

	return b
}

func (b *Benchmark) loadProgram() {
	if b.LaunchSequence == "" {
		if b.HIPImage {
			b.kernels[0] = loadKernel(cdna3SequenceHSACOBytes, "_Z12empty_kernelv")
			return
		}
		program := cdnakernel.Select(b.Arch, cdna3HSACOBytes, cdna4HSACOBytes)
		b.kernels[0] = program.Load("empty_kernel", "_Z12empty_kernelv")
		return
	}
	if b.Arch != arch.CDNA3 {
		panic("empty kernel launch sequences require CDNA3")
	}
	b.kernels[0] = loadKernel(cdna3SequenceHSACOBytes, "_Z12empty_kernelv")
	b.kernels[1] = loadKernel(cdna3SequenceHSACOBytes, "empty_kernel_b")
}

func loadKernel(image []byte, name string) *insts.KernelCodeObject {
	kernel := insts.LoadKernelCodeObjectFromBytes(image, name)
	if kernel == nil {
		log.Panicf("failed to load empty kernel %s", name)
	}
	return kernel
}

// SelectGPU selects the GPUs to run on. empty_kernel uses a single GPU.
func (b *Benchmark) SelectGPU(gpus []int) {
	b.Gpus = gpus
}

// SetUnifiedMemory requests the use of unified memory.
func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

// Prepare the inputs for the first queued phase.
func (b *Benchmark) setup() {
	// The HIP collector embeds both symbols even for a single launch.
	// Older archives and the direct AQL probe use the standalone image.
	b.HIPImage = b.Arch == arch.CDNA3 && b.LaunchSequence == "" && b.ReleaseFence == "" &&
		(b.StreamIndex != 0 || b.rt.NextWaveClockSource(cdna3SequenceHSACOBytes))
	b.loadProgram()

	b.rt.SelectGPU(b.Context, b.Gpus[0])
	if b.StreamIndex == 0 {
		b.Queue = b.rt.CreateCommandQueue(b.Context)
		return
	}

	// Newer queues affect the starting XCD even when they remain empty.
	var queues [8]gpuruntime.CommandQueue
	for i := range queues {
		queues[i] = b.rt.CreateCommandQueue(b.Context)
	}
	b.Queue = queues[b.StreamIndex-1]
}

func (b *Benchmark) exec(launch int) {
	if b.NumBlocks <= 0 {
		b.NumBlocks = 1
	}
	if b.BlockSize <= 0 {
		b.BlockSize = 256
	}

	grid := [3]uint32{uint32(b.NumBlocks * b.BlockSize), 1, 1}
	group := [3]uint16{uint16(b.BlockSize), 1, 1}
	kernel := b.kernels[0]
	if b.LaunchSequence != "" && b.LaunchSequence[launch] == 'B' {
		kernel = b.kernels[1]
	}
	switch {
	case b.FenceScope != "":
		scope := releaseFences[b.FenceScope]
		b.rt.EnqueueLaunchKernelWithFenceScopes(b.Queue, kernel, grid, group, nil, scope, scope)
	case b.ReleaseFence != "":
		b.rt.EnqueueLaunchKernelWithReleaseFence(b.Queue, kernel, grid, group, nil, releaseFences[b.ReleaseFence])
	default:
		b.rt.EnqueueLaunchKernel(b.Queue, kernel, grid, group, nil)
	}
}

// Verify is a no-op: the empty kernel produces no output to check.
func (b *Benchmark) verify() error {
	log.Printf("Passed!\n")

	return nil
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}

	launchCount := b.LaunchCount
	if b.LaunchSequence != "" {
		launchCount = len(b.LaunchSequence)
	}
	if b.Phase == 0 {
		if launchCount < 1 {
			return fmt.Errorf("launch-count must be positive")
		}
		if b.SyncMode != "each" && b.SyncMode != "end" {
			return fmt.Errorf("sync-mode must be each or end")
		}
		if _, ok := releaseFences[b.ReleaseFence]; b.ReleaseFence != "" && !ok {
			return fmt.Errorf("release-fence must be none, agent, or system")
		}
		if err := b.validateLaunchSequence(); err != nil {
			return err
		}
		b.setup()
	}
	if b.Phase < launchCount {
		// Between host phases, the runner drains the queue. In end mode,
		// enqueue the entire sequence in one phase so no drain interrupts it.
		submissions := 1
		if b.SyncMode == "end" {
			submissions = launchCount
		}
		for i := range submissions {
			b.exec(b.Phase + i)
		}
		b.Phase += submissions
		return nil
	}
	if b.Verification {
		if err := b.verify(); err != nil {
			return err
		}
	}
	b.Ended = true
	return nil
}

func (b *Benchmark) validateLaunchSequence() error {
	if b.StreamIndex != 0 {
		if b.StreamIndex != 2 && b.StreamIndex != 4 {
			return fmt.Errorf("stream-index must be 0, 2 or 4")
		}
		if b.Arch != arch.CDNA3 || b.ReleaseFence != "" {
			return fmt.Errorf("stream-index requires MI300X HIP launches")
		}
		if b.LaunchCount > 5 {
			return fmt.Errorf("fixed-stream HIP supports at most five launches")
		}
	}
	if b.FenceScope != "" && b.FenceScope != "agent" && b.FenceScope != "system" {
		return fmt.Errorf("fence-scope must be agent or system")
	}
	switch b.LaunchSequence {
	case "":
		if b.FenceScope != "" {
			return fmt.Errorf("fence-scope requires launch-sequence")
		}
	case "AAA", "ABA", "BAA":
		if b.ReleaseFence != "" {
			return fmt.Errorf("launch-sequence uses the HIP fence-scope option")
		}
	default:
		return fmt.Errorf("launch-sequence must be AAA, ABA, or BAA")
	}
	return nil
}
