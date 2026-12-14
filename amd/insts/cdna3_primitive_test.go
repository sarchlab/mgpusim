package insts_test

import (
	"encoding/binary"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"testing"
)

func TestCDNA3PrimitiveForms(t *testing.T) {
	d := insts.NewDisassembler()
	d.IsCDNA3 = true
	for _, tc := range []struct {
		lo, hi uint32
		want   string
	}{
		{0x7d540ef9, 0x06029c09, "v_cmp_eq_u16_sdwa s[28:29], v9, v7 src0_sel:BYTE_2 src1_sel:DWORD"},
		{0xdd098000, 0x020c0302, "global_atomic_add v2, v2, v3, s[12:13] sc0"},
		{0xdd088000, 0x007f0400, "global_atomic_add v[0:1], v4, off"},
		{0x7d540ef9, 0x06089c09, ""}, // sign extension
		{0xdd090000, 0x020c0302, ""}, // FLAT segment
	} {
		buf := binary.LittleEndian.AppendUint32(nil, tc.lo)
		i, err := d.Decode(binary.LittleEndian.AppendUint32(buf, tc.hi))
		if tc.want == "" {
			if err == nil {
				t.Errorf("accepted unsupported encoding %#x/%#x", tc.lo, tc.hi)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := insts.NewInstPrinter(nil).Print(i); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}
