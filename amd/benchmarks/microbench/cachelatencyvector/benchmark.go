// Package cachelatencyvector runs the gfx942 vector byte-offset pointer chase
// from GPU Benchmarks. A single wave primes the chain, then a second dispatch
// repeats the chase from the same starting node using the same lane count.
package cachelatencyvector

import (
	_ "embed"
	"fmt"
	"log"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/internal/pointerchase"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed kernels_gfx942.hsaco
var kernelBytes []byte

// Parameters describes the allocation and both launches.
type Parameters struct {
	ArrayBytes, CachelineBytes int
	MeasureLaps, NumAccesses   int // zero NumAccesses derives the timed length
	ActiveLanes, Seed          int
	InitialState, CopyTarget   string
}

// DefaultParameters matches an upstream run without parameter overrides.
func DefaultParameters() Parameters {
	return Parameters{ArrayBytes: 2 << 20, CachelineBytes: 64, MeasureLaps: 4, ActiveLanes: 1, Seed: 42}
}

func (p Parameters) validate() error {
	if p.ArrayBytes < 1 || uint64(p.ArrayBytes) > 1<<32 || p.ArrayBytes%4 != 0 ||
		p.CachelineBytes < 1 || uint64(p.CachelineBytes) > math.MaxUint32 ||
		p.CachelineBytes%4 != 0 || p.ArrayBytes/p.CachelineBytes < 2 {
		return fmt.Errorf("require word-aligned sizes, at least two nodes, and at most 4 GiB of addressable bytes")
	}
	if p.ActiveLanes != 1 && p.ActiveLanes != 64 {
		return fmt.Errorf("active lanes must be 1 or 64")
	}
	if p.MeasureLaps < 1 || uint64(p.MeasureLaps) > math.MaxUint32 ||
		p.NumAccesses < 0 || uint64(p.NumAccesses) > math.MaxUint32 || p.Seed < 0 || uint64(p.Seed) > math.MaxUint32 {
		return fmt.Errorf("require positive uint32 measure-laps and uint32 num-accesses and seed")
	}
	if p.InitialState != "" || p.CopyTarget != "" {
		if (p.InitialState != "gpu_written" && p.InitialState != "swept") || (p.CopyTarget != "same" && p.CopyTarget != "other") {
			return fmt.Errorf("overwrite requires initial-state gpu_written or swept and copy-target same or other")
		}
		if p.ActiveLanes != 1 || p.CachelineBytes != 128 || p.ArrayBytes%(256*128) != 0 || p.NumAccesses < 1 {
			return fmt.Errorf("overwrite requires one lane, 128-byte spacing, a multiple of 32 KiB, and explicit num-accesses")
		}
	}
	return nil
}

func (p Parameters) lengths(nodes int) (primer, timed uint32) {
	primer = uint32(min(nodes, max(1, (256<<20)/p.CachelineBytes)))
	if p.NumAccesses > 0 {
		return primer, uint32(p.NumAccesses)
	}
	count := min(uint64(16000000), max(uint64(131072), uint64(p.MeasureLaps)*uint64(nodes)))
	if count%uint64(nodes) == 0 {
		count++
	}
	return primer, uint32(count)
}

type kernelArgs struct {
	Chain    gpuruntime.Ptr
	Offset   uint32
	Accesses uint32
	Result   gpuruntime.Ptr
}

// State holds the small host continuation. After submission the runtime owns
// the staged chain and both dispatches; verification only needs two offsets.
type State struct {
	benchmarks.Progress
	Parameters
	Arch             arch.Type
	GPUs             []int
	UseUnifiedMemory bool
	Context          gpuruntime.Context
	Queue            gpuruntime.CommandQueue
	Result           gpuruntime.Ptr
	Expected         [2]uint32
	Readback         gpuruntime.HostBuffer
}

// Benchmark runs the primer and measured dispatch in one in-order queue.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime
}

func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	s := &State{Parameters: DefaultParameters(), Context: rt.Init()}
	return &Benchmark{State: s, Checkpoint: benchmarks.NewCheckpoint(s, nil), rt: rt}
}

func (b *Benchmark) SelectGPU(gpus []int) { b.GPUs = gpus }
func (b *Benchmark) SetUnifiedMemory()    { b.UseUnifiedMemory = true }

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("cache_latency_vector requires one gfx942 GPU (-arch cdna3 -gpu mi300x)")
	}
	if err := b.Parameters.validate(); err != nil {
		return err
	}
	co := insts.LoadKernelCodeObjectFromBytes(kernelBytes, "vector_pointer_chase_kernel")
	if co == nil {
		return fmt.Errorf("vector_pointer_chase_kernel missing from the embedded gfx942 object")
	}
	b.rt.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	alloc := b.rt.AllocateMemory
	if b.UseUnifiedMemory {
		alloc = b.rt.AllocateUnifiedMemory
	}
	nodes := b.ArrayBytes / b.CachelineBytes
	order := pointerchase.ShuffledOrdinals(nodes, uint32(b.Seed))
	chain := make([]uint32, b.ArrayBytes/4)
	spacing := uint32(b.CachelineBytes)
	for i, ordinal := range order {
		chain[ordinal*spacing/4] = order[(i+1)%nodes] * spacing
	}
	chainAddr := alloc(b.Context, uint64(b.ArrayBytes))
	primer, timed := b.lengths(nodes)
	if b.InitialState == "" {
		b.Upload(b.rt, b.Queue, chainAddr, chain)
		b.initOutput(alloc)
	} else {
		if err := b.prepareOverwrite(alloc, chainAddr, chain); err != nil {
			return err
		}
		primer = timed
	}
	for i, count := range [2]uint32{primer, timed} {
		b.Expected[i] = order[count%uint32(nodes)] * spacing
		args := kernelArgs{chainAddr, order[0] * spacing, count, b.Result + gpuruntime.Ptr(i*b.ActiveLanes*4)}
		b.rt.EnqueueLaunchKernel(b.Queue, co, [3]uint32{uint32(b.ActiveLanes), 1, 1},
			[3]uint16{uint16(b.ActiveLanes), 1, 1}, &args)
	}
	return nil
}

func (b *Benchmark) initOutput(alloc func(gpuruntime.Context, uint64) gpuruntime.Ptr) {
	output := make([]uint32, 2*b.ActiveLanes)
	for i := range output {
		output[i] = math.MaxUint32
	}
	b.Result = alloc(b.Context, uint64(len(output)*4))
	b.Upload(b.rt, b.Queue, b.Result, output)
}

func (b *Benchmark) verify() error {
	output := make([]uint32, 2*b.ActiveLanes)
	if err := benchmarks.Read(b.rt, b.Readback, output); err != nil {
		return err
	}
	for lane := 0; lane < b.ActiveLanes; lane++ {
		primer, measured := output[lane], output[b.ActiveLanes+lane]
		if primer != b.Expected[0] || measured != b.Expected[1] {
			return fmt.Errorf("lane %d terminal offset mismatch: first %d (want %d), second %d (want %d)",
				lane, primer, b.Expected[0], measured, b.Expected[1])
		}
	}
	log.Printf("Passed! %d lane(s), first offset %d, second offset %d", b.ActiveLanes, b.Expected[0], b.Expected[1])
	return nil
}

// Step advances one drained host phase of the benchmark.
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
		b.Readback = benchmarks.Download(b.rt, b.Queue, b.Result, 2*b.ActiveLanes*4)
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
