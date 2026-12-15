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

// matrixCoreWaits reports whether the next instruction is an MFMA that must
// wait for the matrix core of its SIMD to finish the previous one. The
// compute unit then wakes when the core is free, so that it can go idle.
func (cu *ComputeUnit) matrixCoreWaits(wf *Wavefront, next *insts.Inst) bool {
	if cu.matrixCoreCycles(next) == 0 {
		return false
	}
	freeAt := cu.comp.State.SIMDs[wf.execution().SIMDID].MatrixFreeAt
	if cu.CurrentTime() >= freeAt {
		return false
	}
	cu.comp.TickAt(freeAt)
	return true
}

// occupyMatrixCore starts an issued MFMA on its SIMD's matrix core. The
// wavefront issues its next independent instruction as after any VALU
// instruction, while the matrix core works through the passes.
func (cu *ComputeUnit) occupyMatrixCore(wf *Wavefront, inst *insts.Inst) {
	if cycles := cu.matrixCoreCycles(inst); cycles > 0 {
		cu.comp.State.SIMDs[wf.execution().SIMDID].MatrixFreeAt =
			cu.comp.Spec.Freq.NCyclesLater(cycles, cu.CurrentTime())
	}
}
