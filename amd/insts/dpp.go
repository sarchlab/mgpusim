package insts

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// decodeRowDPP accepts wave64 DPP operations without operand modifiers.
func decodeRowDPP(inst *Inst, lo uint32, buf []byte) error {
	if len(buf) < 8 {
		return fmt.Errorf("incomplete DPP instruction")
	}
	hi := binary.LittleEndian.Uint32(buf[4:])
	ctrl := uint16(hi >> 8 & 511)
	mov := inst.FormatType == VOP1 && inst.Opcode == 1
	binaryOp := inst.FormatType == VOP2 &&
		(inst.Opcode == 1 || inst.Opcode == 11 || inst.Opcode == 12 || inst.Opcode == 20 || inst.Opcode == 52)
	shift := ctrl >= 0x101 && ctrl <= 0x12f && ctrl&15 != 0
	mirrorOrBroadcast := ctrl >= 0x140 && ctrl <= 0x143
	valid := ctrl < 0x100 || shift || mirrorOrBroadcast || ctrl&0x1f0 == 0x150
	inst.DPPRowMask = uint8(hi >> 28)
	inst.DPPBankMask = uint8(hi >> 24 & 15)
	if (!mov && !binaryOp) || hi&0x00f60000 != 0 || !valid || inst.DPPBankMask == 0 {
		return fmt.Errorf("unsupported DPP opcode or control %#x/%#x", lo, hi)
	}
	inst.DPPControl = ctrl
	inst.DPPBound = hi&(1<<19) != 0
	inst.ByteSize = 8
	dst, a, b := int(lo>>17&255), int(hi&255), int(lo>>9&255)
	inst.Dst = NewVRegOperand(dst, dst, 1)
	inst.Src0 = NewVRegOperand(a, a, 1)
	if binaryOp {
		inst.Src1 = NewVRegOperand(b, b, 1)
	}
	return nil
}

func rowDPPString(i *Inst) string {
	s := fmt.Sprintf("%s_dpp %s, %s", strings.TrimSuffix(i.InstName, "_e32"), i.Dst, i.Src0)
	if i.Src1 != nil {
		s += ", " + i.Src1.String()
	}
	ctrl := i.DPPControl
	switch {
	case ctrl < 256:
		s += fmt.Sprintf(" quad_perm:[%d,%d,%d,%d]", ctrl&3, ctrl>>2&3, ctrl>>4&3, ctrl>>6)
	case ctrl >= 0x140 && ctrl <= 0x143:
		s += []string{" row_mirror", " row_half_mirror", " row_bcast:15", " row_bcast:31"}[ctrl-0x140]
	default:
		op := map[uint16]string{0x10: "shl", 0x11: "shr", 0x12: "ror", 0x15: "newbcast"}[i.DPPControl>>4]
		s += fmt.Sprintf(" row_%s:%d", op, ctrl&15)
	}
	s += fmt.Sprintf(" row_mask:0x%x bank_mask:0x%x", i.DPPRowMask, i.DPPBankMask)
	if i.DPPBound {
		s += " bound_ctrl:1"
	}
	return s
}
