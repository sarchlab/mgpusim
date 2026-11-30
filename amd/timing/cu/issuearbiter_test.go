package cu

import (
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

var _ = Describe("IssueArbiter", func() {
	var (
		arbiter *IssueArbiter
		wfPools []*WavefrontPool
	)

	BeforeEach(func() {
		arbiter = NewIssueArbiter(newTestComputeUnit("CU", nil))
		wfPools = make([]*WavefrontPool, 0, 4)
		for i := 0; i < 4; i++ {
			wfPools = append(wfPools, NewWavefrontPool(newTestComputeUnit("CU", nil), 0, 10))
		}
	})

	It("should decide which wf to issue", func() {
		wfState := []wavefront.WfState{
			wavefront.WfRunning, wavefront.WfReady, wavefront.WfReady, wavefront.WfReady, wavefront.WfReady,
			wavefront.WfReady, wavefront.WfReady, wavefront.WfReady, wavefront.WfReady, wavefront.WfReady,
		}
		exeUnits := []insts.ExeUnit{
			insts.ExeUnitVALU, insts.ExeUnitScalar, insts.ExeUnitVMem,
			insts.ExeUnitBranch, insts.ExeUnitLDS, insts.ExeUnitSpecial,
			insts.ExeUnitVALU, insts.ExeUnitBranch, insts.ExeUnitVALU,
			insts.ExeUnitVMem,
		}
		wfs := make([]*Wavefront, 0)

		for i := 0; i < len(wfState); i++ {
			wf := newTestWave()
			wf.execution().State = wfState[i]
			wfDescription := insts.NewInst()
			wfDescription.ExeUnit = exeUnits[i]
			wf.setTestNextInst(testInst(testIDs.NewID(), wfDescription))
			wfs = append(wfs, wf)
			testAddWave(wfPools[0], wf)

			if i == 3 || i == 6 {
				wf.setTestNextInst(nil)
			}
		}

		issueCandidate := arbiter.Arbitrate(wfPools)

		Expect(len(issueCandidate)).To(Equal(6))
		Expect(issueCandidate).NotTo(ContainElement(Equal(wfs[0])))
		Expect(issueCandidate).To(ContainElement(Equal(wfs[1])))
		Expect(issueCandidate).To(ContainElement(Equal(wfs[2])))
		Expect(issueCandidate).NotTo(ContainElement(Equal(wfs[3])))
		Expect(issueCandidate).To(ContainElement(Equal(wfs[4])))
		Expect(issueCandidate).To(ContainElement(Equal(wfs[5])))
		Expect(issueCandidate).NotTo(ContainElement(Equal(wfs[6])))
		Expect(issueCandidate).To(ContainElement(Equal(wfs[7])))
		Expect(issueCandidate).To(ContainElement(Equal(wfs[8])))
		Expect(issueCandidate).NotTo(ContainElement(Equal(wfs[9])))
	})

	Context("with rotation", func() {
		valu := func(fast bool) *insts.Inst {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.Src0 = insts.NewVRegOperand(2, 2, 1)
			inst.Src1 = insts.NewVRegOperand(6, 6, 1)
			inst.Dst = insts.NewVRegOperand(2, 2, 1)
			if !fast {
				inst.Src0 = insts.NewSRegOperand(6, 6, 1)
			}
			return inst
		}
		special := func() *insts.Inst {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitSpecial
			return inst
		}
		// issued returns which of the wavefronts, oldest first on SIMD 0,
		// issue in the SIMD's turn.
		issued := func(next ...*insts.Inst) []bool {
			arbiter.rotation = true
			wfs := make([]*Wavefront, len(next))
			for i, inst := range next {
				wfs[i] = newTestWave()
				wfs[i].execution().State = wavefront.WfReady
				wfs[i].setTestNextInst(testInst(testIDs.NewID(), inst))
				testAddWave(wfPools[0], wfs[i])
			}
			picked := arbiter.Arbitrate(wfPools)
			out := make([]bool, len(next))
			for i, wf := range wfs {
				out[i] = slices.ContainsFunc(picked, func(p *Wavefront) bool { return p.handle == wf.handle })
			}
			return out
		}

		It("should issue two fast VALU instructions in a turn", func() {
			Expect(issued(valu(true), valu(true), valu(true))).To(Equal([]bool{true, true, false}))
		})

		It("should issue one slow VALU instruction in a turn", func() {
			Expect(issued(valu(false), valu(true), valu(false))).To(Equal([]bool{true, false, false}))
		})

		It("should fill the slot a slow VALU instruction does not fit with a younger fast one", func() {
			Expect(issued(valu(true), valu(false), valu(true))).To(Equal([]bool{true, false, true}))
		})

		It("should issue every special instruction", func() {
			Expect(issued(special(), valu(false), special(), special())).
				To(Equal([]bool{true, true, true, true}))
		})
	})

	It("should issue every special instruction without rotation", func() {
		wfs := make([]*Wavefront, 3)
		for i := range wfs {
			wfs[i] = newTestWave()
			wfs[i].execution().State = wavefront.WfReady
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitSpecial
			wfs[i].setTestNextInst(testInst(testIDs.NewID(), inst))
			testAddWave(wfPools[0], wfs[i])
		}

		Expect(arbiter.Arbitrate(wfPools)).To(ConsistOf(wfs[0], wfs[1], wfs[2]))
	})

	It("should issue from all SIMDs with wavefronts", func() {
		// Put a VALU wavefront in SIMD 0
		wf0 := newTestWave()
		wf0.execution().State = wavefront.WfReady
		wf0Description := insts.NewInst()
		wf0Description.ExeUnit = insts.ExeUnitVALU
		wf0.setTestNextInst(testInst(testIDs.NewID(), wf0Description))
		testAddWave(wfPools[0], wf0)

		// Put a Scalar wavefront in SIMD 1
		wf1 := newTestWave()
		wf1.execution().State = wavefront.WfReady
		wf1Description := insts.NewInst()
		wf1Description.ExeUnit = insts.ExeUnitScalar
		wf1.setTestNextInst(testInst(testIDs.NewID(), wf1Description))
		testAddWave(wfPools[1], wf1)

		// Put a VMem wavefront in SIMD 2
		wf2 := newTestWave()
		wf2.execution().State = wavefront.WfReady
		wf2Description := insts.NewInst()
		wf2Description.ExeUnit = insts.ExeUnitVMem
		wf2.setTestNextInst(testInst(testIDs.NewID(), wf2Description))
		testAddWave(wfPools[2], wf2)

		// Put a Branch wavefront in SIMD 3
		wf3 := newTestWave()
		wf3.execution().State = wavefront.WfReady
		wf3Description := insts.NewInst()
		wf3Description.ExeUnit = insts.ExeUnitBranch
		wf3.setTestNextInst(testInst(testIDs.NewID(), wf3Description))
		testAddWave(wfPools[3], wf3)

		issueCandidate := arbiter.Arbitrate(wfPools)

		// All 4 wavefronts from all 4 SIMDs should be returned
		Expect(len(issueCandidate)).To(Equal(4))
		Expect(issueCandidate).To(ContainElement(Equal(wf0)))
		Expect(issueCandidate).To(ContainElement(Equal(wf1)))
		Expect(issueCandidate).To(ContainElement(Equal(wf2)))
		Expect(issueCandidate).To(ContainElement(Equal(wf3)))
	})
})
