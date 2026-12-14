package globalmemoryconcurrency

import (
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const sweepBytes = 768 << 20

// OverwriteParameters specifies the target history before two identical reads.
type OverwriteParameters struct {
	PayloadMiB                     int
	Grid, InitialState, CopyTarget string
}

func (p OverwriteParameters) Validate() error {
	if p.PayloadMiB < 48 || p.PayloadMiB > 112 || p.PayloadMiB%8 != 0 {
		return fmt.Errorf("payload-mib must be 48 through 112 in increments of 8")
	}
	if p.Grid != "cfd5" && p.Grid != "fixed8" {
		return fmt.Errorf("unsupported read grid %q", p.Grid)
	}
	if p.InitialState != "gpu_written" && p.InitialState != "swept" {
		return fmt.Errorf("unsupported initial-state %q", p.InitialState)
	}
	if p.CopyTarget != "same" && p.CopyTarget != "other" {
		return fmt.Errorf("unsupported copy-target %q", p.CopyTarget)
	}
	return nil
}

type overwriteState struct {
	benchmarks.Progress
	OverwriteParameters
	Context        rt.Context
	Queue          rt.CommandQueue
	GPUs           []int
	Arch           arch.Type
	Unified        bool
	Status         rt.Ptr
	StatusWords    int
	StatusReadback rt.HostBuffer
}

type Overwrite struct {
	*overwriteState
	benchmarks.Checkpoint[overwriteState]
	runtime *rt.Runtime
}

func NewOverwrite(r *rt.Runtime) *Overwrite {
	s := &overwriteState{Context: r.Init()}
	return &Overwrite{s, benchmarks.NewCheckpoint(s, nil), r}
}

func (b *Overwrite) SelectGPU(ids []int) { b.GPUs = ids }
func (b *Overwrite) SetUnifiedMemory()   { b.Unified = true }

func (b *Overwrite) allocate(n int) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, uint64(n))
	}
	return b.runtime.AllocateMemory(b.Context, uint64(n))
}

// enqueueStream uses the same 32-byte kernarg layout for preparation and both reads.
func (b *Overwrite) enqueueStream(name string, data, status rt.Ptr, n int, g geometry, seed uint32) error {
	object, err := objects.ReadFile(name + ".hsaco")
	if err != nil {
		return err
	}
	code := insts.LoadKernelCodeObjectFromBytes(object, name)
	if code == nil {
		return fmt.Errorf("missing kernel %q", name)
	}
	args := struct {
		Data, Status                       rt.Ptr
		Words, FirstLimit, StepWords, Seed uint32
	}{data, status, uint32(n / 4), uint32(g.firstLimit), uint32(g.stepWords), seed}
	grid := [3]uint32{uint32(g.groups * blockSize), 1, 1}
	b.runtime.EnqueueLaunchKernel(b.Queue, code, grid, [3]uint16{blockSize, 1, 1}, &args)
	return nil
}

func (b *Overwrite) submit() error {
	if err := b.Validate(); err != nil {
		return err
	}
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("h2d_overwrite requires one CDNA3 GPU")
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	n := b.PayloadMiB << 20
	prep, _ := streamGeometry(n, "cfd5")
	sweep, _ := streamGeometry(sweepBytes, "cfd5")
	probe, _ := streamGeometry(n, b.Grid)
	target, other, scratch := b.allocate(n), b.allocate(n), b.allocate(sweepBytes)
	b.StatusWords = (prep.groups + sweep.groups + 2*probe.groups) * statusWordsPerGroup
	b.Status = b.allocate(b.StatusWords * 4)
	status := make([]uint32, b.StatusWords)
	for i := range status {
		status[i] = sentinel
	}
	b.Upload(b.runtime, b.Queue, b.Status, status)
	at := func(groups int) rt.Ptr { return b.Status + rt.Ptr(groups*statusWordsPerGroup*4) }
	dst := other
	seed := uint32(0)
	if b.CopyTarget == "same" {
		dst = target
		seed = 1
	}
	if err := b.enqueueStream("h2d_prepare", target, b.Status, n, prep, seed); err != nil {
		return err
	}
	if b.InitialState == "swept" {
		if err := b.enqueueStream("h2d_prepare", scratch, at(prep.groups), sweepBytes, sweep, 0); err != nil {
			return err
		}
	}
	host := make([]uint32, n/4)
	for i := range host {
		host[i] = payloadValue(i)
	}
	b.Upload(b.runtime, b.Queue, dst, host)
	for i := range 2 {
		statusPtr := at(prep.groups + sweep.groups + i*probe.groups)
		if err := b.enqueueStream("global_memory_read", target, statusPtr, n, probe, 0); err != nil {
			return err
		}
	}
	return nil
}

func (b *Overwrite) Step() error {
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
		b.Phase++
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.StatusReadback = benchmarks.Download(b.runtime, b.Queue, b.Status, 4*b.StatusWords)
		b.Phase++
	case 2:
		words := make([]uint32, b.StatusWords)
		if err := benchmarks.Read(b.runtime, b.StatusReadback, words); err != nil {
			return err
		}
		if err := b.checkStatus(words); err != nil {
			return err
		}
		log.Print("h2d_overwrite verified")
		b.Ended = true
	}
	return nil
}

func (p OverwriteParameters) checkStatus(words []uint32) error {
	prep, _ := streamGeometry(p.PayloadMiB<<20, "cfd5")
	sweep, _ := streamGeometry(sweepBytes, "cfd5")
	for i, v := range words {
		group := i / statusWordsPerGroup
		unwritten := p.InitialState == "gpu_written" && group >= prep.groups && group < prep.groups+sweep.groups
		want := sentinel
		if !unwritten && i%statusWordsPerGroup < blockSize/waveSize {
			want = 0
		}
		if v != want {
			return fmt.Errorf("verification word %d: got %#x, want %#x", i, v, want)
		}
	}
	return nil
}
