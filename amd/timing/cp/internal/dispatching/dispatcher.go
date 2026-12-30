package dispatching

import (
	"fmt"
	"log"

	daisen2 "github.com/sarchlab/akita/v5/monitoring"
	monitoring2 "github.com/sarchlab/akita/v5/monitoring"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/sampling"
)

// A PortSource provides ports by name. The Command Processor component
// satisfies this interface; dispatchers resolve the ports they use lazily,
// since port instances are assigned to the component after Build.
type PortSource interface {
	GetPortByName(name string) messaging.Port
}

// A Dispatcher is a sub-component of a command processor that can dispatch
// work-groups to compute units.
type Dispatcher interface {
	Name() string
	CurrentTime() timing.VTimeInPicoSec
	TaskTracker() *tasks.Tracker
	IsDispatching() bool
	StartDispatching(req messaging.Msg)
	Tick() (madeProgress bool)
}

// A DispatcherImpl is a ticking component that can dispatch work-groups.
//
// All mutable dispatch data belongs to its parent component State.
type DispatcherImpl struct {
	release       func(messaging.Msg, uint64) bool
	hws           []messaging.RemotePort
	queueStartXCD int
	timingSpec    XCDTiming
	history       func() *XCDHistory
	xcdPorts      []messaging.Port
	xcdBusy       func() []int
	sampler       *sampling.SampledEngine
	hooking.HookableBase

	cp                  Parent
	name                string
	portSource          PortSource
	respondingPortName  string
	dispatchingPortName string
	respondingPort      messaging.Port
	dispatchingPort     messaging.Port

	state                          func() *State
	alg                            algorithm
	dieAware                       dieAwareAlgorithm // non-nil iff alg dispatches per-die
	wavefrontDispatchCycles        int
	wavefrontsPerDispatchPeriod    int
	minWorkGroupDispatchCycles     int
	latencyTable                   []int
	constantKernelOverhead         int
	constantKernelLaunchOverhead   int
	subsequentKernelLaunchOverhead int
	wgScalingThreshold             int
	kernelFloorCycles              int
	cyclePeriod                    timing.VTimeInPicoSec

	monitor     *monitoring2.Monitor
	progressBar *daisen2.ProgressBar
}

// Name returns the name of the dispatcher
func (d *DispatcherImpl) Name() string {
	return d.name
}

// CurrentTime returns the current time, as told by the Command Processor that
// the dispatcher belongs to.
func (d *DispatcherImpl) CurrentTime() timing.VTimeInPicoSec {
	return d.cp.CurrentTime()
}

func (d *DispatcherImpl) getDispatchingPort() messaging.Port {
	if d.dispatchingPort == nil {
		d.dispatchingPort = d.portSource.GetPortByName(d.dispatchingPortName)
	}

	return d.dispatchingPort
}

func (d *DispatcherImpl) getRespondingPort() messaging.Port {
	if d.respondingPort == nil {
		d.respondingPort = d.portSource.GetPortByName(d.respondingPortName)
	}

	return d.respondingPort
}

// IsDispatching checks if the dispatcher is dispatching another kernel.
func (d *DispatcherImpl) IsDispatching() bool {
	return d.state().IsDispatching
}

// StartDispatching lets the dispatcher to start dispatch another kernel. A
// State.LaunchDelay that the parent set adds to the kernel's launch overhead.
func (d *DispatcherImpl) StartDispatching(req messaging.Msg) {
	d.mustNotBeDispatchingAnotherKernel()

	payload := req.Payload.(protocol.LaunchKernelReq)
	d.alg.StartNewKernel(
		kernels.KernelLaunchInfo{
			CodeObject: payload.CodeObject.Restore(),
			Packet:     &payload.Packet,
			PacketAddr: payload.PacketAddress,
			Selection:  payload.Selection,
		},
	)
	d.state().LaunchTaskID = d.cp.TaskTracker().StartReqIn(d.cp, req)
	d.state().Started = d.cp.CurrentTime()

	d.state().Dispatching = req
	d.state().IsDispatching = true

	if len(d.hws) > 0 {
		d.state().XCDRequests = make([]uint64, len(d.hws))
		d.state().WavesFrom = 0
		d.state().WavesDone = 0
		if d.timingSpec.Pipes > 0 {
			// Freeze all profiles together, before individual links can stall.
			rank := len(d.hws) - d.queueStartXCD + payload.YoungerQueues
			d.state().XCDStarts = d.history().begin(d.timingSpec, d.CurrentTime(), payload,
				rank, d.firstXCD(payload.YoungerQueues), len(d.hws), d.alg.NumWG())
		}
	}
	d.state().NumDispatchedWGs = 0
	d.state().NumCompletedWGs = 0
	for i := range d.state().DieCyclesLeft {
		d.state().DieCyclesLeft[i] = 0
	}
	if !d.state().FirstKernelLaunched {
		d.state().CycleLeft = d.constantKernelLaunchOverhead
		d.state().FirstKernelLaunched = true
	} else {
		if d.state().PrevKernelWGCount > 0 && d.wgScalingThreshold > 0 {
			scale := float64(d.wgScalingThreshold) / float64(d.state().PrevKernelWGCount)
			d.state().CycleLeft = int(float64(d.subsequentKernelLaunchOverhead) * scale)
		} else {
			d.state().CycleLeft = d.subsequentKernelLaunchOverhead
		}
	}

	d.state().CycleLeft += d.state().LaunchDelay
	d.state().LaunchDelay = 0

	d.initializeProgressBar(req.ID)
}

func (d *DispatcherImpl) initializeProgressBar(kernelID uint64) {
	if d.monitor != nil {
		if d.progressBar != nil {
			d.monitor.CompleteProgressBar(d.progressBar)
		}
		d.progressBar = d.monitor.CreateProgressBar(
			fmt.Sprintf("At %s, Kernel: %d, ", d.Name(), kernelID),
			uint64(d.alg.NumWG()),
		)
	}
}

// syncProgressBar derives observer state from checkpointed content. A load can
// replace counts without changing the enclosing State address or kernel ID.
func (d *DispatcherImpl) syncProgressBar() {
	if d.monitor == nil {
		return
	}
	state := d.state()
	if !state.IsDispatching {
		if d.progressBar != nil {
			d.monitor.CompleteProgressBar(d.progressBar)
			d.progressBar = nil
		}
		return
	}
	name := fmt.Sprintf("At %s, Kernel: %d, ", d.Name(), state.Dispatching.ID)
	total := uint64(d.alg.NumWG())
	finished := uint64(state.NumCompletedWGs)
	inProgress := uint64(state.NumDispatchedWGs - state.NumCompletedWGs)
	if d.progressBar != nil {
		snapshot := d.progressBar.Snapshot()
		if snapshot.Name == name && snapshot.Total == total && snapshot.Finished == finished &&
			snapshot.InProgress == inProgress {
			return
		}
		d.monitor.CompleteProgressBar(d.progressBar)
	}
	d.progressBar = d.monitor.CreateProgressBar(name, total)
	d.progressBar.IncrementInProgress(inProgress)
	d.progressBar.IncrementFinished(finished)
}

func (d *DispatcherImpl) mustNotBeDispatchingAnotherKernel() {
	if d.IsDispatching() {
		panic("dispatcher is dispatching another request")
	}
}

// Tick updates the state of the dispatcher.
func (d *DispatcherImpl) Tick() (madeProgress bool) {
	d.syncProgressBar()

	if d.state().CycleLeft > 0 {
		d.state().CycleLeft--
		return true
	}

	if d.state().IsDispatching {
		if d.kernelCompleted() {
			madeProgress = d.advanceCompletion() || madeProgress
		} else if len(d.hws) > 0 {
			madeProgress = d.submitPartitions() || madeProgress
		} else if d.dieAware != nil {
			madeProgress = d.tickPerDie() || madeProgress
		} else {
			// Dispatch up to 8 WGs per cycle
			for i := 0; i < 8; i++ {
				progress := d.dispatchNextWG()
				madeProgress = progress || madeProgress
				if !progress || d.state().CycleLeft > 0 {
					break
				}
			}
		}
	}

	madeProgress = d.processMessagesFromCU() || madeProgress

	return madeProgress
}

// CollectSamplingData matches only the retiring work-group's waves in a batched response.
func CollectSamplingData(
	sampler *sampling.SampledEngine,
	locations []protocol.WfDispatchLocation,
	times []protocol.WavefrontTiming,
) {
	if sampler == nil || sampler.IfDisable() {
		return
	}
	for _, l := range locations {
		var issue, finish timing.VTimeInPicoSec
		for _, sample := range times {
			if sample.WavefrontID == l.WavefrontID {
				issue, finish = sample.IssueTime, sample.FinishTime
				break
			}
		}
		sampler.Collect(issue, finish)
	}
}

func (d *DispatcherImpl) processMessagesFromCU() bool {
	if len(d.xcdPorts) == 0 {
		return d.processCompletionPort(d.getDispatchingPort())
	}
	progress := false
	for _, port := range d.xcdPorts {
		progress = d.processCompletionPort(port) || progress
	}
	return progress
}

func (d *DispatcherImpl) processCompletionPort(port messaging.Port) bool {
	madeProgress := false

	for i := 0; i < 8; i++ {
		msg, ok := port.PeekIncoming()
		if !ok {
			break
		}

		switch msg.Payload.(type) {
		case protocol.XCDDone:
			if !d.finishPartition(msg) {
				return madeProgress
			}
			port.RetrieveIncoming()
			madeProgress = true
		case protocol.WGCompletionMsg:

			count := 0
			for _, rspToID := range msg.Payload.(protocol.WGCompletionMsg).RspToIDs {
				location, ok := d.state().Inflight[rspToID]
				if ok {
					count++
					///sampling
					CollectSamplingData(d.sampler, location.Locations, msg.Payload.(protocol.WGCompletionMsg).Timings)
				}
			}

			if count == 0 {
				return madeProgress
			} else if count < len(msg.Payload.(protocol.WGCompletionMsg).RspToIDs) {
				log.Panic(
					"all finished WGs must be from the same dispatcher")
			}

			for _, rspToID := range msg.Payload.(protocol.WGCompletionMsg).RspToIDs {
				location := d.state().Inflight[rspToID]
				d.alg.FreeResources(mustRestore(location))
				delete(d.state().Inflight, rspToID)
				d.state().NumCompletedWGs++
				if d.state().NumCompletedWGs == d.alg.NumWG() {
					d.state().WavesDone = d.cp.CurrentTime()
					d.state().CompletionLeft = d.completionCycles()
				}

				d.cp.TaskTracker().EndReqOut(d.state().WgTaskIDs[rspToID])
				delete(d.state().WgTaskIDs, rspToID)

				if d.progressBar != nil {
					d.progressBar.MoveInProgressToFinished(1)
				}
			}

			port.RetrieveIncoming()
			madeProgress = true
		default:
			// Unknown message type, stop processing
			return madeProgress
		}
	}

	return madeProgress
}

// countDispatchedWG counts one more dispatched work-group, and notes when the
// kernel's first one went out.
func (d *DispatcherImpl) countDispatchedWG() {
	if d.state().NumDispatchedWGs == 0 {
		d.state().WavesFrom = d.cp.CurrentTime()
	}
	d.state().NumDispatchedWGs++
}

// advanceCompletion runs the end of a kernel whose work-groups are done. The
// release starts at once and runs while the completion overhead counts down;
// the kernel completes when both are over.
func (d *DispatcherImpl) advanceCompletion() bool {
	if d.state().CompletionLeft == 0 {
		return d.completeKernel()
	}

	d.state().CompletionLeft--
	if d.release != nil && !d.state().Released && d.getRespondingPort().CanSend() {
		d.state().Released = d.release(d.state().Dispatching, d.state().LaunchTaskID)
	}

	return true
}

// completionCycles is how long the kernel takes to complete after its last
// work-group: the constant overhead, or longer if the floor from the kernel's
// start has not passed by then.
func (d *DispatcherImpl) completionCycles() int {
	cycles := d.constantKernelOverhead
	if d.kernelFloorCycles == 0 {
		return cycles
	}

	floor := d.state().Started + timing.VTimeInPicoSec(d.kernelFloorCycles)*d.cyclePeriod
	if now := d.cp.CurrentTime(); floor > now {
		cycles = max(cycles, int((floor-now+d.cyclePeriod-1)/d.cyclePeriod))
	}

	return cycles
}

func (d *DispatcherImpl) kernelCompleted() bool {
	if d.state().Current.Valid {
		return false
	}

	if d.alg.HasNext() {
		return false
	}

	if d.state().NumCompletedWGs < d.state().NumDispatchedWGs {
		return false
	}

	return true
}

func (d *DispatcherImpl) completeKernel() (
	madeProgress bool,
) {
	req := d.state().Dispatching

	port := d.getRespondingPort()
	if !port.CanSend() {
		return false
	}
	if d.release != nil && !d.state().Released && !d.release(req, d.state().LaunchTaskID) {
		return false
	}
	d.state().Released = false

	rsp := messaging.Msg{ID: d.cp.NewID(),
		Src:   port.AsRemote(),
		Dst:   req.Src,
		RspTo: req.ID, Payload: protocol.LaunchKernelRsp{}}

	port.Send(rsp)

	d.state().PrevKernelWGCount = d.state().NumDispatchedWGs
	d.state().Dispatching = messaging.Msg{Payload: protocol.LaunchKernelReq{}}
	d.state().IsDispatching = false

	if d.monitor != nil {
		d.monitor.CompleteProgressBar(d.progressBar)
		d.progressBar = nil
	}

	d.cp.TaskTracker().EndReqIn(d.state().LaunchTaskID)
	d.state().LaunchTaskID = 0

	return true
}

func (d *DispatcherImpl) mapWG(wg kernels.WorkGroupValue, locations []protocol.WfDispatchLocation) protocol.MapWGReq {
	launch := d.state().Dispatching.Payload.(protocol.LaunchKernelReq)
	wg.Packet.Preload = launch.Preload
	return protocol.MapWGReq{WorkGroup: wg, PID: launch.PID, Wavefronts: locations}
}

func (d *DispatcherImpl) dispatchNextWG() (madeProgress bool) {
	if !d.state().Current.Valid {
		if !d.alg.HasNext() {
			return false
		}
		d.state().Current = saveLocation(d.alg.Next())
		if !d.state().Current.Valid {
			return false
		}
	}

	port := d.getDispatchingPort()
	if !port.CanSend() {
		return false
	}

	req := messaging.Msg{ID: d.cp.NewID(),
		Src: port.AsRemote(),
		Dst: d.state().Current.CU, Payload: d.mapWG(d.state().Current.WG, d.state().Current.Locations)}

	d.state().WgTaskIDs[req.ID] = d.cp.TaskTracker().StartReqOut(d, req, d.state().LaunchTaskID)
	port.Send(req)

	d.state().Current.Valid = false
	d.countDispatchedWG()
	d.state().Inflight[req.ID] = d.state().Current
	d.state().CycleLeft = d.latencyTable[len(d.state().Current.Locations)]

	if d.progressBar != nil {
		d.progressBar.IncrementInProgress(1)
	}

	// The MapWGReq req_out is opened on the dispatcher domain (d), while its
	// parent — the LaunchKernelReq req_in — lives on the Command Processor
	// domain (d.cp). This cross-domain parent link is intentional and resolves
	// correctly: the vis DBTracer is the same instance attached to both d (via
	// report.go / the CP builder) and d.cp (via RegisterComponent), so both
	// tasks land in one trace database keyed by task ID.

	return true
}

// tickPerDie advances all dies one cycle: each die whose rate gate is free may
// dispatch one work-group this cycle, so up to NumDies work-groups dispatch per
// cycle (one per die), each die independently throttled by its dispatch rate.
func (d *DispatcherImpl) tickPerDie() (madeProgress bool) {
	for die := range d.state().DieCyclesLeft {
		if len(d.xcdPorts) > 0 {
			if d.xcdBusy()[die] > 0 {
				continue
			}
		} else if d.state().DieCyclesLeft[die] > 0 {
			d.state().DieCyclesLeft[die]--
			madeProgress = true
			continue
		}

		if d.dispatchNextWGForDie(die) {
			madeProgress = true
		}
	}

	return madeProgress
}

// dispatchNextWGForDie dispatches one work-group on the given die and arms that
// die's rate gate. Check port capacity before reserving CU resources so a
// full port cannot strand a reserved work-group.
func (d *DispatcherImpl) dispatchNextWGForDie(die int) (madeProgress bool) {
	var port messaging.Port
	if len(d.xcdPorts) > 0 {
		port = d.xcdPorts[die]
	} else {
		port = d.getDispatchingPort()
	}
	if !port.CanSend() {
		return false
	}

	loc := d.dieAware.NextForDie(die)
	if !loc.valid {
		return false
	}

	req := messaging.Msg{ID: d.cp.NewID(),
		Src: port.AsRemote(),
		Dst: loc.cu, Payload: d.mapWG(kernels.WorkGroupSnapshot(loc.wg), loc.locations)}

	d.state().WgTaskIDs[req.ID] = d.cp.TaskTracker().StartReqOut(d, req, d.state().LaunchTaskID)
	port.Send(req)

	d.countDispatchedWG()
	d.state().Inflight[req.ID] = saveLocation(loc)
	// A work-group occupies a dispatch slot and consumes wavefront throughput.
	// Charge the slower of the two rates. This dispatch consumes the first cycle.
	cycles := d.workGroupDispatchCycles(len(loc.locations))
	if len(d.xcdPorts) > 0 {
		// Shared by all active kernels. The CP advances each physical
		// dispatch link once per tick, before any kernel can issue.
		d.xcdBusy()[die] = max(1, cycles)
	} else {
		d.state().DieCyclesLeft[die] = max(0, cycles-1)
	}

	if d.progressBar != nil {
		d.progressBar.IncrementInProgress(1)
	}

	return true
}

func (d *DispatcherImpl) workGroupDispatchCycles(wavefronts int) int {
	// Round up to the next cycle so fractional throughput never allows
	// the next work-group to dispatch early.
	width := d.wavefrontsPerDispatchPeriod
	wavefrontCycles := (d.wavefrontDispatchCycles*wavefronts + width - 1) / width
	return max(d.minWorkGroupDispatchCycles, wavefrontCycles)
}

// Parent supplies the simulation services owned by the command processor.
type Parent interface {
	tasks.Owner
	CurrentTime() timing.VTimeInPicoSec
	NewID() uint64
	TaskTracker() *tasks.Tracker
}

func (d *DispatcherImpl) TaskTracker() *tasks.Tracker { return d.cp.TaskTracker() }
