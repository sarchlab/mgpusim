// Package storeacklatency streams default-scope stores in a single MI300X
// workgroup, draining VMEM after each burst.
package storeacklatency

import (
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const (
	slabBytes = 1024
	slabWords = slabBytes / 4
	alignment = 2 << 20
	untouched = 0xa5a5a5a5
	guard     = 0xdefaced
)

type Parameters struct {
	Burst, Waves, OffsetBytes, KiBPerWave, Sweeps, Workgroups int
}

func (p Parameters) Validate() error {
	switch {
	case p.Workgroups != 1:
		return fmt.Errorf("the kernel requires exactly one workgroup")
	case p.Waves < 1 || p.Waves > 7:
		return fmt.Errorf("waves must be in [1,7]")
	case p.Burst < 1 || p.Burst > 64 || p.Burst&(p.Burst-1) != 0:
		return fmt.Errorf("burst must be a power of two from 1 to 64")
	case p.OffsetBytes != 0 && p.OffsetBytes != 2048:
		return fmt.Errorf("offset-bytes must be 0 or 2048")
	case p.KiBPerWave < 1 || p.KiBPerWave > 16384:
		return fmt.Errorf("kib-per-wave must be in [1,16384]")
	case p.Sweeps < 1 || p.Sweeps > 65535:
		return fmt.Errorf("sweeps must be in [1,65535]")
	}
	return nil
}

func (p Parameters) symbol() string { return fmt.Sprintf("store_ack_latency_k%d", p.Burst) }
func (p Parameters) dataWords() int { return (p.Waves*p.KiBPerWave + 4) * slabWords }
func (p Parameters) sumWords() int  { return p.Waves*64 + slabWords }
func (p Parameters) firstWord() int { return slabWords + p.OffsetBytes/4 }

// The leading guard precedes a 2 MiB aligned virtual base. Both offsets
// upload and download the same byte count, including two slabs of padding.
func dataStart(allocation runtime.Ptr) runtime.Ptr {
	base := (allocation + slabBytes + alignment - 1) &^ (alignment - 1)
	return base - slabBytes
}

func guarded(words int, leading bool) []uint32 {
	buf := make([]uint32, words)
	for i := range buf {
		buf[i] = untouched
		if (leading && i < slabWords) || i >= words-slabWords {
			buf[i] = guard
		}
	}
	return buf
}

func (p Parameters) expectedData() []uint32 {
	d := guarded(p.dataWords(), true)
	for i := 0; i < p.Waves*p.KiBPerWave*slabWords; i++ {
		d[p.firstWord()+i] = 0x5a5a0000 ^ uint32(i%slabWords)
	}
	return d
}
