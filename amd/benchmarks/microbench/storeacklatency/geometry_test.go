package storeacklatency

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestBursts(t *testing.T) {
	p := Parameters{Workgroups: 1, Waves: 7, KiBPerWave: 512, Sweeps: 64}
	for _, k := range []int{1, 2, 4, 8, 16, 32, 64} {
		p.Burst = k
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		data, err := kernels.ReadFile(p.symbol() + ".hsaco")
		if err != nil || insts.LoadKernelCodeObjectFromBytes(data, p.symbol()) == nil {
			t.Fatalf("missing %s", p.symbol())
		}
	}
	for _, mutate := range []func(*Parameters){
		func(q *Parameters) { q.Burst = 3 }, func(q *Parameters) { q.Burst = 128 },
		func(q *Parameters) { q.OffsetBytes = 1024 }, func(q *Parameters) { q.Waves = 8 },
		func(q *Parameters) { q.Waves = 0 }, func(q *Parameters) { q.Sweeps = 65536 },
		func(q *Parameters) { q.KiBPerWave = 0 }, func(q *Parameters) { q.Workgroups = 2 },
	} {
		q := p
		mutate(&q)
		if q.Validate() == nil {
			t.Errorf("accepted %+v", q)
		}
	}
}

func TestAlignedBuffers(t *testing.T) {
	for _, offset := range []int{0, 2048} {
		p := Parameters{Waves: 7, OffsetBytes: offset, KiBPerWave: 2}
		for _, ptr := range []rt.Ptr{0, 1, alignment - 1024, alignment - 512, 0x100002000} {
			start := dataStart(ptr)
			if start < ptr || start >= ptr+alignment || (start+rt.Ptr(1024+offset))%alignment != rt.Ptr(offset) {
				t.Fatalf("invalid base %#x for %#x offset %d", start, ptr, offset)
			}
		}
		d := p.expectedData()
		if len(d) != 18*256 || p.sumWords() != 7*64+256 {
			t.Fatal("incorrect buffer dimensions")
		}
		for i, v := range d {
			want := uint32(untouched)
			switch {
			case i < 256 || i >= 17*256:
				want = guard
			case i >= 256+offset/4 && i < 15*256+offset/4:
				want = 0x5a5a0000 ^ uint32(i%256)
			}
			if want != v {
				t.Fatalf("word %d = %#x, want %#x", i, v, want)
			}
		}
	}
}
