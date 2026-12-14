package cu

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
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

		memTransactions, zeros := c.generateMemTransactions(wf)
		Expect(zeros).To(BeZero())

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

		memTransactions, zeros := c.generateMemTransactions(wf)
		Expect(zeros).To(BeZero())

		Expect(memTransactions).To(HaveLen(4))
		Expect(memTransactions[0].laneInfo).To(HaveLen(16))
		Expect(memTransactions[1].laneInfo).To(HaveLen(16))
		Expect(memTransactions[2].laneInfo).To(HaveLen(16))
		Expect(memTransactions[3].laneInfo).To(HaveLen(16))
	})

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

		memTransactions, zeros := c.generateMemTransactions(wf)
		Expect(zeros).To(BeZero())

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

		memTransactions, zeros := c.generateMemTransactions(wf)
		Expect(zeros).To(BeZero())

		Expect(memTransactions).To(HaveLen(4))
	})
})

// Exercise the coalescer installed by the CU builder, including its independent
// vector-line override. The scalar/instruction line stays at its default 64 B.
func TestConventionalVectorLineGeometry(t *testing.T) {
	for _, log2 := range []uint64{6, 7} {
		spec := DefaultSpec()
		spec.Log2VectorCachelineSize, spec.IsCDNA3 = log2, true
		cu := checkpointCU(t, spec)
		unit := cu.VectorMemUnit.(*VectorMemoryUnit)
		w := checkpointGroup(cu).waves()[0]
		w.setTestInst(lifecycleInstruction(t, cu, []byte{0, 0, 20 << 2, 0xdc, 0, 8, 0, 4}))
		w.SetEXEC(^uint64(0))
		for lane := 0; lane < 64; lane++ {
			w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(4*lane))
		}
		lineBytes := 1 << log2
		txns, zeros := unit.coalescer.generateMemTransactions(w)
		if zeros != (zeroWords{}) || len(txns) != 256/lineBytes {
			t.Fatalf("%d B lines: %d dword requests", lineBytes, len(txns))
		}
		for i, txn := range txns {
			read := txn.Read.Payload.(memprotocol.ReadReq)
			if read.Address != uint64(i*lineBytes) || read.AccessByteSize != uint64(lineBytes) ||
				len(txn.laneInfo) != lineBytes/4 {
				t.Fatalf("%d B lines: request %d is %+v with %d lanes", lineBytes, i, read, len(txn.laneInfo))
			}
		}
		// Two byte loads straddle the 127/128 boundary with either geometry.
		w.setTestInst(lifecycleInstruction(t, cu, []byte{0, 0, 16 << 2, 0xdc, 0, 8, 0, 4}))
		w.SetEXEC(3)
		w.emulation().WriteOperand(w.Inst().Addr, 0, 127)
		w.emulation().WriteOperand(w.Inst().Addr, 1, 128)
		txns, zeros = unit.coalescer.generateMemTransactions(w)
		if zeros != (zeroWords{}) || len(txns) != 2 ||
			txns[0].Read.Payload.(memprotocol.ReadReq).Address != uint64(128-lineBytes) ||
			txns[1].Read.Payload.(memprotocol.ReadReq).Address != 128 {
			t.Fatalf("%d B lines: incorrect requests at byte 127/128: %+v", lineBytes, txns)
		}
	}
}
