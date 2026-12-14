package emu

import (
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// These are functional scheduling limits, independent of the timing model.
// At 512 registers per lane 256 waves retain at most 32 MiB of VGPRs.
// Admission is FIFO. As on a device, cross-group waits require all
// participants to fit in the resident window.
const (
	maxResidentWaves     = 256
	instructionsPerSlice = 65536
)

// Reuse the canonical dispatch snapshot and keep one LDS image per
// workgroup. The slices are transferred, not copied, on a context switch.
type suspendedGroup struct {
	Req   messaging.Msg
	LDS   []byte
	Waves []suspendedWave
}
type suspendedWave struct {
	PC, Exec, VCC        uint64
	SCC                  byte
	FP16OverflowClamp    bool
	M0                   uint32
	SRegs, VRegs         []byte
	AtBarrier, Completed bool
}

func (g *suspendedGroup) restore(p *cuProcessor) []*Wavefront {
	req := g.Req.Payload.(protocol.MapWGReq)
	wg, err := req.WorkGroup.Restore()
	if err != nil {
		panic(err)
	}
	waves := make([]*Wavefront, len(wg.Wavefronts))
	if g.Waves == nil {
		g.LDS = make([]byte, req.WorkGroup.Packet.Packet.GroupSegmentSize)
	}
	for i, native := range wg.Wavefronts {
		if g.Waves == nil {
			wf := NewWavefront(native)
			wf.pid = req.PID
			wf.LDS = g.LDS
			p.initWfRegs(wf)
			waves[i] = wf
			continue
		}
		saved := g.Waves[i]
		waves[i] = &Wavefront{
			Wavefront: native, pid: req.PID, LDS: g.LDS,
			fp16OverflowClamp: saved.FP16OverflowClamp,
			pc:                saved.PC, exec: saved.Exec, vcc: saved.VCC, scc: saved.SCC, M0: saved.M0,
			SRegFile: saved.SRegs, VRegFile: saved.VRegs, AtBarrier: saved.AtBarrier, Completed: saved.Completed,
		}
	}
	return waves
}

func (g *suspendedGroup) save(waves []*Wavefront) {
	if g.Waves == nil {
		g.Waves = make([]suspendedWave, len(waves))
	}
	for i, wf := range waves {
		g.Waves[i] = suspendedWave{PC: wf.pc, Exec: wf.exec, VCC: wf.vcc, SCC: wf.scc, M0: wf.M0,
			FP16OverflowClamp: wf.fp16OverflowClamp,
			SRegs:             wf.SRegFile, VRegs: wf.VRegFile, AtBarrier: wf.AtBarrier, Completed: wf.Completed,
		}
	}
}

// Give each runnable wave its own budget across barrier rounds. A wave
// at a barrier holds its PC until all peers have arrived, even across
// a yield. No instruction is restarted on resumption.
func (p *cuProcessor) executeGroup(comp *Comp, waves []*Wavefront) bool {
	budget := make([]int, len(waves))
	for i := range budget {
		budget[i] = instructionsPerSlice
	}
	defer comp.Resources.ALU.SetLDS(nil)
	for {
		done, waiting := 0, 0
		for i, wf := range waves {
			if !wf.Completed && !wf.AtBarrier {
				comp.Resources.ALU.SetLDS(wf.LDS)
				budget[i] = p.runWfUntilBarrier(comp, wf, budget[i])
			}
			if wf.Completed {
				done++
			} else if wf.AtBarrier {
				waiting++
			}
		}
		if done == len(waves) {
			return true
		}
		if done+waiting < len(waves) {
			return false
		}
		if done != 0 {
			panic("not all wavefronts at barrier")
		}
		for _, wf := range waves {
			wf.AtBarrier = false
		}
	}
}
