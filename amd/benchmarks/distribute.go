package benchmarks

import gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"

// Distributed allocates a buffer of size bytes on the GPU that the context
// selected and spreads it over the GPUs in page order. A buffer smaller than a
// page is an ordinary allocation: it shares a page with the other small
// allocations on the selected GPU and stays there, as Distribute leaves such
// an allocation where it is. A larger buffer takes whole pages that no other
// allocation shares, so that its pages can move without moving a neighbor,
// and all of them are distributed, the last one with its slack. Kernels and
// copies use the first size bytes either way.
func Distributed(r *gpuruntime.Runtime, ctx gpuruntime.Context, size uint64, gpus []int) gpuruntime.Ptr {
	if size < r.PageSize() {
		return r.AllocateMemory(ctx, size)
	}

	ptr, extent := r.AllocatePages(ctx, size)
	r.Distribute(ctx, ptr, extent, gpus)

	return ptr
}
