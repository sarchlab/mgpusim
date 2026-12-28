package timingconfig

import (
	"fmt"
	"math"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/stridedaccess"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/stridedstore"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/gpubuilder"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi300x"
)

// roundCycles runs a strided kernel of four waves on a small MI300X with 8
// and with 64 rounds and returns the cycles of one further round.
func roundCycles(t *testing.T, build func(rt *gpuruntime.Runtime, rounds int) benchmarks.Benchmark) int {
	t.Helper()
	return roundCyclesBetween(t, 8, 64, build)
}

// roundCyclesBetween runs a kernel with fewer and with more rounds and
// returns the cycles of one further round.
func roundCyclesBetween(
	t *testing.T, fewer, more int, build func(rt *gpuruntime.Runtime, rounds int) benchmarks.Benchmark,
) int {
	t.Helper()
	return int(measureRounds(t, fewer, more, build, readTiming{}))
}

type readTiming struct {
	disableReturnPipeline bool
	disableReadResume     bool
}

func measureRounds(t *testing.T, fewer, more int,
	build func(rt *gpuruntime.Runtime, rounds int) benchmarks.Benchmark, timing readTiming,
) float64 {
	t.Helper()
	var end [2]int64
	var period int64
	for i, rounds := range []int{fewer, more} {
		p := buildStandaloneGPU(t, "mi300x", 21, false, func(b gpubuilder.GPUBuilder) gpubuilder.GPUBuilder {
			gpu := b.(mi300x.Builder).WithNumShaderArray(mi300x.NumXCD).WithNumCUPerShaderArray(1)
			if timing.disableReturnPipeline {
				texture := expectedMI300XTexture()
				texture.NTReadReturnPipeline = false
				gpu = gpu.WithTexture(texture)
			}
			if timing.disableReadResume {
				gpu = gpu.WithReadResumption(0, 0)
			}
			return gpu
		})
		b := build(p.rt, rounds)
		b.SelectGPU([]int{1})
		b.SetVerification(true)
		r := runner.New(p.sim, p.rt)
		r.AddBenchmark(b)
		if err := p.sim.Initialize(); err != nil {
			t.Fatal(err)
		}
		if err := r.Run(); err != nil {
			t.Fatal(err)
		}
		end[i] = int64(p.sim.Engine().CurrentTime())
		period = int64(p.gpu.CommandProcessor.Spec.Freq.Period())
	}
	return float64(end[1]-end[0]) / float64(int64(more-fewer)*period)
}

// The lines of a wave fall in the four sets of the vector L1 by their line
// number. A lane stride of one line spreads the 64 lines of a store over all
// four sets, two lines over two and four lines puts all of them in one. The
// port of a set takes a stored line every four cycles, so four waves of
// stores need 256, 512 and 1024 cycles a round for the set work. With a
// one-line stride, the end-to-end store path limits the round to 442 cycles
// at the 525 MHz L2 input rate. Check both the modeled cycle counts and
// the measured MI300X temporal and non-temporal slopes.
func TestMI300XStoreLinesOfOneSetTakeTurns(t *testing.T) {
	for _, policy := range []string{"T", "NT"} {
		for _, tc := range []struct{ strideLines, want, temporal, nonTemporal int }{
			{1, 442, 426, 431},
			{2, 512, 522, 510},
			{4, 1024, 1027, 1002},
		} {
			t.Run(fmt.Sprintf("%s/%d lines", policy, tc.strideLines), func(t *testing.T) {
				got := roundCycles(t, func(rt *gpuruntime.Runtime, rounds int) benchmarks.Benchmark {
					b := stridedstore.NewBenchmark(rt)
					b.Arch, b.CachePolicy = arch.CDNA3, policy
					b.NumWaves, b.LaneStrideBytes, b.WritesPerLane = 4, 128*tc.strideLines, rounds
					return b
				})
				if got < tc.want-8 || got > tc.want+8 {
					t.Fatalf("a round of stores takes %d cycles, want %d", got, tc.want)
				}
				measured := tc.temporal
				if policy == "NT" {
					measured = tc.nonTemporal
				}
				if got*100 < measured*95 || got*100 > measured*105 {
					t.Fatalf("a round of stores takes %d cycles, want within 5%% of %d", got, measured)
				}
			})
		}
	}
}

// A non-temporal read takes the port of its set for two cycles. Four waves
// that read 64 lines of one set need 512 cycles a round; spread over two or
// four sets the port is not the limit. With one wave per SIMD the loop
// exposes the CU read-resume delay on every round. Measure it separately
// from both the direct response (about 300 cycles) and the NT return path.
// TestNTReadReturnTiming separately checks the 14-cycle single response.
// MI300X measures 307, 303 and 509 cycles. A temporal read is
// served from the resident lines and does not use the port (256 cycles,
// measured 256).
func TestMI300XBypassReadsOfOneSetTakeTurns(t *testing.T) {
	for _, tc := range []struct {
		nt                bool
		strideLines, want int
	}{{true, 1, 300}, {true, 2, 300}, {true, 4, 512}, {false, 4, 256}} {
		t.Run(fmt.Sprintf("nt=%v/%d lines", tc.nt, tc.strideLines), func(t *testing.T) {
			build := func(rt *gpuruntime.Runtime, rounds int) benchmarks.Benchmark {
				b := stridedaccess.NewBenchmark(rt)
				b.Arch, b.NonTemporal = arch.CDNA3, tc.nt
				b.NumWaves, b.LaneStrideBytes, b.ReadsPerLane = 4, 128*tc.strideLines, rounds
				return b
			}
			if tc.nt && tc.strideLines < 4 {
				direct := measureRounds(t, 8, 64, build, readTiming{
					disableReturnPipeline: true, disableReadResume: true,
				})
				resumed := measureRounds(t, 8, 64, build, readTiming{disableReturnPipeline: true})
				got := measureRounds(t, 8, 64, build, readTiming{})
				if direct < float64(tc.want-8) || direct > float64(tc.want+8) {
					t.Fatalf("direct response takes %.3f cycles, want %d", direct, tc.want)
				}
				// Round each difference once. Truncating two slopes separately
				// can turn 316.03 - 303.99 cycles into 13 cycles.
				if math.Round(resumed-direct) != 12 {
					t.Fatalf("CU read resumption adds %.3f cycles per four-wave round, want 12", resumed-direct)
				}
				if math.Round(got-resumed) != 12 {
					t.Fatalf("NT return adds %.3f cycles per four-wave round, want 12", got-resumed)
				}
				return
			}
			got := roundCycles(t, build)
			if got < tc.want-8 || got > tc.want+8 {
				t.Fatalf("a round of reads takes %d cycles, want %d", got, tc.want)
			}
		})
	}
}

// With four private waves, nearby requests often revisit a pending
// translation. Two waves with a page between lanes can have many distinct
// misses in flight. A fixed serialized cost per page fails one of the two.
func TestMI300XPendingPageTiming(t *testing.T) {
	for _, tc := range []struct{ waves, strideKiB, pages, measured int }{
		{4, 256, 32, 258},
		{4, 264, 33, 3522},
		{2, 528, 33, 995},
		{2, 544, 34, 1040},
		{4, 512, 64, 2145},
		{2, 2048, 127, 639},
		{8, 512, 127, 3959},
	} {
		t.Run(fmt.Sprintf("%d_pages/%d_waves", tc.pages, tc.waves), func(t *testing.T) {
			got := roundCyclesBetween(t, 64, 512, func(rt *gpuruntime.Runtime, rounds int) benchmarks.Benchmark {
				b := stridedaccess.NewBenchmark(rt)
				b.Arch, b.Sweep, b.WaveLayout = arch.CDNA3, "page", "private"
				b.NumWaves, b.LaneStrideBytes, b.ReadsPerLane = tc.waves, tc.strideKiB<<10, rounds
				return b
			})
			// MI300X strided_read, temporal, 64 to 512 rounds at 1680 MHz.
			t.Logf("%d waves, %d KiB stride: %d cycles per round", tc.waves, tc.strideKiB, got)
			if got < tc.measured*85/100 || got > tc.measured*115/100 {
				t.Fatalf("got %d cycles per round, want within 15%% of %d", got, tc.measured)
			}
		})
	}
}
