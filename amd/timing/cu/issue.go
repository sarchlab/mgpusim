package cu

import (
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// IssueState records instruction ownership and absolute CU cycles. No
// middleware or scheduled callback holds a reference into this state.
type IssueState struct {
	Waiting             [insts.ExeUnitLDS + 1][]issueEntry
	Branch, Scalar, LDS issueResource
	Vector              []issueResource
}

type issueEntry struct {
	Wave   waveHandle
	Task   uint64
	Waited bool
}

type issueResource struct {
	NextStart uint64
	Active    []reservation
}

type reservation struct {
	Wave          waveHandle
	Inst, Task    uint64
	Apply, Finish uint64
	Taken         bool
}

// An execution resource accepts up to capacity operations. A start reserves
// interval cycles of throughput. Operands are consumed after latency and the
// operation retains its slot for tail more cycles. Lookahead allows one
// queued start behind a non-pipelined LDS access.
type issueTiming struct {
	capacity                           int
	interval, latency, tail, lookahead uint64
}

func (r *issueResource) accepts(now uint64, t issueTiming) bool {
	return len(r.Active) < t.capacity && r.NextStart <= now+t.lookahead
}

func (r *issueResource) reserve(now uint64, t issueTiming, w *Wavefront) *reservation {
	start := max(now, r.NextStart)
	r.NextStart = start + t.interval
	apply := start + t.latency
	r.Active = append(r.Active, reservation{Wave: w.handle, Inst: w.InstID(), Apply: apply, Finish: apply + t.tail})
	return &r.Active[len(r.Active)-1]
}

// issueEngine uses ISA operations and tracing domains shared with the
// pipeline implementation. Only asynchronous memory units retain Run loops.
type issueEngine struct {
	cu     *ComputeUnit
	inputs [insts.ExeUnitLDS + 1]issueInput
	scalar scalarOps
	branch branchOps
	simds  []simdTrace
}

func newIssueEngine(cu *ComputeUnit) *issueEngine {
	spec, alu := cu.comp.Spec, cu.comp.Resources.ALU
	e := &issueEngine{cu: cu, scalar: newScalarOps(cu, alu), branch: branchOps{cu, alu}}
	e.scalar.log2CachelineSize = spec.Log2CachelineSize
	for i := range spec.SIMDCount {
		e.simds = append(e.simds, simdTrace{cu, fmt.Sprintf("%s.SIMD%d", cu.comp.Name(), i)})
	}
	for unit, name := range [...]string{insts.ExeUnitScalar: "decode_scalar", insts.ExeUnitVALU: "decode_vector",
		insts.ExeUnitLDS: "decode_lds", insts.ExeUnitVMem: "decode_vmem", insts.ExeUnitBranch: ""} {
		e.inputs[unit] = issueInput{e, insts.ExeUnit(unit), name}
	}
	return e
}

func (e *issueEngine) cycle() uint64 {
	return e.cu.comp.Spec.Freq.Cycle(e.cu.CurrentTime())
}

type issueInput struct {
	engine *issueEngine
	unit   insts.ExeUnit
	name   string
}

func branchTiming() issueTiming {
	return issueTiming{capacity: branchPipelineCycles, interval: 1, latency: branchPipelineCycles - 1, tail: 1}
}

func (p *issueInput) CanAcceptWave() bool {
	s := &p.engine.cu.comp.State.Issue
	if p.unit == insts.ExeUnitBranch {
		return s.Branch.accepts(p.engine.cycle(), branchTiming())
	}
	return len(s.Waiting[p.unit]) < 4
}

func (p *issueInput) AcceptWave(w *Wavefront) {
	e := p.engine
	s := &e.cu.comp.State.Issue
	if p.unit == insts.ExeUnitBranch {
		s.Branch.reserve(e.cycle(), branchTiming(), w)
		return
	}
	s.Waiting[p.unit] = append(s.Waiting[p.unit], issueEntry{Wave: w.handle, Task: e.cu.startDecode(w.InstID(), p.name)})
}

// Waiters first compete for the resource on the edge after issue. Only
// contested entries stay queued. Preserve order among grants on an edge,
// allowing another SIMD to bypass a busy one.
func (p *issueInput) grant(now uint64) bool {
	e := p.engine
	q := &e.cu.comp.State.Issue.Waiting[p.unit]
	kept := (*q)[:0]
	progress := false
	for _, entry := range *q {
		w := e.cu.wave(entry.Wave)
		if !entry.Waited {
			e.cu.endDecode(w.InstID(), entry.Task, p.name)
			progress = true
		}
		if !e.admit(p.unit, now, w, entry.Waited) {
			entry.Waited = true
			kept = append(kept, entry)
			continue
		}
		progress = true
	}
	*q = kept
	return progress
}

func (e *issueEngine) admit(unit insts.ExeUnit, now uint64, w *Wavefront, waited bool) bool {
	s, spec := &e.cu.comp.State.Issue, &e.cu.comp.Spec
	var target issueTarget
	var resource *issueResource
	var rule issueTiming
	simd := w.execution().SIMDID
	switch unit {
	case insts.ExeUnitScalar:
		resource = &s.Scalar
		rule = issueTiming{capacity: 3, interval: 1, latency: 2, tail: 1}
	case insts.ExeUnitVALU:
		resource = &s.Vector[simd]
		cycles := valuLatency(w, spec.NumSinglePrecisionUnits, spec.UniformVALUCycles)
		rule = issueTiming{capacity: 1, latency: uint64(cycles)}
		if spec.RegisterScoreboard && spec.IssueRotation {
			rule.capacity = simdTurnVALUSlots
		}
		if spec.RegisterScoreboard && spec.VALUIssueOverlap && rule.latency > 1 {
			rule.latency--
			rule.tail = 1
		}
	case insts.ExeUnitLDS:
		if spec.IsCDNA3 {
			target = e.cu.LDSUnit
		} else {
			resource = &s.LDS
			rule = issueTiming{capacity: 3, interval: 15, latency: 2, tail: 15, lookahead: 14}
		}
	case insts.ExeUnitVMem:
		target = e.cu.VectorMemUnit
	default:
		panic("cu: unknown issue resource")
	}
	if target != nil && !target.CanAcceptWave() || resource != nil && !resource.accepts(now, rule) {
		return false
	}
	if waited {
		e.cu.markExecUnitReady(w)
	}
	if target != nil {
		target.AcceptWave(w)
		return true
	}
	op := resource.reserve(now, rule, w)
	if unit == insts.ExeUnitVALU {
		op.Task = e.simds[simd].logPipelineTaskStart(op.Inst)
	}
	if unit == insts.ExeUnitScalar && w.Inst().FormatType == insts.SMEM {
		e.scalar.startIssueSubtask(op.Inst)
	}
	return true
}

// Device-visible effects and retirement keep deterministic unit order.
// The scheduler issues last, so a resource released now can be reused now.
func (e *issueEngine) run() bool {
	s := &e.cu.comp.State.Issue
	now := e.cycle()
	busy := e.resolve(&s.Branch, insts.ExeUnitBranch, now)
	busy = e.scalar.sendRequest() || busy
	busy = e.resolve(&s.Scalar, insts.ExeUnitScalar, now) || busy
	busy = e.inputs[insts.ExeUnitScalar].grant(now) || busy
	for i := range s.Vector {
		busy = e.resolve(&s.Vector[i], insts.ExeUnitVALU, now) || busy
		busy = e.cu.finishMatrixCore(i) || busy
	}
	busy = e.inputs[insts.ExeUnitVALU].grant(now) || busy
	if e.cu.comp.Spec.IsCDNA3 {
		busy = e.cu.LDSUnit.Run() || busy
	} else {
		busy = e.resolve(&s.LDS, insts.ExeUnitLDS, now) || busy
	}
	busy = e.inputs[insts.ExeUnitLDS].grant(now) || busy
	busy = e.cu.VectorMemUnit.Run() || busy
	busy = e.inputs[insts.ExeUnitVMem].grant(now) || busy
	return e.cu.Scheduler.Run() || busy
}

func (e *issueEngine) resolve(r *issueResource, unit insts.ExeUnit, now uint64) bool {
	if len(r.Active) == 0 {
		return false
	}
	kept := r.Active[:0]
	for i := range r.Active {
		op := &r.Active[i]
		if op.Apply != 0 && op.Apply <= now {
			if unit == insts.ExeUnitScalar && e.cu.wave(op.Wave).Inst().FormatType == insts.SMEM {
				// Backpressure holds both the head and its younger reservations.
				// A successful request completes only on its final reply.
				if !e.scalar.executeSMEMInst(e.cu.wave(op.Wave)) {
					for j := i; j < len(r.Active); j++ {
						r.Active[j].Apply++
						r.Active[j].Finish++
					}
					// The input can still admit one younger operation.
					r.NextStart = now + uint64(len(r.Active)-i-1)
					r.Active = append(kept, r.Active[i:]...)
					return true
				}
				continue
			}
			e.apply(unit, op)
			op.Apply = 0
		}
		if op.Finish <= now {
			e.finish(unit, op)
		} else {
			if len(kept) != i {
				r.Active[len(kept)] = *op
			}
			kept = r.Active[:len(kept)+1]
		}
	}
	r.Active = kept
	return true
}

func (e *issueEngine) apply(unit insts.ExeUnit, op *reservation) {
	w := e.cu.wave(op.Wave)
	switch unit {
	case insts.ExeUnitBranch:
		op.Taken = e.branch.executeBranch(w)
	case insts.ExeUnitScalar:
		e.scalar.executeALU(w)
	case insts.ExeUnitLDS:
		executeLDS(e.cu.comp.Resources.ALU, w)
	case insts.ExeUnitVALU:
		e.cu.comp.Resources.ALU.Run(w.emulation())
		e.cu.UpdatePCAndSetReady(w)
	}
}

func (e *issueEngine) finish(unit insts.ExeUnit, op *reservation) {
	w := e.cu.wave(op.Wave)
	switch unit {
	case insts.ExeUnitBranch:
		e.branch.finishBranch(w, op.Taken)
	case insts.ExeUnitVALU:
		simd := w.execution().SIMDID
		e.simds[simd].logPipelineTaskEnd(op.Task)
		if !e.cu.holdsMatrixInstruction(simd, op.Inst) {
			e.cu.completeInstruction(w, op.Inst)
		}
	default:
		e.cu.completeInstruction(w, op.Inst)
		e.cu.UpdatePCAndSetReady(w)
	}
}
