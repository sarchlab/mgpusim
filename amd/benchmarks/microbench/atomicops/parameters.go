// Package atomicops measures the gfx942 global atomic operations from GPU Benchmarks.
package atomicops

import (
	"fmt"
	"math"
)

// Parameters describes one atomic_operations dispatch. Stride is in bytes.
type Parameters struct {
	Ops, Blocks, Threads  int
	Op, DataType, Pattern string
	ReturnValue           bool
	Stride, Sharing       int
}

func (p Parameters) Validate() error {
	if (p.Ops != 8 && p.Ops != 64 && p.Ops != 512) ||
		(p.Blocks != 1 && p.Blocks != 512 && p.Blocks != 4096) || p.Threads != 256 {
		return fmt.Errorf("expected 8/64/512 attempts, 1/512/4096 blocks and 256 threads per block")
	}
	switch p.Op {
	case "atomicAdd":
		if p.DataType != "uint32" && p.DataType != "fp32" {
			return fmt.Errorf("atomicAdd requires uint32 or fp32")
		}
	case "atomicMin", "atomicCAS":
		if p.DataType != "uint32" || p.Op == "atomicCAS" && !p.ReturnValue {
			return fmt.Errorf("%s requires uint32 and CAS must return its result", p.Op)
		}
	default:
		return fmt.Errorf("unknown atomic operation %q", p.Op)
	}
	return p.validateLayout()
}

func (p Parameters) validateLayout() error {
	switch p.Pattern {
	case "shared":
		if p.Stride == 0 && p.Sharing == 1 {
			return nil
		}
	case "private":
		if p.Stride == 4 && p.Sharing == 1 {
			return nil
		}
	case "strided":
		if (p.Stride == 16 || p.Stride == 64 || p.Stride == 128) && p.Sharing == 1 {
			return nil
		}
	case "grouped":
		if p.Stride == 4 && (p.Sharing == 2 || p.Sharing == 8 || p.Sharing == 64) && p.Blocks%p.Sharing == 0 {
			return nil
		}
	}
	return fmt.Errorf("invalid pattern %q with stride %d, sharing %d and %d blocks",
		p.Pattern, p.Stride, p.Sharing, p.Blocks)
}

func (p Parameters) symbol() string {
	name := map[string]string{
		"atomicAdd": "atomic_add_u32",
		"atomicMin": "atomic_min_u32",
		"atomicCAS": "atomic_cas_u32",
	}[p.Op]
	if p.DataType == "fp32" {
		name = "atomic_add_f32"
	}
	if p.ReturnValue {
		name += "_ret"
	}
	return name
}

func (p Parameters) numThreads() int { return p.Blocks * p.Threads }

func (p Parameters) counterWords() int {
	return 1 + (p.numThreads()/p.Sharing-1)*(p.Stride/4)
}

// Verify per word. The old values seen by individual threads are not
// deterministic, but each counter's aggregate is fixed modulo 2^32.
func (p Parameters) verify(counters, results []uint32) error {
	if len(counters) != p.counterWords() || p.ReturnValue && len(results) != p.numThreads() ||
		!p.ReturnValue && len(results) != 0 {
		return fmt.Errorf("unexpected counter or result count (%d, %d)", len(counters), len(results))
	}
	writers := p.Sharing
	if p.Pattern == "shared" {
		writers = p.numThreads()
	}
	sums := make([]uint32, p.numThreads()/writers)
	for tid, v := range results {
		if p.Op == "atomicCAS" && v > uint32(p.Ops) {
			return fmt.Errorf("thread %d recorded %d CAS successes in %d attempts", tid, v, p.Ops)
		}
		index := 0
		if p.Pattern != "shared" {
			index = tid/(p.Threads*p.Sharing)*p.Threads + tid%p.Threads
		}
		sums[index] += v
	}
	stride := max(p.Stride/4, 1)
	for i, word := range counters {
		if i%stride != 0 {
			if word != p.initial() {
				return fmt.Errorf("unexpected write to padding word %d", i)
			}
			continue
		}
		if err := p.checkWord(word, sums[i/stride], writers); err != nil {
			return fmt.Errorf("word %d: %w", i, err)
		}
	}
	return nil
}

func (p Parameters) initial() uint32 {
	if p.Op == "atomicMin" {
		return math.MaxUint32
	}
	return 0
}

func (p Parameters) checkWord(word, sum uint32, writers int) error {
	n := uint64(writers) * uint64(p.Ops)
	if p.Op == "atomicCAS" {
		if word != sum || sum < uint32(p.Ops) {
			return fmt.Errorf("CAS counter %d, successes %d, minimum %d", word, sum, p.Ops)
		}
		return nil
	}
	want, checksum := uint32(n), uint32(n*(n-1)/2)
	if p.Op == "atomicMin" {
		// The first minimum of zero sees UINT32_MAX, all subsequent ones see zero.
		want, checksum = 0, math.MaxUint32
	} else if p.DataType == "fp32" {
		// Repeated FP32 +1 rounds back to 2^24 at the first unrepresentable integer.
		limit := min(n, 1<<24)
		want = math.Float32bits(float32(limit))
		checksum = uint32(limit*(limit-1)/2 + (n-limit)*limit)
	}
	if word != want || p.ReturnValue && sum != checksum {
		return fmt.Errorf("counter %#x (want %#x), returned sum %#x (want %#x)", word, want, sum, checksum)
	}
	return nil
}
