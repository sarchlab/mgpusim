package cuissue

import (
	"embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed cu_*.hsaco
var programs embed.FS

const sentinel = ^uint32(0)
const statusWordsPerGroup = 32

type State struct {
	benchmarks.Progress
	Parameters
	Context                      rt.Context
	Queue                        rt.CommandQueue
	GPUs                         []int
	Arch                         arch.Type
	Unified                      bool
	Data, Status                 rt.Ptr
	DataReadback, StatusReadback rt.HostBuffer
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

func (b *Benchmark) allocate(bytes int) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, uint64(bytes))
	}
	return b.runtime.AllocateMemory(b.Context, uint64(bytes))
}

func (b *Benchmark) dataWords(g geometry) int {
	if b.Family == VMem {
		return ringWords * g.groups
	}
	return 1
}

func (b *Benchmark) initialData(g geometry) []uint32 {
	data := make([]uint32, b.dataWords(g))
	read := b.Family == VMem && (b.Operation == "read" || b.Operation == "control_read")
	for i := range data {
		data[i] = sentinel
		if read {
			data[i] = 4 * uint32(i)
		}
	}
	return data
}

func (b *Benchmark) submit(g geometry) error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("%s requires -arch cdna3 and one GPU", b.Family)
	}
	object, err := programs.ReadFile(b.Family + ".hsaco")
	if err != nil {
		return err
	}
	kernel := insts.LoadKernelCodeObjectFromBytes(object, g.symbol)
	if kernel == nil {
		return fmt.Errorf("missing gfx942 kernel %s", g.symbol)
	}

	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	data := b.initialData(g)
	status := make([]uint32, g.groups*statusWordsPerGroup)
	for i := range status {
		status[i] = sentinel
	}
	b.Data = b.allocate(4 * len(data))
	b.Status = b.allocate(4 * len(status))
	b.Upload(b.runtime, b.Queue, b.Data, data)
	b.Upload(b.runtime, b.Queue, b.Status, status)
	args := struct {
		Data, Status                                    rt.Ptr
		Rounds, InstructionStride, GroupStride, Padding uint32
	}{b.Data, b.Status, uint32(g.rounds), uint32(g.intra), uint32(g.inter), 0}
	grid := [3]uint32{uint32(g.groups * g.block), 1, 1}
	block := [3]uint16{uint16(g.block), 1, 1}
	b.runtime.EnqueueLaunchKernel(b.Queue, kernel, grid, block, &args)
	return nil
}

func (b *Benchmark) verify(g geometry) error {
	status := make([]uint32, g.groups*statusWordsPerGroup)
	if err := benchmarks.Read(b.runtime, b.StatusReadback, status); err != nil {
		return err
	}
	for i, v := range status {
		want := sentinel
		group, wave := i/statusWordsPerGroup, i%statusWordsPerGroup
		if wave < g.block/64 {
			want = b.status(g, group, wave)
		}
		if v != want {
			return fmt.Errorf("%s status[%d] mismatch: got %#x, want %#x", g.symbol, i, v, want)
		}
	}
	got := make([]uint32, b.dataWords(g))
	if err := benchmarks.Read(b.runtime, b.DataReadback, got); err != nil {
		return err
	}
	want := b.initialData(g)
	if b.Family == VMem && b.Operation == "write" {
		for group := range g.groups {
			for r := range g.rounds {
				for j := range g.k {
					i := group*ringWords + ((r*g.inter)%(ringWords*4)+j*g.intra)/4
					want[i] = uint32(r + 1)
				}
			}
		}
	}
	for i, v := range got {
		if v != want[i] {
			return fmt.Errorf("%s payload[%d] mismatch: got %#x, want %#x", g.symbol, i, v, want[i])
		}
	}
	log.Printf("%s verified", g.symbol)
	return nil
}

func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.runtime); err != nil {
		return err
	}
	g, err := b.geometry()
	if err != nil {
		return err
	}
	switch b.Phase {
	case 0:
		if err := b.submit(g); err != nil {
			return err
		}
		b.Phase = 1
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.DataReadback = benchmarks.Download(b.runtime, b.Queue, b.Data, b.dataWords(g)*4)
		b.StatusReadback = benchmarks.Download(b.runtime, b.Queue, b.Status, g.groups*statusWordsPerGroup*4)
		b.Phase = 2
	case 2:
		if err := b.verify(g); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
