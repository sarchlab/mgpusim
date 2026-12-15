package cu

import "github.com/sarchlab/mgpusim/v5/amd/insts"

// matrixPassCycles is the length of one matrix-core pass.
const matrixPassCycles = 4

// mfmaPasses returns the number of matrix-core passes of a supported gfx942
// MFMA instruction, or 0 for any other instruction. The counts are those of
// the dense MFMA table in the MI300 (CDNA3) ISA guide. With four SIMDs they
// reproduce the MI300X peak matrix rates per CU and clock: 1024 FP16 or BF16,
// 2048 FP8 and 128 FP32 or FP64 multiply-adds.
func mfmaPasses(inst *insts.Inst) int {
	switch inst.InstName {
	case "v_mfma_f32_16x16x16_f16", "v_mfma_f32_16x16x16_bf16", "v_mfma_f32_16x16x32_fp8_fp8":
		return 4
	case "v_mfma_f32_32x32x8_f16", "v_mfma_f32_32x32x8_bf16", "v_mfma_f32_32x32x16_fp8_fp8",
		"v_mfma_f32_16x16x4_f32", "v_mfma_f64_16x16x4_f64":
		return 8
	case "v_mfma_f32_32x32x2_f32":
		return 16
	}
	return 0
}

// matrixCoreCycles returns how long an instruction occupies its SIMD's matrix
// core, or 0 when it does not use the matrix core or the model is disabled.
func (cu *ComputeUnit) matrixCoreCycles(inst *insts.Inst) int {
	if !cu.comp.Spec.MatrixCoreTiming {
		return 0
	}
	return mfmaPasses(inst) * matrixPassCycles
}

func (cu *ComputeUnit) matrixCore(wf *Wavefront) *MatrixCoreState {
	return &cu.comp.State.SIMDs[wf.execution().SIMDID].Matrix
}

// matrixCoreWaits reports whether the next instruction must wait for the
// matrix core of its SIMD: an MFMA waits for the previous one to complete,
// and an instruction that writes a register the wavefront's own MFMA still
// writes waits for that MFMA. The compute unit then wakes when the core is
// free, so that it can go idle meanwhile.
func (cu *ComputeUnit) matrixCoreWaits(wf *Wavefront, next *insts.Inst) bool {
	if cu.matrixCoreCycles(next) == 0 && !cu.writesMatrixResult(wf, next) {
		return false
	}
	m, now := cu.matrixCore(wf), cu.CurrentTime()
	if m.Inst == 0 && now >= m.FreeAt {
		return false
	}
	// Until the MFMA leaves the VALU pipeline the SIMD runs every cycle.
	if now < m.FreeAt {
		cu.comp.TickAt(m.FreeAt)
	}
	return true
}

// writesMatrixResult reports whether the instruction writes any register
// that the MFMA the wavefront has in its SIMD's matrix core writes.
func (cu *ComputeUnit) writesMatrixResult(wf *Wavefront, next *insts.Inst) bool {
	m := cu.matrixCore(wf)
	if m.Inst == 0 || m.Wave != wf.handle || wf.scoreboard() == nil {
		return false
	}
	first, count, ok := wf.scoreboard().vgprSpan(destination(next))
	return ok && first < m.First+m.Count && m.First < first+count
}

// occupyMatrixCore starts an issued MFMA on its SIMD's matrix core. The
// wavefront issues its next independent instruction as after any VALU
// instruction, while the matrix core works through the passes. The MFMA
// completes when the core finishes it.
func (cu *ComputeUnit) occupyMatrixCore(wf *Wavefront, inst *insts.Inst) {
	cycles := cu.matrixCoreCycles(inst)
	if cycles == 0 {
		return
	}
	first, count, _ := wf.scoreboard().vgprSpan(inst.Dst)
	m := cu.matrixCore(wf)
	*m = MatrixCoreState{FreeAt: cu.comp.Spec.Freq.NCyclesLater(cycles, cu.CurrentTime()),
		Inst: wf.InstID(), Wave: wf.handle, First: first, Count: count}
	cu.comp.TickAt(m.FreeAt)
}

// holdsMatrixInstruction reports whether the SIMD's matrix core completes the
// instruction rather than the SIMD's VALU pipeline.
func (cu *ComputeUnit) holdsMatrixInstruction(simd int, inst uint64) bool {
	return inst != 0 && cu.comp.State.SIMDs[simd].Matrix.Inst == inst
}

// finishMatrixCore completes the MFMA of the SIMD's matrix core once the core
// is done and the instruction has left the SIMD's VALU pipeline.
func (cu *ComputeUnit) finishMatrixCore(simd int) bool {
	s := &cu.comp.State.SIMDs[simd]
	m := &s.Matrix
	if m.Inst == 0 || cu.CurrentTime() < m.FreeAt {
		return false
	}
	if cu.issue != nil {
		for _, active := range cu.comp.State.Issue.Vector[simd].Active {
			if active.Inst == m.Inst {
				return false
			}
		}
	}
	for _, slot := range s.Slots {
		if slot.Inst == m.Inst {
			return false
		}
	}
	inst, wave := m.Inst, m.Wave
	*m = MatrixCoreState{FreeAt: m.FreeAt}
	cu.completeInstruction(cu.wave(wave), inst)
	return true
}

// matrixPending reports whether the wavefront has an MFMA in its SIMD's
// matrix core that has not completed.
func (cu *ComputeUnit) matrixPending(wf *Wavefront) bool {
	m := cu.matrixCore(wf)
	return m.Inst != 0 && m.Wave == wf.handle
}
