// Package fir implements the FIR benchmark form Hetero-Mark.
package fir

import (
	// embed hsaco files
	_ "embed"
	"fmt"
	"log"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/cdnakernel"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// GCN3KernelArgs defines kernel arguments for GCN3 architecture
type GCN3KernelArgs struct {
	Output              gpuruntime.Ptr
	Filter              gpuruntime.Ptr
	Input               gpuruntime.Ptr
	History             gpuruntime.Ptr
	NumTaps             uint32
	Padding             uint32
	HiddenGlobalOffsetX int64
	HiddenGlobalOffsetY int64
	HiddenGlobalOffsetZ int64
}

// CDNA3KernelArgs defines kernel arguments for CDNA3 architecture (GFX942)
type CDNA3KernelArgs struct {
	Output  gpuruntime.Ptr // offset 0
	Filter  gpuruntime.Ptr // offset 8
	Input   gpuruntime.Ptr // offset 16
	History gpuruntime.Ptr // offset 24
	NumTaps uint32         // offset 32
	Pad     uint32         // offset 36 - alignment padding
	// Hidden kernel arguments (required by HIP runtime for GFX942)
	HiddenBlockCountX   uint32   // offset 40
	HiddenBlockCountY   uint32   // offset 44
	HiddenBlockCountZ   uint32   // offset 48
	HiddenGroupSizeX    uint16   // offset 52
	HiddenGroupSizeY    uint16   // offset 54
	HiddenGroupSizeZ    uint16   // offset 56
	HiddenRemainderX    uint16   // offset 58
	HiddenRemainderY    uint16   // offset 60
	HiddenRemainderZ    uint16   // offset 62
	Padding             [16]byte // offset 64-79 - reserved
	HiddenGlobalOffsetX int64    // offset 80
	HiddenGlobalOffsetY int64    // offset 88
	HiddenGlobalOffsetZ int64    // offset 96
	HiddenGridDims      uint16   // offset 104
}

type v11KernelArgs struct {
	Input, Output, Filter gpuruntime.Ptr
	Samples, Taps         int32
	Launch                benchmarks.GFX942LaunchDimensions
}

// Benchmark defines a benchmark
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	hsaco *insts.KernelCodeObject
}

//go:embed kernels.hsaco
var gcn3HSACOBytes []byte

//go:embed kernels_gfx942.hsaco
var cdna3HSACOBytes []byte

//go:embed kernels_gfx950.hsaco
var cdna4HSACOBytes []byte

// NewBenchmark returns a benchmark
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = b.rt.Init()

	return b
}

func (b *Benchmark) loadProgram() {
	if b.usesNativeFIR() {
		program := cdnakernel.Select(b.Arch, cdna3HSACOBytes, cdna4HSACOBytes)
		b.hsaco = program.Load("fir_filter_kernel", "_Z17fir_filter_kernelPKfPfS0_ii")
		return
	}
	if b.Arch == arch.CDNA4 {
		panic("CDNA4 FIR requires a single GPU and at most 128 taps")
	}
	image := gcn3HSACOBytes
	if b.Arch == arch.CDNA3 {
		image = cdna3HSACOBytes
	}
	b.hsaco = insts.LoadKernelCodeObjectFromBytes(image, "FIR")
}

// SelectGPU select GPU
func (b *Benchmark) SelectGPU(gpus []int) {
	b.Gpus = gpus
}

// SetUnifiedMemory uses Unified Memory
func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

// Prepare the inputs for the first queued phase.
func (b *Benchmark) submit() {
	b.configureTaps()
	b.loadProgram()

	b.rt.SelectGPU(b.Context, b.Gpus[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	b.initMem()
}

func (b *Benchmark) usesNativeFIR() bool {
	return b.Arch.IsCDNA() && len(b.Gpus) == 1 && b.NumTaps <= 128
}

func (b *Benchmark) configureTaps() {
	if b.NumTapsParam > 0 {
		b.NumTaps = b.NumTapsParam
	} else if b.NumTaps == 0 {
		b.NumTaps = 16
	}
}

func (b *Benchmark) initMem() {
	b.FilterData = make([]float32, b.NumTaps)
	b.InputData = make([]float32, b.Length)
	if b.usesNativeFIR() {
		for i := range b.InputData {
			b.InputData[i] = float32(math.Sin(float64(float32(i)*0.01))) + 0.5
		}
		var sum float32
		for i := range b.FilterData {
			b.FilterData[i] = 1 / float32(i+1)
			sum += b.FilterData[i]
		}
		for i := range b.FilterData {
			b.FilterData[i] /= sum
		}
	} else {
		for i := range b.InputData {
			b.InputData[i] = float32(i)
		}
		for i := range b.FilterData {
			b.FilterData[i] = float32(i)
		}
	}

	if b.UseUnifiedMemory {
		b.GFilterData = make([]gpuruntime.Ptr, len(b.Gpus))
		b.GHistoryData = b.rt.AllocateUnifiedMemory(
			b.Context, uint64(b.NumTaps*4))
		b.GInputData = b.rt.AllocateUnifiedMemory(
			b.Context, uint64(b.Length*4))
		b.GOutputData = b.rt.AllocateUnifiedMemory(
			b.Context, uint64(b.Length*4))
	} else {
		b.GFilterData = make([]gpuruntime.Ptr, len(b.Gpus))
		b.GHistoryData = b.rt.AllocateMemory(
			b.Context, uint64(b.NumTaps*4))
		b.GInputData = b.rt.AllocateMemory(
			b.Context, uint64(b.Length*4))
		b.rt.Distribute(b.Context,
			b.GInputData, uint64(b.Length*4), b.Gpus)
		b.GOutputData = b.rt.AllocateMemory(
			b.Context, uint64(b.Length*4))
		b.rt.Distribute(b.Context,
			b.GOutputData, uint64(b.Length*4), b.Gpus)
	}

	b.Upload(b.rt, b.Queue, b.GInputData, b.InputData)

	for i, gpu := range b.Gpus {
		b.rt.SelectGPU(b.Context, gpu)
		if b.UseUnifiedMemory {
			b.GFilterData[i] = b.rt.AllocateUnifiedMemory(
				b.Context, uint64(b.NumTaps*4))
		} else {
			b.GFilterData[i] = b.rt.AllocateMemory(
				b.Context, uint64(b.NumTaps*4))
		}
		b.Upload(b.rt, b.Queue, b.GFilterData[i], b.FilterData)
	}
}

func (b *Benchmark) enqueueKernel(queue gpuruntime.CommandQueue, gpuIndex, numGPUs int) {
	numWi := b.Length
	gridSize := uint32(numWi / numGPUs)

	if b.Arch == arch.CDNA3 {
		wgSizeX := uint16(256)
		wgSizeY := uint16(1)
		wgSizeZ := uint16(1)

		kernArg := CDNA3KernelArgs{
			Output:  b.GOutputData,
			Filter:  b.GFilterData[gpuIndex],
			Input:   b.GInputData,
			History: b.GHistoryData,
			NumTaps: uint32(b.NumTaps),
			// Hidden kernel arguments for GFX942
			HiddenBlockCountX:   gridSize / uint32(wgSizeX),
			HiddenBlockCountY:   1,
			HiddenBlockCountZ:   1,
			HiddenGroupSizeX:    wgSizeX,
			HiddenGroupSizeY:    wgSizeY,
			HiddenGroupSizeZ:    wgSizeZ,
			HiddenRemainderX:    uint16(gridSize % uint32(wgSizeX)),
			HiddenRemainderY:    0,
			HiddenRemainderZ:    0,
			HiddenGlobalOffsetX: int64(gpuIndex * numWi / numGPUs),
			HiddenGlobalOffsetY: 0,
			HiddenGlobalOffsetZ: 0,
			HiddenGridDims:      1,
		}

		b.rt.EnqueueLaunchKernel(
			queue,
			b.hsaco,
			[3]uint32{gridSize, 1, 1},
			[3]uint16{256, 1, 1}, &kernArg,
		)
	} else {
		kernArg := GCN3KernelArgs{
			b.GOutputData,
			b.GFilterData[gpuIndex],
			b.GInputData,
			b.GHistoryData,
			uint32(b.NumTaps),
			0,
			int64(gpuIndex * numWi / numGPUs), 0, 0,
		}

		b.rt.EnqueueLaunchKernel(
			queue,
			b.hsaco,
			[3]uint32{gridSize, 1, 1},
			[3]uint16{256, 1, 1}, &kernArg,
		)
	}
}

func (b *Benchmark) enqueueNativeFIR() {
	block := b.BlockSize
	if block == 0 {
		block = 256
	}
	if block < 1 || block > 1024 {
		panic("FIR block size must be between 1 and 1024")
	}
	grid := [3]uint32{uint32((b.Length + block - 1) / block * block), 1, 1}
	group := [3]uint16{uint16(block), 1, 1}
	args := v11KernelArgs{Input: b.GInputData, Output: b.GOutputData, Filter: b.GFilterData[0],
		Samples: int32(b.Length), Taps: int32(b.NumTaps),
		Launch: benchmarks.NewGFX942LaunchDimensions(grid, group)}
	b.rt.EnqueueLaunchKernel(b.Queue, b.hsaco, grid, group, &args)
}

func (b *Benchmark) exec() {
	if b.usesNativeFIR() {
		b.enqueueNativeFIR()
		return
	}

	queues := make([]gpuruntime.CommandQueue, len(b.Gpus))

	for i, gpu := range b.Gpus {
		b.rt.SelectGPU(b.Context, gpu)
		queues[i] = b.rt.CreateCommandQueue(b.Context)
		b.enqueueKernel(queues[i], i, len(b.Gpus))
	}
}

// Verify verifies
func (b *Benchmark) verify() error {
	gpuOutput := make([]float32, b.Length)
	if err := benchmarks.Read(b.rt, b.Readbacks[0], gpuOutput); err != nil {
		return err
	}

	for i := 0; i < b.Length; i++ {
		var sum float32
		sum = 0

		for j := 0; j < b.NumTaps; j++ {
			if i < j {
				continue
			}
			sum += b.InputData[i-j] * b.FilterData[j]
		}

		tol := 1e-5
		if b.usesNativeFIR() {
			tol = 1e-4*math.Abs(float64(sum)) + 1e-6
		}
		actual := float64(gpuOutput[i])
		if math.IsNaN(actual) || math.IsInf(actual, 0) || math.Abs(float64(sum)-actual) > tol {
			return fmt.Errorf("At position %d, expected %f, but get %f.\n",
				i, sum, gpuOutput[i])
		}
	}

	log.Printf("Passed!\n")

	return nil
}

func (b *Benchmark) enqueueVerification() {
	b.Readbacks = append(b.Readbacks, benchmarks.Download(b.rt, b.Queue, b.GOutputData, 4*(b.Length)))
}

// Step submits computation, then verification readback, then consumes results.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}

	switch b.Phase {
	case 0:
		b.submit()
		b.Phase = 1
	case 1:
		b.exec()
		b.Phase = 2
	case 2:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.enqueueVerification()
		b.Phase = 3
	case 3:
		if err := b.verify(); err != nil {
			return err
		}
		b.Readbacks = nil
		b.Ended = true
	}
	return nil
}
