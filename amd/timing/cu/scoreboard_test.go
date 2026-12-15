package cu

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// markRegBusy keeps the registers of op busy for latency cycles, the way an
// instruction writing them would. Tests use it rather than writing counters
// directly, which would leave Scoreboard.MaxBusy stale.
func markRegBusy(sb *Scoreboard, op *insts.Operand, latency int) {
	inst := insts.NewInst()
	inst.Dst = op
	sb.MarkBusy(inst, latency)
}

func vReg(index int) *insts.Operand {
	return insts.NewVRegOperand(0, index, 1)
}

func sReg(index int) *insts.Operand {
	return insts.NewSRegOperand(0, index, 1)
}

func sccReg() *insts.Operand {
	return insts.NewRegOperand(0, insts.SCC, 1)
}

func vccReg() *insts.Operand {
	return insts.NewRegOperand(0, insts.VCC, 1)
}

func execReg() *insts.Operand {
	return insts.NewRegOperand(0, insts.EXEC, 1)
}

var _ = Describe("Scoreboard", func() {
	var sb *Scoreboard

	BeforeEach(func() {
		sb = NewScoreboard()
	})

	Describe("Tick", func() {
		It("should decrement all non-zero counters by 1", func() {
			markRegBusy(sb, vReg(0), 5)
			markRegBusy(sb, vReg(10), 1)
			markRegBusy(sb, sReg(3), 3)
			markRegBusy(sb, sccReg(), 2)
			markRegBusy(sb, vccReg(), 4)
			markRegBusy(sb, execReg(), 1)

			sb.Tick()

			Expect(sb.VGPRBusyUntil[0]).To(Equal(4))
			Expect(sb.VGPRBusyUntil[10]).To(Equal(0))
			Expect(sb.SGPRBusyUntil[3]).To(Equal(2))
			Expect(sb.SCCBusyUntil).To(Equal(1))
			Expect(sb.VCCBusyUntil).To(Equal(3))
			Expect(sb.EXECBusyUntil).To(Equal(0))
		})

		It("should not decrement counters below zero", func() {
			sb.Tick()

			Expect(sb.VGPRBusyUntil[0]).To(Equal(0))
			Expect(sb.SCCBusyUntil).To(Equal(0))
			Expect(sb.MaxBusy).To(Equal(0))
		})

		It("should keep MaxBusy equal to the largest counter", func() {
			markRegBusy(sb, vReg(0), 5)
			markRegBusy(sb, sReg(3), 3)
			Expect(sb.MaxBusy).To(Equal(5))

			sb.Tick()

			Expect(sb.MaxBusy).To(Equal(4))
			Expect(sb.VGPRBusyUntil[0]).To(Equal(4))
			Expect(sb.SGPRBusyUntil[3]).To(Equal(2))
		})

		It("should be idle after exactly the largest latency", func() {
			markRegBusy(sb, vReg(7), 4)
			markRegBusy(sb, sReg(2), 2)
			markRegBusy(sb, execReg(), 3)

			for i := 0; i < 3; i++ {
				sb.Tick()
				Expect(sb.AnyBusy()).To(BeTrue())
			}
			Expect(sb.SGPRBusyUntil[2]).To(Equal(0))
			Expect(sb.EXECBusyUntil).To(Equal(0))
			Expect(sb.VGPRBusyUntil[7]).To(Equal(1))

			sb.Tick()

			Expect(sb.AnyBusy()).To(BeFalse())
			Expect(sb.MaxBusy).To(Equal(0))
			Expect(*sb).To(Equal(Scoreboard{}))
		})

		It("should follow a register marked busy while others drain", func() {
			markRegBusy(sb, vReg(1), 4)
			sb.Tick()
			sb.Tick()
			sb.Tick()

			// One cycle is left on v1; a shorter and a longer latency arrive.
			markRegBusy(sb, sReg(4), 1)
			Expect(sb.MaxBusy).To(Equal(1))
			markRegBusy(sb, vReg(2), 8)
			Expect(sb.MaxBusy).To(Equal(8))

			sb.Tick()
			Expect(sb.VGPRBusyUntil[1]).To(Equal(0))
			Expect(sb.SGPRBusyUntil[4]).To(Equal(0))
			Expect(sb.AnyBusy()).To(BeTrue())

			for i := 0; i < 7; i++ {
				Expect(sb.AnyBusy()).To(BeTrue())
				sb.Tick()
			}
			Expect(sb.AnyBusy()).To(BeFalse())
			Expect(*sb).To(Equal(Scoreboard{}))
		})

		It("should not shorten a register that is already busy for longer", func() {
			markRegBusy(sb, vReg(1), 8)
			markRegBusy(sb, vReg(1), 4)

			Expect(sb.VGPRBusyUntil[1]).To(Equal(8))
			Expect(sb.MaxBusy).To(Equal(8))
		})
	})

	Describe("MarkBusy", func() {
		It("should mark VGPR destination busy", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.Dst = insts.NewVRegOperand(0, 5, 1)

			sb.MarkBusy(inst, 4)

			Expect(sb.VGPRBusyUntil[5]).To(Equal(4))
		})

		It("should mark multi-register VGPR destination busy", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.Dst = insts.NewVRegOperand(0, 2, 4)

			sb.MarkBusy(inst, 4)

			Expect(sb.VGPRBusyUntil[2]).To(Equal(4))
			Expect(sb.VGPRBusyUntil[3]).To(Equal(4))
			Expect(sb.VGPRBusyUntil[4]).To(Equal(4))
			Expect(sb.VGPRBusyUntil[5]).To(Equal(4))
			Expect(sb.VGPRBusyUntil[6]).To(Equal(0))
		})

		It("should mark SGPR destination busy", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitScalar
			inst.Dst = insts.NewSRegOperand(0, 10, 2)

			sb.MarkBusy(inst, 4)

			Expect(sb.SGPRBusyUntil[10]).To(Equal(4))
			Expect(sb.SGPRBusyUntil[11]).To(Equal(4))
			// Scalar ALU implicitly writes SCC
			Expect(sb.SCCBusyUntil).To(Equal(4))
		})

		It("should mark VCC busy for VOPC instructions", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.FormatType = insts.VOPC
			inst.Src0 = insts.NewVRegOperand(0, 0, 1)
			inst.Src1 = insts.NewVRegOperand(1, 1, 1)

			sb.MarkBusy(inst, 4)

			Expect(sb.VCCBusyUntil).To(Equal(4))
		})

		It("should not mark anything for zero latency", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVMem
			inst.Dst = insts.NewVRegOperand(0, 0, 1)

			sb.MarkBusy(inst, 0)

			Expect(sb.VGPRBusyUntil[0]).To(Equal(0))
			Expect(sb.AnyBusy()).To(BeFalse())
		})

		It("should stay idle when the instruction writes no register", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitBranch
			inst.FormatType = insts.SOPP
			inst.Src0 = insts.NewVRegOperand(0, 1, 1)

			sb.MarkBusy(inst, 3)

			Expect(sb.MaxBusy).To(Equal(0))
			Expect(sb.AnyBusy()).To(BeFalse())
			Expect(*sb).To(Equal(Scoreboard{}))
		})

		It("should stay idle when the destination is not a register", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.FormatType = insts.VOP2
			inst.Dst = insts.NewIntOperand(0, 1)
			inst.SDst = insts.NewRegOperand(0, insts.PC, 1)

			sb.MarkBusy(inst, 4)

			Expect(sb.MaxBusy).To(Equal(0))
			Expect(sb.AnyBusy()).To(BeFalse())
		})

		It("should not count registers beyond the tracked range", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.FormatType = insts.VOP2
			inst.Dst = insts.NewVRegOperand(0, 254, 4)
			inst.SDst = insts.NewSRegOperand(0, 101, 2)

			sb.MarkBusy(inst, 4)

			Expect(sb.VGPRBusyUntil[254]).To(Equal(4))
			Expect(sb.VGPRBusyUntil[255]).To(Equal(4))
			Expect(sb.SGPRBusyUntil[101]).To(Equal(4))
			Expect(sb.MaxBusy).To(Equal(4))

			// The registers past v255 and s101 are not tracked: nothing else
			// is written, and the scoreboard drains in exactly 4 ticks.
			want := Scoreboard{MaxBusy: 4}
			want.VGPRBusyUntil[254], want.VGPRBusyUntil[255] = 4, 4
			want.SGPRBusyUntil[101] = 4
			want.BusyVGPR[3] = 3 << 62
			want.BusySGPR[1] = 1 << 37
			Expect(*sb).To(Equal(want))
			for i := 0; i < 4; i++ {
				sb.Tick()
			}
			Expect(*sb).To(Equal(Scoreboard{}))
		})

		It("should mark SDst busy", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.SDst = insts.NewSRegOperand(0, 0, 1)

			sb.MarkBusy(inst, 4)

			Expect(sb.SGPRBusyUntil[0]).To(Equal(4))
		})
	})

	Describe("HasHazard", func() {
		It("should return true when src reads a busy VGPR", func() {
			markRegBusy(sb, vReg(3), 10)

			inst := insts.NewInst()
			inst.Src0 = insts.NewVRegOperand(0, 3, 1)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})

		It("should return false when no dependency", func() {
			markRegBusy(sb, vReg(3), 10)

			inst := insts.NewInst()
			inst.Src0 = insts.NewVRegOperand(0, 5, 1)

			Expect(sb.HasHazard(inst)).To(BeFalse())
		})

		It("should check multi-register source operands", func() {
			markRegBusy(sb, vReg(4), 5)

			inst := insts.NewInst()
			inst.Src0 = insts.NewVRegOperand(0, 2, 4)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})

		It("should check SGPR source operands", func() {
			markRegBusy(sb, sReg(7), 3)

			inst := insts.NewInst()
			inst.Src0 = insts.NewSRegOperand(0, 7, 1)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})

		It("should check SCC hazard", func() {
			markRegBusy(sb, sccReg(), 2)

			inst := insts.NewInst()
			inst.Src0 = insts.NewRegOperand(253, insts.SCC, 1)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})

		It("should check VCC hazard", func() {
			markRegBusy(sb, vccReg(), 2)

			inst := insts.NewInst()
			inst.Src0 = insts.NewRegOperand(106, insts.VCCLO, 1)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})

		It("should check EXEC hazard", func() {
			markRegBusy(sb, execReg(), 2)

			inst := insts.NewInst()
			inst.Src0 = insts.NewRegOperand(126, insts.EXECLO, 1)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})

		It("should return false when all counters are zero", func() {
			inst := insts.NewInst()
			inst.Src0 = insts.NewVRegOperand(0, 0, 1)
			inst.Src1 = insts.NewSRegOperand(0, 0, 1)

			Expect(sb.HasHazard(inst)).To(BeFalse())
		})

		It("should check Addr operand", func() {
			markRegBusy(sb, vReg(10), 3)

			inst := insts.NewInst()
			inst.Addr = insts.NewVRegOperand(0, 10, 1)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})

		It("should check Data operand", func() {
			markRegBusy(sb, vReg(20), 3)

			inst := insts.NewInst()
			inst.Data = insts.NewVRegOperand(0, 20, 1)

			Expect(sb.HasHazard(inst)).To(BeTrue())
		})
	})

	Describe("Clear", func() {
		It("should reset all counters to 0", func() {
			markRegBusy(sb, vReg(0), 10)
			markRegBusy(sb, vReg(100), 5)
			markRegBusy(sb, sReg(50), 3)
			markRegBusy(sb, sccReg(), 7)
			markRegBusy(sb, vccReg(), 2)
			markRegBusy(sb, execReg(), 1)

			sb.Clear()

			Expect(sb.VGPRBusyUntil[0]).To(Equal(0))
			Expect(sb.VGPRBusyUntil[100]).To(Equal(0))
			Expect(sb.SGPRBusyUntil[50]).To(Equal(0))
			Expect(sb.SCCBusyUntil).To(Equal(0))
			Expect(sb.VCCBusyUntil).To(Equal(0))
			Expect(sb.EXECBusyUntil).To(Equal(0))
			Expect(sb.MaxBusy).To(Equal(0))
			Expect(sb.AnyBusy()).To(BeFalse())
		})

		It("should leave an idle scoreboard that can be marked busy again", func() {
			markRegBusy(sb, vReg(0), 10)
			sb.Clear()
			sb.Tick()
			Expect(*sb).To(Equal(Scoreboard{}))

			markRegBusy(sb, vReg(0), 2)
			Expect(sb.AnyBusy()).To(BeTrue())
			sb.Tick()
			sb.Tick()
			Expect(sb.AnyBusy()).To(BeFalse())
		})
	})

	Describe("AnyBusy", func() {
		It("should return false when all counters are zero", func() {
			Expect(sb.AnyBusy()).To(BeFalse())
		})

		It("should return true when a VGPR is busy", func() {
			markRegBusy(sb, vReg(5), 3)
			Expect(sb.AnyBusy()).To(BeTrue())
		})

		It("should return true when an SGPR is busy", func() {
			markRegBusy(sb, sReg(2), 1)
			Expect(sb.AnyBusy()).To(BeTrue())
		})

		It("should return true when SCC is busy", func() {
			markRegBusy(sb, sccReg(), 1)
			Expect(sb.AnyBusy()).To(BeTrue())
		})

		It("should return true when VCC is busy", func() {
			markRegBusy(sb, vccReg(), 1)
			Expect(sb.AnyBusy()).To(BeTrue())
		})

		It("should return true when EXEC is busy", func() {
			markRegBusy(sb, execReg(), 1)
			Expect(sb.AnyBusy()).To(BeTrue())
		})
	})

	Describe("scoreboardLatency", func() {
		It("should return 4 for VALU FP32", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.InstName = "v_add_f32"

			Expect(scoreboardLatency(inst, false)).To(Equal(4))
		})

		It("should return 8 for VALU FP64", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.InstName = "v_add_f64"

			Expect(scoreboardLatency(inst, false)).To(Equal(8))
		})

		It("should return 4 for VALU FP64 with uniform VALU cycles", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVALU
			inst.InstName = "v_add_f64"

			Expect(scoreboardLatency(inst, true)).To(Equal(4))
		})

		It("should return 2 for scalar", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitScalar

			Expect(scoreboardLatency(inst, false)).To(Equal(2))
		})

		It("should return 3 for branch", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitBranch

			Expect(scoreboardLatency(inst, false)).To(Equal(3))
		})

		It("should return 0 for VMem", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitVMem

			Expect(scoreboardLatency(inst, false)).To(Equal(0))
		})

		It("should return 0 for LDS", func() {
			inst := insts.NewInst()
			inst.ExeUnit = insts.ExeUnitLDS

			Expect(scoreboardLatency(inst, false)).To(Equal(0))
		})
	})
})

func TestFP64FMACWaitsForAccumulatorPair(t *testing.T) {
	d := insts.NewDisassembler()
	d.IsCDNA3 = true
	inst, err := d.Decode([]byte{0x08, 0x21, 0x00, 0x08})
	if err != nil {
		t.Fatal(err)
	}

	for _, reg := range []int{0, 1} {
		scoreboard := NewScoreboard()
		markRegBusy(scoreboard, vReg(reg), 1)
		if !scoreboard.HasHazard(inst) {
			t.Fatalf("FMAC did not wait for incoming accumulator register v%d", reg)
		}
		scoreboard.Tick()
		if scoreboard.HasHazard(inst) {
			t.Fatalf("FMAC still blocked after v%d became available", reg)
		}
	}
}

func TestCDNA3VOP2WaitsForFP32Accumulator(t *testing.T) {
	cases := []struct {
		name string
		word []byte
	}{
		{"v_mac_f32_e32", []byte{0x03, 0x21, 0x0e, 0x2c}},
		{"v_fmac_f32_e32", []byte{0x03, 0x21, 0x0e, 0x76}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := insts.NewDisassembler()
			scoreboard := NewScoreboard()
			markRegBusy(scoreboard, vReg(7), 1)

			legacy, err := d.Decode(tc.word)
			if err != nil {
				t.Fatal(err)
			}
			if scoreboard.HasHazard(legacy) {
				t.Fatal("legacy decoder changed its hazard behavior")
			}

			d.IsCDNA3 = true
			inst, err := d.Decode(tc.word)
			if err != nil {
				t.Fatal(err)
			}
			if !scoreboard.HasHazard(inst) {
				t.Fatal("CDNA3 accumulator should wait for v7")
			}
			scoreboard.Tick()
			if scoreboard.HasHazard(inst) {
				t.Fatal("CDNA3 accumulator still blocked after v7 became available")
			}
		})
	}
}

func TestScoreboardTicksAcrossRegisterWords(t *testing.T) {
	s := Scoreboard{AccumulatorOffset: 256}
	acc := insts.NewVRegOperand(0, 254, 2)
	acc.Accumulator = true
	markRegBusy(&s, acc, 64)
	markRegBusy(&s, insts.NewVRegOperand(0, 63, 2), 4)
	markRegBusy(&s, insts.NewSRegOperand(0, 63, 2), 2)
	s.Tick()
	markRegBusy(&s, vReg(64), 1) // cannot shorten an overlapping write
	markRegBusy(&s, sReg(63), 5)
	for cycle := 1; cycle <= 64; cycle++ {
		if s.VGPRBusyUntil[63] != max(4-cycle, 0) || s.VGPRBusyUntil[64] != max(4-cycle, 0) ||
			s.SGPRBusyUntil[63] != max(6-cycle, 0) || s.SGPRBusyUntil[64] != max(2-cycle, 0) ||
			s.VGPRBusyUntil[510] != 64-cycle || s.VGPRBusyUntil[511] != 64-cycle ||
			s.HasHazard(&insts.Inst{Src0: acc}) != (cycle < 64) {
			t.Fatalf("unexpected register availability at cycle %d", cycle)
		}
		s.Tick()
	}
	if s != (Scoreboard{AccumulatorOffset: 256}) {
		t.Fatal("scoreboard did not drain")
	}
}
