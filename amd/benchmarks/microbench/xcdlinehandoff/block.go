package xcdlinehandoff

import (
	_ "embed"
	"fmt"
	"log"
	"math/bits"
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed xcd_block_handoff.hsaco
var blockObject []byte

var blockMiB = []int{2, 4, 6, 8, 10, 12, 16, 20, 24, 28, 32, 40, 48, 64, 96, 128, 160, 192, 224, 256, 320, 384}

func (p Parameters) validateBlock() error {
	if p.PayloadKiB%1024 != 0 || !slices.Contains(blockMiB, p.PayloadKiB/1024) {
		return fmt.Errorf("unsupported block payload-kib %d", p.PayloadKiB)
	}
	if p.WritersPerLine != 1 || (p.BytesPerWave != 4096 && p.BytesPerWave != 8192) {
		return fmt.Errorf("block handoff requires one writer and 4096 or 8192 bytes per wave")
	}
	if !slices.Contains([]int{0, 1, 2, 4, 8}, p.Rotation) || (p.ConsumerBuffer == "other" && p.Rotation != 0) {
		return fmt.Errorf("unsupported rotation for %s: %d", p.ConsumerBuffer, p.Rotation)
	}
	if p.ProducerOp != "write" && p.ProducerOp != "read_write" {
		return fmt.Errorf("unsupported producer operation %q", p.ProducerOp)
	}
	if !slices.Contains([]string{"read", "write", "read_write"}, p.ConsumerOp) {
		return fmt.Errorf("unsupported consumer operation %q", p.ConsumerOp)
	}
	return nil
}

func (p Parameters) laneCount() int {
	if p.Pattern == "block_handoff" {
		return p.PayloadKiB * 1024 / p.BytesPerWave * groupSize
	}
	return threads
}

type blockArgs struct {
	Data, Sums                        rt.Ptr
	Blocks, Rotation, Shift, Reserved uint32
}

func (b *Benchmark) submitBlock() error {
	producer := insts.LoadKernelCodeObjectFromBytes(blockObject, "xcd_block_producer_"+b.ProducerOp)
	consumer := insts.LoadKernelCodeObjectFromBytes(blockObject, "xcd_block_consumer_"+b.ConsumerOp)
	if producer == nil || consumer == nil {
		return fmt.Errorf("missing block handoff kernel")
	}
	size := b.PayloadKiB * 1024
	b.Producer, b.Other = b.allocate(size), b.allocate(size)
	if (b.Producer|b.Other)%rt.Ptr(b.BytesPerWave) != 0 {
		return fmt.Errorf("expected chunk-aligned block payloads")
	}
	b.Checksums = b.allocate(b.laneCount() * 4)
	data := make([]uint32, size/4)
	for i := range data {
		data[i] = uint32(i)
	}
	b.Upload(b.runtime, b.Queue, b.Producer, data)
	for i := range data {
		data[i]++
	}
	b.Upload(b.runtime, b.Queue, b.Other, data)
	sums := make([]uint32, b.laneCount())
	for i := range sums {
		sums[i] = ^uint32(0)
	}
	b.Upload(b.runtime, b.Queue, b.Checksums, sums)

	grid, group := [3]uint32{uint32(b.laneCount()), 1, 1}, [3]uint16{groupSize, 1, 1}
	a := blockArgs{Data: b.Producer, Sums: b.Checksums,
		Blocks: grid[0] / groupSize, Shift: uint32(bits.TrailingZeros(uint(b.BytesPerWave)))}
	c := a
	c.Rotation = uint32(b.Rotation)
	if b.ConsumerBuffer == "other" {
		c.Data = b.Other
	}
	b.runtime.EnqueueLaunchKernel(b.Queue, producer, grid, group, &a)
	b.runtime.EnqueueLaunchKernel(b.Queue, consumer, grid, group, &c)
	return nil
}

// Reconstruct the consumer group from the absolute chunk. A write tags every
// dword with the group ID. A read returns one sum per work-item in group order.
func (p Parameters) checkPayload(words, sums []uint32, target string) error {
	blocks := p.laneCount() / groupSize
	inPlace := p.ConsumerBuffer == target
	width := p.BytesPerWave / 4
	for chunk := 0; chunk < blocks; chunk++ {
		wg := (chunk + blocks - p.Rotation) % blocks
		delta := uint32(1)
		if inPlace && p.ConsumerOp == "write" {
			delta = uint32(wg + 3)
		}
		if inPlace && p.ConsumerOp == "read_write" {
			delta = uint32(wg + 4)
		}
		for j := 0; j < width; j++ {
			i := chunk*width + j
			if words[i] != uint32(i)+delta {
				return fmt.Errorf("%s word %d: got %d, want %d", target, i, words[i], uint32(i)+delta)
			}
			if inPlace && p.ConsumerOp == "read" {
				sums[wg*groupSize+(j/4)%groupSize] += uint32(i) + 1
			}
		}
	}
	return nil
}

func (b *Benchmark) verifyBlock() error {
	data := make([]uint32, b.PayloadKiB*256)
	sums := make([]uint32, b.laneCount())
	if b.ConsumerOp != "read" {
		for i := range sums {
			sums[i] = ^uint32(0)
		}
	}
	for _, buf := range []struct {
		name string
		src  rt.HostBuffer
	}{
		{"same", b.PayloadReadback}, {"other", b.OtherReadback},
	} {
		if err := benchmarks.Read(b.runtime, buf.src, data); err != nil {
			return err
		}
		if err := b.checkPayload(data, sums, buf.name); err != nil {
			return err
		}
	}
	actual := make([]uint32, len(sums))
	if err := benchmarks.Read(b.runtime, b.ChecksumReadback, actual); err != nil {
		return err
	}
	if !slices.Equal(actual, sums) {
		return fmt.Errorf("unexpected block lane checksum")
	}
	log.Print("xcd_line_handoff block handoff verified")
	return nil
}
