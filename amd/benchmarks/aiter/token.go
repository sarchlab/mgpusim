package aiter

import (
	"bytes"
	"encoding/binary"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/clocksource"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// AITER uses a row per workgroup until a large enough grid justifies
// processing several rows per block. The paired sweeps use powers of two.
func (p Parameters) rowsPerBlock() int {
	if p.Operation == Quant && p.Width == 1024 && p.Rows >= 256 {
		return 4
	}
	if p.Operation == TopK && p.Rows >= 1024 {
		if p.Experts == 64 {
			return 16
		}
		return 8
	}
	return 1
}

func (p Parameters) tokenColumns() int {
	if p.Operation == TopK {
		return p.Experts
	}
	return p.Width
}

func (p Parameters) outputSizes() (primary, secondary int) {
	switch p.Operation {
	case Quant:
		return p.Rows * p.Width, p.Rows * 4
	case TopK:
		return p.Rows * 8, p.Rows * 8
	default:
		return p.elements() * 2, 0
	}
}

func (p Parameters) tokenInput() []byte {
	cols := p.tokenColumns()
	data := make([]byte, p.Rows*cols*2)
	for r := range p.Rows {
		for c := range cols {
			var x float32
			if p.Operation == Quant {
				x = float32(((c*13+r*7)%35-17)*(1<<uint(r%4))) / 16
			} else {
				x = float32(((c*13+r*7)%cols-cols/2)*(1+r%3)) / 16
			}
			binary.LittleEndian.PutUint16(data[2*(r*cols+c):], uint16(math.Float32bits(x)>>16))
		}
	}
	return data
}

func (p Parameters) tokenArgSize() int {
	if p.Operation == TopK {
		return 72
	}
	if p.rowsPerBlock() == 4 {
		return 44
	}
	return 52
}

func (b *Benchmark) tokenArgs(launch benchmarks.GFX942LaunchDimensions, kernargSize uint64) []byte {
	in := b.stage(b.tokenInput())
	primary, secondary := b.outputSizes()
	// Match the GPU host's sentinels so missing stores fail verification.
	if b.Operation == Quant {
		b.Out, b.Aux = b.stage(bytes.Repeat([]byte{0x80}, primary)), b.stage(make([]byte, secondary))
	} else {
		b.Out, b.Aux = b.stage(make([]byte, primary)), b.stage(bytes.Repeat([]byte{0xff}, secondary))
	}
	return b.packArgs(in, b.Out, b.Aux, launch, kernargSize)
}

func (p Parameters) packArgs(
	in, out, aux rt.Ptr, launch benchmarks.GFX942LaunchDimensions, kernargSize uint64,
) []byte {
	args := make([]byte, p.tokenArgSize())
	ptr := func(offset int, v rt.Ptr) { binary.LittleEndian.PutUint64(args[offset:], uint64(v)) }
	word := func(offset, v int) { binary.LittleEndian.PutUint32(args[offset:], uint32(v)) }
	if p.Operation == Quant {
		ptr(0, out)
		ptr(8, aux)
		ptr(16, in)
		// The multirow ABI replaces scale_ub with two int32 dimensions.
		if p.rowsPerBlock() == 4 {
			word(24, p.Rows)
			word(28, p.Width)
			word(40, 1)
		} else {
			word(32, p.Width)
			word(48, 1)
		}
	} else {
		ptr(0, in)
		ptr(16, out)
		ptr(24, aux)
		word(32, 2) // stride_tk (size_t)
		offset := 40
		if p.Experts == 8 {
			word(offset, p.Experts)
			offset += 4
		}
		word(offset, 2) // topk
		word(offset+4, p.Rows)
		word(offset+8, int(math.Float32bits(1)))
		word(offset+12, p.Experts) // gating stride
	}
	// An explicit-only TopK descriptor has no room for hidden launch
	// dimensions. Match that measured ABI only on MI300X clock replay.
	if p.Operation == Quant || (kernargSize == uint64(len(args)) && clocksource.Active()) {
		return args
	}
	data, err := binary.Append(args, binary.LittleEndian, launch)
	if err != nil {
		panic(err)
	}
	return data
}
