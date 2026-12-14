package instcache

import (
	"math"
	"testing"

	"github.com/sarchlab/akita/v5/mem/cache"
)

// counters are the two instruction-cache counters of one dispatch.
type counters struct {
	misses   int // fetches of an absent line: SQC_ICACHE_MISSES
	requests int // lines read from the L2: SQC_TC_INST_REQ
}

type reference struct {
	kernel string
	passes int
	mi300x counters
}

// replay runs the fetch sequence of one dispatch through the organization with
// no timing: a line is resident as soon as it is requested.
func replay(o Organization, fetches []uint64) counters {
	var d cache.DirectoryState
	cache.DirectoryReset(&d, o.NumSets, o.NumWays, int(o.LineBytes()))

	var c counters
	touch := func(line uint64) (resident bool) {
		set, way, found := o.Lookup(&d, 1, line)
		if found {
			cache.DirectoryVisit(&d, set, way)
			return true
		}
		Install(&d, set, Victim(&d, set), 1, line)
		c.requests++

		return false
	}
	for _, addr := range fetches {
		line := o.LineOf(addr)
		if !touch(line) {
			c.misses++
		}
		for ahead, end := o.ReadAhead(line); ahead < end; ahead += o.LineBytes() {
			touch(ahead)
		}
	}

	return c
}

func references() []reference {
	refs := make([]reference, 0, len(mi300xCounters))
	for _, c := range mi300xCounters {
		refs = append(refs, reference{c.kernel, c.passes, c.mi300x})
	}

	return refs
}

func within(got, want int, tolerance float64) bool {
	return math.Abs(float64(got-want)) <= tolerance*float64(want)
}

// The MI300X counters of every chase dispatch that has them: 30 kernels at 8
// passes and 6 captures at 1 or 2 passes, two counters each. residual lists
// the replayed values that are still more than 10 % from hardware; every other
// value must be within 10 %, and every listed one must be what the list says,
// so that a policy change shows up here either way.
func TestReplayAgainstMI300XCounters(t *testing.T) {
	type key struct {
		kernel string
		passes int
	}
	residual := map[key]counters{
		// Four ways and the page fold put the conflicts where hardware has
		// them, and the lines re-read per pass agree. Hardware keeps the
		// fetched lines of these layouts better than the lines read ahead:
		// 27 node lines miss per pass at 24 regions, not 48.
		{"instruction_page_chase_16_4096", 8}:  {misses: 88},
		{"instruction_page_chase_24_4096", 8}:  {misses: 401},
		{"instruction_page_chase_48_4096", 8}:  {misses: 486},
		{"instruction_page_chase_64_4096", 8}:  {misses: 444},
		{"instruction_page_chase_32_65536", 8}: {requests: 2386},
		{"instruction_page_chase_48_65536", 8}: {misses: 269, requests: 2322},
		{"instruction_page_chase_64_65536", 8}: {misses: 255, requests: 2231},
	}

	o := MI300X()
	values, close := 0, 0
	for _, ref := range references() {
		got := replay(o, chaseKernel(t, ref.kernel).fetches(ref.passes))
		known := residual[key{ref.kernel, ref.passes}]
		check := func(what string, got, want, listed int) {
			values++
			switch {
			case listed != 0 && got != listed:
				t.Errorf("%s x%d %s: replay %d, listed residual %d (MI300X %d)",
					ref.kernel, ref.passes, what, got, listed, want)
			case listed == 0 && !within(got, want, 0.10):
				t.Errorf("%s x%d %s: replay %d, MI300X %d", ref.kernel, ref.passes, what, got, want)
			case listed == 0:
				close++
			}
		}
		check("misses", got.misses, ref.mi300x.misses, known.misses)
		check("requests", got.requests, ref.mi300x.requests, known.requests)
	}
	if values != 72 || close != 63 {
		t.Errorf("%d of %d values within 10 %% of MI300X, want 63 of 72", close, values)
	}
}

// Layouts whose lines never compete for a way fix the read-ahead alone, and
// the replay must reproduce their counters to the last count.
func TestReplayIsExactWithoutConflicts(t *testing.T) {
	exact := map[string]bool{
		"instruction_page_chase_1_4096": true, "instruction_page_chase_1_65536": true,
		"instruction_page_chase_4_4096": true, "instruction_page_chase_4_65536": true,
		"instruction_page_chase_8_4096":            true,
		"instruction_pointer_chase_512_sequential": true, "instruction_pointer_chase_512_shuffled": true,
		"instruction_pointer_chase_960_sequential": true, "instruction_pointer_chase_960_shuffled": true,
		// Twice and four times the capacity in sequence: every line is read
		// again in every pass, and each 4 KiB page costs one miss.
		"instruction_pointer_chase_2048_sequential": true, "instruction_pointer_chase_4096_sequential": true,
	}
	o := MI300X()
	for _, ref := range references() {
		if !exact[ref.kernel] {
			continue
		}
		if got := replay(o, chaseKernel(t, ref.kernel).fetches(ref.passes)); got != ref.mi300x {
			t.Errorf("%s x%d: replay %+v, MI300X %+v", ref.kernel, ref.passes, got, ref.mi300x)
		}
	}
}

// One pass over 8 regions 64 KiB apart touches 505 lines, half the capacity,
// and MI300X still misses the pass-loop line once and reads 12 lines twice:
// four of the regions share the entry page's sets. A modulo index of the same
// geometry stacks all eight regions, and eight ways hold what four cannot.
func TestFirstPassConflictNeedsFourWaysAndThePageFold(t *testing.T) {
	fetches := chaseKernel(t, "instruction_page_chase_8_65536").fetches(1)
	mi300x := counters{misses: 30, requests: 517}

	if got := replay(MI300X(), fetches); got != mi300x {
		t.Errorf("4 ways, page fold: %+v, MI300X %+v", got, mi300x)
	}

	modulo := MI300X()
	modulo.IndexFoldShift = 0
	if got := replay(modulo, fetches); got == mi300x || got.misses <= mi300x.misses {
		t.Errorf("4 ways, modulo index: %+v, expected more conflicts than MI300X %+v", got, mi300x)
	}

	eightWays := MI300X()
	eightWays.NumSets, eightWays.NumWays, eightWays.IndexFoldShift = 128, 8, 7
	if got, none := replay(eightWays, fetches), (counters{misses: 29, requests: 505}); got != none {
		t.Errorf("8 ways: %+v, expected no conflict %+v", got, none)
	}
}

// Sequential code just over the capacity separates the associativity from the
// index: MI300X re-reads 109, 429 and 729 lines per pass with 1,024, 1,088 and
// 1,152 blocks, about five for each line over the capacity.
func TestSequentialOverflowRereadsFiveLinesPerExcessLine(t *testing.T) {
	for _, tc := range []struct {
		kernel          string
		mi300x, perPass int
	}{
		{"instruction_pointer_chase_1024_sequential", 109, 105},
		{"instruction_pointer_chase_1088_sequential", 429, 425},
		{"instruction_pointer_chase_1152_sequential", 729, 725},
	} {
		c := chaseKernel(t, tc.kernel)
		o := MI300X()
		got := replay(o, c.fetches(3)).requests - replay(o, c.fetches(2)).requests
		// Four lines per pass are still unexplained, at all three sizes.
		if got != tc.perPass || tc.mi300x-got != 4 {
			t.Errorf("%s: %d lines re-read per pass, want %d (MI300X %d)", tc.kernel, got, tc.perPass, tc.mi300x)
		}

		eightWays := o
		eightWays.NumSets, eightWays.NumWays, eightWays.IndexFoldShift = 128, 8, 7
		if wide := replay(eightWays, c.fetches(3)).requests - replay(eightWays, c.fetches(2)).requests; wide < tc.mi300x*5/4 {
			t.Errorf("%s: 8 ways re-read %d lines per pass, expected well over MI300X %d", tc.kernel, wide, tc.mi300x)
		}
	}
}
