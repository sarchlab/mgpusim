package aiter

import (
	"encoding/binary"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

const (
	heads = 8
	dim   = headDim
	page  = 16
)

func (p Parameters) attention() bool { return p.Operation == Paged || p.Operation == Flash }

func (p Parameters) elements() int {
	if p.attention() {
		return p.Batch * p.queries() * heads * dim
	}
	return p.Rows * p.columns()
}

func (p Parameters) queries() int {
	if p.Operation == Paged {
		return 1
	}
	return p.Rows
}

func (p Parameters) pages() int { return (p.Rows + page - 1) / page }

func (p Parameters) block(b, n int) int { return (p.pages()-1-n)*p.Batch + b }

func (p Parameters) tables() (table, lengths []byte) {
	table = make([]byte, p.Batch*p.pages()*4)
	lengths = make([]byte, p.Batch*4)
	for b := range p.Batch {
		binary.LittleEndian.PutUint32(lengths[b*4:], uint32(p.Rows))
		for n := range p.pages() {
			binary.LittleEndian.PutUint32(table[(b*p.pages()+n)*4:], uint32(p.block(b, n)))
		}
	}
	return table, lengths
}

func (p Parameters) cache(key bool) []byte {
	seed := uint32(3)
	if key {
		seed = 2
	}
	data := librarydata.ScaledInput("bf16", p.Batch*p.Rows*p.KVHeads*dim, seed, 2, 0)
	if p.Operation != Paged {
		return data
	}
	// Physical layouts [block,dim/8,page,8] for K and [block,page/8,dim,8] for V.
	dst := make([]byte, p.Batch*p.pages()*page*dim*2)
	for b := range p.Batch {
		for t := range p.Rows {
			base := p.block(b, t/page) * page * dim
			slot := t % page
			for d := range dim {
				i := ((b*p.Rows+t)*dim + d) * 2
				j := (slot/8*dim+d)*8 + slot%8
				if key {
					j = (d/8*page+slot)*8 + d%8
				}
				copy(dst[(base+j)*2:], data[i:i+2])
			}
		}
	}
	return dst
}

func (b *Benchmark) attentionArgs() []byte {
	// Both upstream assembly ABIs store a pointer or scalar in the low
	// bytes of each 16-byte slot, with zero padding.
	width := heads * dim * 2
	kv := b.KVHeads * dim * 2
	size := b.elements()
	q := b.stage(librarydata.ScaledInput("bf16", size, 1, 2, 0))
	k, v := b.stage(b.cache(true)), b.stage(b.cache(false))
	b.Out = b.stage(make([]byte, 2*size))
	args := make([]byte, b.attentionArgSize())
	for i, p := range []uint64{uint64(b.Out), uint64(q), uint64(k), uint64(v)} {
		binary.LittleEndian.PutUint64(args[i*16:], p)
	}
	if b.Operation == Paged {
		t, l := b.tables()
		binary.LittleEndian.PutUint64(args[4*16:], uint64(b.stage(t)))
		binary.LittleEndian.PutUint64(args[5*16:], uint64(b.stage(l)))
		scale := float32(math.Log2E) / float32(math.Sqrt(dim))
		binary.LittleEndian.PutUint32(args[8*16:], math.Float32bits(scale))
		// Table stride, KV heads, Q/physical-block/KV strides, MTP, GQA.
		scalars(args, 9, b.pages(), 1, width, page*kv, page*kv, 0, heads)
	} else {
		binary.LittleEndian.PutUint32(args[5*16:], math.Float32bits(float32(1/math.Sqrt(dim))))
		// Q strides, GQA, K strides, tuning, LSE, lengths and V/O strides.
		scalars(args, 6, b.Rows, width, 256*width, dim*2, b.Rows*width, heads/b.KVHeads,
			kv, dim*2, b.Rows*kv, 5, 0, b.Rows, dim, dim, heads, kv, dim*2, b.Rows*kv, width, dim*2, b.Rows*width)
	}
	return args
}

func (p Parameters) attentionArgSize() int {
	if p.Operation == Paged {
		return 272
	}
	return 512
}

func scalars(args []byte, first int, values ...int) {
	for i, v := range values {
		binary.LittleEndian.PutUint32(args[(first+i)*16:], uint32(v))
	}
}
