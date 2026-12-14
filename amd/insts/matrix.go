package insts

import "fmt"

// decodeMatrix accepts unmodified VGPR inputs, VGPR or AGPR accumulation and
// explicit moves across the two register namespaces.
func decodeMatrix(inst *Inst, lo, hi uint32) error {
	dst := int(lo & 255)
	inst.Dst = NewVRegOperand(dst, dst, 1)
	var err error
	inst.Src0, err = getOperand(uint16(hi & 511))
	if err != nil {
		return err
	}
	switch inst.Opcode {
	case 965, 972, 973, 992, 993, 1011:
		if lo&0x7f00 != 0 || hi&0xfc020100 != 0x04020100 {
			return fmt.Errorf("unsupported MFMA operands or modifiers %#x/%#x", lo, hi)
		}
		inputs, outputs := inst.SRC0Width/32, inst.DSTWidth/32
		inst.Dst.Accumulator = lo&0x8000 != 0
		inst.Dst.RegCount = outputs
		inst.Src0.RegCount = inputs
		b, c := int(hi>>9&255), int(hi>>18&255)
		if max(inst.Src0.Register.RegIndex(), b)+inputs > 256 || max(c, dst)+outputs > 256 {
			return fmt.Errorf("MFMA operand extends past register 255")
		}
		inst.Src1 = NewVRegOperand(b, b, inputs)
		inst.Src2 = NewVRegOperand(c, c, outputs)
		inst.Src2.Accumulator = inst.Dst.Accumulator
	case 984, 985:
		constant := inst.Src0.OperandType == IntOperand || inst.Src0.OperandType == FloatOperand
		if lo&0xff00 != 0x4000 || hi&^uint32(511) != 0x18000000 || hi&511 < 256 && !(inst.Opcode == 985 && constant) {
			return fmt.Errorf("unsupported ACCVGPR move %#x/%#x", lo, hi)
		}
		inst.Src0.RegCount = 1
		inst.Src0.Accumulator = inst.Opcode == 984
		inst.Dst.Accumulator = inst.Opcode == 985
	}
	return nil
}
