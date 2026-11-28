package insts_test

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestDisassembler(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "GCN3 Disassembler")
}

var _ = Describe("GCN3 Disassembler", func() {

	var (
		disassembler *insts.Disassembler
		printer      *insts.InstPrinter
	)

	BeforeEach(func() {
		disassembler = insts.NewDisassembler()
		printer = insts.NewInstPrinter(nil)
	})

	It("should decode BF8C0F70", func() {
		buf := []byte{0x70, 0x0f, 0x8c, 0xbf}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("s_waitcnt vmcnt(0)"))
	})

	It("should decode the scalar source 0 of a gfx9 SDWA instruction", func() {
		// v_and_b32_sdwa v2, s2, v6 with DWORD selects: bit 23 of the SDWA
		// word marks source 0 as a scalar register, bit 31 source 1.
		disassembler.IsCDNA3 = true
		scalarSrc0 := []byte{0xf9, 0x0c, 0x04, 0x26, 0x02, 0x06, 0x86, 0x06}

		inst, err := disassembler.Decode(scalarSrc0)

		Expect(err).To(BeNil())
		Expect(inst.IsSdwa).To(BeTrue())
		Expect(inst.Src0.Register).To(Equal(insts.Regs[insts.S2]))
		Expect(inst.Src1.Register).To(Equal(insts.Regs[insts.V6]))
		Expect(inst.Dst.Register).To(Equal(insts.Regs[insts.V2]))

		// The same with source 1 scalar instead: v_and_b32_sdwa v2, v2, s6.
		scalarSrc1 := []byte{0xf9, 0x0c, 0x04, 0x26, 0x02, 0x06, 0x06, 0x86}

		inst, err = disassembler.Decode(scalarSrc1)

		Expect(err).To(BeNil())
		Expect(inst.Src0.Register).To(Equal(insts.Regs[insts.V2]))
		Expect(inst.Src1.Register).To(Equal(insts.Regs[insts.S6]))
	})

	It("should decode special scalar registers as gfx9 SDWA sources", func() {
		disassembler.IsCDNA3 = true
		// v_and_b32_sdwa v2, exec_lo, v6: scalar source 0 with operand code 126.
		execSrc0 := []byte{0xf9, 0x0c, 0x04, 0x26, 0x7e, 0x06, 0x86, 0x06}

		inst, err := disassembler.Decode(execSrc0)

		Expect(err).To(BeNil())
		Expect(inst.Src0.Register).To(Equal(insts.Regs[insts.EXECLO]))
		Expect(inst.Src1.Register).To(Equal(insts.Regs[insts.V6]))

		// v_and_b32_sdwa v2, v2, vcc_lo: scalar source 1 with operand code 106.
		vccSrc1 := []byte{0xf9, 0xd4, 0x04, 0x26, 0x02, 0x06, 0x06, 0x86}

		inst, err = disassembler.Decode(vccSrc1)

		Expect(err).To(BeNil())
		Expect(inst.Src0.Register).To(Equal(insts.Regs[insts.V2]))
		Expect(inst.Src1.Register).To(Equal(insts.Regs[insts.VCCLO]))
	})

	It("should decode m0 as a gfx9 SDWA source", func() {
		disassembler.IsCDNA3 = true
		// v_and_b32_sdwa v2, m0, v6: scalar source 0 with operand code 124.
		inst, err := disassembler.Decode([]byte{0xf9, 0x0c, 0x04, 0x26, 0x7c, 0x06, 0x86, 0x06})

		Expect(err).To(BeNil())
		Expect(inst.Src0.Register).To(Equal(insts.Regs[insts.M0]))
	})

	DescribeTable("should reject a gfx9 SDWA scalar source that it does not support",
		func(code byte) {
			disassembler.IsCDNA3 = true
			// v_and_b32_sdwa v2, <code>, v6 with the scalar flag of source 0.
			_, err := disassembler.Decode([]byte{0xf9, 0x0c, 0x04, 0x26, code, 0x06, 0x86, 0x06})
			Expect(err).To(MatchError(fmt.Sprintf("unsupported SDWA scalar source %d", code)))

			// v_and_b32_sdwa v2, v2, <code> with the scalar flag of source 1.
			word := uint32(0x260400f9) | uint32(code)<<9
			_, err = disassembler.Decode([]byte{byte(word), byte(word >> 8), byte(word >> 16), byte(word >> 24),
				0x02, 0x06, 0x06, 0x86})
			Expect(err).To(MatchError(fmt.Sprintf("unsupported SDWA scalar source %d", code)))
		},
		Entry("vcc_hi", byte(107)),
		Entry("ttmp0, tba_lo in the operand table", byte(108)),
		Entry("an unassigned code", byte(125)),
		Entry("exec_hi", byte(127)),
		Entry("the inline integer constant 1", byte(129)),
		Entry("the inline float constant 1/(2*pi)", byte(248)),
		Entry("a 32-bit literal", byte(255)),
	)

	It("should report an unsupported instruction with its size", func() {
		disassembler.IsCDNA3 = true
		// v_and_b32_sdwa v2, 1, v6: scalar-flagged constant source 0.
		_, err := disassembler.Decode([]byte{0xf9, 0x0c, 0x04, 0x26, 0x81, 0x06, 0x86, 0x06})

		var unsupported *insts.UnsupportedInstError
		Expect(errors.As(err, &unsupported)).To(BeTrue())
		Expect(unsupported.ByteSize).To(Equal(8))

		// With only its first word the instruction is incomplete, which is
		// not the same error.
		_, err = disassembler.Decode([]byte{0xf9, 0x0c, 0x04, 0x26})

		Expect(err).To(HaveOccurred())
		Expect(errors.As(err, &unsupported)).To(BeFalse())
	})

	It("should stay aligned after an unsupported instruction when disassembling", func() {
		disassembler.IsCDNA3 = true
		hsaco, err := os.ReadFile("../benchmarks/microbench/fp16throughput/kernels_gfx942.hsaco")
		Expect(err).To(BeNil())
		disassemble := func(image []byte) []string {
			file, err := elf.NewFile(bytes.NewReader(image))
			Expect(err).To(BeNil())
			var out bytes.Buffer
			disassembler.Disassemble(file, "kernels.hsaco", &out)
			return strings.Split(out.String(), "\n")
		}
		original := disassemble(hsaco)

		// Overwrite the 8-byte v_fma_f32 at offset 0x18 of .text with
		// v_and_b32_sdwa v2, 1, v6, which the decoder does not support.
		file, err := elf.NewFile(bytes.NewReader(hsaco))
		Expect(err).To(BeNil())
		at := file.Section(".text").Offset + 0x18
		Expect(hsaco[at : at+8]).To(Equal([]byte{0x04, 0x00, 0xcb, 0xd1, 0x02, 0x09, 0xc8, 0x03}))
		patched := bytes.Clone(hsaco)
		copy(patched[at:], []byte{0xf9, 0x0c, 0x04, 0x26, 0x81, 0x06, 0x86, 0x06})
		got := disassemble(patched)

		// Only that instruction's line differs: every later instruction
		// still decodes at its own address.
		Expect(got).To(HaveLen(len(original)))
		differing := 0
		for i := range got {
			if got[i] != original[i] {
				differing++
				Expect(original[i]).To(ContainSubstring("000000000018: D1CB0004 03C80902"))
				Expect(got[i]).To(ContainSubstring("<unsupported SDWA scalar source 129>"))
				Expect(got[i]).To(ContainSubstring("000000000018: 26040CF9 06860681"))
			}
		}
		Expect(differing).To(Equal(1))
	})

	It("should decode BE801D04 without a destination", func() {
		// s_setpc_b64 as it closes a long loop in code_fetch_latency.
		buf := []byte{0x04, 0x1d, 0x80, 0xbe}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(inst.Dst).To(BeNil())
		Expect(inst.Src0.Register).To(Equal(insts.Regs[insts.S4]))
		Expect(inst.Src0.RegCount).To(Equal(2))
		Expect(inst.AssignsPC()).To(BeTrue())
		Expect(printer.Print(inst)).To(Equal("s_setpc_b64 s[4:5]"))
	})

	It("should decode BE841C00 with a destination", func() {
		// s_getpc_b64, the instruction before it in that sequence.
		buf := []byte{0x00, 0x1c, 0x84, 0xbe}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(inst.Dst.Register).To(Equal(insts.Regs[insts.S4]))
		Expect(inst.Dst.RegCount).To(Equal(2))
		Expect(inst.AssignsPC()).To(BeFalse())
	})

	It("should decode BF8C0171", func() {
		buf := []byte{0x71, 0x01, 0x8c, 0xbf}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("s_waitcnt vmcnt(1) lgkmcnt(1)"))
	})

	It("should decode D81A0004 00000210", func() {
		buf := []byte{0x04, 0x00, 0x1A, 0xd8, 0x10, 0x02, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("ds_write_b32 v16, v2 offset:4"))
	})

	It("should decode D86C0008 01000010", func() {
		buf := []byte{0x08, 0x00, 0x6c, 0xd8, 0x10, 0x00, 0x00, 0x01}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("ds_read_b32 v1, v16 offset:8"))
	})

	It("should decode D2850001 00000503", func() {
		buf := []byte{0x01, 0x00, 0x85, 0xd2, 0x03, 0x05, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_mul_lo_u32 v1, v3, s2"))
	})

	It("should decode D2860004 00000503", func() {
		buf := []byte{0x04, 0x00, 0x86, 0xd2, 0x03, 0x05, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_mul_hi_u32 v4, v3, s2"))
	})

	It("should decode 041C0D0E", func() {
		buf := []byte{0x0e, 0x0d, 0x1c, 0x04}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_sub_f32_e32 v14, v14, v6"))
	})

	It("should decode 7E224911", func() {
		buf := []byte{0x11, 0x49, 0x22, 0x7e}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_rsq_f32_e32 v17, v17"))
	})

	It("should decode 7E540900", func() {
		buf := []byte{0x00, 0x09, 0x54, 0x7e}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_cvt_f64_i32_e32 v[42:43], v0"))
	})

	It("should decode 7E221F0F", func() {
		buf := []byte{0x0f, 0x1f, 0x22, 0x7e}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_cvt_f32_f64_e32 v17, v[15:16]"))
	})

	It("should decode D281000F 0000012A", func() {
		buf := []byte{0x0f, 0x00, 0x81, 0xd2, 0x2a, 0x01, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_mul_f64 v[15:16], v[42:43], s[0:1]"))
	})

	It("should decode D04E0100 00000111", func() {
		buf := []byte{0x00, 0x01, 0x4e, 0xd0, 0x11, 0x01, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_cmp_nlt_f32_e64 s[0:1], |v17|, s0"))
	})

	It("should decode 309E9F16 BE2AAA9D", func() {
		buf := []byte{0x16, 0x9f, 0x9e, 0x30, 0x9d, 0xaa, 0x2a, 0xbe}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_madak_f32 v79, v22, v79, 0xbe2aaa9d"))
	})

	It("should decode D81C4200 002E1411", func() {
		buf := []byte{0x00, 0x42, 0x1c, 0xd8, 0x11, 0x14, 0x2e, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("ds_write2_b32 v17, v20, v46 offset1:66"))
	})

	It("should decode D81E4200 002E1411", func() {
		buf := []byte{0x00, 0x42, 0x1e, 0xd8, 0x11, 0x14, 0x2e, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("ds_write2st64_b32 v17, v20, v46 offset1:66"))
		// Regression: opcode 15 previously had SRC0Width/SRC1Width 0 in the decode
		// table, so both data operands were left nil and the LDS execution handler
		// (runDSWRITE2ST64B32) nil-paniced when a kernel used this instruction.
		Expect(inst.Data).NotTo(BeNil())
		Expect(inst.Data1).NotTo(BeNil())
	})

	It("should decode D81A03C0 0000211F", func() {
		buf := []byte{0xC0, 0x03, 0x1a, 0xd8, 0x1F, 0x21, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("ds_write_b32 v31, v33 offset:960"))
	})

	It("should decode D11B0006 0002060D", func() {
		buf := []byte{0x06, 0x00, 0x1b, 0xd1, 0x0d, 0x06, 0x02, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_subrev_u32_e64 v6, s[0:1], s13, v3"))
	})

	It("should decode D11A0222 00020081", func() {
		buf := []byte{0x22, 0x02, 0x1a, 0xd1, 0x81, 0x00, 0x02, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_sub_u32_e64 v34, s[2:3], 1, v0"))
	})

	It("should decode D1CC0002 041A0504", func() {
		buf := []byte{0x02, 0x00, 0xcc, 0xd1, 0x04, 0x05, 0x1a, 0x04}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_fma_f64 v[2:3], v[4:5], v[2:3], v[6:7]"))
	})

	It("should decode 7E0C2106", func() {
		buf := []byte{0x06, 0x21, 0x0c, 0x7e}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_cvt_f64_f32_e32 v[6:7], v6"))
	})

	It("should decode D2800004 00000104", func() {
		buf := []byte{0x04, 0x00, 0x80, 0xd2, 0x04, 0x01, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_add_f64 v[4:5], v[4:5], s[0:1]"))
	})

	It("should decode D1E10008 03CE0904", func() {
		buf := []byte{0x08, 0x00, 0xe1, 0xd1, 0x04, 0x09, 0xce, 0x03}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_div_scale_f64 v[8:9], s[0:1], v[4:5], v[4:5], -1.0"))
	})

	It("should devoce 7E144B08", func() {
		buf := []byte{0x08, 0x4b, 0x14, 0x7e}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_rcp_f64_e32 v[10:11], v[8:9]"))
	})

	It("should decode D1E30008 043A1508", func() {
		buf := []byte{0x08, 0x00, 0xe3, 0xd1, 0x08, 0x15, 0x3a, 0x04}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_div_fmas_f64 v[8:9], v[8:9], v[10:11], v[14:15]"))
	})

	It("should decode D1DF0002 03CE0D08", func() {
		buf := []byte{0x02, 0x00, 0xdf, 0xd1, 0x08, 0x0d, 0xce, 0x03}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("v_div_fixup_f64 v[2:3], v[8:9], v[6:7], -1.0"))
	})

	It("should decode D9BE0000 00000D09", func() {
		buf := []byte{0x00, 0x00, 0xbe, 0xd9, 0x09, 0x0d, 0x00, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("ds_write_b128 v9, v[13:16]"))
	})

	It("should decode D9FE0080 11000001", func() {
		buf := []byte{0x80, 0x00, 0xfe, 0xd9, 0x01, 0x00, 0x00, 0x11}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).
			To(Equal("ds_read_b128 v[17:20], v1 offset:128"))
	})
})

var _ = Describe("CDNA3 Disassembler", func() {
	var (
		disassembler *insts.Disassembler
		printer      *insts.InstPrinter
	)

	BeforeEach(func() {
		disassembler = insts.NewDisassembler()
		printer = insts.NewInstPrinter(nil)
	})

	It("should decode 68020203 as v_add_u32_e32", func() {
		// v_add_u32_e32 v1, s3, v1
		buf := []byte{0x03, 0x02, 0x02, 0x68}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_add_u32_e32 v1, s3, v1"))
	})

	It("should decode D1FF0000 04060002 as v_add3_u32", func() {
		// v_add3_u32 v0, s2, v0, v1
		buf := []byte{0x00, 0x00, 0xFF, 0xD1, 0x02, 0x00, 0x06, 0x04}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_add3_u32 v0, s2, v0, v1"))
	})

	It("should decode D2080002 04010002 as v_lshl_add_u64", func() {
		// v_lshl_add_u64 v[2:3], s[2:3], 0, v[0:1]
		buf := []byte{0x02, 0x00, 0x08, 0xD2, 0x02, 0x00, 0x01, 0x04}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("v_lshl_add_u64 v[2:3], s[2:3], 0, v[0:1]"))
	})

	It("should decode DC508000 067F0004 as global_load_dword", func() {
		disassembler.IsCDNA3 = true
		// global_load_dword v6, v[4:5], off
		buf := []byte{0x00, 0x80, 0x50, 0xDC, 0x04, 0x00, 0x7F, 0x06}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("global_load_dword v6, v[4:5], off"))
	})

	It("should decode DC708000 007F0200 as global_store_dword", func() {
		disassembler.IsCDNA3 = true
		// global_store_dword v[0:1], v2, off
		buf := []byte{0x00, 0x80, 0x70, 0xDC, 0x00, 0x02, 0x7F, 0x00}

		inst, err := disassembler.Decode(buf)

		Expect(err).To(BeNil())
		Expect(printer.Print(inst)).To(Equal("global_store_dword v[0:1], v2, off"))
	})
})

func TestCDNA3OverridesLegacyVOPEncodings(t *testing.T) {
	d := insts.NewDisassembler()
	cases := []struct {
		bytes     []byte
		cdna3Name string
		gcnName   string
	}{
		{[]byte{0x08, 0x21, 0x00, 0x08}, "v_fmac_f64_e32", "v_mul_legacy_f32"},
		{[]byte{0x12, 0x71, 0x00, 0x7e}, "v_mov_b64_e32", "v_movrelsd_b32"},
	}
	for _, tc := range cases {
		d.IsCDNA3 = false
		legacy, err := d.Decode(tc.bytes)
		if err != nil {
			t.Fatal(err)
		}
		if legacy.InstName != tc.gcnName || legacy.Dst.RegCount > 1 {
			t.Fatalf("unexpected legacy decode: %s %s", legacy.InstName, legacy.Dst)
		}

		d.IsCDNA3 = true
		native, err := d.Decode(tc.bytes)
		if err != nil {
			t.Fatal(err)
		}
		if native.InstName != tc.cdna3Name || native.Dst.RegCount != 2 || native.Src0.RegCount != 2 {
			t.Fatalf("unexpected CDNA3 decode: %s %s %s", native.InstName, native.Dst, native.Src0)
		}
		if native.FormatType == insts.VOP2 && (native.Src1.RegCount != 2 || native.Src2 != native.Dst) {
			t.Fatalf("invalid FMAC source operands: %s %s", native.Src1, native.Src2)
		}
	}
}
