package cp

import (
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// A launch stays at the head of the driver port or its AQL queue while
// the Command Processor admits it: it empties the TLBs (Spec.FlushTLBsOnKernelStart),
// translates the address of the kernel's code object (Spec.KernelObjectTLB),
// and, unless deferred, samples the idle state (Spec.IdleAtDispatch). The
// kernel-start sequence and the dispatch follow (cpMiddleware).
const (
	admitNew = iota
	admitFlushTLBs
	admitTranslate
	admitArrived
	admitStart
)

// Steps of the TLB flush of an admission, in admissionState.TLBStep.
const (
	tlbFlushPause = iota
	tlbFlushInvalidate
	tlbFlushEnable
)

// admissionState is the admission in progress. ReqID is the launch request
// and IdleDelay its idle exit cost when sampled at admission. TLBStep
// and TLBAcks follow the TLB flush, and TranslationID is the translation
// request in flight.
type admissionState struct {
	ReqID         uint64 `json:"req_id"`
	Phase         int    `json:"phase"`
	IdleDelay     int    `json:"idle_delay"`
	TLBStep       int    `json:"tlb_step"`
	TLBAcks       int    `json:"tlb_acks"`
	TranslationID uint64 `json:"translation_id"`
}

// l1iResumeState is the restart of the paused L1 instruction caches: At is
// when the Enable requests go out, and Pending whether they still have to.
type l1iResumeState struct {
	Pending bool                  `json:"pending"`
	At      timing.VTimeInPicoSec `json:"at"`
}

// admit advances the admission of req and reports whether the kernel-start
// sequence may begin, and whether the tick made progress.
func (m *cpMiddleware) admit(req messaging.Msg) (ready, progress bool) {
	s := &m.comp.State
	a := &s.Admission
	if a.ReqID != req.ID {
		spec := &m.comp.Spec
		*a = admissionState{ReqID: req.ID, Phase: admitNew}
		internalCopy := req.Payload.(protocol.LaunchKernelReq).InternalCopy
		if !spec.IdleAtDispatch || internalCopy {
			a.IdleDelay = m.idleExitCycles(internalCopy)
		}
	}

	for {
		switch a.Phase {
		case admitNew:
			if !m.startTLBFlush(req) {
				return false, progress
			}
		case admitFlushTLBs:
			return false, progress
		case admitTranslate:
			if !m.translateKernelObject(req) {
				return false, progress
			}
		case admitArrived:
			a.Phase = admitStart
		default:
			return true, progress
		}

		progress = true
	}
}

// idleExitCycles tests for idle once, at the platform's sampling point.
// Both a running kernel and the warm period after its waves suppress the
// delay, even when an idle threshold has otherwise been reached.
func (m *cpMiddleware) idleExitCycles(internalCopy bool) int {
	spec, s := &m.comp.Spec, &m.comp.State
	if spec.IdleExitCycles == 0 || s.KernelsDone == 0 || m.anyKernelInFlight() {
		return 0
	}
	gap := m.comp.CurrentTime() - s.LastWavesDone
	if gap < timing.VTimeInPicoSec(spec.IdleHoldRatio)*s.LastKernelWaves {
		return 0
	}
	if !internalCopy && spec.LongIdleExitCycles > 0 && gap >= spec.LongIdleAfter {
		return spec.LongIdleExitCycles
	}
	return spec.IdleExitCycles
}

// startTLBFlush begins the TLB flush of a kernel that follows another one, and
// reports whether the admission can go on without waiting for it. It shares
// the TLBs with the shootdown rounds of page migration, so each waits for the
// other.
func (m *cpMiddleware) startTLBFlush(req messaging.Msg) bool {
	s := &m.comp.State
	a := &s.Admission
	spec := &m.comp.Spec
	profile := spec.FlushTLBsOnKernelStart && s.KernelsDone > 0
	afterCopy := spec.FlushTLBsAfterCopy && s.LastDispatchWasCopy && !req.Payload.(protocol.LaunchKernelReq).InternalCopy
	if (!profile && !afterCopy) || len(spec.TLBs) == 0 {
		a.Phase = admitTranslate
		return true
	}
	if s.Shootdown.Step != shootdownIdle {
		return false
	}

	a.Phase = admitFlushTLBs
	a.TLBStep = tlbFlushPause
	a.TLBAcks = m.enqueueAdmissionTLBCtrl(memcontrolprotocol.CmdPause)

	return false
}

func (m *cpMiddleware) enqueueAdmissionTLBCtrl(cmd memcontrolprotocol.Command) int {
	s := &m.comp.State
	port := m.comp.Ports.ToTranslation
	for _, dst := range m.comp.Spec.TLBs {
		req := messaging.Msg{ID: m.comp.NewID(), Src: port.AsRemote(), Dst: dst,
			Payload: memcontrolprotocol.Req{Command: cmd}}
		s.PendingTranslationReqs = append(s.PendingTranslationReqs, req)
		s.CtrlWaits[req.ID] = ctrlWait{Task: m.comp.TaskTracker().StartReqOut(m.comp, req, 0), Admission: true}
	}

	return len(m.comp.Spec.TLBs)
}

// admissionTLBAcked takes in one acknowledgement of the TLB flush.
func (m *cpMiddleware) admissionTLBAcked() {
	a := &m.comp.State.Admission
	if a.Phase != admitFlushTLBs || a.TLBAcks == 0 {
		panic("cp: TLB acknowledgement without a TLB flush in progress")
	}

	a.TLBAcks--
	if a.TLBAcks > 0 {
		return
	}

	switch a.TLBStep {
	case tlbFlushPause:
		a.TLBStep = tlbFlushInvalidate
		a.TLBAcks = m.enqueueAdmissionTLBCtrl(memcontrolprotocol.CmdInvalidate)
	case tlbFlushInvalidate:
		a.TLBStep = tlbFlushEnable
		a.TLBAcks = m.enqueueAdmissionTLBCtrl(memcontrolprotocol.CmdEnable)
	default:
		a.Phase = admitTranslate
	}
}

// translateKernelObject sends the translation of the kernel's code object
// address, and reports whether the admission can go on: when there is none to
// make, or its response has arrived. A copy kernel of the driver has no code
// object in device memory.
func (m *cpMiddleware) translateKernelObject(req messaging.Msg) bool {
	a := &m.comp.State.Admission
	launch := req.Payload.(protocol.LaunchKernelReq)
	if m.comp.Spec.KernelObjectTLB == "" || launch.InternalCopy || launch.Packet.KernelObject == 0 {
		a.Phase = admitArrived
		return true
	}

	port := m.comp.Ports.ToKernelObjectTLB[0]
	if a.TranslationID == 0 {
		if !port.CanSend() {
			return false
		}
		a.TranslationID = m.comp.NewID()
		page := m.comp.Spec.KernelObjectLog2PageSize
		port.Send(messaging.Msg{ID: a.TranslationID, Src: port.AsRemote(), Dst: m.comp.Spec.KernelObjectTLB,
			Payload: addrtransprotocol.Req{VAddr: launch.Packet.KernelObject >> page << page, PID: launch.PID,
				DeviceID: m.comp.Spec.DeviceID}})

		return false
	}

	rsp, ok := port.PeekIncoming()
	if !ok || rsp.RspTo != a.TranslationID {
		return false
	}
	port.RetrieveIncoming()
	a.Phase = admitArrived

	return true
}

func (m *cpMiddleware) anyKernelInFlight() bool {
	for _, d := range m.dispatchers {
		if d.IsDispatching() {
			return true
		}
	}

	return false
}

// tracksKernels reports whether the Command Processor needs to know when its
// kernels complete.
func (m *cpMiddleware) tracksKernels() bool {
	spec := &m.comp.Spec
	return spec.IdleExitCycles > 0 || spec.FlushTLBsOnKernelStart ||
		spec.InstructionResumeCycles > 0 || spec.RestartInstructionStream
}

// resumeL1I restarts the L1 instruction caches that the last kernel start
// left paused, once their time has come. A later sequence that enables them
// first makes these requests repeat an Enable, which the caches accept.
func (m *ctrlMiddleware) resumeL1I() bool {
	s := &m.comp.State
	if !s.L1IResume.Pending || m.comp.CurrentTime() < s.L1IResume.At {
		return false
	}

	s.L1IResume.Pending = false
	for _, dst := range m.comp.Spec.L1ICaches {
		req := messaging.Msg{ID: m.comp.NewID(), Src: m.toCaches().AsRemote(), Dst: dst,
			Payload: memcontrolprotocol.Req{Command: memcontrolprotocol.CmdEnable}}
		s.PendingCacheReqs = append(s.PendingCacheReqs, req)
		s.CtrlWaits[req.ID] = ctrlWait{Task: m.comp.TaskTracker().StartReqOut(m.comp, req, 0), Resume: true}
	}

	return true
}

// holdsL1I reports whether the kernel-start sequence in progress leaves the
// L1 instruction caches paused for cpMiddleware to restart later.
func (m *ctrlMiddleware) holdsL1I() bool {
	return m.comp.Spec.InstructionResumeCycles > 0 && m.comp.State.KernelsDone > 0
}
