package stridedaccess

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

type laneIndex int

func (step laneIndex) ReadOperand(op *insts.Operand, lane int) uint64 {
	if op.OperandType == insts.IntOperand {
		return uint64(op.IntValue)
	}
	return uint64(lane * int(step))
}
func (laneIndex) ReadOperandBytes(*insts.Operand, int, int) []byte {
	panic("unexpected descriptor read")
}

func checkLaneAddresses(t *testing.T, stride int, swizzle bool, layout bufferLayout) {
	t.Helper()
	const base = 0x1234abcde000
	descriptor := insts.BufferDescriptor(layout.descriptor(base, false))
	inst := &insts.Inst{Addr: insts.NewVRegOperand(1, 1, 1), Offset: insts.NewIntOperand(128, 0)}
	for lane := 0; lane < 64; lane++ {
		actual, want := layout.byteOffset(lane), nativeLaneOffset(stride, lane, swizzle)
		if actual != want {
			t.Fatalf("stride %d lane %d swizzle %t: offset %d, want %d", stride, lane, swizzle, actual, want)
		}
		addr, valid := descriptor.IndexedAddress(laneIndex(layout.indexStep), inst, lane)
		if !valid || addr != uint64(base+want) {
			t.Fatalf("stride %d lane %d swizzle %t: ISA address %#x", stride, lane, swizzle, addr)
		}
	}
}

// nativeLaneOffset enumerates the layouts of the measured native kernel.
// The two large strides advance by 2 and 64 records per lane respectively.
func nativeLaneOffset(stride, lane int, swizzle bool) int {
	if !swizzle || stride == 0 || stride == 524288 {
		return stride * lane
	}
	if stride == 16384 {
		if lane >= 32 {
			return 524288 + (lane-32)*8
		}
		return lane * 8
	}
	return lane * 4
}

func TestMeasuredStrideLayouts(t *testing.T) {
	var strides []int
	for stride := 0; stride <= 256; stride += 4 {
		strides = append(strides, stride)
	}
	strides = append(strides, 1024, 2048, 4096, 16384, 524288)
	for _, stride := range strides {
		for _, swizzle := range []bool{false, true} {
			b := Benchmark{State: &State{LaneStrideBytes: stride, AddressSwizzle: swizzle}}
			layout := b.layout()
			wantStride, wantStep := stride, 1
			switch stride {
			case 0:
				wantStride, wantStep = 4, 0
			case 16384:
				wantStride, wantStep = 8192, 2
			case 524288:
				wantStride, wantStep = 8192, 64
			}
			if layout.recordStride != wantStride || layout.indexStep != wantStep {
				t.Fatalf("stride %d: %+v", stride, layout)
			}
			for _, cache := range []bool{false, true} {
				descriptor := layout.descriptor(0x1234abcde000, cache)
				high := uint32(0x1234) | uint32(wantStride)<<16
				if cache {
					high |= 1 << 30
				}
				if swizzle {
					high |= 1 << 31
				}
				want := [4]uint32{0xabcde000, high, uint32(63*wantStep + 1), 3<<21 | 4<<15}
				if descriptor != want {
					t.Fatalf("stride %d cache %t address %t: SRD %x want %x", stride, cache, swizzle, descriptor, want)
				}
			}
			checkLaneAddresses(t, stride, swizzle, layout)
		}
	}
}
