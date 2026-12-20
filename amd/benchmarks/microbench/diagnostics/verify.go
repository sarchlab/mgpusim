package diagnostics

import (
	"fmt"
	"math"
)

func (p Parameters) verify(data, out []uint32) error {
	switch p.Family {
	case MemoryReturn:
		return p.verifyReturn(data, out)
	case Fetch:
		for wave, v := range out {
			want := 32 // 16 conditioning hops and 16 measured hops.
			if wave != 0 {
				want = wave<<16 + p.ProbeIterations + 1
			} else if p.InterfererState == "cold" {
				want += 1 << 16
			}
			if v != uint32(want) {
				return fmt.Errorf("wave %d returned %#x, expected %#x", wave, v, want)
			}
		}
	case Matrix:
		// Every product is one and each of the four elements in a lane's
		// accumulator is an exact FP32 integer, even at the maximum count.
		k := 16
		if p.Dtype == "fp8" {
			k = 32
		}
		want := float32(k * p.Instructions / p.Chains)
		for i, v := range out {
			if v != math.Float32bits(want) {
				return fmt.Errorf("MFMA output %d is %g, expected %g", i, math.Float32frombits(v), want)
			}
		}
	default:
		return p.verifyScalar(data, out)
	}
	return nil
}

func (p Parameters) verifyScalar(data, out []uint32) error {
	mutates := p.Family == Service && p.Operation != "load"
	readValue := uint32(seed)
	if p.Family == Polling && p.Init == "dec" {
		readValue--
	}
	visits := make([]uint64, dataWords)
	sums := make([]uint64, dataWords)
	start, spacing, spread := p.scalarLayout()
	for block := range p.Blocks {
		word := (start+(block/16%p.Sectors)*spacing)*16 + spread*(block%16)
		if out[2*block] != uint32(word) {
			return fmt.Errorf("block %d reported word %d, expected %d", block, out[2*block], word)
		}
		returned := out[2*block+1]
		if mutates {
			if returned == 0 || returned > seed*uint32(p.Iterations) {
				return fmt.Errorf("invalid returned sum %d in block %d", returned, block)
			}
		} else if returned != readValue*uint32(p.Iterations) {
			return fmt.Errorf("block %d returned %d, expected %d", block, returned, readValue*uint32(p.Iterations))
		}
		visits[word] += uint64(p.Iterations)
		sums[word] += uint64(returned)
	}

	// The interleaving of returning decrements is unspecified. Their sum
	// at each address is invariant, including for the one-lane vector add.
	for i, v := range data {
		n := visits[i]
		want := uint64(p.initialWord())
		if n != 0 {
			want = uint64(readValue)
		}
		sum := n * want
		if mutates && n != 0 {
			sum -= n * (n - 1) / 2
			want -= n
		}
		if uint64(v) != want || sums[i] != sum {
			return fmt.Errorf("word %d final value %d, returned sum %d; expected %d and %d", i, v, sums[i], want, sum)
		}
	}
	return nil
}
