package cu

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

var _ = Describe("Default Coalescer", func() {
	var (
		wf          *Wavefront
		c           defaultCoalescer
		regAccessor *mockRegFileAccessor
	)

	BeforeEach(func() {
		wf = newTestWave()
		c = defaultCoalescer{
			ids:               &testIDs,
			log2CacheLineSize: 6,
		}
		regAccessor = newMockRegFileAccessor()
		setTestAccessor(wf, regAccessor)
	})

	It("should coalesce to a single cacheline", func() {
		inst := insts.NewInst()
		inst.FormatType = insts.FLAT
		inst.Opcode = 20 // flat_load_dword
		inst.Dst = insts.NewVRegOperand(0, 0, 1)
		inst.Addr = insts.NewVRegOperand(2, 2, 2)
		wf.setTestInst(testInst(testIDs.NewID(), inst))
		wf.SetEXEC(0xffffffffffffffff)

		// Set all 64 lanes' ADDR (v2:v3) to 0x1000
		for i := 0; i < 64; i++ {
			addrReg := insts.VReg(2)
			regAccessor.setRegValue(addrReg, 2, i, wf.execution().VRegOffset,
				insts.Uint64ToBytes(0x1000)[:8])
		}

		memTransactions := c.generateMemTransactions(wf)

		Expect(memTransactions).To(HaveLen(1))
		Expect(memTransactions[0].laneInfo).To(HaveLen(64))
	})

	It("should coalesce to multiple cachelines", func() {
		inst := insts.NewInst()
		inst.FormatType = insts.FLAT
		inst.Opcode = 20 // flat_load_dword
		inst.Dst = insts.NewVRegOperand(0, 0, 1)
		inst.Addr = insts.NewVRegOperand(2, 2, 2)
		wf.setTestInst(testInst(testIDs.NewID(), inst))
		wf.SetEXEC(0xffffffffffffffff)

		for i := 0; i < 64; i++ {
			addrReg := insts.VReg(2)
			regAccessor.setRegValue(addrReg, 2, i, wf.execution().VRegOffset,
				insts.Uint64ToBytes(uint64(0x1000 + i*4))[:8])
		}

		memTransactions := c.generateMemTransactions(wf)

		Expect(memTransactions).To(HaveLen(4))
		Expect(memTransactions[0].laneInfo).To(HaveLen(16))
		Expect(memTransactions[1].laneInfo).To(HaveLen(16))
		Expect(memTransactions[2].laneInfo).To(HaveLen(16))
		Expect(memTransactions[3].laneInfo).To(HaveLen(16))
	})

	DescribeTable("uses the load width for the coalescing penalty", func(
		opcode insts.Opcode, lanes, stride, wantEntries, wantPenalty int,
	) {
		inst := insts.NewInst()
		inst.FormatType = insts.FLAT
		inst.Opcode = opcode
		inst.Dst = insts.NewVRegOperand(0, 0, 1)
		inst.Addr = insts.NewVRegOperand(4, 4, 2)
		wf.setTestInst(testInst(testIDs.NewID(), inst))
		wf.SetEXEC((uint64(1) << lanes) - 1)
		for i := 0; i < lanes; i++ {
			addr := uint64(0x1000 + i*stride)
			regAccessor.setRegValue(insts.VReg(4), 2, i, wf.execution().VRegOffset, insts.Uint64ToBytes(addr))
		}

		transactions := c.generateMemTransactions(wf)
		Expect(transactions).To(HaveLen(1))
		txn := wf.cu.vectorState(transactions[0])
		Expect(txn.Lanes).To(HaveLen(wantEntries))
		unit := VectorMemoryUnit{cu: wf.cu, maxCoalescingPenalty: 8}
		Expect(unit.computeCoalescingPenalty(txn)).To(Equal(wantPenalty))
	},
		Entry("strided unsigned bytes", insts.Opcode(16), 16, 4, 16, 6),
		Entry("strided signed bytes", insts.Opcode(17), 16, 4, 16, 6),
		Entry("contiguous bytes", insts.Opcode(16), 64, 1, 64, 0),
		Entry("strided unsigned shorts", insts.Opcode(18), 16, 4, 16, 4),
		Entry("strided signed shorts", insts.Opcode(19), 16, 4, 16, 4),
		Entry("contiguous dwords", insts.Opcode(20), 16, 4, 16, 0),
		Entry("strided dword pairs", insts.Opcode(21), 4, 16, 8, 4),
	)

	It("should not generate cross-cache-line requests", func() {
		inst := insts.NewInst()
		inst.FormatType = insts.FLAT
		inst.Opcode = 21 // flat_load_dwordx2
		inst.Dst = insts.NewVRegOperand(0, 0, 1)
		inst.Addr = insts.NewVRegOperand(4, 4, 2)
		wf.setTestInst(testInst(testIDs.NewID(), inst))
		wf.SetEXEC(0xffffffffffffffff)

		for i := 0; i < 64; i++ {
			addrReg := insts.VReg(4)
			regAccessor.setRegValue(addrReg, 2, i, wf.execution().VRegOffset,
				insts.Uint64ToBytes(uint64(0x1004 + i*4))[:8])
		}

		memTransactions := c.generateMemTransactions(wf)

		Expect(memTransactions).To(HaveLen(5))
		Expect(memTransactions[0].laneInfo).To(HaveLen(29))
		Expect(memTransactions[1].laneInfo).To(HaveLen(32))
		Expect(memTransactions[2].laneInfo).To(HaveLen(32))
		Expect(memTransactions[3].laneInfo).To(HaveLen(32))
		Expect(memTransactions[4].laneInfo).To(HaveLen(3))
	})

	It("should coalesce store instructions", func() {
		inst := insts.NewInst()
		inst.FormatType = insts.FLAT
		inst.Opcode = 28 // flat_store_dword
		inst.Addr = insts.NewVRegOperand(2, 2, 2)
		inst.Data = insts.NewVRegOperand(4, 4, 1)
		wf.setTestInst(testInst(testIDs.NewID(), inst))
		wf.SetEXEC(0xffffffffffffffff)

		for i := 0; i < 64; i++ {
			addrReg := insts.VReg(2)
			regAccessor.setRegValue(addrReg, 2, i, wf.execution().VRegOffset,
				insts.Uint64ToBytes(uint64(0x1000 + i*4))[:8])

			dataReg := insts.VReg(4)
			regAccessor.setRegValue(dataReg, 1, i, wf.execution().VRegOffset,
				insts.Uint32ToBytes(1))
		}

		memTransactions := c.generateMemTransactions(wf)

		Expect(memTransactions).To(HaveLen(4))
	})
})
