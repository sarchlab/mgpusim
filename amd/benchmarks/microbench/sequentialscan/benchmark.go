// Package sequentialscan measures one lane reading one dword per 128-byte line after
// different access histories on the same or a disjoint buffer.
package sequentialscan

import (
	_ "embed"
	"fmt"
	"log"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed sequential_scan_read.hsaco
var readImage []byte

//go:embed sequential_scan_write.hsaco
var writeImage []byte

const (
	lineBytes  = 128
	otherBytes = 1 << 20
)

// Parameters controls the scan length and the operations preceding its timed read.
type Parameters struct {
	ArrayBytes uint64
	Condition  string
}

func (p Parameters) Validate() error {
	if p.ArrayBytes < lineBytes || p.ArrayBytes > 1<<32 || p.ArrayBytes%lineBytes != 0 {
		return fmt.Errorf("array-bytes must be a multiple of 128 B from 128 B through 4 GiB")
	}
	switch p.Condition {
	case "after_h2d", "after_read", "after_read_write",
		"after_read_write_b", "after_read_h2d_a", "after_read_h2d_b":
		return nil
	default:
		return fmt.Errorf("unknown scan condition %q", p.Condition)
	}
}

type state struct {
	benchmarks.Progress
	Parameters
	Arch          arch.Type
	GPUs          []int
	Unified       bool
	Context       rt.Context
	Queue         rt.CommandQueue
	Data, Other   rt.Ptr
	Result        rt.Ptr
	OtherReadback rt.HostBuffer
	Readback      rt.HostBuffer
}

type Benchmark struct {
	*state
	benchmarks.Checkpoint[state]
	runtime *rt.Runtime
}

func NewBenchmark(r *rt.Runtime) *Benchmark {
	s := &state{Context: r.Init(), Parameters: Parameters{ArrayBytes: 4096, Condition: "after_h2d"}}
	return &Benchmark{s, benchmarks.NewCheckpoint(s, nil), r}
}
func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }
func (b *Benchmark) SetUnifiedMemory()   { b.Unified = true }

// Prepare a pinned CPU buffer in bounded chunks so the 4 GiB case requires
// only a single full-sized staging allocation. Submit one DMA copy.
func (b *Benchmark) uploadFill(dst rt.Ptr, n int, value uint32) error {
	host := b.runtime.AllocateHostBuffer(b.Queue, n)
	b.Uploads = append(b.Uploads, host)
	chunk := make([]uint32, min(n/4, 1<<18))
	for i := range chunk {
		chunk[i] = value
	}
	for offset := 0; offset < n; {
		slice := host
		slice.Address += rt.Ptr(offset)
		slice.ByteSize = min(n-offset, 4*len(chunk))
		if err := b.runtime.WriteHost(slice, chunk[:slice.ByteSize/4]); err != nil {
			return err
		}
		offset += slice.ByteSize
	}
	b.runtime.EnqueueMemCopyH2D(b.Queue, dst, host.Address, n)
	return nil
}

func (b *Benchmark) submit() error {
	if err := b.Validate(); err != nil {
		return err
	}
	if len(b.GPUs) != 1 || b.Arch != arch.CDNA3 {
		return fmt.Errorf("sequential_memory_scan requires one gfx942 GPU")
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	alloc := b.runtime.AllocateMemory
	if b.Unified {
		alloc = b.runtime.AllocateUnifiedMemory
	}
	b.Data = alloc(b.Context, b.ArrayBytes)
	if b.Condition == "after_read_write_b" || b.Condition == "after_read_h2d_b" {
		b.Other = alloc(b.Context, otherBytes)
	}
	b.Result = alloc(b.Context, 8)
	b.Upload(b.runtime, b.Queue, b.Result, []uint32{math.MaxUint32, math.MaxUint32})
	if err := b.uploadFill(b.Data, int(b.ArrayBytes), 1); err != nil {
		return err
	}
	if b.Other != 0 {
		if err := b.uploadFill(b.Other, otherBytes, 1); err != nil {
			return err
		}
	}
	if b.Condition != "after_h2d" {
		return b.enqueueRead(b.Result)
	}
	return nil
}

func (b *Benchmark) enqueueRead(slot rt.Ptr) error {
	read := insts.LoadKernelCodeObjectFromBytes(readImage, "sequential_scan_read")
	if read == nil {
		return fmt.Errorf("missing sequential scan read kernel")
	}
	args := struct {
		Data, Result rt.Ptr
		Bytes        uint64
	}{b.Data, slot, b.ArrayBytes}
	b.runtime.EnqueueLaunchKernel(b.Queue, read, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, &args)
	return nil
}

func (b *Benchmark) measure() error {
	switch b.Condition {
	case "after_read_write", "after_read_write_b":
		write := insts.LoadKernelCodeObjectFromBytes(writeImage, "sequential_scan_write")
		if write == nil {
			return fmt.Errorf("missing sequential scan write kernel")
		}
		args := struct {
			Data  rt.Ptr
			Bytes uint64
		}{b.Data, b.ArrayBytes}
		if b.Condition == "after_read_write_b" {
			args.Data, args.Bytes = b.Other, otherBytes
		}
		b.runtime.EnqueueLaunchKernel(b.Queue, write, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, &args)
	case "after_read_h2d_a":
		if err := b.uploadFill(b.Data, int(b.ArrayBytes), 2); err != nil {
			return err
		}
	case "after_read_h2d_b":
		if err := b.uploadFill(b.Other, otherBytes, 2); err != nil {
			return err
		}
	}
	return b.enqueueRead(b.Result + 4)
}

func (b *Benchmark) verify() error {
	var result [2]uint32
	if err := benchmarks.Read(b.runtime, b.Readback, result[:]); err != nil {
		return err
	}
	words := uint32(b.ArrayBytes / lineBytes)
	want := [2]uint32{words, words}
	if b.Condition == "after_h2d" {
		want[0] = math.MaxUint32
	}
	if b.Condition == "after_read_write" || b.Condition == "after_read_h2d_a" {
		want[1] = 2 * words
	}
	if result != want {
		return fmt.Errorf("scan checksums %v, want %v", result, want)
	}
	if b.Other != 0 {
		other := make([]uint32, otherBytes/4)
		if err := benchmarks.Read(b.runtime, b.OtherReadback, other); err != nil {
			return err
		}
		for i, got := range other {
			expected := uint32(1)
			if b.Condition == "after_read_h2d_b" || i%(lineBytes/4) == 0 {
				expected = 2
			}
			if got != expected {
				return fmt.Errorf("B[%d] = %d, want %d", i, got, expected)
			}
		}
	}
	log.Printf("sequential_memory_scan verified: checksums %v", result)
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
		// Drain the first upload before staging its replacement. Two 4 GiB
		// copies plus the result would exceed the host address range.
		b.Phase++
		if b.Condition == "after_read_h2d_a" || b.Condition == "after_read_h2d_b" {
			return nil
		}
		fallthrough
	case 1:
		if err := b.measure(); err != nil {
			return err
		}
		b.Phase++
	case 2:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		if b.Other != 0 {
			b.OtherReadback = benchmarks.Download(b.runtime, b.Queue, b.Other, otherBytes)
		}
		b.Readback = benchmarks.Download(b.runtime, b.Queue, b.Result, 8)
		b.Phase++
	case 3:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
