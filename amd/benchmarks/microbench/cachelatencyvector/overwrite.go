package cachelatencyvector

import (
	_ "embed"
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

//go:embed pointer_chase_prepare.hsaco
var prepareKernel []byte

// A and B are distinct allocations. Both probes always chase A. Copying the
// same bytes to B controls for the transfer without overwriting the probe chain.
func (b *Benchmark) prepareOverwrite(alloc func(rt.Context, uint64) rt.Ptr, a rt.Ptr, chain []uint32) error {
	prepare := insts.LoadKernelCodeObjectFromBytes(prepareKernel, "pointer_chase_prepare")
	if prepare == nil {
		return fmt.Errorf("missing pointer_chase_prepare")
	}
	other := alloc(b.Context, uint64(b.ArrayBytes))
	packed := make([]uint32, b.ArrayBytes/b.CachelineBytes)
	for i := range packed {
		packed[i] = chain[i*(b.CachelineBytes/4)]
	}
	table := alloc(b.Context, uint64(len(packed)*4))
	const sweepBytes = 768 << 20
	var scratch rt.Ptr
	if b.InitialState == "swept" {
		scratch = alloc(b.Context, sweepBytes)
	}
	b.Upload(b.rt, b.Queue, table, packed)
	b.initOutput(alloc)
	enqueue := func(dst, successors rt.Ptr, size int) {
		args := struct{ Dst, Successors rt.Ptr }{dst, successors}
		b.rt.EnqueueLaunchKernel(b.Queue, prepare, [3]uint32{uint32(size / 128), 1, 1}, [3]uint16{256, 1, 1}, &args)
	}
	enqueue(a, table, b.ArrayBytes)
	if b.InitialState == "swept" {
		enqueue(scratch, 0, sweepBytes)
	}
	dst := a
	if b.CopyTarget == "other" {
		dst = other
	}
	b.Upload(b.rt, b.Queue, dst, chain)
	return nil
}
