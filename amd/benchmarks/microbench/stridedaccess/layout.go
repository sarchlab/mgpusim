package stridedaccess

import gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"

type bufferKernelArgs struct {
	Descriptor       [4]uint32
	Output           gpuruntime.Ptr
	IndexStep, Reads uint32
}

type bufferLayout struct {
	recordStride, indexStep int
	swizzle                 bool
}

func (b *Benchmark) layout() bufferLayout {
	stride := b.LaneStrideBytes
	if stride == 0 {
		return bufferLayout{4, 0, b.AddressSwizzle}
	}
	step := 1
	for stride/step > 0x3fff {
		step *= 2
	}
	return bufferLayout{stride / step, step, b.AddressSwizzle}
}

func (l bufferLayout) byteOffset(lane int) int {
	index := lane * l.indexStep
	if l.swizzle {
		return index/64*64*l.recordStride + index%64*4
	}
	return index * l.recordStride
}

func (l bufferLayout) descriptor(base gpuruntime.Ptr, cache bool) [4]uint32 {
	high := uint32(base>>32) | uint32(l.recordStride)<<16
	if cache {
		high |= 1 << 30
	}
	if l.swizzle {
		high |= 1 << 31
	}
	return [4]uint32{uint32(base), high, uint32(63*l.indexStep + 1), 3<<21 | 4<<15}
}
