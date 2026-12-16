// Package atax implements the ATAX benchmark from Polybench.
package atax

import (
	// embed hsaco files
	_ "embed"
	"encoding/binary"
	"fmt"
	"log"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/cdnakernel"
	"github.com/sarchlab/mgpusim/v5/amd/bitops"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// GCN3 Kernel Arguments

// Kernel1Args list first set of kernel arguments for GCN3
type Kernel1Args struct {
	A   gpuruntime.Ptr
	X   gpuruntime.Ptr
	Tmp gpuruntime.Ptr
	NX  int32
	NY  int32
}

// Kernel2Args list second set of kernel arguments for GCN3
type Kernel2Args struct {
	A      gpuruntime.Ptr
	Y      gpuruntime.Ptr
	Tmp    gpuruntime.Ptr
	NX, NY int32
}

// CDNA3 Kernel Arguments

// CDNA3Kernel1Args defines kernel arguments for CDNA3 architecture (GFX942)
type CDNA3Kernel1Args struct {
	A   gpuruntime.Ptr // offset 0
	X   gpuruntime.Ptr // offset 8
	Tmp gpuruntime.Ptr // offset 16
	NX  int32          // offset 24
	NY  int32          // offset 28
	// Implicit args expected by CDNA3 runtime
	Pad1             [12]byte  // offset 32-43 (padding)
	HiddenGroupSizeX uint16    // offset 44 (0x2c)
	HiddenGroupSizeY uint16    // offset 46
	HiddenGroupSizeZ uint16    // offset 48
	Pad2             [238]byte // offset 50-287 (rest of implicit args)
}

// CDNA3Kernel2Args defines kernel arguments for CDNA3 architecture (GFX942)
type CDNA3Kernel2Args struct {
	A   gpuruntime.Ptr // offset 0
	Tmp gpuruntime.Ptr // offset 8
	Y   gpuruntime.Ptr // offset 16
	NX  int32          // offset 24
	NY  int32          // offset 28
	// Implicit args expected by CDNA3 runtime
	Pad1             [12]byte  // offset 32-43 (padding)
	HiddenGroupSizeX uint16    // offset 44 (0x2c)
	HiddenGroupSizeY uint16    // offset 46
	HiddenGroupSizeZ uint16    // offset 48
	Pad2             [238]byte // offset 50-287 (rest of implicit args)
}

// Benchmark defines a benchmark
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	kernel1, kernel2 *insts.KernelCodeObject
}

// NewBenchmark makes a new benchmark
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = rt.Init()
	return b
}

// SelectGPU selects GPU
func (b *Benchmark) SelectGPU(gpus []int) {
	b.Gpus = gpus
}

// SetUnifiedMemory uses Unified Memory
func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

//go:embed kernels.hsaco
var gcn3HSACOBytes []byte

//go:embed kernels_gfx942.hsaco
var cdna3HSACOBytes []byte

//go:embed kernels_gfx950.hsaco
var cdna4HSACOBytes []byte

func (b *Benchmark) loadProgram() {
	if b.Arch.IsCDNA() {
		program := cdnakernel.Select(b.Arch, cdna3HSACOBytes, cdna4HSACOBytes)
		b.kernel1 = program.Load("atax_kernel1", "_Z12atax_kernel1PKfS0_Pfii")
		b.kernel2 = program.Load("atax_kernel2", "_Z12atax_kernel2PKfS0_Pfii")
	} else {
		b.kernel1 = insts.LoadKernelCodeObjectFromBytes(gcn3HSACOBytes, "atax_kernel1")
		b.kernel2 = insts.LoadKernelCodeObjectFromBytes(gcn3HSACOBytes, "atax_kernel2")
	}
}

// Prepare the inputs for the first queued phase.
func (b *Benchmark) setup() {
	b.rt.SelectGPU(b.Context, b.Gpus[len(b.Gpus)-1])
	b.Queue = b.rt.CreateCommandQueue(b.Context)

	b.loadProgram()

	b.initMem()
}

func (b *Benchmark) initMem() {
	b.A = make([]float32, b.NX*b.NY)
	b.X = make([]float32, b.NY)
	b.Y = make([]float32, b.NY)
	b.YOutput = make([]float32, b.NY)
	b.Tmp = make([]float32, b.NX)

	if b.Arch.IsCDNA() {
		rand := benchmarks.NewGlibcRand(42)
		for _, input := range [][]float32{b.A, b.X} {
			for i := range input {
				input[i] = float32(rand.Next()%100) / 10.0
			}
		}
	} else {
		for i := range b.X {
			b.X[i] = float32(i) * math.Pi
		}
		for i := 0; i < b.NX; i++ {
			for j := 0; j < b.NY; j++ {
				b.A[i*b.NY+j] = float32(i) * float32(j) / float32(b.NX)
			}
		}
	}

	if b.UseUnifiedMemory {
		b.DA = b.rt.AllocateUnifiedMemory(b.Context,
			uint64(b.NY*b.NX*4))
		b.DX = b.rt.AllocateUnifiedMemory(b.Context,
			uint64(b.NY*4))
		b.DY = b.rt.AllocateUnifiedMemory(b.Context,
			uint64(b.NY*4))
		b.DTmp = b.rt.AllocateUnifiedMemory(b.Context,
			uint64(b.NX*4))
	} else {
		b.DA = b.rt.AllocateMemory(b.Context,
			uint64(b.NY*b.NX*4))
		b.DX = b.rt.AllocateMemory(b.Context,
			uint64(b.NY*4))
		b.DY = b.rt.AllocateMemory(b.Context,
			uint64(b.NY*4))
		b.DTmp = b.rt.AllocateMemory(b.Context,
			uint64(b.NX*4))
	}
}

func (b *Benchmark) launchKernel1(localSize [3]uint16, globalSize [3]uint32) {
	if b.Arch.IsCDNA() {
		kernel1Arg := CDNA3Kernel1Args{
			A:                b.DA,
			X:                b.DX,
			Tmp:              b.DTmp,
			NX:               int32(b.NX),
			NY:               int32(b.NY),
			HiddenGroupSizeX: localSize[0],
			HiddenGroupSizeY: localSize[1],
			HiddenGroupSizeZ: localSize[2],
		}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel1,
			globalSize, localSize, &kernel1Arg)
	} else {
		kernel1Arg := Kernel1Args{
			A:   b.DA,
			X:   b.DX,
			Tmp: b.DTmp,
			NX:  int32(b.NX),
			NY:  int32(b.NY),
		}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel1,
			globalSize, localSize, &kernel1Arg)
	}
}

func (b *Benchmark) launchKernel2(localSize [3]uint16, globalSize [3]uint32) {
	if b.Arch.IsCDNA() {
		kernel2Arg := CDNA3Kernel2Args{
			A:                b.DA,
			Y:                b.DY,
			Tmp:              b.DTmp,
			NX:               int32(b.NX),
			NY:               int32(b.NY),
			HiddenGroupSizeX: localSize[0],
			HiddenGroupSizeY: localSize[1],
			HiddenGroupSizeZ: localSize[2],
		}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel2,
			globalSize, localSize, &kernel2Arg)
	} else {
		kernel2Arg := Kernel2Args{
			A:   b.DA,
			Y:   b.DY,
			Tmp: b.DTmp,
			NX:  int32(b.NX),
			NY:  int32(b.NY),
		}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel2,
			globalSize, localSize, &kernel2Arg)
	}
}

func (b *Benchmark) exec() {
	b.Upload(b.rt, b.Queue, b.DA, b.A)
	b.Upload(b.rt, b.Queue, b.DX, b.X)

	block := b.BlockSize
	if block == 0 {
		block = 256
	}
	if block < 1 || block > 1024 {
		panic("block size must be between 1 and 1024")
	}
	localSize := [3]uint16{uint16(block), 1, 1}
	launchRows := func() {
		globalX := uint32(((b.NX + block - 1) / block) * block)
		grid := [3]uint32{globalX, 1, 1}
		b.launchKernel1(localSize, grid)
	}
	launchColumns := func() {
		globalX := uint32(((b.NY + block - 1) / block) * block)
		grid := [3]uint32{globalX, 1, 1}
		b.launchKernel2(localSize, grid)
	}
	launchRows()
	launchColumns()

	b.Readbacks = append(b.Readbacks, benchmarks.Readback{Source: b.DY, Target: 0})
}

// Verify verifies
func (b *Benchmark) verify() error {
	b.cpuAtax()

	for i := 0; i < b.NY; i++ {
		if b.CpuY[i] != b.YOutput[i] {
			return fmt.Errorf("Mismatch at %d, expected %f, but get %f",
				i, b.CpuY[i], b.YOutput[i])
		}
	}

	log.Printf("Passed!\n")

	return nil
}

func (b *Benchmark) cpuAtax() {
	b.CpuY = make([]float32, b.NY)
	tmp := make([]float32, b.NX)
	// Both CDNA kernels accumulate with v_fmac_f32.
	fused := b.Arch.IsCDNA()

	for i := 0; i < b.NY; i++ {
		b.CpuY[i] = 0
	}

	for i := 0; i < b.NX; i++ {
		tmp[i] = 0

		for j := 0; j < b.NY; j++ {
			a := b.A[i*b.NY+j]
			if fused {
				tmp[i] = bitops.FMAF32(a, b.X[j], tmp[i])
			} else {
				tmp[i] += a * b.X[j]
			}
		}

		for j := 0; j < b.NY; j++ {
			a := b.A[i*b.NY+j]
			if fused {
				b.CpuY[j] = bitops.FMAF32(a, tmp[i], b.CpuY[j])
			} else {
				b.CpuY[j] += a * tmp[i]
			}
		}
	}
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}

	switch b.Phase {
	case 0:
		b.setup()
		b.Phase = 1
	case 1:
		b.exec()
		b.Phase = 2
	case 2:
		for i := range b.Readbacks {
			var dst any
			switch b.Readbacks[i].Target {
			case 0:
				dst = b.YOutput
			}
			b.Readbacks[i].Buffer = benchmarks.Download(b.rt, b.Queue, b.Readbacks[i].Source, binary.Size(dst))
		}
		b.Phase = 3
	case 3:
		for _, copy := range b.Readbacks {
			var dst any
			switch copy.Target {
			case 0:
				dst = b.YOutput
			}
			if err := benchmarks.Read(b.rt, copy.Buffer, dst); err != nil {
				return err
			}
		}
		if b.Verification {
			if err := b.verify(); err != nil {
				return err
			}
		}
		b.Readbacks = nil
		b.Ended = true
	}
	return nil
}
