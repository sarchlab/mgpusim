package emu

import (
	"encoding/binary"
	"log"

	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

const psPerSecond = timing.VTimeInPicoSec(1_000_000_000_000)

// ceilToSecond rounds the time up to the next whole virtual second. The
// emulation ComputeUnit batches all the work-groups that arrive before a
// whole-second boundary into a single emulation pass (matching the v4
// behavior of scheduling the emulation event at math.Ceil(now)).
func ceilToSecond(t timing.VTimeInPicoSec) timing.VTimeInPicoSec {
	return (t + psPerSecond - 1) / psPerSecond * psPerSecond
}

// pendingWGCompletion is a work-group that finished emulation and whose
// completion is scheduled at a future time.
type pendingWGCompletion struct {
	CompleteAt timing.VTimeInPicoSec
	ReqID      uint64
	Dst        messaging.RemotePort
}

// cuProcessor implements modeling.EventProcessor for the emulation
// ComputeUnit. It receives protocol.MapWGReq messages, functionally emulates
// the work-groups, and responds with protocol.WGCompletionMsg.
type cuProcessor struct {
	comp *Comp
	// Atomic-work-group scratch, cleared before and after every execution.
	wfs       map[*kernels.WorkGroup][]*Wavefront
	instCache map[uint64]*insts.Inst
}

// Process reacts to a wakeup: it collects newly arrived MapWGReqs, runs the
// emulation pass when due, and sends out matured work-group completions.
func (p *cuProcessor) Process(comp *Comp, now timing.VTimeInPicoSec) bool {
	progress := false

	progress = p.collectMapWGReqs(comp, now) || progress
	progress = p.runEmulation(comp, now) || progress
	progress = p.completeWorkGroups(comp, now) || progress

	return progress
}

func (p *cuProcessor) collectMapWGReqs(
	comp *Comp,
	now timing.VTimeInPicoSec,
) bool {
	port := comp.Ports.ToDispatcher
	state := &comp.State
	progress := false

	for {
		msg, ok := port.RetrieveIncoming()
		if !ok {
			break
		}

		req := msg

		if state.NextEmulationAt <= now {
			state.NextEmulationAt = ceilToSecond(now)
			comp.WakeAt(state.NextEmulationAt)
		}

		comp.State.QueuedWGs = append(comp.State.QueuedWGs, req)

		progress = true
	}

	return progress
}

func (p *cuProcessor) runEmulation(
	comp *Comp,
	now timing.VTimeInPicoSec,
) bool {
	if len(comp.State.QueuedWGs) == 0 {
		return false
	}

	if now < comp.State.NextEmulationAt {
		comp.WakeAt(comp.State.NextEmulationAt)
		return false
	}

	for len(comp.State.QueuedWGs) > 0 {
		req := comp.State.QueuedWGs[0]
		comp.State.QueuedWGs = comp.State.QueuedWGs[1:]
		p.runWG(comp, req, now)
	}

	return true
}

func (p *cuProcessor) runWG(
	comp *Comp,
	req messaging.Msg,
	now timing.VTimeInPicoSec,
) {
	wg, err := req.Payload.(protocol.MapWGReq).WorkGroup.Restore()
	if err != nil {
		panic(err)
	}
	// Work-groups execute atomically. Scratch decoding never crosses an event,
	// process address space, code reload, or checkpoint restore.
	clear(p.instCache)
	defer clear(p.instCache)
	p.wfs[wg] = nil
	defer delete(p.wfs, wg)
	p.initWfs(wg, req)

	alu := comp.Resources.ALU
	for !p.isAllWfCompleted(wg) {
		for _, wf := range p.wfs[wg] {
			alu.SetLDS(wf.LDS)
			p.runWfUntilBarrier(comp, wf)
		}
		p.resolveBarrier(wg)
	}

	completeAt := comp.Spec.Freq.NextTick(now)
	comp.State.PendingCompletions = append(comp.State.PendingCompletions, pendingWGCompletion{
		CompleteAt: completeAt,
		ReqID:      req.ID,
		Dst:        req.Src,
	})
	comp.WakeAt(completeAt)
}

func (p *cuProcessor) initWfs(
	wg *kernels.WorkGroup,
	req messaging.Msg,
) {
	lds := p.initLDS(req)

	for _, wf := range wg.Wavefronts {
		managedWf := NewWavefront(wf)
		managedWf.LDS = lds
		managedWf.pid = req.Payload.(protocol.MapWGReq).PID
		p.wfs[wg] = append(p.wfs[wg], managedWf)
	}

	for _, managedWf := range p.wfs[wg] {
		p.initWfRegs(managedWf)
	}
}

func (p *cuProcessor) initLDS(req messaging.Msg) []byte {
	ldsSize := req.Payload.(protocol.MapWGReq).WorkGroup.Packet.Packet.GroupSegmentSize
	lds := make([]byte, ldsSize)
	return lds
}

//nolint:funlen,gocyclo
func (p *cuProcessor) initWfRegs(wf *Wavefront) {
	co := wf.CodeObject
	pkt := wf.Packet

	wf.SetPC(pkt.KernelObject + co.KernelCodeEntryByteOffset)
	wf.SetEXEC(wf.InitExecMask)

	SGPRPtr := 0
	if co.EnableSgprPrivateSegmentBuffer {
		SGPRPtr += 16
	}

	if co.EnableSgprDispatchPtr {
		binary.LittleEndian.PutUint64(wf.SRegFile[SGPRPtr:SGPRPtr+8], wf.PacketAddress)
		SGPRPtr += 8
	}

	if co.EnableSgprQueuePtr {
		// Note: QueuePtr is not currently supported. For V5+ kernels, the kernel
		// descriptor flags may be incorrect. We do NOT reserve space, as the
		// kernel may not actually use this register.
	}

	if co.EnableSgprKernargSegmentPtr {
		binary.LittleEndian.PutUint64(wf.SRegFile[SGPRPtr:SGPRPtr+8], pkt.KernargAddress)
		SGPRPtr += 8
	}

	if co.EnableSgprDispatchID {
		log.Printf("EnableSgprDispatchID is not supported")
		//fmt.Printf("s%d SGPRDispatchID\n", SGPRPtr/4)
		SGPRPtr += 8
	}

	if co.EnableSgprFlatScratchInit {
		log.Printf("EnableSgprFlatScratchInit is not supported")
		//fmt.Printf("s%d SGPRFlatScratchInit\n", SGPRPtr/4)
		SGPRPtr += 8
	}

	if co.EnableSgprPrivateSegmentSize {
		// Note: PrivateSegmentSize is not currently supported. For V5+ kernels,
		// the kernel descriptor flags may be incorrect. We do NOT reserve space.
	}

	if co.EnableSgprGridWorkgroupCountX {
		binary.LittleEndian.PutUint32(wf.SRegFile[SGPRPtr:SGPRPtr+4],
			(pkt.GridSizeX+uint32(pkt.WorkgroupSizeX)-1)/uint32(pkt.WorkgroupSizeX))
		//fmt.Printf("s%d WorkGroupCountX\n", SGPRPtr/4)
		SGPRPtr += 4
	}

	if co.EnableSgprGridWorkgroupCountY {
		binary.LittleEndian.PutUint32(wf.SRegFile[SGPRPtr:SGPRPtr+4],
			(pkt.GridSizeY+uint32(pkt.WorkgroupSizeY)-1)/uint32(pkt.WorkgroupSizeY))
		//fmt.Printf("s%d WorkGroupCountY\n", SGPRPtr/4)
		SGPRPtr += 4
	}

	if co.EnableSgprGridWorkgroupCountZ {
		binary.LittleEndian.PutUint32(wf.SRegFile[SGPRPtr:SGPRPtr+4],
			(pkt.GridSizeZ+uint32(pkt.WorkgroupSizeZ)-1)/uint32(pkt.WorkgroupSizeZ))
		//fmt.Printf("s%d WorkGroupCountZ\n", SGPRPtr/4)
		SGPRPtr += 4
	}

	// The kernarg compatibility prologue leaves the preloading slots
	// reserved. Place system SGPRs after all user SGPRs.
	if co.MachineVersionMajor == 9 {
		SGPRPtr = max(SGPRPtr, int(co.UserSgprCount())*4)
	}
	if co.EnableSgprWorkGroupIDX() {
		binary.LittleEndian.PutUint32(wf.SRegFile[SGPRPtr:SGPRPtr+4],
			uint32(wf.WG.IDX))
		//fmt.Printf("s%d WorkGroupIdX\n", SGPRPtr/4)
		SGPRPtr += 4
	}

	if co.EnableSgprWorkGroupIDY() {
		binary.LittleEndian.PutUint32(wf.SRegFile[SGPRPtr:SGPRPtr+4],
			uint32(wf.WG.IDY))
		//fmt.Printf("s%d WorkGroupIdY\n", SGPRPtr/4)
		SGPRPtr += 4
	}

	// Wire up work-group ID Z for genuinely 3D launches even when the (unreliable,
	// often zero for extern "C" kernels) rsrc2 enable bit is clear -- see the
	// matching note in amd/timing/cu/wfdispatcher.go.
	if co.EnableSgprWorkGroupIDZ() ||
		(pkt != nil && pkt.GridSizeZ > uint32(pkt.WorkgroupSizeZ)) {
		binary.LittleEndian.PutUint32(wf.SRegFile[SGPRPtr:SGPRPtr+4],
			uint32(wf.WG.IDZ))
		//fmt.Printf("s%d WorkGroupIdZ\n", SGPRPtr/4)
		// SGPRPtr += 4
	}

	if co.EnableSgprWorkGroupInfo() {
		log.Printf("EnableSgprPrivateSegmentSize is not supported")
		// SGPRPtr += 4
	}

	if co.EnableSgprPrivateSegmentWaveByteOffset() {
		log.Printf("EnableSgprPrivateSegentWaveByteOffset is not supported")
		// SGPRPtr += 4
	}

	var x, y, z int
	for i := wf.FirstWiFlatID; i < wf.FirstWiFlatID+64; i++ {
		z = i / (wf.WG.SizeX * wf.WG.SizeY)
		y = i % (wf.WG.SizeX * wf.WG.SizeY) / wf.WG.SizeX
		x = i % (wf.WG.SizeX * wf.WG.SizeY) % wf.WG.SizeX
		laneID := i - wf.FirstWiFlatID

		if co.Version == insts.CodeObjectV5 && co.MachineVersionMajor != 8 {
			// For gfx9+/CDNA V5 code objects (e.g. gfx942), pack work-item IDs
			// into v0 as: v0 = (z << 20) | (y << 10) | x. gfx8 (GCN3) uses
			// separate VGPRs even as a V5 code object, so it takes the branch
			// below.
			packed := uint32(x) | (uint32(y) << 10) | (uint32(z) << 20)
			wf.WriteReg(insts.VReg(0), 1, laneID, insts.Uint32ToBytes(packed))
		} else {
			// For V2/V3 (GCN3) and gfx8 V5 code objects, use separate registers
			wf.WriteReg(insts.VReg(0), 1, laneID, insts.Uint32ToBytes(uint32(x)))

			if co.EnableVgprWorkItemID() > 0 {
				wf.WriteReg(insts.VReg(1), 1, laneID, insts.Uint32ToBytes(uint32(y)))
			}

			if co.EnableVgprWorkItemID() > 1 {
				wf.WriteReg(insts.VReg(2), 1, laneID, insts.Uint32ToBytes(uint32(z)))
			}
		}
	}
}

func (p *cuProcessor) isAllWfCompleted(wg *kernels.WorkGroup) bool {
	for _, wf := range p.wfs[wg] {
		if !wf.Completed {
			return false
		}
	}
	return true
}

func (p *cuProcessor) runWfUntilBarrier(comp *Comp, wf *Wavefront) {
	if wf.Completed {
		return
	}

	resources := comp.Resources

	for {
		pc := wf.PC()
		inst, ok := p.instCache[pc]
		if !ok {
			instBuf := resources.StorageAccessor.Read(wf.pid, pc, 8)
			var err error
			inst, err = resources.Decoder.Decode(instBuf)
			if err != nil {
				log.Panicf("Failed to decode instruction at PC=0x%x: %v (bytes: %x)", pc, err, instBuf)
			}
			// Bound scratch even for a single exceptionally long work-group.
			if len(p.instCache) >= 4096 {
				clear(p.instCache)
			}
			p.instCache[pc] = inst
		}
		wf.inst = inst

		wf.SetPC(wf.PC() + uint64(inst.ByteSize))

		if inst.FormatType == insts.SOPP && inst.Opcode == 10 { // S_BARRIER
			wf.AtBarrier = true
			p.logInst(comp, wf, inst)
			break
		}

		if inst.FormatType == insts.SOPP && inst.Opcode == 1 { // S_ENDPGM
			wf.Completed = true
			p.logInst(comp, wf, inst)
			break
		}

		p.executeInst(comp.Resources.ALU, wf)
		p.logInst(comp, wf, inst)
	}
}

func (p *cuProcessor) logInst(comp *Comp, wf *Wavefront, inst *insts.Inst) {
	ctx := hooking.HookCtx{
		Domain: comp,
		Item:   wf,
		Detail: inst,
	}
	comp.InvokeHook(ctx)
}

func (p *cuProcessor) executeInst(alu ALU, wf *Wavefront) {
	alu.Run(wf)
}

func (p *cuProcessor) resolveBarrier(wg *kernels.WorkGroup) {
	if p.isAllWfCompleted(wg) {
		return
	}

	for _, wf := range p.wfs[wg] {
		if !wf.AtBarrier {
			log.Panic("not all wavefronts at barrier")
		}
		wf.AtBarrier = false
	}
}

// completeWorkGroups retires the pending work-group completions that have
// matured. Once all the in-flight work-groups have completed, it sends a
// single WGCompletionMsg that acknowledges all of them.
func (p *cuProcessor) completeWorkGroups(
	comp *Comp,
	now timing.VTimeInPicoSec,
) bool {
	state := &comp.State
	progress := false
	remaining := make([]pendingWGCompletion, 0, len(comp.State.PendingCompletions))

	for _, pc := range comp.State.PendingCompletions {
		if pc.CompleteAt > now {
			remaining = append(remaining, pc)
			comp.WakeAt(pc.CompleteAt)
			continue
		}

		if !containsID(state.FinishedMapWGReqIDs, pc.ReqID) {
			state.FinishedMapWGReqIDs =
				append(state.FinishedMapWGReqIDs, pc.ReqID)
		}
		state.CompletionDst = pc.Dst

		progress = true
	}

	comp.State.PendingCompletions = remaining

	return p.sendWGCompletionMsg(comp) || progress
}

func (p *cuProcessor) sendWGCompletionMsg(comp *Comp) bool {
	state := &comp.State

	if len(state.FinishedMapWGReqIDs) == 0 || len(state.QueuedWGs) != 0 || len(state.PendingCompletions) != 0 {
		return false
	}

	port := comp.Ports.ToDispatcher
	if !port.CanSend() {
		// NotifyPortFree will wake the component up to retry.
		return false
	}

	msg := messaging.Msg{ID: comp.NewID(),
		Src: port.AsRemote(),
		Dst: state.CompletionDst, Payload: protocol.WGCompletionMsg{RspToIDs: state.FinishedMapWGReqIDs}}

	port.Send(msg)

	state.FinishedMapWGReqIDs = nil

	return true
}

func containsID(ids []uint64, id uint64) bool {
	for _, i := range ids {
		if i == id {
			return true
		}
	}
	return false
}

func (p *cuProcessor) Handle(timing.Event) bool { return p.Process(p.comp, p.comp.CurrentTime()) }
