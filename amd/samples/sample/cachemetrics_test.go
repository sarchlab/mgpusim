package sample

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
)

func TestHitRateIncludesMALLButNotItsInterface(t *testing.T) {
	old := *cacheHitRateReportFlag
	*cacheHitRateReportFlag = true
	t.Cleanup(func() { *cacheHitRateReportFlag = old })
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() { _ = s.Terminate() })
	mall := modeling.MakeBuilder[*writethrough.Comp](writethrough.DefaultSpec()).WithSimulation(s).Build("GPU.MALL[0]")
	modeling.MakeBuilder[*lineadapter.Comp](lineadapter.DefaultSpec()).WithSimulation(s).Build("GPU.MALL[0].MALLInterface")
	r := new(reporter)
	r.injectCacheHitRateTracer(s)
	if len(r.cacheHitRateTracers) != 1 || r.cacheHitRateTracers[0].cache != mall {
		t.Fatal("expected a hit-rate tracer on just the MALL")
	}
}
