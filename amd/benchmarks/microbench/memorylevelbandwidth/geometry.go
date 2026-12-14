// Package memorylevelbandwidth runs the gpu_benchmarks memory_level_bandwidth
// gfx942 kernels. One four-wave workgroup per CU streams dwordx4 loads or
// stores over a working set split into 1 KiB slabs across all waves.
package memorylevelbandwidth

import (
	"fmt"
	"slices"
)

const (
	wavesPerGroup = 4
	groupSize     = 64 * wavesPerGroup
	slabBytes     = 1024
	slabWords     = slabBytes / 4
	// guardWords follow both the data and the checksum buffers.
	guardWords = 64
	// minPassMiB is the least a pass moves: one pass is
	// ceil(minPassMiB / working set) sweeps of every wave's range.
	minPassMiB = 128
)

// Parameters selects one configuration of the hardware sweep. The accepted
// values are exactly those of the benchmark's params.json.
type Parameters struct {
	Operation, CachePolicy                   string
	Workgroups, WorkingSetMiB, Burst, Passes int
}

func (p Parameters) Validate() error {
	if p.Operation != "read" && p.Operation != "write" {
		return fmt.Errorf("unsupported operation %q", p.Operation)
	}
	if p.CachePolicy != "default" && p.CachePolicy != "device_scope" {
		return fmt.Errorf("unsupported cache policy %q", p.CachePolicy)
	}
	if !slices.Contains([]int{1, 8, 32, 64, 96, 128, 160, 224, 304}, p.Workgroups) {
		return fmt.Errorf("unsupported workgroup count %d", p.Workgroups)
	}
	if !slices.Contains([]int{2, 4, 8, 16, 24, 32, 48, 64, 96, 128, 192, 256, 320, 384, 512}, p.WorkingSetMiB) {
		return fmt.Errorf("unsupported working set %d MiB", p.WorkingSetMiB)
	}
	if p.Burst != 8 && p.Burst != 32 {
		return fmt.Errorf("unsupported burst %d", p.Burst)
	}
	if !slices.Contains([]int{1, 2, 4}, p.Passes) {
		return fmt.Errorf("unsupported pass count %d", p.Passes)
	}
	return nil
}

func (p Parameters) symbol() string {
	return fmt.Sprintf("memory_level_bandwidth_%s_k%d_%s", p.Operation, p.Burst, p.CachePolicy)
}

func (p Parameters) waves() int { return p.Workgroups * wavesPerGroup }

func (p Parameters) slabs() int { return p.WorkingSetMiB * 1024 }

// sweeps is the number of times every wave covers its range in the dispatch,
// the kernel's sweep-count argument.
func (p Parameters) sweeps() int {
	return p.Passes * ((minPassMiB + p.WorkingSetMiB - 1) / p.WorkingSetMiB)
}

// partition returns the slabs every wave owns (q) and how many leading waves
// own one more (r), as the host passes them to the kernel.
func (p Parameters) partition() (q, r int) {
	return p.slabs() / p.waves(), p.slabs() % p.waves()
}

// waveRange returns the first slab and slab count of wave g.
func (p Parameters) waveRange(g int) (start, count int) {
	q, r := p.partition()
	count = q
	if g < r {
		count++
	}
	return g*q + min(g, r), count
}
