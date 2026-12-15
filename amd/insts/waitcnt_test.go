package insts_test

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestCDNA3WaitCounters(t *testing.T) {
	d := insts.NewDisassembler()
	printer := insts.NewInstPrinter(nil)
	for _, tc := range []struct {
		cdna3    bool
		encoding uint32
		vm, lgkm int
		text     string
	}{
		{true, 0xbf8c0f70, 0, 15, "s_waitcnt vmcnt(0)"},
		{true, 0xbf8c0f7f, 15, 15, "s_waitcnt vmcnt(15)"},
		{true, 0xbf8c4f70, 16, 15, "s_waitcnt vmcnt(16)"},
		{true, 0xbf8c8f70, 32, 15, "s_waitcnt vmcnt(32)"},
		{true, 0xbf8c8f71, 33, 15, "s_waitcnt vmcnt(33)"},
		{true, 0xbf8cc374, 52, 3, "s_waitcnt vmcnt(52) lgkmcnt(3)"},
		{true, 0xbf8cc07f, 63, 0, "s_waitcnt lgkmcnt(0)"},
		{false, 0xbf8c007f, 15, 0, "s_waitcnt lgkmcnt(0)"},
	} {
		d.IsCDNA3 = tc.cdna3
		inst, err := d.Decode(binary.LittleEndian.AppendUint32(nil, tc.encoding))
		if err != nil {
			t.Fatal(err)
		}
		if got := printer.Print(inst); inst.VMCNT != tc.vm || inst.LKGMCNT != tc.lgkm || got != tc.text {
			t.Errorf("%#08x CDNA3=%t: got vm=%d lgkm=%d %q, want vm=%d lgkm=%d %q",
				tc.encoding, tc.cdna3, inst.VMCNT, inst.LKGMCNT, got, tc.vm, tc.lgkm, tc.text)
		}
	}
}
