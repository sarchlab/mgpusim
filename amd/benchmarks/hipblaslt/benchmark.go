package hipblaslt

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// State retains only the host continuation. Once the launches are enqueued,
// the runtime owns immutable snapshots and no catalog is needed to verify.
type State struct {
	benchmarks.Progress
	Parameters
	Catalog string
	Arch    arch.Type
	Context rt.Context
	Queue   rt.CommandQueue
	GPUs    []int
	Unified bool
	Result  rt.Ptr
	Output  rt.HostBuffer
}

type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	runtime *rt.Runtime
}

func NewBenchmark(r *rt.Runtime) *Benchmark {
	s := &State{Context: r.Init()}
	return &Benchmark{State: s, Checkpoint: benchmarks.NewCheckpoint(s, nil), runtime: r}
}

func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }
func (b *Benchmark) SetUnifiedMemory()   { b.Unified = true }

func (b *Benchmark) alloc(size uint64) rt.Ptr {
	allocate := b.runtime.AllocateMemory
	if b.Unified {
		allocate = b.runtime.AllocateUnifiedMemory
	}
	return allocate(b.Context, size)
}

func (b *Benchmark) stage(data []byte) rt.Ptr {
	return b.stageWithTail(data, 0)
}

func (b *Benchmark) stageWithTail(data []byte, tail int) rt.Ptr {
	buf := b.alloc(uint64(len(data) + tail))
	b.Upload(b.runtime, b.Queue, buf, data)
	return buf
}

func (p Parameters) resultBytes() int {
	m, n, _ := p.dimensions()
	return m * n * p.BatchCount * librarydata.ByteWidth(p.outputType())
}

func (b *Benchmark) prepareBuffers(s *solution) map[string]rt.Ptr {
	m, n, k := b.dimensions()
	out := b.outputType()
	buf := map[string]rt.Ptr{}
	tailA, tailB := s.inputTailBytes()
	buf["A"] = b.stageWithTail(librarydata.Input(b.DType, m*k*b.BatchCount, 1, 0), tailA)
	buf["B"] = b.stageWithTail(librarydata.Input(b.DType, n*k*b.BatchCount, 2, 0), tailB)
	buf["D"] = b.stage(make([]byte, b.resultBytes()))
	if b.Epilogue != "none" {
		buf["bias"] = b.stage(librarydata.Input(out, n, 3, 0))
	}
	if b.DType == "fp8" {
		one := binary.LittleEndian.AppendUint32(nil, math.Float32bits(1))
		buf["scale_a"] = b.stage(one)
		buf["scale_b"] = b.stage(one)
	}
	buf["workspace"] = b.alloc(s.WorkspaceBytes)
	// The internal reduction counters must start clear. Do not assume
	// that a page recycled by an earlier upload still contains zeros.
	if s.SynchronizerBytes != 0 {
		buf["synchronizer"] = b.stage(make([]byte, s.SynchronizerBytes))
	}
	if s.StreamKFlagsBytes != 0 {
		buf["stream_k_flags"] = b.stage(make([]byte, s.StreamKFlagsBytes))
	}
	b.Result = buf["D"]
	return buf
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("hipblaslt_gemm requires one gfx942 GPU")
	}
	s, err := b.lookup()
	if err != nil {
		return err
	}
	co, err := s.Code(b.Catalog)
	if err != nil {
		return err
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	args, err := s.Arguments(b.prepareBuffers(s))
	if err != nil {
		return err
	}
	b.runtime.EnqueueLaunchKernel(b.Queue, co, s.Grid, s.Workgroup, &args)
	return nil
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.runtime); err != nil {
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
		b.Output = benchmarks.Download(b.runtime, b.Queue, b.Result, b.resultBytes())
		b.Phase = 2
	case 2:
		got := make([]byte, b.resultBytes())
		if err := benchmarks.Read(b.runtime, b.Output, got); err != nil {
			return err
		}
		if err := b.verify(got); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}

// Tensile can load a complete edge tile before masking unused values.
// Reserve the maximum trailing offset with the original strides. Neither
// the logical matrix shapes nor the bytes uploaded for each input change.
func (s *solution) inputTailBytes() (int, int) {
	m, n, k := s.dimensions()
	extraM := tileRemainder(m, s.tileM)
	extraN := tileRemainder(n, s.tileN)
	extraK := tileRemainder(k, s.depthU)

	a := extraM*k + extraK // A is stored as M rows of K elements.
	if s.Transpose[0] == 'T' {
		a = extraK*m + extraM
	}
	b := extraK*n + extraN // B is stored as K rows of N elements.
	if s.Transpose[1] == 'T' {
		b = extraN*k + extraK
	}
	width := librarydata.ByteWidth(s.DType)
	return a * width, b * width
}

func tileRemainder(size, tile int) int {
	return (tile - size%tile) % tile
}
