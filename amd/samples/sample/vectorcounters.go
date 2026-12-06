package sample

import (
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/tasks/tracing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorat"
)

type textureCounter struct {
	cu     *cu.Comp
	ta, td *tracing.BusyTimeTracer
}

func pipelineBusy(what string) *tracing.BusyTimeTracer {
	return tracing.NewBusyTimeTracer(func(t tasks.Task) bool {
		return t.Kind == tasks.KindPipeline && t.What == what
	})
}

func (r *reporter) injectVectorCounters(s *simulation.Simulation) {
	if !*reportAll {
		return
	}
	for _, comp := range s.Components() {
		c, ok := comp.(*cu.Comp)
		if !ok || c.Spec.Texture == (cu.TextureSpec{}) {
			continue
		}
		t := textureCounter{cu: c, ta: pipelineBusy(c.Name() + ".TA"), td: pipelineBusy(c.Name() + ".TD")}
		r.textureCounters = append(r.textureCounters, t)
		s.TaskTracker().Subscribe(t.ta, c)
		s.TaskTracker().Subscribe(t.td, c)
	}
}

func (r *reporter) reportVectorCounters() {
	if !*reportAll {
		return
	}
	for _, comp := range r.simulation.Components() {
		if c, ok := comp.(*vectorat.Comp); ok {
			r.dataRecorder.InsertData(tableName, metric{
				Location: c.Name(), What: "ta_write_data_stall_cycles",
				Value: float64(c.Spec.Freq.Cycle(c.State.StoreIngress.StallTime)), Unit: "cycle",
			})
		}
	}
	for _, t := range r.textureCounters {
		texture := &t.cu.State.Texture
		wait := texture.TDCacheWaitTime
		if texture.TDCacheWaiting {
			wait += t.cu.CurrentTime() - texture.TDCacheWaitStart
		}
		r.dataRecorder.InsertData(tableName, metric{
			Location: t.cu.Name(), What: "td_tc_stall_cycles",
			Value: float64(t.cu.Spec.Freq.Cycle(wait)), Unit: "cycle",
		})
		data := texture.StoreData.StallTime
		if texture.StoreData.Stalled {
			data += t.cu.CurrentTime() - texture.StoreData.StallStart
		}
		r.dataRecorder.InsertData(tableName, metric{
			Location: t.cu.Name(), What: "ta_data_exit_stall_cycles",
			Value: float64(t.cu.Spec.Freq.Cycle(data)), Unit: "cycle",
		})
		r.dataRecorder.InsertData(tableName, metric{
			Location: t.cu.Name(), What: "ta_address_stall_cycles",
			Value: float64(t.cu.Spec.Freq.Cycle(t.cu.State.Texture.AddressStallTime)), Unit: "cycle",
		})
		r.dataRecorder.InsertData(tableName, metric{
			Location: t.cu.Name(), What: "ta_busy_cycles",
			Value: float64(t.cu.Spec.Freq.Cycle(t.ta.BusyTime())), Unit: "cycle",
		})
		r.dataRecorder.InsertData(tableName, metric{
			Location: t.cu.Name(), What: "td_busy_cycles",
			Value: float64(t.cu.Spec.Freq.Cycle(t.td.BusyTime())), Unit: "cycle",
		})
	}
}
