package cp

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/rdma"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// ctrlMiddleware runs cache flush, kernel-start L1 invalidation, RDMA
// drain/restart, and the page-migration commands (see migration.go). Driver
// flush drains, flushes, and invalidates L1 before L2, then enables all
// caches. Kernel start drains, invalidates, and enables L1S/L1V, and the L1I
// with Spec.InvalidateL1IOnKernelStart, so an earlier kernel cannot leave
// stale private cache lines. Each step waits for all acknowledgements before
// advancing.
type ctrlMiddleware struct {
	comp *Comp
}

func (m *ctrlMiddleware) toDriver() messaging.Port {
	return m.comp.Ports.ToDriver
}

func (m *ctrlMiddleware) toCaches() messaging.Port {
	return m.comp.Ports.ToCaches
}

func (m *ctrlMiddleware) toRDMA() messaging.Port {
	return m.comp.Ports.ToRDMA
}

func (m *ctrlMiddleware) Tick() bool {
	madeProgress := false

	madeProgress = m.resumeWaitingSeq() || madeProgress
	madeProgress = m.resumeL1I() || madeProgress
	madeProgress = m.sendPendingReqs() || madeProgress
	madeProgress = m.sendMigrationMsgs() || madeProgress
	madeProgress = m.sendPendingDriverRsps() || madeProgress
	madeProgress = m.processReqFromDriver() || madeProgress
	madeProgress = m.acceptMigrationReqs() || madeProgress
	madeProgress = m.processRspFromRDMA() || madeProgress
	madeProgress = m.processRspFromCaches() || madeProgress
	madeProgress = m.processRspFromTranslation() || madeProgress
	madeProgress = m.processRspFromDataMover() || madeProgress
	madeProgress = m.startL2Ops() || madeProgress
	madeProgress = m.advanceShootdown() || madeProgress

	return madeProgress
}

// sendPendingReqs drains the outbound control-message queues as the ports
// become available.
func (m *ctrlMiddleware) sendPendingReqs() bool {
	return drainCtrlQueue(m.toCaches(), &m.comp.State.PendingCacheReqs)
}

func drainCtrlQueue(
	port messaging.Port,
	queue *[]messaging.Msg,
) bool {
	madeProgress := false

	for len(*queue) > 0 && port.CanSend() {
		port.Send((*queue)[0])
		*queue = (*queue)[1:]
		madeProgress = true
	}

	return madeProgress
}

// sendPendingDriverRsps sends the queued responses to the driver.
func (m *ctrlMiddleware) sendPendingDriverRsps() bool {
	state := &m.comp.State

	if len(state.PendingDriverRsps) == 0 {
		return false
	}

	if !m.toDriver().CanSend() {
		return false
	}

	kind := state.PendingDriverRsps[0]
	meta := messaging.Msg{
		ID:  m.comp.NewID(),
		Src: m.toDriver().AsRemote(),
		Dst: m.comp.Spec.Driver,
	}

	switch kind {
	case driverRspFlushDone:
		meta.Dst = state.CurrFlushReq.Src
		meta.RspTo = state.CurrFlushReq.ID
		meta.Payload = protocol.GeneralRsp{}
	case driverRspRDMADrainDone:
		meta.Payload = protocol.RDMADrainRspToDriver{}
	case driverRspRDMARestartDone:
		meta.Payload = protocol.RDMARestartRspToDriver{}
	default:
		panic("unknown driver response kind " + kind)
	}
	m.toDriver().Send(meta)
	if kind == driverRspFlushDone {
		// Close the request opened by cpMiddleware.processFlushReq.
		m.comp.TaskTracker().EndReqIn(state.FlushTaskID)
		state.FlushTaskID = 0
		state.CurrFlushReq = messaging.Msg{Payload: protocol.FlushReq{}}
	}

	state.PendingDriverRsps = state.PendingDriverRsps[1:]

	return true
}

func (m *ctrlMiddleware) processReqFromDriver() bool {
	msg, ok := m.toDriver().PeekIncoming()
	if !ok {
		return false
	}

	switch msg.Payload.(type) {
	case protocol.RDMADrainCmdFromDriver:
		req := msg

		return m.processRDMADrainCmd(req)
	case protocol.RDMARestartCmdFromDriver:
		req := msg

		return m.processRDMARestartCmd(req)
	}

	return false
}

func (m *ctrlMiddleware) processRDMADrainCmd(
	cmd messaging.Msg,
) bool {
	if !m.toRDMA().CanSend() {
		return false
	}

	req := messaging.Msg{ID: m.comp.NewID(),
		Src: m.toRDMA().AsRemote(),
		Dst: m.comp.Spec.RDMA, Payload: rdma.DrainReq{}}

	m.toRDMA().Send(req)

	m.toDriver().RetrieveIncoming()

	return true
}

func (m *ctrlMiddleware) processRDMARestartCmd(
	cmd messaging.Msg,
) bool {
	if !m.toRDMA().CanSend() {
		return false
	}

	req := messaging.Msg{ID: m.comp.NewID(),
		Src: m.toRDMA().AsRemote(),
		Dst: m.comp.Spec.RDMA, Payload: rdma.RestartReq{}}

	m.toRDMA().Send(req)

	m.toDriver().RetrieveIncoming()

	return true
}

func (m *ctrlMiddleware) processRspFromRDMA() bool {
	msg, ok := m.toRDMA().PeekIncoming()
	if !ok {
		return false
	}

	state := &m.comp.State

	switch msg.Payload.(type) {
	case rdma.DrainRsp:
		state.PendingDriverRsps = append(
			state.PendingDriverRsps, driverRspRDMADrainDone)
	case rdma.RestartRsp:
		state.PendingDriverRsps = append(
			state.PendingDriverRsps, driverRspRDMARestartDone)
	default:
		panic("never")
	}

	m.toRDMA().RetrieveIncoming()

	return true
}

// A package-wide private-L2 fence can collect all ready slice ACKs in one
// tick. Page jobs also drain their ready ACKs. The existing L1 acquire and
// driver flush controller consume one sequence ACK per tick.
func (m *ctrlMiddleware) processRspFromCaches() bool {
	port := m.toCaches()
	madeProgress := false
	sequenceAcked := false

	for {
		msg, ok := port.PeekIncoming()
		if !ok {
			return madeProgress
		}

		mustBeSuccessfulCtrlRsp(msg)

		if _, ok := m.comp.State.CtrlWaits[msg.RspTo]; ok {
			port.RetrieveIncoming()
			m.migrationAcked(msg.RspTo)

			madeProgress = true

			continue
		}

		if sequenceAcked && !m.inXCDFence() {
			return madeProgress
		}

		port.RetrieveIncoming()
		m.ackReceived()

		sequenceAcked = true
		madeProgress = true
	}
}

const (
	kernelStartCodeStep = 3 // after L1 Drain, Invalidate and Enable
	kernelStartL2Step   = 4 // after the L2 code invalidation
)

// inXCDFence reports whether the sequence waits for the L2 caches of every
// die, which answer independently, so that their ACKs are collected together.
func (m *ctrlMiddleware) inXCDFence() bool {
	s := &m.comp.State
	if s.CtrlSeq == ctrlSeqKernelRelease {
		return true
	}

	return s.CtrlSeq == ctrlSeqKernelStart &&
		(s.CtrlStep == kernelStartCodeStep || s.AcquireRemoteWrites && s.CtrlStep >= kernelStartL2Step)
}

func mustBeSuccessfulCtrlRsp(msg messaging.Msg) {
	rsp, ok := msg.Payload.(memcontrolprotocol.Rsp)
	if !ok {
		panic("never")
	}

	if !rsp.Success {
		panic(fmt.Sprintf(
			"control command %d to %s failed: %s",
			rsp.Command, msg.Src, rsp.Error))
	}
}

func (m *ctrlMiddleware) ackReceived() {
	state := &m.comp.State

	if state.PendingAcks == 0 {
		panic("received a control response while no ack is pending")
	}

	state.PendingAcks--
	if state.PendingAcks == 0 {
		m.advanceSeq()
	}
}

// startSeq starts a control sequence and runs its first step.
func (m *ctrlMiddleware) startSeq(seq string) {
	state := &m.comp.State

	state.CtrlSeq = seq
	state.CtrlStep = -1

	m.advanceSeq()
}

// stepNotReady is returned by a step that has to run again at a later time.
// The step has asked for a tick at that time.
const stepNotReady = -1

// advanceSeq runs the steps of the current sequence until a step expects
// responses or is not ready, or until the sequence finishes.
func (m *ctrlMiddleware) advanceSeq() {
	state := &m.comp.State

	for state.CtrlSeq != ctrlSeqNone {
		state.CtrlStep++

		expectedAcks := m.execStep()
		if expectedAcks == stepNotReady {
			state.CtrlStep--
			state.CtrlWaiting = true

			return
		}

		if expectedAcks > 0 {
			state.PendingAcks = uint64(expectedAcks)
			return
		}
	}
}

// resumeWaitingSeq retries a step that was not ready. A tick before the step's
// time finds it not ready again and is no progress, so the Command Processor
// does not tick while the step waits.
func (m *ctrlMiddleware) resumeWaitingSeq() bool {
	state := &m.comp.State
	if !state.CtrlWaiting {
		return false
	}

	state.CtrlWaiting = false
	m.advanceSeq()

	return !state.CtrlWaiting
}

func (m *ctrlMiddleware) execStep() int {
	state := &m.comp.State

	switch state.CtrlSeq {
	case ctrlSeqFlush:
		if req := state.CurrFlushReq.Payload.(protocol.FlushReq); req.ByteSize != 0 {
			return m.execCopyStep(state.CtrlStep, req)
		}
		return m.execFlushStep(state.CtrlStep)
	case ctrlSeqKernelRelease:
		return m.execReleaseStep(state.CtrlStep)
	case ctrlSeqKernelStart:
		return m.execKernelStartStep(state.CtrlStep)
	default:
		panic("unknown control sequence " + state.CtrlSeq)
	}
}

func (m *ctrlMiddleware) l1Caches() []messaging.RemotePort {
	l1s := make([]messaging.RemotePort, 0,
		len(m.comp.Spec.L1ICaches)+len(m.comp.Spec.L1SCaches)+len(m.comp.Spec.L1VCaches))
	l1s = append(l1s, m.comp.Spec.L1ICaches...)
	l1s = append(l1s, m.comp.Spec.L1SCaches...)
	l1s = append(l1s, m.comp.Spec.L1VCaches...)

	return l1s
}

func (m *ctrlMiddleware) allCaches() []messaging.RemotePort {
	return append(m.l1Caches(), m.comp.Spec.L2Caches...)
}

// kernelStartCaches returns the L1 caches that the kernel-start acquire
// invalidates: the scalar and vector L1 caches, which can hold data written
// by an earlier kernel or copy, and, with Spec.InvalidateL1IOnKernelStart, the
// instruction caches.
func (m *ctrlMiddleware) kernelStartCaches() []messaging.RemotePort {
	if m.comp.Spec.InvalidateL1IOnKernelStart {
		return m.l1Caches()
	}

	l1s := make([]messaging.RemotePort, 0,
		len(m.comp.Spec.L1SCaches)+len(m.comp.Spec.L1VCaches))
	l1s = append(l1s, m.comp.Spec.L1SCaches...)
	l1s = append(l1s, m.comp.Spec.L1VCaches...)

	return l1s
}

// kernelStartEnables returns the caches that the kernel-start sequence
// enables again. A dispatch can restart instruction read-ahead while keeping
// resident lines. A profiler pass can hold the instruction caches paused.
func (m *ctrlMiddleware) kernelStartEnables() []messaging.RemotePort {
	if !m.holdsL1I() {
		// Enabling the still-running L1I restarts its stream while retaining the lines.
		if m.comp.State.RestartL1I {
			return m.l1Caches()
		}
		return m.kernelStartCaches()
	}

	l1s := make([]messaging.RemotePort, 0, len(m.comp.Spec.L1SCaches)+len(m.comp.Spec.L1VCaches))
	l1s = append(l1s, m.comp.Spec.L1SCaches...)
	l1s = append(l1s, m.comp.Spec.L1VCaches...)

	return l1s
}

// invalidateL2Code drops the lines of the code ranges from every L2 cache,
// which keep running. It returns the number of ACKs to wait for.
func (m *ctrlMiddleware) invalidateL2Code(code []memcontrolprotocol.AddressRange) int {
	s := &m.comp.State
	for _, r := range code {
		for _, dst := range m.comp.Spec.L2Caches {
			s.PendingCacheReqs = append(s.PendingCacheReqs, messaging.Msg{
				ID: m.comp.NewID(), Src: m.toCaches().AsRemote(), Dst: dst,
				Payload: memcontrolprotocol.Req{Command: memcontrolprotocol.CmdInvalidate, HasRange: true, Range: r}})
		}
	}

	return len(code) * len(m.comp.Spec.L2Caches)
}

// execKernelStartStep invalidates the L1 caches before a kernel is
// dispatched. The L1s are write-through, so draining them leaves no dirty
// data and no Flush is needed. With Spec.InvalidateL2CodeOnKernelStart the
// L2 caches then drop the kernel's code lines. cpMiddleware dispatches the
// kernel once the sequence finishes.
func (m *ctrlMiddleware) execKernelStartStep(step int) int {
	state := &m.comp.State

	switch step {
	case 0:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.kernelStartCaches(), memcontrolprotocol.CmdDrain, nil, 0)
	case 1:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.kernelStartCaches(), memcontrolprotocol.CmdInvalidate, nil, 0)
	case 2:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.kernelStartEnables(), memcontrolprotocol.CmdEnable, nil, 0)
	case kernelStartCodeStep:
		return m.invalidateL2Code(state.KernelStartCode)
	default:
		if state.AcquireRemoteWrites {
			if step < kernelStartL2Step+4 {
				return m.execL2FenceStep(step - kernelStartL2Step)
			}
			state.AcquireRemoteWrites = false
		}
		state.CtrlSeq = ctrlSeqNone
		return 0
	}
}

// releaseDispatch uses the platform's private-L2 fence for both agent and
// system requests. There is no distinct system-scope completion path.
// Explicit none supports store-free diagnostics: skipping the fence can
// leave dirty writes unpublished to other XCDs until a later release or flush.
func (m *ctrlMiddleware) releaseDispatch(req messaging.Msg, task uint64) bool {
	// The hardware collector appends a system-release barrier to publish
	// probe writes. Fold it into the normal release after the last wave.
	// Keep the application's AQL packet and any existing release unchanged.
	launch := req.Payload.(protocol.LaunchKernelReq)
	scope, explicit := launch.Packet.ReleaseFence()
	if explicit && scope == kernels.FenceScopeNone && !launch.PublishWaveLog {
		return true
	}
	return m.releaseKernel(req.ID, task)
}

// releaseKernel is called after the last WG completes and the return port can
// send. A single release owns the private caches until every enable is acked.
func (m *ctrlMiddleware) releaseKernel(id, task uint64) bool {
	s := &m.comp.State
	if s.ReleaseKernelID == id && s.ReleaseReady {
		s.ReleaseKernelID = 0
		s.ReleaseReady = false
		s.ReleaseTaskID = 0
		return true
	}
	if s.ReleaseKernelID == 0 {
		s.ReleaseKernelID = id
		s.ReleaseTaskID = task
		m.comp.TaskTracker().AddMilestone(tasks.Milestone{TaskID: task, Kind: tasks.MilestoneKindDependency,
			What: "work-group completion permits kernel L2 release"})
	}
	if s.ReleaseKernelID == id && s.CtrlSeq == ctrlSeqNone && !m.l2OpsStarted() {
		m.startSeq(ctrlSeqKernelRelease)
	}
	return false
}

func (m *ctrlMiddleware) execReleaseStep(step int) int {
	if step < 4 {
		return m.execL2FenceStep(step)
	}
	m.comp.State.ReleaseReady = true
	m.comp.State.CtrlSeq = ctrlSeqNone
	return 0
}

func (m *ctrlMiddleware) withAtomics(dst []messaging.RemotePort) []messaging.RemotePort {
	if port := m.comp.Spec.AtomicControl; port != "" {
		return append(dst[:len(dst):len(dst)], port)
	}
	return dst
}

// Stop admissions, publish all dirty bytes, then evict every private copy of
// the written lines, the writer's included: a later kernel on any die reads
// them from the memory side. The L2 writeback ACK includes its lower-memory
// write ACK. At step 2, all writers (including demand evictions) have reached
// the memory-side directory. Each die evicts its copies one written sector at
// a time from the start of the fence, while the writebacks proceed; step 3
// waits for the slowest die before the L2s run again.
func (m *ctrlMiddleware) execL2FenceStep(step int) int {
	s := &m.comp.State
	caches := m.comp.Spec.L2Caches
	if step != 2 {
		caches = m.withAtomics(caches)
	}
	switch step {
	case 0:
		s.FenceStart = m.comp.CurrentTime()
		return m.enqueueCtrlReqs(&s.PendingCacheReqs, m.toCaches(), caches, memcontrolprotocol.CmdDrain, nil, 0)
	case 1:
		return m.enqueueCtrlReqs(&s.PendingCacheReqs, m.toCaches(), caches, memcontrolprotocol.CmdFlush, nil, 0)
	case 2:
		if s.CtrlSeq == ctrlSeqKernelRelease && s.ReleaseTaskID != 0 {
			m.comp.TaskTracker().AddMilestone(tasks.Milestone{TaskID: s.ReleaseTaskID, Kind: tasks.MilestoneKindDependency,
				What: "L2 writebacks acknowledged"})
		}
		release := m.comp.Resources.XCDDirectory.Take()
		s.EvictionEnd = s.FenceStart + m.evictionTime(release)
		count := 0
		for _, dst := range caches {
			if lines := release.Stale[dst]; len(lines) > 0 {
				count += m.enqueueCtrlReqs(&s.PendingCacheReqs, m.toCaches(), []messaging.RemotePort{dst},
					memcontrolprotocol.CmdInvalidate, lines, 0)
			}
		}
		return count
	case 3:
		if m.comp.CurrentTime() < s.EvictionEnd {
			m.comp.TickAt(s.EvictionEnd)
			return stepNotReady
		}
		if s.CtrlSeq == ctrlSeqKernelRelease && s.ReleaseTaskID != 0 {
			m.comp.TaskTracker().AddMilestone(tasks.Milestone{TaskID: s.ReleaseTaskID, Kind: tasks.MilestoneKindDependency,
				What: "private L2 copies evicted"})
		}
		return m.enqueueCtrlReqs(&s.PendingCacheReqs, m.toCaches(), caches, memcontrolprotocol.CmdEnable, nil, 0)
	default:
		panic("invalid L2 fence step")
	}
}

// evictionTime is how long the slowest die takes to evict its copies.
func (m *ctrlMiddleware) evictionTime(release xcd.Release) timing.VTimeInPicoSec {
	spec := &m.comp.Spec
	slowest := 0

	for die := range release.Peer {
		held, fresh := release.Held[die], release.New[die]
		if limit := spec.WriterEvictionSectorLimit; limit > 0 {
			held = min(held, limit)
			fresh = min(fresh, limit-held)
		}

		slowest = max(slowest, held*spec.HeldLineEvictionPicoseconds+
			fresh*spec.NewLineEvictionPicoseconds+release.Peer[die]*spec.PeerEvictionPicoseconds)
	}

	return timing.VTimeInPicoSec(slowest)
}

func (m *ctrlMiddleware) execFlushStep(step int) int {
	state := &m.comp.State

	switch step {
	case 0:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.l1Caches(), memcontrolprotocol.CmdDrain, nil, 0)
	case 1:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.l1Caches(), memcontrolprotocol.CmdFlush, nil, 0)
	case 2:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.l1Caches(), memcontrolprotocol.CmdInvalidate, nil, 0)
	case 3:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.withAtomics(m.comp.Spec.L2Caches), memcontrolprotocol.CmdDrain, nil, 0)
	case 4:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.withAtomics(m.comp.Spec.L2Caches), memcontrolprotocol.CmdFlush, nil, 0)
	case 5:
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.comp.Spec.L2Caches, memcontrolprotocol.CmdInvalidate, nil, 0)
	case 6:
		if directory := m.comp.Resources.XCDDirectory; directory != nil {
			directory.Cleared()
		}
		return m.enqueueCtrlReqs(&state.PendingCacheReqs, m.toCaches(),
			m.withAtomics(m.allCaches()), memcontrolprotocol.CmdEnable, nil, 0)
	case 7:
		state.PendingDriverRsps = append(
			state.PendingDriverRsps, driverRspFlushDone)
		state.CtrlSeq = ctrlSeqNone
		return 0
	default:
		panic("invalid flush step")
	}
}

func (m *ctrlMiddleware) enqueueCtrlReqs(
	queue *[]messaging.Msg,
	port messaging.Port,
	dsts []messaging.RemotePort,
	cmd memcontrolprotocol.Command,
	addresses []uint64,
	pid vm.PID,
) int {
	for _, dst := range dsts {
		req := messaging.Msg{ID: m.comp.NewID(),
			Src: port.AsRemote(),
			Dst: dst, Payload: memcontrolprotocol.Req{Command: cmd,
				Addresses: addresses,
				PID:       pid}}

		*queue = append(*queue, req)
	}

	return len(dsts)
}

func (m *ctrlMiddleware) Handle(timing.Event) bool { return m.Tick() }

// execCopyStep cleans dirty bytes before either direction. Only a host write
// discards lines. L1 and MALL are write-through, so maintenance there only
// invalidates; the L2 flush reaches DRAM before a partial-line overwrite.
// As for any noncoherent mover, streams must order device accesses to these
// lines around the transfer. The control ACK does not reserve the lines.
func (m *ctrlMiddleware) execCopyStep(step int, copyReq protocol.FlushReq) int {
	s := &m.comp.State
	span := memcontrolprotocol.AddressRange{Start: copyReq.Address, End: copyReq.Address + copyReq.ByteSize}
	issue := func(dsts []messaging.RemotePort, command memcontrolprotocol.Command) int {
		for _, dst := range dsts {
			s.PendingCacheReqs = append(s.PendingCacheReqs, messaging.Msg{
				ID: m.comp.NewID(), Src: m.toCaches().AsRemote(), Dst: dst,
				Payload: memcontrolprotocol.Req{Command: command, HasRange: true, Range: span}})
		}
		return len(dsts)
	}
	switch step {
	case 0:
		if !copyReq.ReadOnly {
			return issue(m.l1Caches(), memcontrolprotocol.CmdInvalidate)
		}
	case 1:
		return issue(m.withAtomics(m.comp.Spec.L2Caches), memcontrolprotocol.CmdFlush)
	case 2:
		if !copyReq.ReadOnly {
			return issue(m.comp.Spec.L2Caches, memcontrolprotocol.CmdInvalidate)
		}
	case 3:
		if !copyReq.ReadOnly {
			if d := m.comp.Resources.XCDDirectory; d != nil {
				d.Invalidated(span.Start, span.End)
			}
			return issue(m.comp.Spec.MALLCaches, memcontrolprotocol.CmdInvalidate)
		}
	case 4:
		s.PendingDriverRsps = append(s.PendingDriverRsps, driverRspFlushDone)
		s.CtrlSeq = ctrlSeqNone
	default:
		panic("invalid copy maintenance step")
	}
	return 0
}
