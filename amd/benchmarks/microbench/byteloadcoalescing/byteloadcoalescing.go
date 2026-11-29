// Package byteloadcoalescing measures repeated byte loads from one gfx942
// work-group. All wavefronts read the same set of addresses.
package byteloadcoalescing

import (
	_ "embed" // embed the exact code objects measured on MI300X
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const (
	waveSize            = 64
	maxStride           = 256
	inputBytes          = waveSize * maxStride
	DefaultReadsPerLane = 1024
	maxReadsPerLane     = 1 << 20
	kernelName          = "byte_load_coalescing"
)

//go:embed byte_load_coalescing.hsaco
var temporalHSACO []byte

//go:embed byte_load_coalescing_nt.hsaco
var nonTemporalHSACO []byte

type kernelArgs struct {
	Input, Output gpuruntime.Ptr
	Stride, Reads uint32
}

// Benchmark launches and optionally verifies byte_load_coalescing.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime
}

// NewBenchmark returns a benchmark with the hardware sample's defaults.
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	state := &State{
		Context: rt.Init(), NumWaves: 1, LaneStrideBytes: 1, ReadsPerLane: DefaultReadsPerLane,
	}
	return &Benchmark{State: state, Checkpoint: benchmarks.NewCheckpoint(state, nil), rt: rt}
}

// CheckParameters validates the supported GPU Benchmarks sweep and loop bounds.
func CheckParameters(waves, stride, reads int) error {
	switch waves {
	case 1, 2, 4, 8, 16:
	default:
		return fmt.Errorf("num-waves must be 1, 2, 4, 8, or 16; got %d", waves)
	}
	if stride < 0 || stride > maxStride || (stride > 2 && stride%4 != 0) {
		return fmt.Errorf("lane-stride-bytes must be 0, 1, 2, or a multiple of 4 through %d; got %d", maxStride, stride)
	}
	if reads < 1 || reads > maxReadsPerLane {
		return fmt.Errorf("reads-per-lane must be in [1, %d]; got %d", maxReadsPerLane, reads)
	}
	return nil
}

// SelectGPU selects the GPU on which to launch the single work-group.
func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }

// SetUnifiedMemory selects unified memory for the input and output.
func (b *Benchmark) SetUnifiedMemory() { b.UseUnifiedMemory = true }

func inputAt(i int) byte { return byte(1 + (17*i+i/64)%251) }

func (b *Benchmark) threads() int { return waveSize * b.NumWaves }

func (b *Benchmark) allocate(size uint64) gpuruntime.Ptr {
	if b.UseUnifiedMemory {
		return b.rt.AllocateUnifiedMemory(b.Context, size)
	}
	return b.rt.AllocateMemory(b.Context, size)
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 {
		return fmt.Errorf("%s requires gfx942; run with -arch cdna3 -gpu mi300x", kernelName)
	}
	if err := CheckParameters(b.NumWaves, b.LaneStrideBytes, b.ReadsPerLane); err != nil {
		return err
	}
	binary := temporalHSACO
	if b.NonTemporal {
		binary = nonTemporalHSACO
	}
	code := insts.LoadKernelCodeObjectFromBytes(binary, kernelName)
	if code == nil {
		return fmt.Errorf("failed to load %s kernel", kernelName)
	}
	b.rt.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	input := b.initMemory()
	grid := [3]uint32{uint32(b.threads()), 1, 1}
	group := [3]uint16{uint16(b.threads()), 1, 1}
	args := kernelArgs{input, b.GOut, uint32(b.LaneStrideBytes), uint32(b.ReadsPerLane)}
	b.rt.EnqueueLaunchKernel(b.Queue, code, grid, group, &args)
	return nil
}

func (b *Benchmark) initMemory() gpuruntime.Ptr {
	input := make([]byte, inputBytes)
	for i := range input {
		input[i] = inputAt(i)
	}
	gIn := b.allocate(inputBytes)
	b.Upload(b.rt, b.Queue, gIn, input)

	output := make([]uint32, b.threads())
	for i := range output {
		output[i] = ^uint32(0)
	}
	b.GOut = b.allocate(uint64(b.threads() * 4))
	b.Upload(b.rt, b.Queue, b.GOut, output)
	return gIn
}

func (b *Benchmark) verify() error {
	output := make([]uint32, b.threads())
	if err := benchmarks.Read(b.rt, b.Readback, output); err != nil {
		return err
	}
	for i, got := range output {
		// The priming load also contributes to the result.
		want := uint32(b.ReadsPerLane+1) * uint32(inputAt((i%waveSize)*b.LaneStrideBytes))
		if got != want {
			return fmt.Errorf("thread %d: expected %d, got %d", i, want, got)
		}
	}
	log.Printf("Verified %d lane results against CPU", len(output))
	return nil
}

// Step launches the one work-group, then reads back and verifies every lane.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}
	switch b.Phase {
	case 0:
		if err := b.submit(); err != nil {
			return err
		}
		b.Phase = 1
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.Readback = benchmarks.Download(b.rt, b.Queue, b.GOut, b.threads()*4)
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
