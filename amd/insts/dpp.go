package insts

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// decodeRowDPP accepts unmodified wave64 rows, with all rows and banks enabled.
func decodeRowDPP(inst *Inst, lo uint32, buf []byte) error {
	if len(buf) < 8 {
		return fmt.Errorf("incomplete DPP instruction")
	}
	hi := binary.LittleEndian.Uint32(buf[4:])
	ctrl := uint16(hi >> 8 & 511)
	mov := inst.FormatType == VOP1 && inst.Opcode == 1
	or := inst.FormatType == VOP2 && inst.Opcode == 20
	shift := ctrl >= 0x101 && ctrl <= 0x12f && ctrl&15 != 0
	if (!mov && !or) || hi&0xfff60000 != 0xff000000 || (!shift && ctrl&0x1f0 != 0x150) {
		return fmt.Errorf("unsupported DPP opcode or control %#x/%#x", lo, hi)
	}
	inst.DPPControl = ctrl
	inst.DPPBound = hi&(1<<19) != 0
	inst.ByteSize = 8
	dst, a, b := int(lo>>17&255), int(hi&255), int(lo>>9&255)
	inst.Dst = NewVRegOperand(dst, dst, 1)
	inst.Src0 = NewVRegOperand(a, a, 1)
	if or {
		inst.Src1 = NewVRegOperand(b, b, 1)
	}
	return nil
}

func rowDPPString(i *Inst) string {
	s := fmt.Sprintf("%s_dpp %s, %s", strings.TrimSuffix(i.InstName, "_e32"), i.Dst, i.Src0)
	if i.Src1 != nil {
		s += ", " + i.Src1.String()
	}
	op := map[uint16]string{0x10: "shl", 0x11: "shr", 0x12: "ror", 0x15: "newbcast"}[i.DPPControl>>4]
	s += fmt.Sprintf(" row_%s:%d row_mask:0xf bank_mask:0xf", op, i.DPPControl&15)
	if i.DPPBound {
		s += " bound_ctrl:1"
	}
	return s
}
