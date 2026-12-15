package cu

import (
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// matrixIssueSpec has the issue settings of the MI300X compute unit.
func matrixIssueSpec() Spec {
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	spec.RegisterScoreboard = true
	spec.IssueRotation = true
	spec.VALUIssueOverlap = true
	spec.UniformVALUCycles = true
	spec.SCCToBranchCycles = 8
	spec.MatrixCoreTiming = true
	return spec
}

func encode(lo, hi uint32) []byte {
	b := binary.LittleEndian.AppendUint32(nil, lo)
	if hi != 0 {
		b = binary.LittleEndian.AppendUint32(b, hi)
	}
	return b
}

// mfma16x16x4F32 encodes v_mfma_f32_16x16x4_f32 dst[0:3], v[a], v[b], 0,
// whose result is AGPRs when acc is set. It takes 8 passes, 32 cycles.
func mfma16x16x4F32(dst, a, b uint32, acc bool) []byte {
	lo := 0xd3c50000 | dst
	if acc {
		lo |= 0x8000
	}
	return encode(lo, (256+a)|(256+b)<<9|128<<18)
}

func vMovB32(dst, src uint32) []byte { return encode(0x7e000200|dst<<17|(256+src), 0) }

func vAccWriteB32(dst, src uint32) []byte { return encode(0xd3d94000|dst, 0x18000000|(256+src)) }

// dsWrite2B32 encodes ds_write2_b32 v[addr], v[data0], v[data1] offset1:1.
func dsWrite2B32(addr, data0, data1 uint32) []byte {
	return encode(0xd81c0100, addr|data0<<8|data1<<16)
}

// globalLoadDword encodes global_load_dword v[dst], v[addr:addr+1], off. A
// load has no data operand: unused is the value of that encoding field.
func globalLoadDword(dst, addr, unused uint32) []byte {
	return encode(0xdc508000, addr|unused<<8|0x7f<<16|dst<<24)
}

// globalStoreDword encodes global_store_dword v[addr:addr+1], v[data], off.
// A store has no destination: unused is the value of that encoding field.
func globalStoreDword(addr, data, unused uint32) []byte {
	return encode(0xdc708000, addr|data<<8|0x7f<<16|unused<<24)
}

var sEndPgm = []byte{0, 0, 0x81, 0xbf}

func program(parts ...[]byte) []byte {
	var code []byte
	for _, p := range parts {
		code = append(code, p...)
	}
	return code
}

func TestMatrixProgramEncodings(t *testing.T) {
	c := checkpointCU(t, matrixIssueSpec())
	for want, raw := range map[string][]byte{
		"v_mfma_f32_16x16x4_f32 v[0:3]": mfma16x16x4F32(0, 4, 5, false),
		"v_mfma_f32_16x16x4_f32 a[0:3]": mfma16x16x4F32(0, 4, 5, true),
		"v_mov_b32_e32 v3":              vMovB32(3, 8),
		"v_accvgpr_write_b32 a3":        vAccWriteB32(3, 9),
		"s_endpgm":                      sEndPgm,
	} {
		inst, err := c.Decoder.Decode(raw)
		if err != nil {
			t.Fatalf("%s: %v", want, err)
		}
		got := inst.InstName
		if d := inst.Dst; d != nil {
			reg, first := "v", d.Register.RegIndex()
			if d.Accumulator {
				reg = "a"
			}
			got += fmt.Sprintf(" %s%d", reg, first)
			if d.RegCount > 1 {
				got = fmt.Sprintf("%s %s[%d:%d]", inst.InstName, reg, first, first+d.RegCount-1)
			}
		}
		if got != want {
			t.Fatalf("decoded %q, want %q", got, want)
		}
	}
	operands := func(raw []byte) (*insts.Inst, [5]int) {
		inst, err := c.Decoder.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		index := func(op *insts.Operand) int {
			if op == nil {
				return -1
			}
			return op.Register.RegIndex()
		}
		return inst, [5]int{index(inst.Addr), index(inst.Data), index(inst.Data1), index(inst.Dst),
			int(inst.Segment)}
	}
	for _, tc := range []struct {
		name string
		raw  []byte
		want [5]int // Addr, Data, Data1, Dst, segment
	}{
		{"ds_write2_b32", dsWrite2B32(6, 7, 3), [5]int{6, 7, 3, -1, 0}},
		// The FLAT decoder fills both encoding fields whatever the operation.
		{"flat_load_dword", globalLoadDword(10, 6, 0), [5]int{6, 0, -1, 10, 2}},
		{"flat_store_dword", globalStoreDword(6, 8, 0), [5]int{6, 8, -1, 0, 2}},
	} {
		inst, got := operands(tc.raw)
		if inst.InstName != tc.name || got != tc.want {
			t.Fatalf("decoded %s %v, want %s %v", inst.InstName, got, tc.name, tc.want)
		}
	}
}

// matrixTrace records, in cycles, when each instruction of each wavefront
// issued and stopped executing, and when each wavefront completed. The
// programs are straight-line code, so instructions are in program order.
type matrixTrace struct {
	issued, finished map[int]map[int]uint64 // wave -> instruction index -> cycle
	ended            map[int]uint64
}

// runMatrixProgram runs one wavefront per entry of simds through the whole
// compute unit, issue to retirement, each with its own copy of code.
func runMatrixProgram(t *testing.T, code []byte, simds []int, accOffsetRsrc3 uint32) matrixTrace {
	t.Helper()
	return runMatrixProgramRestoring(t, code, simds, accOffsetRsrc3, -1)
}

// runMatrixProgramRestoring also replaces the CU state with a decoded copy
// of itself after the given step, as loading a checkpoint does.
func runMatrixProgramRestoring(t *testing.T, code []byte, simds []int, accOffsetRsrc3 uint32,
	restoreAt int,
) matrixTrace {
	t.Helper()
	return runMatrixProgramWith(t, matrixIssueSpec(), code, simds, accOffsetRsrc3, restoreAt)
}

func runMatrixProgramWith(t *testing.T, spec Spec, code []byte, simds []int, accOffsetRsrc3 uint32,
	restoreAt int,
) matrixTrace {
	t.Helper()
	c, simulation := checkpointCUAndSimulation(t, false, spec)
	engine := simulation.Engine().(*timing.SerialEngine)
	// Keep the completed work-group resident so that its waves stay visible.
	ace := newFakePort("CU.ACE")
	ace.full = true
	c.ToACE = ace
	vector := newFakePort("CU.VectorMem")
	c.ToVectorMem = vector
	replied := 0
	waves := setupMatrixWaves(c, code, simds, accOffsetRsrc3)
	trace := matrixTrace{issued: map[int]map[int]uint64{}, finished: map[int]map[int]uint64{},
		ended: map[int]uint64{}}
	inFlight := map[int]map[uint64]int{} // wave -> instruction ID -> index
	for i := range waves {
		trace.issued[i], trace.finished[i], inFlight[i] = map[int]uint64{}, map[int]uint64{}, map[uint64]int{}
	}
	for step := 0; step < 400 && len(trace.ended) < len(waves); step++ {
		c.comp.TickLater()
		if err := engine.RunUntil(c.comp.Spec.Freq.NextTick(engine.CurrentTime())); err != nil {
			t.Fatal(err)
		}
		replied = replyVectorMemory(vector, replied)
		cycle := c.comp.Spec.Freq.Cycle(engine.CurrentTime())
		trace.observeMatrixCycle(c, waves, inFlight, cycle)
		assertLifecycleHolders(t, c)
		if step == restoreAt {
			if c.comp.State.SIMDs[simds[0]].Matrix.Inst == 0 {
				t.Fatal("no MFMA in flight at the restore point")
			}
			replaceCUState(t, c)
			c.comp.State.AfterCheckpointLoad(c.comp)
		}
	}
	if len(trace.ended) != len(waves) {
		t.Fatalf("wavefronts did not complete: %+v", trace)
	}
	t.Logf("issued %v finished %v ended %v", trace.issued, trace.finished, trace.ended)
	return trace
}

func setupMatrixWaves(c *ComputeUnit, code []byte, simds []int, accOffsetRsrc3 uint32) []*Wavefront {
	g := lifecycleGroup(c, len(simds))
	g.state().LDS = make([]byte, 64)
	g.raw().CodeObject.HasSymbol = true
	g.raw().CodeObject.Symbol.Size = uint64(len(code))
	g.raw().CodeObject.Meta.ComputePgmRsrc3 = accOffsetRsrc3
	g.raw().CodeObject.Meta.WIVgprCount = 32
	waves := g.waves()
	for i, w := range waves {
		w.execution().InstBuffer = append([]byte(nil), code...)
		w.execution().State = wavefront.WfReady
		w.execution().SIMDID = simds[i]
		w.scoreboard().AccumulatorOffset = w.codeObject().Meta.AccumulatorOffset()
		w.SetEXEC(^uint64(0))
		c.WfPools[simds[i]].AddWf(w)
	}
	return waves
}

func (trace *matrixTrace) observeMatrixCycle(
	c *ComputeUnit, waves []*Wavefront, inFlight map[int]map[uint64]int, cycle uint64,
) {
	for i, w := range waves {
		if _, done := trace.ended[i]; done {
			continue
		}
		if id := w.InstID(); id != 0 {
			if _, seen := inFlight[i][id]; !seen {
				index := len(inFlight[i])
				inFlight[i][id] = index
				trace.issued[i][index] = cycle
			}
		}
		for id, index := range inFlight[i] {
			if _, done := trace.finished[i][index]; done {
				continue
			}
			if v, ok := c.comp.State.Instructions[id]; !ok || !v.ExecutionPending {
				trace.finished[i][index] = cycle
			}
		}
		if w.execution().State == wavefront.WfCompleted {
			trace.ended[i] = cycle
		}
	}
}

// replyVectorMemory answers every read and write the CU sent since start.
func replyVectorMemory(port *fakePort, start int) int {
	for _, req := range port.sent[start:] {
		var rsp any = memprotocol.WriteDoneRsp{}
		if read, ok := req.Payload.(memprotocol.ReadReq); ok {
			rsp = memprotocol.DataReadyRsp{Data: make([]byte, read.AccessByteSize)}
		}
		port.incoming = append(port.incoming, messaging.Msg{RspTo: req.ID, Payload: rsp})
	}
	return len(port.sent)
}

// turnAt returns the first cycle at or after the given one in which the SIMD
// may issue: the scheduler serves SIMD cycle % 4.
func turnAt(cycle uint64, simd int) uint64 {
	for int(cycle%4) != simd {
		cycle++
	}
	return cycle
}

const fp32MFMACycles = 32

func TestMFMAIssuesIndependentWorkButHoldsItsResult(t *testing.T) {
	// MFMA v[0:3]; independent write of v8; write of v3, the last result
	// register; s_endpgm.
	code := program(mfma16x16x4F32(0, 4, 5, false), vMovB32(8, 9), vMovB32(3, 8), sEndPgm)
	trace := runMatrixProgram(t, code, []int{0}, 0)
	free := trace.issued[0][0] + fp32MFMACycles
	if got := trace.issued[0][1]; got >= free {
		t.Errorf("independent write issued at %d, not during the MFMA (free at %d)", got, free)
	}
	if got, want := trace.issued[0][2], turnAt(free, 0); got != want {
		t.Errorf("overlapping write issued at %d, want %d", got, want)
	}
	if got := trace.finished[0][0]; got != free {
		t.Errorf("MFMA finished at %d, want %d", got, free)
	}
}

func TestMFMAResultReadWaitsForTheMatrixCore(t *testing.T) {
	code := program(mfma16x16x4F32(0, 4, 5, false), vMovB32(8, 9), vMovB32(9, 3), sEndPgm)
	trace := runMatrixProgram(t, code, []int{0}, 0)
	free := trace.issued[0][0] + fp32MFMACycles
	if got := trace.issued[0][1]; got >= free {
		t.Errorf("independent write issued at %d, not during the MFMA", got)
	}
	if got, want := trace.issued[0][2], turnAt(free, 0); got != want {
		t.Errorf("result read issued at %d, want %d", got, want)
	}
}

func TestWavefrontEndsAfterItsMFMA(t *testing.T) {
	code := program(mfma16x16x4F32(0, 4, 5, false), sEndPgm)
	trace := runMatrixProgram(t, code, []int{0}, 0)
	free := trace.issued[0][0] + fp32MFMACycles
	if got := trace.issued[0][1]; got >= free {
		t.Errorf("s_endpgm issued at %d, not during the MFMA", got)
	}
	if got := trace.finished[0][0]; got != free {
		t.Errorf("MFMA finished at %d, want %d", got, free)
	}
	if got := trace.ended[0]; got < free {
		t.Errorf("wavefront ended at %d, before its MFMA finished at %d", got, free)
	}
}

func TestMatrixCoreLeavesOtherInstructionTimingAlone(t *testing.T) {
	// Dependent and independent VALU writes on two SIMDs, without an MFMA.
	code := program(vMovB32(8, 9), vMovB32(3, 8), vMovB32(9, 3), vMovB32(10, 11), sEndPgm)
	simds := []int{0, 1, 0}
	on := runMatrixProgram(t, code, simds, 0)
	spec := matrixIssueSpec()
	spec.MatrixCoreTiming = false
	off := runMatrixProgramWith(t, spec, code, simds, 0, -1)
	if fmt.Sprint(on) != fmt.Sprint(off) {
		t.Fatalf("matrix core timing changed VALU timing: %+v, without it %+v", on, off)
	}
}

func TestMFMACompletesAfterStateRestore(t *testing.T) {
	code := program(mfma16x16x4F32(0, 4, 5, false), vMovB32(3, 8), sEndPgm)
	want := runMatrixProgram(t, code, []int{0}, 0)
	got := runMatrixProgramRestoring(t, code, []int{0}, 0, 10)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("restored run %+v differs from %+v", got, want)
	}
}

func TestCheckpointKeepsMatrixCore(t *testing.T) {
	spec := matrixIssueSpec()
	original := checkpointCU(t, spec)
	wf := checkpointGroup(original).waves()[0]
	mfma := lifecycleInstruction(t, original, mfma16x16x4F32(0, 4, 5, false))
	wf.setTestInst(mfma)
	original.beginInstruction(wf, mfma.ID)
	held := MatrixCoreState{FreeAt: 77000, Inst: mfma.ID, Wave: handleOf(wf), First: 0, Count: 4}
	original.comp.State.SIMDs[0].Matrix = held
	restored := roundTripCUState(t, original)
	if got := restored.comp.State.SIMDs[0].Matrix; got != held {
		t.Fatalf("matrix core restored as %+v, want %+v", got, held)
	}
	view := restored.wave(handleOf(wf))
	if !restored.matrixPending(view) || !restored.holdsMatrixInstruction(0, mfma.ID) {
		t.Fatal("restored matrix core lost its MFMA")
	}
}

func TestMatrixCoreIsPerSIMD(t *testing.T) {
	// Waves 0 and 2 share SIMD 0; wave 1 runs on SIMD 1.
	code := program(mfma16x16x4F32(0, 4, 5, false), sEndPgm)
	trace := runMatrixProgram(t, code, []int{0, 1, 0}, 0)
	first := trace.issued[0][0]
	second := trace.issued[2][0]
	if second < first {
		first, second = second, first
	}
	free := first + fp32MFMACycles
	if got, want := second, turnAt(free, 0); got != want {
		t.Errorf("second MFMA on SIMD 0 issued at %d, want %d", got, want)
	}
	if got := trace.issued[1][0]; got >= free {
		t.Errorf("MFMA on SIMD 1 issued at %d, not while SIMD 0 is busy until %d", got, free)
	}
	if got, want := trace.finished[1][0], trace.issued[1][0]+fp32MFMACycles; got != want {
		t.Errorf("MFMA on SIMD 1 finished at %d, want %d", got, want)
	}
}

func TestMatrixCoreSerializesAWavefrontsMFMAs(t *testing.T) {
	code := program(mfma16x16x4F32(0, 4, 5, false), mfma16x16x4F32(8, 4, 5, false), sEndPgm)
	trace := runMatrixProgram(t, code, []int{0}, 0)
	free := trace.issued[0][0] + fp32MFMACycles
	if got, want := trace.issued[0][1], turnAt(free, 0); got != want {
		t.Errorf("second MFMA issued at %d, want %d", got, want)
	}
	if got := trace.ended[0]; got < free+fp32MFMACycles {
		t.Errorf("wavefront ended at %d, before its second MFMA finished", got)
	}
}

func TestMFMAAccumulatorResultFollowsRegisterAliasing(t *testing.T) {
	// With COMPUTE_PGM_RSRC3 = 3 the AGPRs start at v16, so a[0:3] is
	// physically v[16:19]: v3 is disjoint, a3 overlaps.
	code := program(mfma16x16x4F32(0, 4, 5, true), vMovB32(3, 9), vAccWriteB32(3, 9), sEndPgm)
	trace := runMatrixProgram(t, code, []int{0}, 3)
	free := trace.issued[0][0] + fp32MFMACycles
	if got := trace.issued[0][1]; got >= free {
		t.Errorf("write of v3 issued at %d, not during the MFMA into a[0:3]", got)
	}
	if got, want := trace.issued[0][2], turnAt(free, 0); got != want {
		t.Errorf("write of a3 issued at %d, want %d", got, want)
	}
}

// issueAfterMFMA runs MFMA v[0:3], next and s_endpgm on SIMD 0. It returns
// when next issued and when the MFMA leaves the matrix core.
func issueAfterMFMA(t *testing.T, next []byte) (issued, free uint64) {
	t.Helper()
	trace := runMatrixProgram(t, program(mfma16x16x4F32(0, 4, 5, false), next, sEndPgm), []int{0}, 0)
	return trace.issued[0][1], trace.issued[0][0] + fp32MFMACycles
}

func TestMFMAResultHoldsLDSSecondSource(t *testing.T) {
	// ds_write2_b32 reads its second value through Data1.
	if got, free := issueAfterMFMA(t, dsWrite2B32(6, 7, 3)); got != turnAt(free, 0) {
		t.Errorf("ds_write2_b32 with second source v3 issued at %d, want %d", got, turnAt(free, 0))
	}
	if got, free := issueAfterMFMA(t, dsWrite2B32(6, 7, 8)); got >= free {
		t.Errorf("ds_write2_b32 with disjoint sources issued at %d, not during the MFMA", got)
	}
}

func TestMFMAIgnoresVNopDestination(t *testing.T) {
	// The canonical v_nop encodes v0 in the unused VOP1 destination field.
	got, free := issueAfterMFMA(t, encode(0x7e000000, 0))
	if want := turnAt(free-fp32MFMACycles+1, 0); got != want {
		t.Errorf("v_nop issued at %d, want the next turn %d", got, want)
	}
}

func TestMFMAIgnoresUnusedFLATFields(t *testing.T) {
	for name, next := range map[string][]byte{
		"store whose unused destination field is v0": globalStoreDword(6, 8, 0),
		"load whose unused data field is v0":         globalLoadDword(10, 6, 0),
	} {
		if got, free := issueAfterMFMA(t, next); got >= free {
			t.Errorf("%s issued at %d, not during the MFMA writing v[0:3]", name, got)
		}
	}
	if got, free := issueAfterMFMA(t, globalLoadDword(3, 6, 8)); got != turnAt(free, 0) {
		t.Errorf("load into v3 issued at %d, want %d", got, turnAt(free, 0))
	}
}

func TestVALUResultsDoNotDelayLDSOrFLATIssue(t *testing.T) {
	// A VALU result is ready by the wavefront's next turn, so neither the
	// second LDS source nor a load's unused data field adds a wait.
	code := program(vMovB32(3, 8), dsWrite2B32(6, 7, 3), vMovB32(4, 8), globalLoadDword(10, 6, 4), sEndPgm)
	trace := runMatrixProgram(t, code, []int{0}, 0)
	for i := 1; i < 4; i++ {
		if got, want := trace.issued[0][i], trace.issued[0][i-1]+4; got != want {
			t.Errorf("instruction %d issued at %d, want the next turn %d", i, got, want)
		}
	}
}

func TestFairVectorTurnSkipsLoadIntoMFMAResult(t *testing.T) {
	c := checkpointCU(t, matrixIssueSpec())
	arbiter := NewIssueArbiter(c)
	arbiter.rotation, arbiter.fairVectorMem, arbiter.scoreboardEnabled = true, true, true
	waves := lifecycleGroup(c, 2).waves()
	held, other := waves[0], waves[1]
	for _, w := range waves {
		w.execution().State = wavefront.WfReady
		c.WfPools[0].AddWf(w)
	}
	mfma := lifecycleInstruction(t, c, mfma16x16x4F32(0, 4, 5, false))
	held.setTestInst(mfma)
	c.occupyMatrixCore(held, mfma.Inst)
	held.setTestNextInst(lifecycleInstruction(t, c, globalLoadDword(3, 6, 8)))
	other.setTestNextInst(lifecycleInstruction(t, c, globalLoadDword(10, 6, 8)))
	// The held wavefront issued vector memory longest ago, so it would win
	// the turn if it were eligible.
	held.state().VectorIssuedAt, other.state().VectorIssuedAt = 1, 2
	got := arbiter.Arbitrate(c.WfPools)
	if len(got) != 1 || got[0].handle != other.handle {
		t.Fatalf("SIMD 0 issued %d wavefronts, want only the independent load", len(got))
	}
}
