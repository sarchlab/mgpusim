package diagnostics

import (
	"fmt"
	"slices"

	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const returnDataWords = 64 * 32

type returnArgs struct {
	Data, Out                rt.Ptr
	Loads, Lane, Cold, Group uint32
}

func (p Parameters) validateReturn() error {
	if p.InterfererState != "hot" && p.InterfererState != "cold" {
		return fmt.Errorf("interferer state must be hot or cold")
	}
	if p.Path != "scalar" && p.Path != "vector" {
		return fmt.Errorf("path must be scalar or vector")
	}
	if p.ProbeLoads < 0 || p.ProbeLoads > 256 {
		return fmt.Errorf("expected 0..256 probe loads")
	}
	switch p.Mode {
	case "wave":
		if !slices.Contains([]int{2, 4, 8, 16}, p.Waves) {
			return fmt.Errorf("wave mode requires 2, 4, 8 or 16 waves")
		}
		if p.ProbeLane != 0 && (p.Path != "vector" || p.Waves != 2 ||
			!slices.Contains([]int{1, 4, 16, 32}, p.ProbeLane)) {
			return fmt.Errorf("lane 0 required except lanes 1, 4, 16 or 32 with two vector waves")
		}
	case "group":
		if p.Waves != 2 || p.ProbeLane != 0 {
			return fmt.Errorf("group mode requires two waves and lane 0")
		}
	case "burst":
		if p.Path != "vector" || p.Waves != 1 || p.ProbeLane < 0 || p.ProbeLane > 1 || p.ProbeLoads > 14 {
			return fmt.Errorf("burst requires one vector wave, lane 0 or 1 and 0..14 loads")
		}
	default:
		return fmt.Errorf("mode must be wave, group or burst")
	}
	return nil
}

// Each node stores the next byte offset. A stride of five permutes all
// sixteen nodes. The last node identifies which chain the wave traversed.
func returnData() []uint32 {
	data := make([]uint32, returnDataWords)
	for _, base := range []int{0, 16, 32} {
		for i := range 16 {
			word := (base + 5*i%16) * 32
			if i == 15 {
				data[word] = uint32(7000 + base)
			} else {
				data[word] = uint32((base + 5*(i+1)%16) * 128)
			}
		}
	}
	for wave := range 16 {
		for j := range 14 {
			data[(48+wave)*32+j] = uint32(1000 + 16*wave + j)
		}
	}
	return data
}

func (p Parameters) verifyReturn(data, out []uint32) error {
	if !slices.Equal(data, returnData()) {
		return fmt.Errorf("the load kernel changed its input")
	}
	prime := 7000
	if p.InterfererState == "cold" {
		prime += 16
	}
	want := filled(16, ^uint32(0))
	if p.Mode == "burst" {
		// The burst reads only the first link (byte offset 640) after
		// priming the chase and the first word of the probe line.
		sum := prime + 640 + 1000
		for i := range p.ProbeLoads {
			sum += 1000 + i
		}
		want[0] = uint32(sum)
	} else {
		want[0] = uint32(prime + 7000)
		for wave := 1; wave < p.Waves; wave++ {
			want[wave] = uint32((1 + p.ProbeLoads) * (1000 + 16*wave))
			if p.Mode == "group" {
				want[wave] += 7032 // The other workgroup primes the third chain.
			}
		}
	}
	for wave, v := range out {
		if v != want[wave] {
			return fmt.Errorf("wave %d returned %#x, expected %#x", wave, v, want[wave])
		}
	}
	return nil
}
