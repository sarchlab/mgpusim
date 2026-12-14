package sample

import (
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/naming"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/tasks/tracing"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/driver"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
)

// The test drives the arrival and admission boundaries independently of CP ticks.
type kernelTimingSimulation struct {
	*sim.Simulation
	now     timing.VTimeInPicoSec
	tracker *tasks.Tracker
}

func (s *kernelTimingSimulation) CurrentTime() timing.VTimeInPicoSec { return s.now }
func (s *kernelTimingSimulation) TaskTracker() *tasks.Tracker        { return s.tracker }

func buildKernelTimingSystem(
	t *testing.T, selection tasks.Selection,
) (*kernelTimingSimulation, *driver.Comp, *cp.Comp) {
	t.Helper()
	g := gomega.NewWithT(t)
	s := &kernelTimingSimulation{Simulation: sim.MakeBuilder().Build(), now: 3}
	s.tracker = tasks.NewSelectiveTracker(s, s.NewID, func(naming.Named) bool { return true }, selection)
	t.Cleanup(func() { g.Expect(s.Terminate()).To(gomega.Succeed()) })
	d := modeling.MakeBuilder[*driver.Comp](driver.DefaultSpec()).WithSimulation(s).Build("Driver")
	processor := cp.MakeBuilder().WithSimulation(s).Build("GPU.CommandProcessor")
	port := twowaybuffered.MakeBuilder().WithSimulation(s).Build()
	processor.BindPort("ToDriver", port)
	direct.NewConnection("Link", s, timing.GHz).BindPort(port)
	return s, d, processor
}

func TestKernelOnlyTracingPreservesQueuedLaunchTime(t *testing.T) {
	g := gomega.NewWithT(t)
	old := *kernelOnlyTracing
	*kernelOnlyTracing = true
	t.Cleanup(func() { *kernelOnlyTracing = old })
	selection := timingTaskSelection()
	s, d, processor := buildKernelTimingSystem(t, selection)
	port := processor.Ports.ToDriver
	msg := messaging.Msg{ID: s.NewID(), Payload: protocol.LaunchKernelReq{}}
	g.Expect(selection.PortBuffer(port, msg, true)).To(gomega.BeTrue())
	g.Expect(selection.PortBuffer(port, msg, false)).To(gomega.BeFalse())
	g.Expect(selection.PortBuffer(port, messaging.Msg{Payload: protocol.HostCopyReq{}}, true)).To(gomega.BeFalse())

	tracker := s.TaskTracker()
	driverTime := tracing.NewBusyTimeTracer(nil)
	gpuTime := tracing.NewBusyTimeTracer(nil)
	dispatchTime := tracing.NewBusyTimeTracer(func(t tasks.Task) bool { return t.Kind == tasks.KindReqIn })
	queuedTime := tracing.NewBusyTimeTracer(func(t tasks.Task) bool {
		return t.Kind == tasks.KindIncomingBuffer && t.What == launchKernelRequest
	})
	tracker.Subscribe(queuedTime, port)
	tracker.Subscribe(driverTime, d)
	tracker.Subscribe(gpuTime, processor)
	tracker.Subscribe(dispatchTime, processor)
	launch := tracker.StartTask(d, tasks.StartInfo{Kind: "Driver Command", What: launchKernelCommand})
	g.Expect(tracker.StartReqOut(d, msg, launch)).To(gomega.BeZero())
	copyCommand := tasks.StartInfo{Kind: "Driver Command", What: "*driver.MemCopyH2DCommand"}
	g.Expect(tracker.StartTask(d, copyCommand)).To(gomega.BeZero())
	s.now = 5
	port.Deliver(msg)
	s.now = 11 // The CP finally admits the queued launch.
	received, ok := port.RetrieveIncoming()
	g.Expect(ok).To(gomega.BeTrue())
	handler := tracker.StartReqIn(processor, received)
	s.now = 19
	tracker.EndReqIn(handler)
	s.now = 23
	tracker.EndTask(launch)
	g.Expect(queuedTime.BusyTime()).To(gomega.Equal(timing.VTimeInPicoSec(6)))
	g.Expect(driverTime.BusyTime()).To(gomega.Equal(timing.VTimeInPicoSec(20)))
	g.Expect(gpuTime.BusyTime()).To(gomega.Equal(timing.VTimeInPicoSec(14)))
	g.Expect(dispatchTime.BusyTime()).To(gomega.Equal(timing.VTimeInPicoSec(8)))
}

func TestDetailedReportingRestoresFullTracing(t *testing.T) {
	g := gomega.NewWithT(t)
	old := *kernelOnlyTracing
	t.Cleanup(func() { *kernelOnlyTracing = old })
	*kernelOnlyTracing = false
	defaults := timingTaskSelection()
	g.Expect(defaults.Start).To(gomega.BeNil())
	g.Expect(defaults.PortBuffer).To(gomega.BeNil())
	*kernelOnlyTracing = true
	for name, detail := range map[string]*bool{
		"trace-vis":                     visTracing,
		"trace-mem":                     memTracing,
		"debug-isa":                     isaDebug,
		"report-all":                    reportAll,
		"report-inst-count":             instCountReportFlag,
		"report-cpi-stack":              reportCPIStackFlag,
		"report-cache-latency":          cacheLatencyReportFlag,
		"report-cache-hit-rate":         cacheHitRateReportFlag,
		"report-tlb-hit-rate":           tlbHitRateReportFlag,
		"report-rdma-transaction-count": rdmaTransactionCountReportFlag,
		"report-dram-transaction-count": dramTransactionCountReportFlag,
		"report-busy-time":              simdBusyTimeTracerFlag,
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

func TestWorkgroupReportSelectsOnlyReceivingCURequests(t *testing.T) {
	old := *reportWorkgroupPlacement
	t.Cleanup(func() { *reportWorkgroupPlacement = old })
	request := tasks.StartInfo{Kind: tasks.KindReqIn, What: "MapWGReq"}
	computeUnit := new(cu.Comp)
	*reportWorkgroupPlacement = false
	if kernelTimingTask(computeUnit, request) {
		t.Fatal("work-group tracking enabled by default")
	}
	*reportWorkgroupPlacement = true
	if !kernelTimingTask(computeUnit, request) || kernelTimingTask(new(cp.Comp), request) {
		t.Fatal("expected only CU admissions to be selected")
	}
	request.Kind = tasks.KindReqOut
	if kernelTimingTask(computeUnit, request) {
		t.Fatal("an outgoing request was selected")
	}
}

func TestInternalCopiesAreExcludedFromKernelTiming(t *testing.T) {
	g := gomega.NewWithT(t)
	selection := tasks.Selection{PortBuffer: kernelTimingBuffer, Start: kernelTimingTask}
	s, _, processor := buildKernelTimingSystem(t, selection)
	port := processor.Ports.ToDriver
	internal := messaging.Msg{ID: s.NewID(), Payload: protocol.LaunchKernelReq{InternalCopy: true}}
	g.Expect(selection.PortBuffer(port, internal, true)).To(gomega.BeFalse())
	g.Expect(s.TaskTracker().StartReqIn(processor, internal)).To(gomega.BeZero())
	g.Expect(isApplicationLaunch(tasks.Task{What: launchKernelRequest, Detail: internal})).To(gomega.BeFalse())
}
