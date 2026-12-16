// Package nw defines the Needleman–Wunsch benchmark
package nw

import (
	// embed hsaco files
	_ "embed"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/cdnakernel"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// KernelArgs defines kernel arguments for GCN3 architecture
type KernelArgs struct {
	Reference          gpuruntime.Ptr
	InputItemSets      gpuruntime.Ptr
	OutputItemSets     gpuruntime.Ptr
	LocalInputItemSets gpuruntime.LocalPtr
	LocalReference     gpuruntime.LocalPtr
	Cols               int32
	Penalty            int32
	Blk                int32
	BlockSize          int32
	BlockWidth         int32
	WorkSize           int32
	OffsetR            int32
	OffsetC            int32
}

type nativeNWArgs struct {
	Reference, Matrix          gpuruntime.Ptr
	Columns, Penalty, Diagonal int32
}

// The lower triangle adds the block count before the work-group width.
type nativeNWLowerArgs struct {
	nativeNWArgs
	Blocks, BlockSize int32
}

var blosum62 = [][]int32{
	{4, -1, -2, -2, 0, -1, -1, 0, -2, -1, -1, -1, -1, -2, -1, 1, 0, -3, -2, 0, -2, -1, 0, -4},
	{-1, 5, 0, -2, -3, 1, 0, -2, 0, -3, -2, 2, -1, -3, -2, -1, -1, -3, -2, -3, -1, 0, -1, -4},
	{-2, 0, 6, 1, -3, 0, 0, 0, 1, -3, -3, 0, -2, -3, -2, 1, 0, -4, -2, -3, 3, 0, -1, -4},
	{-2, -2, 1, 6, -3, 0, 2, -1, -1, -3, -4, -1, -3, -3, -1, 0, -1, -4, -3, -3, 4, 1, -1, -4},
	{0, -3, -3, -3, 9, -3, -4, -3, -3, -1, -1, -3, -1, -2, -3, -1, -1, -2, -2, -1, -3, -3, -2, -4},
	{-1, 1, 0, 0, -3, 5, 2, -2, 0, -3, -2, 1, 0, -3, -1, 0, -1, -2, -1, -2, 0, 3, -1, -4},
	{-1, 0, 0, 2, -4, 2, 5, -2, 0, -3, -3, 1, -2, -3, -1, 0, -1, -3, -2, -2, 1, 4, -1, -4},
	{0, -2, 0, -1, -3, -2, -2, 6, -2, -4, -4, -2, -3, -3, -2, 0, -2, -2, -3, -3, -1, -2, -1, -4},
	{-2, 0, 1, -1, -3, 0, 0, -2, 8, -3, -3, -1, -2, -1, -2, -1, -2, -2, 2, -3, 0, 0, -1, -4},
	{-1, -3, -3, -3, -1, -3, -3, -4, -3, 4, 2, -3, 1, 0, -3, -2, -1, -3, -1, 3, -3, -3, -1, -4},
	{-1, -2, -3, -4, -1, -2, -3, -4, -3, 2, 4, -2, 2, 0, -3, -2, -1, -2, -1, 1, -4, -3, -1, -4},
	{-1, 2, 0, -1, -3, 1, 1, -2, -1, -3, -2, 5, -1, -3, -1, 0, -1, -3, -2, -2, 0, 1, -1, -4},
	{-1, -1, -2, -3, -1, 0, -2, -3, -2, 1, 2, -1, 5, 0, -2, -1, -1, -1, -1, 1, -3, -1, -4},
	{-2, -3, -3, -3, -2, -3, -3, -3, -1, 0, 0, -3, 0, 6, -4, -2, -2, 1, 3, -1, -3, -3, -1, -4},
	{-1, -2, -2, -1, -3, -1, -1, -2, -2, -3, -3, -1, -2, -4, 7, -1, -1, -4, -3, -2, -2, -1, -2, -4},
	{1, -1, 1, 0, -1, 0, 0, 0, -1, -2, -2, 0, -1, -2, -1, 4, 1, -3, -2, -2, 0, 0, 0, -4},
	{0, -1, 0, -1, -1, -1, -1, -2, -2, -1, -1, -1, -1, -2, -1, 1, 5, -2, -2, 0, -1, -1, 0, -4},
	{-3, -3, -4, -4, -2, -2, -3, -2, -2, -3, -2, -3, -1, 1, -4, -3, -2, 11, 2, -3, -4, -3, -2, -4},
	{-2, -2, -2, -3, -2, -1, -2, -3, 2, -1, -1, -2, -1, 3, -3, -2, -2, 2, 7, -1, -3, -2, -1, -4},
	{0, -3, -3, -3, -1, -2, -2, -3, -3, 3, 1, -2, 1, -1, -2, -2, 0, -3, -1, 4, -3, -2, -1, -4},
	{-2, -1, 3, 4, -3, 0, 1, -1, 0, -3, -4, 0, -3, -3, -2, 0, -1, -4, -3, -3, 4, 1, -1, -4},
	{-1, 0, 0, 1, -3, 3, 4, -2, 0, -3, -3, 1, -1, -3, -1, 0, -1, -3, -2, -2, 1, 4, -1, -4},
	{0, -1, -1, -1, -2, -1, -1, -1, -1, -1, -1, -1, -1, -1, -2, 0, 0, -2, -1, -1, -1, -1, -1, -4},
	{-4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, -4, 1},
}

// Benchmark defines a benchmark
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime

	kernel1, kernel2 *insts.KernelCodeObject
}

// NewBenchmark creates a new benchmark
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	b := new(Benchmark)
	b.State = &State{}
	b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)

	b.rt = rt
	b.Context = rt.Init()
	b.Queue = rt.CreateCommandQueue(b.Context)

	b.BlockSize = 64
	b.SetLength(256)
	b.Penalty = 10

	return b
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
		b.kernel1 = program.Load("nw_kernel1", "_Z10nw_kernel1PKiPiiiii")
		b.kernel2 = program.Load("nw_kernel2", "_Z10nw_kernel2PKiPiiiiii")
	} else {
		b.kernel1 = insts.LoadKernelCodeObjectFromBytes(gcn3HSACOBytes, "nw_kernel1")
		b.kernel2 = insts.LoadKernelCodeObjectFromBytes(gcn3HSACOBytes, "nw_kernel2")
	}
}

// SetLength sets length
func (b *Benchmark) SetLength(length int) {
	b.Length = length
	b.Row = length + 1
	b.Col = length + 1
}

// SetPenalty sets penalty
func (b *Benchmark) SetPenalty(penalty int) {
	b.Penalty = penalty
}

// SelectGPU selects gpu
func (b *Benchmark) SelectGPU(gpuIDs []int) {
	if len(gpuIDs) > 1 {
		panic("nw does not support multi-GPU mode")
	}

	b.GpuIDs = gpuIDs
}

// Prepare the inputs for the first queued phase.
func (b *Benchmark) setup() {
	b.rt.SelectGPU(b.Context, b.GpuIDs[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)

	b.loadProgram()
	b.rt.SelectGPU(b.Context, b.GpuIDs[0])
	b.initMem()
}

// SetUnifiedMemory Use Unified Memory
func (b *Benchmark) SetUnifiedMemory() {
	b.UseUnifiedMemory = true
}

func (b *Benchmark) initMem() {
	b.initData()
	b.allocateGPUMem()
}

func (b *Benchmark) initNativeData() {
	block := b.NativeBlockSize
	if block == 0 {
		block = 16
	}
	if block < 1 || block > 64 || b.Length <= 0 || b.Penalty <= 0 {
		panic("invalid Needleman-Wunsch configuration")
	}
	effective := ((b.Length-1)/block + 1) * block
	b.BlockSize = block
	b.Row, b.Col = effective+1, effective+1
	if b.Col > math.MaxInt32/b.Col || b.Col > math.MaxInt32/max(b.Penalty, 11) {
		panic("Needleman-Wunsch indices or scores overflow 32-bit limits")
	}
	b.Reference = make([]int32, b.Row*b.Col)
	b.InputItemSets = make([]int32, b.Row*b.Col)
	b.OutputItemSets = make([]int32, b.Row*b.Col)
	rows, cols := make([]uint32, b.Row), make([]uint32, b.Col)
	rand := benchmarks.NewGlibcRand(7)
	for _, seq := range [][]uint32{rows, cols} {
		for i := 1; i < len(seq); i++ {
			seq[i] = rand.Next()%10 + 1
		}
	}
	for i := 1; i < b.Row; i++ {
		b.InputItemSets[i*b.Col], b.InputItemSets[i] = int32(-i*b.Penalty), int32(-i*b.Penalty)
		for j := 1; j < b.Col; j++ {
			b.Reference[i*b.Col+j] = blosum62[rows[i]][cols[j]]
		}
	}
}

func (b *Benchmark) initData() {
	if b.Arch.IsCDNA() {
		b.initNativeData()
		return
	}
	rng := rand.New(rand.NewSource(1))
	b.Reference = make([]int32, b.Row*b.Col)
	b.InputItemSets = make([]int32, b.Row*b.Col)
	b.OutputItemSets = make([]int32, b.Row*b.Col)

	for i := 0; i < b.Row; i++ {
		b.InputItemSets[i*b.Col] = int32(rng.Int()%10 + 1)
	}

	for i := 0; i < b.Col; i++ {
		b.InputItemSets[i] = int32(rng.Int()%10 + 1)
	}

	for i := 0; i < b.Col; i++ {
		for j := 0; j < b.Row; j++ {
			b.Reference[i*b.Col+j] =
				blosum62[b.InputItemSets[i*b.Col]][b.InputItemSets[j]]
		}
	}

	b.InputItemSets[0] = 0

	for i := 1; i < b.Row; i++ {
		b.InputItemSets[i*b.Col] = int32(-i * b.Penalty)
	}
	for j := 1; j < b.Col; j++ {
		b.InputItemSets[j] = int32(-j * b.Penalty)
	}
}

func (b *Benchmark) allocateGPUMem() {
	b.DInputItemSets = b.allocate(uint64(b.Col * b.Row * 4))
	b.DOutputItemSets = b.allocate(uint64(b.Col * b.Row * 4))
	b.DReference = b.allocate(uint64(b.Col * b.Row * 4))
	b.rt.Distribute(b.Context, b.DInputItemSets, uint64(b.Col*b.Row*4), b.GpuIDs)
	b.rt.Distribute(b.Context, b.DOutputItemSets, uint64(b.Col*b.Row*4), b.GpuIDs)
	b.rt.Distribute(b.Context, b.DReference, uint64(b.Col*b.Row*4), b.GpuIDs)
}

func (b *Benchmark) allocate(byteSize uint64) gpuruntime.Ptr {
	if b.UseUnifiedMemory {
		return b.rt.AllocateUnifiedMemory(b.Context, byteSize)
	}

	return b.rt.AllocateMemory(b.Context, byteSize)
}

func (b *Benchmark) exec() {
	b.copyInputDataToGPU()
	if b.Arch.IsCDNA() {
		b.runNativeNW()
	} else {
		b.runKernel1()
		b.runKernel2()
	}
	b.copyOutputDataFromGPU()
}

func (b *Benchmark) copyInputDataToGPU() {
	b.Upload(b.rt, b.Queue, b.DInputItemSets, b.InputItemSets)
	b.Upload(b.rt, b.Queue, b.DReference, b.Reference)
}

func (b *Benchmark) copyOutputDataFromGPU() {
	b.Readbacks = append(b.Readbacks, benchmarks.Readback{Source: b.DInputItemSets, Target: 0})
}

func (b *Benchmark) runNativeNW() {
	block := b.BlockSize
	blocks := (b.Col - 1) / block
	local := [3]uint16{uint16(block), 1, 1}
	dynamicBytes := uint32(((block+1)*(block+1) + block*block) * 4)
	upper, lower := *b.kernel1, *b.kernel2
	upperMeta, lowerMeta := *upper.KernelCodeObjectMeta, *lower.KernelCodeObjectMeta
	upperMeta.GroupSegmentByteSize += dynamicBytes
	lowerMeta.GroupSegmentByteSize += dynamicBytes
	upper.KernelCodeObjectMeta, lower.KernelCodeObjectMeta = &upperMeta, &lowerMeta
	for diagonal := 0; diagonal < blocks; diagonal++ {
		args := struct {
			nativeNWArgs
			BlockSize int32
		}{nativeNWArgs{b.DReference, b.DInputItemSets, int32(b.Col), int32(b.Penalty), int32(diagonal)}, int32(block)}
		grid := [3]uint32{uint32((diagonal + 1) * block), 1, 1}
		b.rt.EnqueueLaunchKernel(b.Queue, &upper, grid, local, &args)
	}
	for diagonal := 0; diagonal < blocks-1; diagonal++ {
		args := nativeNWLowerArgs{
			nativeNWArgs{b.DReference, b.DInputItemSets, int32(b.Col), int32(b.Penalty), int32(diagonal)},
			int32(blocks), int32(block)}
		grid := [3]uint32{uint32((blocks - 1 - diagonal) * block), 1, 1}
		b.rt.EnqueueLaunchKernel(b.Queue, &lower, grid, local, &args)
	}
}

func (b *Benchmark) runKernel1() {
	workSize := b.Col - 1
	offsetR := 0
	offsetC := 0
	blockWidth := workSize / b.BlockSize

	for blk := 1; blk <= workSize/b.BlockSize; blk++ {
		globalSize := [3]uint32{uint32(b.BlockSize * blk), 1, 1}
		localSize := [3]uint16{uint16(b.BlockSize), 1, 1}

		args := KernelArgs{
			Reference:          b.DReference,
			InputItemSets:      b.DInputItemSets,
			OutputItemSets:     b.DOutputItemSets,
			LocalInputItemSets: gpuruntime.LocalPtr((b.BlockSize + 1) * (b.BlockSize + 1) * 4),
			LocalReference:     gpuruntime.LocalPtr(b.BlockSize * b.BlockSize * 4),
			Cols:               int32(b.Col),
			Penalty:            int32(b.Penalty),
			Blk:                int32(blk),
			BlockSize:          int32(b.BlockSize),
			BlockWidth:         int32(blockWidth),
			WorkSize:           int32(workSize),
			OffsetR:            int32(offsetR),
			OffsetC:            int32(offsetC),
		}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel1, globalSize, localSize, &args)
	}
}

func (b *Benchmark) runKernel2() {
	workSize := b.Col - 1
	offsetR := 0
	offsetC := 0
	blockWidth := workSize / b.BlockSize

	for blk := blockWidth - 1; blk >= 1; blk-- {
		globalSize := [3]uint32{uint32(b.BlockSize * blk), 1, 1}
		localSize := [3]uint16{uint16(b.BlockSize), 1, 1}

		args := KernelArgs{
			Reference:          b.DReference,
			InputItemSets:      b.DInputItemSets,
			OutputItemSets:     b.DOutputItemSets,
			LocalInputItemSets: gpuruntime.LocalPtr((b.BlockSize + 1) * (b.BlockSize + 1) * 4),
			LocalReference:     gpuruntime.LocalPtr(b.BlockSize * b.BlockSize * 4),
			Cols:               int32(b.Col),
			Penalty:            int32(b.Penalty),
			Blk:                int32(blk),
			BlockSize:          int32(b.BlockSize),
			BlockWidth:         int32(blockWidth),
			WorkSize:           int32(workSize),
			OffsetR:            int32(offsetR),
			OffsetC:            int32(offsetC),
		}
		b.rt.EnqueueLaunchKernel(b.Queue, b.kernel2, globalSize, localSize, &args)
	}
}

// Verify verifies
func (b *Benchmark) verify() error {
	b.cpuNW()

	for i := 0; i < b.Row; i++ {
		for j := 0; j < b.Col; j++ {
			if b.OutputItemSets[i*b.Col+j] != b.InputItemSets[i*b.Col+j] {
				return fmt.Errorf(
					"mismatch at (%d,%d), expected %d, but got %d\n",
					i, j, b.InputItemSets[i*b.Col+j],
					b.OutputItemSets[i*b.Col+j])
			}
		}
	}

	return nil
}

func (b *Benchmark) cpuNW() {
	for i := 1; i < b.Row; i++ {
		for j := 1; j < b.Col; j++ {
			leftPenalty := b.InputItemSets[i*b.Col+(j-1)] - int32(b.Penalty)
			topPenalty := b.InputItemSets[(i-1)*b.Col+j] - int32(b.Penalty)
			refValue := b.Reference[i*b.Col+j]
			diagPenalty := b.InputItemSets[(i-1)*b.Col+(j-1)] + refValue

			max := leftPenalty
			if topPenalty > max {
				max = topPenalty
			}
			if diagPenalty > max {
				max = diagPenalty
			}

			b.InputItemSets[i*b.Col+j] = max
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
				dst = b.OutputItemSets
			}
			b.Readbacks[i].Buffer = benchmarks.Download(b.rt, b.Queue, b.Readbacks[i].Source, binary.Size(dst))
		}
		b.Phase = 3
	case 3:
		for _, copy := range b.Readbacks {
			var dst any
			switch copy.Target {
			case 0:
				dst = b.OutputItemSets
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
