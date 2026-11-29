package sample

import (
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/naming"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/tasks/tracing"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/driver"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
)

type kernelClock struct{ now timing.VTimeInPicoSec }

func (c *kernelClock) CurrentTime() timing.VTimeInPicoSec { return c.now }

func TestKernelOnlyTracingPreservesQueuedLaunchTime(t *testing.T) {
	g := gomega.NewWithT(t)
	old := *kernelOnlyTracing
	*kernelOnlyTracing = true
	t.Cleanup(func() { *kernelOnlyTracing = old })
	selection := timingTaskSelection()
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() { g.Expect(s.Terminate()).To(gomega.Succeed()) })
	d := modeling.MakeBuilder[*driver.Comp](driver.DefaultSpec()).WithSimulation(s).Build("Driver")
	processor := cp.MakeBuilder().WithSimulation(s).Build("GPU.CommandProcessor")
	port := twowaybuffered.MakeBuilder().WithSimulation(s).Build()
	processor.BindPort("ToDriver", port)
	msg := messaging.Msg{ID: s.NewID(), Payload: protocol.LaunchKernelReq{}}
	g.Expect(selection.PortBuffer(port, msg, true)).To(gomega.BeTrue())
	g.Expect(selection.PortBuffer(port, msg, false)).To(gomega.BeFalse())
	g.Expect(selection.PortBuffer(port, messaging.Msg{Payload: protocol.MemCopyH2DReq{}}, true)).To(gomega.BeFalse())

	clock := &kernelClock{now: 3}
	tracker := tasks.NewSelectiveTracker(clock, s.NewID, func(naming.Named) bool { return true }, selection)
	driverTime := tracing.NewBusyTimeTracer(nil)
	gpuTime := tracing.NewBusyTimeTracer(nil)
	dispatchTime := tracing.NewBusyTimeTracer(func(t tasks.Task) bool { return t.Kind == tasks.KindReqIn })
	tracker.Subscribe(driverTime, d)
	tracker.Subscribe(gpuTime, processor)
	tracker.Subscribe(dispatchTime, processor)
	launch := tracker.StartTask(d, tasks.StartInfo{Kind: "Driver Command", What: launchKernelCommand})
	g.Expect(tracker.StartReqOut(d, msg, launch)).To(gomega.BeZero())
	copyCommand := tasks.StartInfo{Kind: "Driver Command", What: "*driver.MemCopyH2DCommand"}
	g.Expect(tracker.StartTask(d, copyCommand)).To(gomega.BeZero())
	clock.now = 5
	buffer := tracker.StartTask(port, tasks.StartInfo{Kind: tasks.KindIncomingBuffer, What: launchKernelRequest})
	clock.now = 11 // The CP finally admits the queued launch.
	handler := tracker.StartReqIn(processor, msg)
	tracker.EndTask(buffer)
	clock.now = 19
	tracker.EndReqIn(handler)
	clock.now = 23
	tracker.EndTask(launch)
	g.Expect(driverTime.BusyTime()).To(gomega.Equal(timing.VTimeInPicoSec(20)))
	g.Expect(gpuTime.BusyTime()).To(gomega.Equal(timing.VTimeInPicoSec(14)))
	g.Expect(dispatchTime.BusyTime()).To(gomega.Equal(timing.VTimeInPicoSec(8)))
}

func TestDetailedReportingRestoresFullTracing(t *testing.T) {
	g := gomega.NewWithT(t)
	old := *kernelOnlyTracing
	t.Cleanup(func() { *kernelOnlyTracing = old })
	*kernelOnlyTracing = false
	g.Expect(timingTaskSelection().Start).To(gomega.BeNil())
	*kernelOnlyTracing = true
	for name, detail := range map[string]*bool{
		"report-all": reportAll, "report-inst-count": instCountReportFlag, "trace-vis": visTracing,
	} {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewWithT(t)
			original := *detail
			*detail = true
			t.Cleanup(func() { *detail = original })
			selection := timingTaskSelection()
			g.Expect(selection.Start).To(gomega.BeNil())
			g.Expect(selection.PortBuffer).To(gomega.BeNil())
		})
	}
}
