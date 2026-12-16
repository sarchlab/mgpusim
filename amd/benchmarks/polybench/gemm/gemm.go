// Package gemm implements the PolyBench GEMM benchmark, ported from
// sarchlab/gpu_benchmarks (tier2/polybench_gemm) for the MGPUSim MI300X and MI355X models.
//
// It computes C = alpha*A*B + beta*C for NxN square matrices, using a
// shared-memory tiled kernel (TILE_SIZE = 16).
package gemm

import (
	// embed hsaco files
	_ "embed"
	"fmt"
	"log"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/cdnakernel"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const tileSize = 16

const (
	alpha float32 = 1.5
	beta  float32 = 1.2
)

// KernelArgs defines the kernel arguments for the CDNA kernel.
//
// The layout below is verified against the compiled kernel's AMDGPU
// metadata (kernarg_segment_size = 36): three 8-byte global_buffer
// pointers followed by three 4-byte by_value scalars, packed with no
// padding (mgpusim serializes args with binary.Write, which does not
// insert alignment padding). The kernel reads only blockIdx/threadIdx,
// so no hidden ABI arguments are emitted.
type KernelArgs struct {
	A     gpuruntime.Ptr // offset 0
	B     gpuruntime.Ptr // offset 8
	C     gpuruntime.Ptr // offset 16
	N     int32          // offset 24
	Alpha float32        // offset 28
	Beta  float32        // offset 32
}

// Benchmark defines the GEMM benchmark.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	hsaco *insts.KernelCodeObject
}

//go:embed kernels_gfx942.hsaco
var cdna3HSACOBytes []byte

//go:embed kernels_gfx950.hsaco
var cdna4HSACOBytes []byte

// NewBenchmark returns a new GEMM benchmark.
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = b.rt.Init()

	return b
}

func (b *Benchmark) loadProgram() {
	program := cdnakernel.Select(b.Arch, cdna3HSACOBytes, cdna4HSACOBytes)
	b.hsaco = program.Load("polybench_gemm_kernel", "_Z21polybench_gemm_kernelPKfS0_Pfiff")
	if b.hsaco == nil {
		log.Panic("Failed to load kernel binary")
	}
}

// SelectGPU selects the GPUs to run on. GEMM uses a single GPU.
func (b *Benchmark) SelectGPU(gpus []int) {
	b.Gpus = gpus
}

// SetUnifiedMemory requests the use of unified memory.
func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

// Prepare the inputs for the first queued phase.
func (b *Benchmark) submit() {
	b.loadProgram()

	b.rt.SelectGPU(b.Context, b.Gpus[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	b.initMem()
	b.exec()
}

func (b *Benchmark) initMem() {
	if b.N <= 0 {
		b.N = 512
	}

	n := b.N
	numElem := n * n

	b.A = make([]float32, numElem)
	b.B = make([]float32, numElem)
	b.CInit = make([]float32, numElem)
	rand := benchmarks.NewGlibcRand(42)
	for i := range b.A {
		b.A[i] = float32(rand.Next()%100) / 10.0
		b.B[i] = float32(rand.Next()%100) / 10.0
		b.CInit[i] = float32(rand.Next()%100) / 10.0
	}

	if b.UseUnifiedMemory {
		b.GA = b.rt.AllocateUnifiedMemory(b.Context, uint64(numElem*4))
		b.GB = b.rt.AllocateUnifiedMemory(b.Context, uint64(numElem*4))
		b.GC = b.rt.AllocateUnifiedMemory(b.Context, uint64(numElem*4))
	} else {
		b.GA = b.rt.AllocateMemory(b.Context, uint64(numElem*4))
		b.GB = b.rt.AllocateMemory(b.Context, uint64(numElem*4))
		b.GC = b.rt.AllocateMemory(b.Context, uint64(numElem*4))
	}

	b.Upload(b.rt, b.Queue, b.GA, b.A)
	b.Upload(b.rt, b.Queue, b.GB, b.B)
	b.Upload(b.rt, b.Queue, b.GC, b.CInit)
}

func (b *Benchmark) exec() {
	n := b.N
	gridDim := uint32((n + tileSize - 1) / tileSize)
	globalX := gridDim * tileSize
	globalY := gridDim * tileSize

	args := KernelArgs{
		A:     b.GA,
		B:     b.GB,
		C:     b.GC,
		N:     int32(n),
		Alpha: alpha,
		Beta:  beta,
	}

	b.rt.EnqueueLaunchKernel(
		b.Queue,
		b.hsaco,
		[3]uint32{globalX, globalY, 1},
		[3]uint16{tileSize, tileSize, 1},
		&args,
	)
}

// Verify checks the GPU result against a CPU reference computation.
func (b *Benchmark) verify() error {
	n := b.N
	gpuC := make([]float32, n*n)
	if err := benchmarks.Read(b.rt, b.Readbacks[0], gpuC); err != nil {
		return err
	}

	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			var sum float64
			for k := 0; k < n; k++ {
				sum += float64(b.A[i*n+k]) * float64(b.B[k*n+j])
			}
			ref := float64(alpha)*sum + float64(beta)*float64(b.CInit[i*n+j])
			got := float64(gpuC[i*n+j])

			tolerance := 5e-4 * math.Max(1, math.Abs(ref))
			if math.IsInf(got, 0) || math.IsInf(ref, 0) || !(math.Abs(ref-got) <= tolerance) {
				return fmt.Errorf("At (%d,%d), expected %f, but got %f.\n",
					i, j, ref, got)
			}
		}
	}

	log.Printf("Passed!\n")

	return nil
}

func (b *Benchmark) enqueueVerification() {
	b.Readbacks = append(b.Readbacks, benchmarks.Download(b.rt, b.Queue, b.GC, 4*((b.N)*(b.N))))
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
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.enqueueVerification()
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Readbacks = nil
		b.Ended = true
	}
	return nil
}
