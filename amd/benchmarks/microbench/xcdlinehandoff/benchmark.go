// Package xcdlinehandoff measures two consecutive gfx942 dispatches while
// varying writers per line or the rotation of whole blocks between dispatches.
package xcdlinehandoff

import (
	_ "embed"
	"fmt"
	"log"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed xcd_line_handoff.hsaco
var object []byte

const (
	groups    = 512
	groupSize = 64
	threads   = groups * groupSize
	tileKiB   = 512
	seed      = 0x9e3779b9
)

type Parameters struct {
	PayloadKiB, WritersPerLine int
	ConsumerBuffer, ConsumerOp string
	Pattern, ProducerOp        string
	BytesPerWave, Rotation     int
}

func (p Parameters) Validate() error {
	if p.ConsumerBuffer != "same" && p.ConsumerBuffer != "other" {
		return fmt.Errorf("consumer-buffer must be same or other")
	}
	if p.Pattern == "block_handoff" {
		return p.validateBlock()
	}
	if p.Pattern != "" && p.Pattern != "line_handoff" {
		return fmt.Errorf("unsupported pattern %q", p.Pattern)
	}
	if p.Rotation != 0 || (p.BytesPerWave != 0 && p.BytesPerWave != 4096) ||
		(p.ProducerOp != "" && p.ProducerOp != "write") {
		return fmt.Errorf("block parameters require -pattern=block_handoff")
	}
	sizes := []int{512, 1024, 4096, 16384, 32768, 65536, 131072, 196608, 229376, 262144, 294912, 327680, 393216}
	if !slices.Contains(sizes, p.PayloadKiB) {
		return fmt.Errorf("unsupported payload-kib %d", p.PayloadKiB)
	}
	if p.WritersPerLine != 1 && p.WritersPerLine != 2 && p.WritersPerLine != 4 {
		return fmt.Errorf("writers-per-line must be 1, 2, or 4")
	}
	if p.ConsumerOp != "" && p.ConsumerOp != "read" && p.ConsumerOp != "read_write" {
		return fmt.Errorf("consumer-op must be read or read_write")
	}
	return nil
}

type State struct {
	benchmarks.Progress
	Parameters
	Arch                                             arch.Type
	Context                                          rt.Context
	Queue                                            rt.CommandQueue
	GPUs                                             []int
	Unified                                          bool
	Producer, Other, Checksums                       rt.Ptr
	PayloadReadback, OtherReadback, ChecksumReadback rt.HostBuffer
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

func (b *Benchmark) allocate(size int) rt.Ptr {
	if b.Unified {
		return b.runtime.AllocateUnifiedMemory(b.Context, uint64(size))
	}
	return b.runtime.AllocateMemory(b.Context, uint64(size))
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 || len(b.GPUs) != 1 {
		return fmt.Errorf("xcd_line_handoff requires one CDNA3 GPU")
	}
	b.runtime.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.runtime.CreateCommandQueue(b.Context)
	if b.Pattern == "block_handoff" {
		return b.submitBlock()
	}
	producer := insts.LoadKernelCodeObjectFromBytes(object, "xcd_line_producer")
	consumerSymbol := "xcd_line_consumer"
	if b.ConsumerOp == "read_write" {
		consumerSymbol = "xcd_line_consumer_rmw"
	}
	consumer := insts.LoadKernelCodeObjectFromBytes(object, consumerSymbol)
	if producer == nil || consumer == nil {
		return fmt.Errorf("missing xcd_line_handoff kernel")
	}
	b.initializeBuffers()
	grid, group := [3]uint32{threads, 1, 1}, [3]uint16{groupSize, 1, 1}
	tiles := uint32(b.PayloadKiB / tileKiB)
	producerArgs := struct {
		Data              rt.Ptr
		Tiles, WriterMask uint32
	}{b.Producer, tiles, uint32(b.WritersPerLine - 1)}
	b.runtime.EnqueueLaunchKernel(b.Queue, producer, grid, group, &producerArgs)
	input := b.Producer
	if b.ConsumerBuffer == "other" {
		input = b.Other
	}
	consumerArgs := struct {
		Data, Checksums rt.Ptr
		Tiles           uint32
	}{input, b.Checksums, tiles}
	b.runtime.EnqueueLaunchKernel(b.Queue, consumer, grid, group, &consumerArgs)
	return nil
}

func (b *Benchmark) initializeBuffers() {
	size := b.PayloadKiB * 1024
	b.Producer = b.allocate(size)
	b.Other = b.allocate(size)
	b.Checksums = b.allocate(threads * 4)
	data := make([]uint32, size/4)
	for i := range data {
		data[i] = uint32(i) ^ seed ^ 1
	}
	b.Upload(b.runtime, b.Queue, b.Producer, data)
	for i := range data {
		data[i] ^= 1
	}
	b.Upload(b.runtime, b.Queue, b.Other, data)
	checksums := make([]uint32, threads)
	for i := range checksums {
		checksums[i] = ^uint32(0)
	}
	b.Upload(b.runtime, b.Queue, b.Checksums, checksums)
}

func (b *Benchmark) verify() error {
	if b.Pattern == "block_handoff" {
		return b.verifyBlock()
	}
	data := make([]uint32, b.PayloadKiB*256)
	if err := benchmarks.Read(b.runtime, b.PayloadReadback, data); err != nil {
		return err
	}
	wantSums := make([]uint32, threads)
	for i, v := range data {
		want := uint32(i) ^ seed
		wantSums[i%threads] += want
		if b.ConsumerOp == "read_write" && b.ConsumerBuffer == "same" {
			want++
		}
		if v != want {
			return fmt.Errorf("producer word %d: got %#x, want %#x", i, v, want)
		}
	}
	if b.ConsumerOp == "read_write" {
		if err := benchmarks.Read(b.runtime, b.OtherReadback, data); err != nil {
			return err
		}
		for i, v := range data {
			want := uint32(i) ^ seed
			if b.ConsumerBuffer == "other" {
				want++
			}
			if v != want {
				return fmt.Errorf("control word %d: got %#x, want %#x", i, v, want)
			}
		}
	}
	sums := make([]uint32, threads)
	if err := benchmarks.Read(b.runtime, b.ChecksumReadback, sums); err != nil {
		return err
	}
	for i, v := range sums {
		if v != wantSums[i] {
			return fmt.Errorf("consumer block %d lane %d: got %#x, want %#x", i/groupSize, i%groupSize, v, wantSums[i])
		}
	}
	log.Print("xcd_line_handoff verified")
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
		if err := b.Validate(); err != nil {
			return err
		}
		if err := b.submit(); err != nil {
			return err
		}
		b.Phase++
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.PayloadReadback = benchmarks.Download(b.runtime, b.Queue, b.Producer, b.PayloadKiB*1024)
		if b.ConsumerOp == "read_write" || b.Pattern == "block_handoff" {
			b.OtherReadback = benchmarks.Download(b.runtime, b.Queue, b.Other, b.PayloadKiB*1024)
		}
		b.ChecksumReadback = benchmarks.Download(b.runtime, b.Queue, b.Checksums, b.laneCount()*4)
		b.Phase++
	case 2:
		if err := b.verify(); err != nil {
			return fmt.Errorf("verification failed: %w", err)
		}
		b.Ended = true
	}
	return nil
}
