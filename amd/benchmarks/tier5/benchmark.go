package tier5

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// State holds only the host continuation. Once submitted, Runtime owns the
// queued dispatches and transfers. No files are needed to resume that work.
type State struct {
	benchmarks.Progress
	Parameters
	Bundle, PlanSHA256, ExpectedSHA256 string
	TokenLimit                         int
	Arch                               arch.Type
	Ctx                                rt.Context
	Queue                              rt.CommandQueue
	GPUs                               []int
	Unified                            bool
	TokensPtr, LogitsPtr               rt.Ptr
	TokensHost, LogitsHost             rt.HostBuffer
	Vocab                              int
	Tokens                             []int32
	Expected                           Expectation
}

type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	runtime *rt.Runtime
}

func NewBenchmark(r *rt.Runtime) *Benchmark {
	s := &State{Ctx: r.Init()}
	return &Benchmark{State: s, Checkpoint: benchmarks.NewCheckpoint(s, nil), runtime: r}
}

func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }
func (b *Benchmark) SetUnifiedMemory()   { b.Unified = true }

func (b *Benchmark) allocate(buffers []buffer) (map[string]rt.Ptr, error) {
	allocate := b.runtime.AllocateMemory
	if b.Unified {
		allocate = b.runtime.AllocateUnifiedMemory
	}
	ptrs := make(map[string]rt.Ptr)
	for _, buf := range buffers {
		addr := allocate(b.Ctx, uint64(buf.Bytes))
		ptrs[buf.Name] = addr
		switch {
		case buf.File != "":
			data, err := os.ReadFile(filepath.Join(b.Bundle, buf.File))
			if err != nil {
				return nil, err
			}
			if len(data) != buf.Bytes || fmt.Sprintf("%x", sha256.Sum256(data)) != buf.SHA256 {
				return nil, fmt.Errorf("wrong size or SHA256 for %s", buf.File)
			}
			b.Upload(b.runtime, b.Queue, addr, data)
		case buf.Zero:
			b.Upload(b.runtime, b.Queue, addr, make([]byte, buf.Bytes))
		}
	}
	return ptrs, nil
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("inference requires one gfx942 GPU")
	}
	p, err := b.readPlan()
	if err != nil {
		return err
	}
	n := p.Generated
	if b.TokenLimit > 0 {
		n = b.TokenLimit
	}
	b.Vocab = p.Vocab
	b.Tokens = make([]int32, n*p.Batch)
	if b.Verification {
		if err := b.loadExpected(p); err != nil {
			return err
		}
	}
	b.runtime.SelectGPU(b.Ctx, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Ctx)
	ptrs, err := b.allocate(p.Buffers)
	if err != nil {
		return err
	}
	b.TokensPtr, b.LogitsPtr = ptrs["tokens"], ptrs["logits"]
	return b.enqueue(p.Launches, ptrs, n)
}

func (b *Benchmark) enqueue(launches []launch, ptrs map[string]rt.Ptr, n int) error {
	// The same Tensile entry can recur hundreds of times. Keep just its
	// instructions, not the containing library's entire .text section.
	type key struct {
		object, kernel string
		lds            uint32
		argBytes       int
	}
	entries := make(map[key]*insts.KernelCodeObject)
	for i, l := range launches {
		if l.Step >= n {
			break
		}
		args, err := l.Arguments(ptrs)
		if err != nil {
			return fmt.Errorf("dispatch %d (%s): %w", i, l.Op, err)
		}
		k := key{l.ObjectSHA256, l.Kernel, l.DynamicLDS, len(args)}
		co := entries[k]
		if co == nil {
			co, err = l.Code(filepath.Join(b.Bundle, "images"))
			if err != nil {
				return fmt.Errorf("dispatch %d (%s): %w", i, l.Op, err)
			}
			co.Data = bytes.Clone(co.Data)
			entries[k] = co
		}
		b.runtime.EnqueueLaunchKernel(b.Queue, co, l.Grid, l.Workgroup, &args)
	}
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
		n := len(b.Tokens)
		b.TokensHost = benchmarks.Download(b.runtime, b.Queue, b.TokensPtr, 4*n)
		if b.Verification {
			b.LogitsHost = benchmarks.Download(b.runtime, b.Queue, b.LogitsPtr, 2*n*b.Vocab)
		}
		b.Phase = 2
	case 2:
		if err := benchmarks.Read(b.runtime, b.TokensHost, b.Tokens); err != nil {
			return err
		}
		if b.Verification {
			raw := make([]byte, b.LogitsHost.ByteSize)
			if err := benchmarks.Read(b.runtime, b.LogitsHost, raw); err != nil {
				return err
			}
			if err := b.verify(raw); err != nil {
				return fmt.Errorf("verification failed: %w", err)
			}
		}
		b.Ended = true
	}
	return nil
}
