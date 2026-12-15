package stridedstore

import (
	"bytes"
	"embed"
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed *.hsaco
var objects embed.FS

// State holds configuration and the checkpointable readback continuation.
type State struct {
	benchmarks.Progress
	Parameters
	Context          gpuruntime.Context
	Queue            gpuruntime.CommandQueue
	Staging          gpuruntime.HostBuffer
	Output           gpuruntime.Ptr
	ReadOffset       int
	GPUs             []int
	Arch             arch.Type
	UseUnifiedMemory bool
}

// Benchmark launches one global-store kernel and can verify the whole allocation.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime
}

// NewBenchmark returns a benchmark with the gfx942 native defaults.
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	s := &State{Parameters: Defaults(), Context: rt.Init()}
	return &Benchmark{State: s, Checkpoint: benchmarks.NewCheckpoint(s, nil), rt: rt}
}

func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }
func (b *Benchmark) SetUnifiedMemory()   { b.UseUnifiedMemory = true }

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 {
		return fmt.Errorf("strided_store requires gfx942; run with -arch cdna3 -gpu mi300x")
	}
	if err := b.Validate(); err != nil {
		return err
	}
	name := "strided_store"
	if b.Sweep == "tile" {
		name += "_tile"
		if b.LaneOrder == "interleave" {
			name += "_interleave"
		}
	} else if b.CachePolicy == "NT" {
		name += "_nt"
	}
	obj, err := objects.ReadFile(name + ".hsaco")
	if err != nil {
		return err
	}
	code := insts.LoadKernelCodeObjectFromBytes(obj, "strided_store")
	if code == nil {
		return fmt.Errorf("failed to load strided_store")
	}
	b.rt.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	if err := b.initializeMemory(); err != nil {
		return err
	}
	threads := b.NumWaves * waveSize
	grid, group := [3]uint32{uint32(threads), 1, 1}, [3]uint16{uint16(threads), 1, 1}
	if b.Sweep == "tile" {
		args := struct {
			Output                             gpuruntime.Ptr
			RowStride, Pitch, Writes, LogWidth uint32
		}{b.Output, uint32(b.RowStrideBytes), uint32(b.pitch()), uint32(b.WritesPerLane), b.LogWidth()}
		b.rt.EnqueueLaunchKernel(b.Queue, code, grid, group, &args)
		return nil
	}
	args := struct {
		Output                gpuruntime.Ptr
		Stride, Pitch, Writes uint32
	}{b.Output, uint32(b.LaneStrideBytes), uint32(b.pitch()), uint32(b.WritesPerLane)}
	b.rt.EnqueueLaunchKernel(b.Queue, code, grid, group, &args)
	return nil
}

func (b *Benchmark) initializeMemory() error {
	size := b.size()
	allocation := size
	const mask = (2 << 20) - 1
	if b.Sweep == "page" {
		allocation += mask
	}
	if b.UseUnifiedMemory {
		b.Output = b.rt.AllocateUnifiedMemory(b.Context, uint64(allocation))
	} else {
		b.Output = b.rt.AllocateMemory(b.Context, uint64(allocation))
	}
	if b.Sweep == "page" {
		b.Output = (b.Output + mask) &^ gpuruntime.Ptr(mask)
	}
	if b.Output%lineBytes != 0 {
		return fmt.Errorf("output address %#x is not 128-byte aligned", b.Output)
	}

	// Reuse one staging allocation even when private waves span hundreds of MiB.
	chunk := min(size, 2<<20)
	b.Staging = b.rt.AllocateHostBuffer(b.Queue, chunk)
	if err := b.rt.WriteHost(b.Staging, bytes.Repeat([]byte{0xff}, chunk)); err != nil {
		return err
	}
	for offset := 0; offset < size; offset += chunk {
		b.rt.EnqueueMemCopyH2D(b.Queue, b.Output+gpuruntime.Ptr(offset), b.Staging.Address, min(chunk, size-offset))
	}
	return nil
}

func (b *Benchmark) readback() gpuruntime.HostBuffer {
	buf := b.Staging
	buf.ByteSize = min(buf.ByteSize, b.size()-b.ReadOffset)
	return buf
}

func (b *Benchmark) finish() error {
	if err := b.rt.FreeMemory(b.Context, b.Staging.Address); err != nil {
		return err
	}
	b.Ended = true
	return nil
}

// Step drains setup and dispatch before reusing the staging allocation for readback.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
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
			return b.finish()
		}
		b.Phase = 2
	case 2:
		buf := b.readback()
		words := make([]uint32, buf.ByteSize/wordBytes)
		if err := b.rt.ReadHost(buf, words); err != nil {
			return err
		}
		if err := b.verifyWords(b.ReadOffset, words); err != nil {
			return err
		}
		b.ReadOffset += buf.ByteSize
		if b.ReadOffset == b.size() {
			log.Printf("Verified %d dwords against CPU", b.size()/wordBytes)
			return b.finish()
		}
	}
	if b.Phase == 2 {
		b.rt.EnqueueMemCopyD2H(b.Queue, b.Staging.Address, b.Output+gpuruntime.Ptr(b.ReadOffset), b.readback().ByteSize)
	}
	return nil
}
