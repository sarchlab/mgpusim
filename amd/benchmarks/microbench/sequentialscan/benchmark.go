// Package sequentialscan measures one lane reading one dword per 128-byte line after
// three different access histories.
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

const lineBytes = 128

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
	case "after_h2d", "after_read", "after_read_write":
		return nil
	default:
		return fmt.Errorf("unknown scan condition %q", p.Condition)
	}
}

type state struct {
	benchmarks.Progress
	Parameters
	Arch     arch.Type
	GPUs     []int
	Unified  bool
	Context  rt.Context
	Queue    rt.CommandQueue
	Result   rt.Ptr
	Readback rt.HostBuffer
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
func (b *Benchmark) uploadOnes(dst rt.Ptr) error {
	n := int(b.ArrayBytes)
	host := b.runtime.AllocateHostBuffer(b.Queue, n)
	b.Uploads = append(b.Uploads, host)
	chunk := make([]uint32, min(n/4, 1<<18))
	for i := range chunk {
		chunk[i] = 1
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
	data := alloc(b.Context, b.ArrayBytes)
	b.Result = alloc(b.Context, 8)
	b.Upload(b.runtime, b.Queue, b.Result, []uint32{math.MaxUint32, math.MaxUint32})
	if err := b.uploadOnes(data); err != nil {
		return err
	}
	read := insts.LoadKernelCodeObjectFromBytes(readImage, "sequential_scan_read")
	write := insts.LoadKernelCodeObjectFromBytes(writeImage, "sequential_scan_write")
	if read == nil || write == nil {
		return fmt.Errorf("missing sequential scan code object")
	}
	grid, group := [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}
	enqueueRead := func(slot rt.Ptr) {
		args := struct {
			Data, Result rt.Ptr
			Bytes        uint64
		}{data, slot, b.ArrayBytes}
		b.runtime.EnqueueLaunchKernel(b.Queue, read, grid, group, &args)
	}
	if b.Condition != "after_h2d" {
		enqueueRead(b.Result)
	}
	if b.Condition == "after_read_write" {
		args := struct {
			Data  rt.Ptr
			Bytes uint64
		}{data, b.ArrayBytes}
		b.runtime.EnqueueLaunchKernel(b.Queue, write, grid, group, &args)
	}
	enqueueRead(b.Result + 4)
	return nil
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
	if b.Condition == "after_read_write" {
		want[1] = 2 * words
	}
	if result != want {
		return fmt.Errorf("scan checksums %v, want %v", result, want)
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
		b.Phase++
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.Readback = benchmarks.Download(b.runtime, b.Queue, b.Result, 8)
		b.Phase++
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}
