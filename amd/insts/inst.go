package insts

// ExeUnit defines which execution unit should execute the instruction
type ExeUnit int

// Defines all possible execution units
const (
	ExeUnitVALU ExeUnit = iota
	ExeUnitScalar
	ExeUnitVMem
	ExeUnitBranch
	ExeUnitLDS
	ExeUnitGDS
	ExeUnitSpecial
)

// A InstType represents an instruction type. For example s_barrier instruction
// is a instruction type
type InstType struct {
	InstName  string
	Opcode    Opcode
	Format    *Format
	ID        int
	ExeUnit   ExeUnit
	DSTWidth  int
	SRC0Width int
	SRC1Width int
	SRC2Width int
	SDSTWidth int
}

// An Inst is a GCN3 instruction
type Inst struct {
	*Format
	*InstType
	ByteSize int
	PC       uint64

	Src0 *Operand
	Src1 *Operand
	Src2 *Operand
	Dst  *Operand
	SDst *Operand // For VOP3b

	Addr   *Operand
	Data   *Operand
	Data1  *Operand
	Base   *Operand
	Offset *Operand
	SImm16 *Operand
	SAddr  *Operand // FLAT scalar address (0x7F = OFF for global addressing)
	// Segment is the CDNA3 FLAT encoding's SEG field: 0=FLAT, 1=SCRATCH,
	// 2=GLOBAL. GCN3 leaves it zero.
	Segment uint32

	Abs                 int
	Omod                int
	TruthTable          uint8 // V_BITOP3 ternary logic function
	Neg                 int
	OpSel               int // VOP3P: bits 11-14 for packed instructions
	OpSelHi             int // VOP3P: bits 59-60 for packed instructions
	Offset0             uint32
	Offset1             uint32
	SC1                 bool // gfx942 FLAT scope high bit
	BufferLDS           bool // gfx942 BUFFER_LOAD_DWORD writes LDS at M0 + 4*lane
	BufferOffen         bool // MUBUF vector byte offset instead of index
	NonTemporal         bool // gfx942 vector-memory NT policy hint
	SystemLevelCoherent bool
	GlobalLevelCoherent bool
	TextureFailEnable   bool
	Imm                 bool
	Clamp               bool
	GDS                 bool
	VMCNT               int
	LKGMCNT             int
	cdna3Wait           bool

	DPPControl  uint16
	DPPRowMask  uint8
	DPPBankMask uint8 // nonzero for supported DPP operations
	DPPBound    bool

	// Fields for SDWA extensions
	IsSdwa    bool
	DstSel    SDWASelect
	DstUnused SDWAUnused
	Src0Sel   SDWASelect
	Src0Sext  bool
	Src0Neg   bool
	Src0Abs   bool
	Src1Sel   SDWASelect
	Src1Sext  bool
	Src1Neg   bool
	Src1Abs   bool
	Src2Neg   bool
	Src2Abs   bool
}

// AssignsPC reports whether the instruction continues at an absolute address
// taken from a register, as S_SETPC_B64 does, instead of at an offset from the
// next instruction.
func (i *Inst) AssignsPC() bool {
	return i.FormatType == SOP1 && (i.Opcode == 29 || i.Opcode == 30)
}

// IsGlobalAtomic reports a supported CDNA3 GLOBAL read-modify-write operation.
func (i *Inst) IsGlobalAtomic() bool {
	return i.FormatType == FLAT && i.Segment == 2 &&
		(i.Opcode == 65 || i.Opcode == 66 || i.Opcode == 69 || i.Opcode == 77)
}

// RequireSupportedAtomicScope rejects GLOBAL atomics that require ordering
// beyond a single physical GPU. SC1 loads and stores retain their usual paths.
func (i *Inst) RequireSupportedAtomicScope(multiMemberUnifiedGPU bool) {
	if !i.IsGlobalAtomic() {
		return
	}
	if i.SC1 {
		panic("unsupported system-scope GLOBAL atomic (SC1)")
	}
	if multiMemberUnifiedGPU {
		panic("unsupported system-scope GLOBAL atomic on a multi-member Unified GPU")
	}
}

// NewInst creates a zero-filled instruction
func NewInst() *Inst {
	i := new(Inst)
	i.Format = new(Format)
	i.InstType = new(InstType)
	return i
}
