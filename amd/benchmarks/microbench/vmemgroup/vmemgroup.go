// Package vmemgroup runs the single-wave gfx942 grouped load/store benchmark.
package vmemgroup

import (
	_ "embed"
	"fmt"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed vmem_group.hsaco
var object []byte

const ringWords = 512 * 1024 / 4

type Parameters struct {
	Operation                                string
	OpsPerGroup, NumGroups                   int
	InstructionStrideBytes, GroupStrideBytes int
}

func (p Parameters) validate() error {
	if p.Operation != "load" && p.Operation != "store" {
		return fmt.Errorf("unsupported operation %q", p.Operation)
	}
	if (p.OpsPerGroup < 1 || p.OpsPerGroup > 16) && p.OpsPerGroup != 32 && p.OpsPerGroup != 64 {
		return fmt.Errorf("unsupported ops-per-group %d", p.OpsPerGroup)
	}
	if !slices.Contains([]int{64, 128, 256, 512}, p.NumGroups) ||
		!slices.Contains([]int{0, 4, 8, 16, 128}, p.InstructionStrideBytes) ||
		!slices.Contains([]int{0, 8192}, p.GroupStrideBytes) {
		return fmt.Errorf("unsupported group count or strides: %+v", p)
	}
	return nil
}

type State struct {
	benchmarks.Progress
	Parameters
	Context      rt.Context
	Queue        rt.CommandQueue
	GPUs         []int
	Arch         arch.Type
	Unified      bool
	Data, Output rt.Ptr
	Readback     rt.HostBuffer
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

func (b *Benchmark) SetUnifiedMemory() { b.Unified = true }

func (b *Benchmark) allocate(size int) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, uint64(size))
	}
	return b.runtime.AllocateMemory(b.Context, uint64(size))
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 {
		return fmt.Errorf("vmem_group requires gfx942")
	}
	if err := b.validate(); err != nil {
		return err
	}
	name := fmt.Sprintf("vmem_%s_k%d", b.Operation, b.OpsPerGroup)
	code := insts.LoadKernelCodeObjectFromBytes(object, name)
	if code == nil {
		return fmt.Errorf("missing kernel %s", name)
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	data := make([]uint32, ringWords)
	for i := range data {
		data[i] = ^uint32(0)
	}
	b.Data = b.allocate(len(data) * 4)
	if b.Operation == "load" {
		for i := range data {
			data[i] = uint32(i + 1)
		}
		out := make([]uint32, 64*b.OpsPerGroup)
		for i := range out {
			out[i] = ^uint32(0)
		}
		b.Output = b.allocate(len(out) * 4)
		b.Upload(b.runtime, b.Queue, b.Output, out)
	}
	b.Upload(b.runtime, b.Queue, b.Data, data)
	args := struct {
		Data, Output                  rt.Ptr
		Groups, Intra, Inter, Padding uint32
	}{b.Data, b.Output, uint32(b.NumGroups), uint32(b.InstructionStrideBytes), uint32(b.GroupStrideBytes), 0}
	b.runtime.EnqueueLaunchKernel(b.Queue, code, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &args)
	return nil
}

func (b *Benchmark) index(group, slot int) int {
	return ((group*b.GroupStrideBytes + slot*b.InstructionStrideBytes) / 4) % ringWords
}

func (b *Benchmark) verify() error {
	got := make([]uint32, b.Readback.ByteSize/4)
	if err := b.runtime.ReadHost(b.Readback, got); err != nil {
		return err
	}
	want := make([]uint32, len(got))
	if b.Operation == "load" {
		for i := range want {
			want[i] = uint32(1 + b.index(b.NumGroups-1, i%b.OpsPerGroup))
		}
	} else {
		for i := range want {
			want[i] = ^uint32(0)
		}
		for g := range b.NumGroups {
			for op := range b.OpsPerGroup {
				want[b.index(g, op)] = uint32(g + 1)
			}
		}
	}
	for i, v := range got {
		if v != want[i] {
			return fmt.Errorf("word %d: got %#x, want %#x", i, v, want[i])
		}
	}
	return b.runtime.FreeMemory(b.Context, b.Readback.Address)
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
		ptr, size := b.Data, ringWords*4
		if b.Operation == "load" {
			ptr, size = b.Output, 64*b.OpsPerGroup*4
		}
		b.Readback = benchmarks.Download(b.runtime, b.Queue, ptr, size)
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
