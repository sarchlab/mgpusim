// Package spmv include the benchmark of sparse matrix-vector matiplication.
package spmv

import (
	// embed hsaco files
	_ "embed"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"math/rand"
	"os"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/cdnakernel"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/matrix/csr"
	"github.com/sarchlab/mgpusim/v5/amd/bitops"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// KernelArgs sets up kernel arguments for GCN3
type KernelArgs struct {
	Val                 gpuruntime.Ptr
	Vec                 gpuruntime.Ptr
	Cols                gpuruntime.Ptr
	RowDelimiters       gpuruntime.Ptr
	Dim                 int32
	Padding             int32
	Out                 gpuruntime.Ptr
	HiddenGlobalOffsetX int64
	HiddenGlobalOffsetY int64
	HiddenGlobalOffsetZ int64
}

// CDNA3KernelArgs describes the v1.1 scalar CSR kernel.
type CDNA3KernelArgs struct {
	RowOffsets, Columns, Values, X, Y gpuruntime.Ptr
	Rows                              int32
	_                                 uint32
	Launch                            benchmarks.GFX942LaunchDimensions
}

// Benchmark set up test parameters
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	spmvKernel *insts.KernelCodeObject
}

// NewBenchmark creates a new benchmark
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = rt.Init()
	b.Maxval = 10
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

//go:embed spmv.hsaco
var gcn3HSACOBytes []byte

//go:embed kernels_gfx942.hsaco
var cdna3HSACOBytes []byte

//go:embed kernels_gfx950.hsaco
var cdna4HSACOBytes []byte

func (b *Benchmark) loadProgram() {
	if b.Arch.IsCDNA() {
		program := cdnakernel.Select(b.Arch, cdna3HSACOBytes, cdna4HSACOBytes)
		b.spmvKernel = program.Load("spmv_csr_kernel", "_Z15spmv_csr_kernelPKiS0_PKfS2_Pfi")
	} else {
		b.spmvKernel = insts.LoadKernelCodeObjectFromBytes(gcn3HSACOBytes, "spmv_csr_scalar_kernel")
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
	if b.Arch.IsCDNA() {
		b.initCDNA3Inputs()
	} else {
		b.initLegacyInputs()
	}
	b.allocateMemory()
}

func (b *Benchmark) initLegacyInputs() {
	b.NItems = int32(float64(b.Dim) * float64(b.Dim) * b.Sparsity)
	fmt.Fprintf(os.Stderr, "Number of non-zero elements %d\n", b.NItems)

	b.Matrix = csr.MakeMatrixGenerator(uint32(b.Dim), uint32(b.NItems)).
		GenerateMatrix()
	b.Vec = make([]float32, b.Dim)
	b.Out = make([]float32, b.Dim)

	// Use a local random source so the input is reproducible. The global
	// generator is seeded randomly at startup (rand.Seed is a no-op since
	// Go 1.24), which made this benchmark's input differ on every run.
	rng := rand.New(rand.NewSource(1))
	for j := int32(0); j < b.Dim; j++ {
		b.Vec[j] = (rng.Float32() * b.Maxval)
	}
}

func (b *Benchmark) initCDNA3Inputs() {
	rows, nnz := b.Dim, b.NNZPerRow
	if nnz <= 0 {
		nnz = max(1, int32(float64(rows)*b.Sparsity+0.5))
	}
	b.NItems = cdna3ItemCount(rows, nnz)
	b.Matrix.RowOffsets = make([]uint32, int(rows)+1)
	b.Matrix.ColumnNumbers = make([]uint32, b.NItems)
	b.Matrix.Values = make([]float32, b.NItems)
	b.Vec = make([]float32, rows)
	b.Out = make([]float32, rows)
	for i := range b.Matrix.RowOffsets {
		b.Matrix.RowOffsets[i] = uint32(i) * uint32(nnz)
	}
	rand := benchmarks.NewGlibcRand(42)
	for i := range b.Matrix.Values {
		b.Matrix.ColumnNumbers[i] = rand.Next() % uint32(rows)
		b.Matrix.Values[i] = float32(rand.Next()) / 2147483647
	}
	for i := range b.Vec {
		b.Vec[i] = float32(rand.Next()) / 2147483647
	}
}

func cdna3ItemCount(rows, nnzPerRow int32) int32 {
	count := int64(rows) * int64(nnzPerRow)
	if rows <= 0 || nnzPerRow <= 0 || count > math.MaxInt32 {
		panic("SHOC SpMV dimensions exceed the signed 32-bit CSR kernel indices")
	}
	return int32(count)
}

func csrBufferBytes(rows, items int32) (values, vector, offsets uint64) {
	return uint64(items) * 4, uint64(rows) * 4, (uint64(rows) + 1) * 4
}

func (b *Benchmark) allocateMemory() {
	allocate := b.rt.AllocateMemory
	if b.UseUnifiedMemory {
		allocate = b.rt.AllocateUnifiedMemory
	}
	values, vector, offsets := csrBufferBytes(b.Dim, b.NItems)
	b.DValData = allocate(b.Context, values)
	b.DVecData = allocate(b.Context, vector)
	b.DColsData = allocate(b.Context, values)
	b.DRowDData = allocate(b.Context, offsets)
	b.DOutData = allocate(b.Context, vector)
}

func (b *Benchmark) exec() {
	b.Upload(b.rt, b.Queue, b.DValData, b.Matrix.Values)
	b.Upload(b.rt, b.Queue, b.DVecData, b.Vec)
	b.Upload(b.rt, b.Queue, b.DColsData, b.Matrix.ColumnNumbers)
	b.Upload(b.rt, b.Queue, b.DRowDData, b.Matrix.RowOffsets)
	b.Upload(b.rt, b.Queue, b.DOutData, b.Out)

	blockSize := int32(128)

	globalSize := [3]uint32{uint32(b.Dim), 1, 1}
	localSize := [3]uint16{uint16(blockSize), 1, 1}

	if b.Arch.IsCDNA() {
		const group = 256
		globalSize[0] = uint32((uint64(b.Dim) + group - 1) / group * group)
		localSize[0] = group
		b.execCDNA3(globalSize, localSize)
	} else {
		b.execGCN3(globalSize, localSize)
	}

	b.Readbacks = append(b.Readbacks, benchmarks.Readback{Source: b.DOutData, Target: 0})
}

func (b *Benchmark) execGCN3(
	globalSize [3]uint32, localSize [3]uint16,
) {
	args := KernelArgs{
		Val:           b.DValData,
		Vec:           b.DVecData,
		Cols:          b.DColsData,
		RowDelimiters: b.DRowDData,
		Dim:           b.Dim,
		Padding:       0,
		Out:           b.DOutData,
	}

	b.rt.EnqueueLaunchKernel(b.Queue,
		b.spmvKernel,
		globalSize, localSize,
		&args,
	)
}

func (b *Benchmark) execCDNA3(
	globalSize [3]uint32, localSize [3]uint16,
) {
	args := CDNA3KernelArgs{
		RowOffsets: b.DRowDData, Columns: b.DColsData, Values: b.DValData,
		X: b.DVecData, Y: b.DOutData, Rows: b.Dim,
		Launch: benchmarks.NewGFX942LaunchDimensions(globalSize, localSize),
	}

	b.rt.EnqueueLaunchKernel(b.Queue,
		b.spmvKernel,
		globalSize, localSize,
		&args,
	)
}

// Verify verifies results
func (b *Benchmark) verify() error {
	cpuOutput := b.spmvCPU()

	mismatch := false
	for i := int32(0); i < b.Dim; i++ {
		if b.Out[i] != cpuOutput[i] {
			mismatch = true
			log.Printf("not match at (%d), expected %f to equal %f\n",
				i,
				b.Out[i], cpuOutput[i])
		}
	}

	if mismatch {
		return fmt.Errorf("Mismatch!\n")
	}

	log.Printf("Passed!\n")

	return nil
}

func (b *Benchmark) spmvCPU() []float32 {
	cpuOutput := make([]float32, b.Dim)
	for i := int32(0); i < b.Dim; i++ {
		t := float32(0)
		for j := b.Matrix.RowOffsets[i]; j < b.Matrix.RowOffsets[i+1]; j++ {
			col := b.Matrix.ColumnNumbers[j]
			value, input := b.Matrix.Values[j], b.Vec[col]
			if b.Arch.IsCDNA() {
				// The CDNA kernel accumulates with v_fmac_f32.
				t = bitops.FMAF32(value, input, t)
			} else {
				t += value * input
			}
		}
		cpuOutput[i] = t
	}
	return cpuOutput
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
				dst = b.Out
			}
			b.Readbacks[i].Buffer = benchmarks.Download(b.rt, b.Queue, b.Readbacks[i].Source, binary.Size(dst))
		}
		b.Phase = 3
	case 3:
		for _, copy := range b.Readbacks {
			var dst any
			switch copy.Target {
			case 0:
				dst = b.Out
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
