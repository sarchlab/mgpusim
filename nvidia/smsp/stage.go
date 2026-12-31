package smsp

import (
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

// ========================================
// Stage + Unit Metadata for H100 Simulation
// ========================================

// Stage names used in all instruction pipelines
//   "Decode", "Issue", "Execute", "MemoryPipeRead", "MemoryPipeWrite", "BranchResolve", "Writeback"

// Execution unit types used for resource conflict checking
type ExecUnitKind int

const (
	UnitNone ExecUnitKind = iota
	UnitInt
	UnitFP32
	UnitFP64
	UnitTensor
	UnitLdSt
	UnitSpecial
	UnitShuffle
)

// String returns a human-readable name for ExecUnitKind.
func (u ExecUnitKind) String() string {
	switch u {
	case UnitNone:
		return "UnitNone"
	case UnitInt:
		return "UnitInt"
	case UnitFP32:
		return "UnitFP32"
	case UnitFP64:
		return "UnitFP64"
	case UnitTensor:
		return "UnitTensor"
	case UnitLdSt:
		return "UnitLdSt"
	case UnitSpecial:
		return "UnitSpecial"
	case UnitShuffle:
		return "UnitShuffle"
	default:
		return fmt.Sprintf("ExecUnitKind(%d)", int(u))
	}
}

// =====================
// Stage & Pipeline Types
// =====================

type StageDef struct {
	Name   string
	Cycles int
	Unit   ExecUnitKind
}

type InstructionPipelineTemplate struct {
	Opcode string
	Stages []StageDef
}

// ======================
// Helper Stage Builders
// ======================

func s(name string, cycles int, unit ExecUnitKind) StageDef {
	return StageDef{Name: name, Cycles: cycles, Unit: unit}
}

func stDecode() StageDef { return s("Decode", 0, UnitNone) }
func stIssue() StageDef  { return s("Issue", 1, UnitNone) }
func stWB() StageDef     { return s("Writeback", 0, UnitNone) }

// =======================
// Default Fallback Entry
// =======================
func defaultStages(op string) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{
		Opcode: op,
		Stages: []StageDef{
			stDecode(),
			stIssue(),
			s("Execute", 1, UnitNone),
			stWB(),
		},
	}
}

// SimilarityThreshold is the minimum normalized similarity (0..1) required
// to consider an unseen opcode "similar" enough to an existing entry.
// Editable at runtime/tests.
var SimilarityThreshold = 0.60

var (
	warnedOpcodesMu sync.Mutex
	warnedOpcodes   = map[string]bool{}
)

// warnOncef prints a warning about an opcode the first time it is seen.
func warnOncef(opcode, format string, args ...any) {
	warnedOpcodesMu.Lock()
	defer warnedOpcodesMu.Unlock()

	if warnedOpcodes[opcode] {
		return
	}

	warnedOpcodes[opcode] = true

	log.Printf(format, args...)
}

// resolvedTemplates caches the result of the similarity search for opcodes
// that are not in PipelineTable.
var resolvedTemplates sync.Map

// getPipelineStages returns a pipeline template for opcode. If there is no
// exact match in PipelineTable, it searches for the most similar existing
// opcode and returns that template if similarity >= SimilarityThreshold.
// Otherwise it falls back to defaultStages(opcode).
func getPipelineStages(opcode string) InstructionPipelineTemplate {
	uc := strings.ToUpper(opcode)
	if pipeline, exists := PipelineTable[uc]; exists {
		return pipeline
	}

	if tpl, found := resolvedTemplates.Load(opcode); found {
		return tpl.(InstructionPipelineTemplate)
	}

	tpl, found := familyPipelineStages(uc)
	if !found {
		tpl = findSimilarPipelineStages(opcode, uc)
	}
	resolvedTemplates.Store(opcode, tpl)

	return tpl
}

// PipelineMatch says how an opcode resolves to a pipeline template: "exact"
// (in PipelineTable), "family" (the template of its instruction family),
// "similar" (borrows the template of the most similar table entry) or
// "default" (the 1-cycle default pipeline). Template is the table entry used
// ("exact", "similar") or the opcode itself ("family"); it is empty for
// "default". It does not log.
func PipelineMatch(opcode string) (kind, template string) {
	uc := strings.ToUpper(opcode)
	if _, exists := PipelineTable[uc]; exists {
		return "exact", uc
	}

	if _, found := familyPipelineStages(uc); found {
		return "family", uc
	}

	key, sim := mostSimilarPipelineKey(uc)
	if sim >= SimilarityThreshold {
		return "similar", key
	}

	return "default", ""
}

// mostSimilarPipelineKey returns the PipelineTable key most similar to uc.
// Keys are visited in sorted order so that ties are broken deterministically.
func mostSimilarPipelineKey(uc string) (string, float64) {
	bestSim := 0.0

	var bestKey string

	for _, k := range slices.Sorted(maps.Keys(PipelineTable)) {
		sim := normalizedSimilarity(uc, strings.ToUpper(k))
		if sim > bestSim {
			bestSim = sim
			bestKey = k
		}
	}

	return bestKey, bestSim
}

func findSimilarPipelineStages(
	opcode, uc string,
) InstructionPipelineTemplate {
	// Find best match by normalized Levenshtein similarity.
	bestKey, bestSim := mostSimilarPipelineKey(uc)

	if bestSim >= SimilarityThreshold {
		warnOncef(opcode,
			"opcode %s is not in the pipeline table, using %s (similarity %.2f)",
			opcode, bestKey, bestSim)

		return PipelineTable[bestKey]
	}

	warnOncef(opcode,
		"opcode %s is not in the pipeline table, using the default pipeline",
		opcode)

	return defaultStages(opcode)
}

// =======================
// Pipeline Table (H100 PCIe model)
// =======================

func alu(op string, unit ExecUnitKind, cycles int) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{Opcode: op, Stages: []StageDef{
		stDecode(), s("Issue", 1, unit), s("Execute", cycles, unit), stWB(),
	}}
}

func issueOnly(op string, unit ExecUnitKind, cycles int) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{Opcode: op, Stages: []StageDef{
		stDecode(), s("Issue", cycles, unit), stWB(),
	}}
}

// accessesMemory reports whether the instruction reads or writes global,
// shared or local memory. Without active threads (the trace mask includes the
// predicate, so a predicated-off load has mask 0) such an instruction only
// takes its issue slot: it sends no request and books no shared-memory bank.
func (t InstructionPipelineTemplate) accessesMemory() bool {
	return slices.ContainsFunc(t.Stages, func(st StageDef) bool {
		return isMemoryPipeStage(st.Name) || st.Name == sharedMemStageName || st.Name == localMemStageName
	})
}

// Memory stages take two steps: sending the request and receiving the
// response.
func memRead(op string) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{Opcode: op, Stages: []StageDef{
		stDecode(), s("MemoryPipeRead", 2, UnitLdSt), stWB(),
	}}
}

func memWrite(op string) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{Opcode: op, Stages: []StageDef{
		stDecode(), s("MemoryPipeWrite", 2, UnitLdSt), stWB(),
	}}
}

// Shared memory is SM-local: an access does not go to the L1/L2 caches.
// The SM's banks (SharedMemBanks, shared by its SMSPs) serve one access at a
// time for max(wavefronts, SharedMemMinOccupancy) cycles, wavefronts being
// its bank-conflict degree. An access completes SharedMemLatency cycles after
// it starts, plus SharedMemReplayCycles per extra wavefront. A warp's shared
// load waits until its earlier shared stores have completed.
//
// Calibrated on H100 PCIe with tier1 shared_mem_bandwidth (a dependent
// load / add / multiply / store loop over a 48 KB array, 1000+ iterations):
// conflict-free, 1-8 warps, 97.7-98.6 cycles per iteration (latency chain);
// 32 warps 143.7 (bank occupancy, 2.25 cycles per access); 32-way conflicts,
// 1 warp 187.2 (1.45 cycles per extra wavefront), 8-32 warps 509.6-2039
// (one wavefront per cycle per SM).
const (
	SharedMemLatency      = 44
	SharedMemReplayCycles = 1.45
	SharedMemMinOccupancy = 2.25
	sharedMemStageName    = "SharedMemory"
)

func smem(op string) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{Opcode: op, Stages: []StageDef{
		stDecode(), s("Issue", 1, UnitLdSt),
		s(sharedMemStageName, SharedMemLatency-1, UnitNone), stWB(),
	}}
}

// Local memory (register spills, LDL/STL) is private to each thread and in
// practice stays in the L1 cache: it is modeled as an L1 hit of
// LocalMemLatency cycles that does not reach L2. (The trace gives every
// thread the same local address, so sending spills to L2 piled every SM's
// spills onto one cache line.)
const (
	LocalMemLatency   = 33
	localMemStageName = "LocalMemory"
)

func localMem(op string) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{Opcode: op, Stages: []StageDef{
		stDecode(), s("Issue", 1, UnitLdSt),
		s(localMemStageName, LocalMemLatency-1, UnitNone), stWB(),
	}}
}

// IsSharedStoreOpcode reports whether a shared-memory access writes (STS,
// shared atomics); IsSharedLoadOpcode whether it reads (LDS, LDSM, shared
// atomics).
func IsSharedStoreOpcode(op string) bool {
	return strings.HasPrefix(op, "STS") || strings.HasPrefix(op, "ATOMS")
}

// IsSharedLoadOpcode reports whether a shared-memory access reads.
func IsSharedLoadOpcode(op string) bool {
	return strings.HasPrefix(op, "LDS") || strings.HasPrefix(op, "ATOMS")
}

// IsBarrierOpcode reports whether an opcode waits for all the warps of its
// thread block (__syncthreads).
func IsBarrierOpcode(op string) bool {
	return strings.HasPrefix(op, "BAR.SYNC") || strings.HasPrefix(op, "BAR.RED")
}

// aluFamilies lists the arithmetic, conversion and other register-only
// instruction families with their execution unit and latency. The first entry
// with a matching mnemonic applies.
var aluFamilies = []struct {
	unit     ExecUnitKind
	cycles   int
	prefixes []string
}{
	{UnitSpecial, 1, []string{"REDG", "ATOMG", "RED.", "ATOM."}}, // atomics: not modeled yet
	{UnitSpecial, 7, []string{"BAR.SYNC", "BAR.RED"}},            // see IsBarrierOpcode
	{UnitFP32, 3, []string{"HFMA2", "HADD2", "HMUL2", "HMNMX2"}},
	{UnitFP32, 1, []string{"FSETP", "FMNMX", "FSEL", "FCHK"}},
	{UnitFP32, 3, []string{"FADD", "FFMA", "FMUL"}},
	{UnitFP64, 1, []string{"DSETP"}},
	{UnitFP64, 7, []string{"DADD", "DFMA", "DMUL"}},
	{UnitSpecial, 1, []string{"ISETP", "UISETP", "PLOP3", "P2R", "R2P", "VOTE", "LDC", "ULDC",
		"S2R", "S2UR", "CS2R", "SHF", "USHF"}},
	{UnitSpecial, 2, []string{"POPC", "FLO", "UFLO", "BREV"}},
	{UnitSpecial, 4, []string{"F2I", "I2F", "F2F", "I2FP", "F2FP"}},
	{UnitSpecial, 11, []string{"MUFU"}},
	{UnitInt, 1, []string{"IADD3", "UIADD3", "VIADD", "IABS", "LOP3", "ULOP3", "VIMNMX", "PRMT", "UPRMT"}},
	{UnitInt, 2, []string{"IMAD", "UIMAD", "LEA", "ULEA", "VIADDMNMX"}},
	{UnitSpecial, 1, []string{"BSSY"}},
	{UnitSpecial, 7, []string{"BSYNC"}},
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

// familyPipelineStages gives an opcode that is not in PipelineTable the
// template of its instruction family, chosen by its leading mnemonic. This
// keeps variants such as STL, HFMA2 or FSETP.GT.AND in the right execution
// unit, which a spelling-similarity match does not (STL used to match SEL,
// HFMA2 used to match DFMA).
func familyPipelineStages(uc string) (InstructionPipelineTemplate, bool) {
	switch {
	case hasAnyPrefix(uc, "SHFL"):
		return alu(uc, UnitShuffle, ShuffleLatency), true
	case trace.IsSharedMemOpcode(uc):
		return smem(uc), true
	case hasAnyPrefix(uc, "LDL", "STL"):
		return localMem(uc), true
	case hasAnyPrefix(uc, "LDG"):
		return memRead(uc), true
	case hasAnyPrefix(uc, "STG"):
		return memWrite(uc), true
	case hasAnyPrefix(uc, "BRA", "BREAK", "CALL", "RET", "BRX", "JMP"):
		return branch(uc, 2), true
	case hasAnyPrefix(uc, "YIELD", "NOP", "WARPSYNC", "DEPBAR", "BMOV"):
		return issueOnly(uc, UnitNone, 1), true
	}

	for _, f := range aluFamilies {
		if hasAnyPrefix(uc, f.prefixes...) {
			return alu(uc, f.unit, f.cycles), true
		}
	}

	return InstructionPipelineTemplate{}, false
}

// IssueInterval returns how many cycles an SMSP's execution unit takes to
// accept a warp instruction of opcode op, i.e. the reciprocal of its
// throughput in warp instructions per cycle (32 lanes: 1, 16 lanes: 2).
// Measured on H100 PCIe with the tier1 *_throughput microbenchmarks (one
// block of 8 warps, an independent-FMA loop): FFMA 0.87, DFMA 0.49, IMAD
// 0.50, HFMA2 0.48 warp instructions per cycle per SMSP.
func IssueInterval(op string) int {
	uc := strings.ToUpper(op)
	switch {
	case strings.HasPrefix(uc, "HFMA2.MMA"):
		return 1
	case strings.HasPrefix(uc, "SHFL"):
		return ShuffleIssueInterval
	case strings.HasPrefix(uc, "DFMA"), strings.HasPrefix(uc, "DADD"),
		strings.HasPrefix(uc, "DMUL"), strings.HasPrefix(uc, "IMAD"),
		strings.HasPrefix(uc, "HFMA2"), strings.HasPrefix(uc, "HADD2"),
		strings.HasPrefix(uc, "HMUL2"):
		return 2
	}
	return 1
}

// ShuffleLatency is the execute latency of a warp shuffle (SHFL). Calibrated
// on H100 PCIe with tier1 warp_shuffle (8 warps, a dependent shfl_xor chain):
// the hardware adds 23.7 cycles per shuffle, a synthetic chain of this shape
// gives 23.0.
const ShuffleLatency = 22

// ShuffleIssueInterval: an SM shuffles 32 lanes per cycle (CUDA programming
// guide, compute capability 9.0), one warp instruction per cycle per SM, so
// one per 4 cycles per SMSP.
const ShuffleIssueInterval = 4

func branch(op string, cycles int) InstructionPipelineTemplate {
	return InstructionPipelineTemplate{Opcode: op, Stages: []StageDef{
		stDecode(), s("BranchResolve", cycles, UnitNone), stWB(),
	}}
}

var PipelineTable = map[string]InstructionPipelineTemplate{
	// --- Control Flow ---
	"BRA":           branch("BRA", 2),
	"EXIT":          branch("EXIT", 1),
	"RET.REL.NODEC": branch("RET.REL.NODEC", 2),

	// --- Synchronization / Barriers ---
	"BAR.SYNC.DEFER_BLOCKING": alu("BAR.SYNC.DEFER_BLOCKING", UnitSpecial, 7),
	"BSSY":                    alu("BSSY", UnitSpecial, 1),
	"BSYNC":                   alu("BSYNC", UnitSpecial, 7),

	// --- Type Conversion ---
	"F2I.FTZ.U32.TRUNC.NTZ": alu("F2I.FTZ.U32.TRUNC.NTZ", UnitFP32, 3),
	"I2F.U32.RP":            alu("I2F.U32.RP", UnitInt, 4),
	"I2F.RP":                alu("I2F.RP", UnitInt, 3),
	"I2FP.F32.S32":          alu("I2FP.F32.S32", UnitInt, 3),

	// --- FP32 Arithmetic ---
	"FADD":     alu("FADD", UnitFP32, 3),
	"FADD.FTZ": alu("FADD.FTZ", UnitFP32, 3),
	"FFMA":     alu("FFMA", UnitFP32, 3),
	"FFMA.SAT": alu("FFMA.SAT", UnitFP32, 3),
	"FFMA.RM":  alu("FFMA.RM", UnitFP32, 3),
	"FMUL":     alu("FMUL", UnitFP32, 3),
	"FMUL.FTZ": alu("FMUL.FTZ", UnitFP32, 3),
	"FMUL.D2":  alu("FMUL.D2", UnitFP32, 3),

	// --- FP32 Predicates & Special ---
	"FSETP.GEU.AND":     alu("FSETP.GEU.AND", UnitFP32, 1),
	"FSETP.GTU.FTZ.AND": alu("FSETP.GTU.FTZ.AND", UnitFP32, 1),
	"FSETP.NEU.AND":     alu("FSETP.NEU.AND", UnitFP32, 1),
	"FSETP.NEU.FTZ.AND": alu("FSETP.NEU.FTZ.AND", UnitFP32, 1),
	"FSEL":              alu("FSEL", UnitFP32, 1),
	"FCHK":              alu("FCHK", UnitFP32, 1),

	// --- FP64 Arithmetic ---
	"DFMA": alu("DFMA", UnitFP64, 7),
	"DMUL": alu("DMUL", UnitFP64, 7),

	// --- FP64 Predicates ---
	"DSETP.NEU.AND": alu("DSETP.NEU.AND", UnitFP64, 1),

	// --- Tensor / Half ---
	"HFMA2.MMA": alu("HFMA2.MMA", UnitTensor, 7),

	// --- INT ALU ---
	"IADD3":    alu("IADD3", UnitInt, 1),
	"IADD3.X":  alu("IADD3.X", UnitInt, 1),
	"UIADD3":   alu("UIADD3", UnitInt, 1),
	"UIADD3.X": alu("UIADD3.X", UnitInt, 1),
	"VIADD":    alu("VIADD", UnitInt, 1),
	"IABS":     alu("IABS", UnitInt, 1),

	// --- INT Multiply-Add ---
	"IMAD":           alu("IMAD", UnitInt, 2),
	"IMAD.HI.U32":    alu("IMAD.HI.U32", UnitInt, 2),
	"IMAD.IADD":      alu("IMAD.IADD", UnitInt, 2),
	"IMAD.MOV":       alu("IMAD.MOV", UnitInt, 1),
	"IMAD.MOV.U32":   alu("IMAD.MOV.U32", UnitInt, 1),
	"IMAD.U32":       alu("IMAD.U32", UnitInt, 2),
	"IMAD.WIDE":      alu("IMAD.WIDE", UnitInt, 3),
	"IMAD.WIDE.U32":  alu("IMAD.WIDE.U32", UnitInt, 3),
	"IMAD.X":         alu("IMAD.X", UnitInt, 2),
	"IMAD.SHL.U32":   alu("IMAD.SHL.U32", UnitInt, 2),
	"UIMAD":          alu("UIMAD", UnitInt, 2),
	"UIMAD.WIDE":     alu("UIMAD.WIDE", UnitInt, 3),
	"UIMAD.WIDE.U32": alu("UIMAD.WIDE.U32", UnitInt, 3),

	// --- LEA (Load Effective Address) ---
	"LEA":           alu("LEA", UnitInt, 2),
	"LEA.HI":        alu("LEA.HI", UnitInt, 2),
	"LEA.HI.X":      alu("LEA.HI.X", UnitInt, 2),
	"LEA.HI.X.SX32": alu("LEA.HI.X.SX32", UnitInt, 2),
	"ULEA":          alu("ULEA", UnitInt, 2),
	"ULEA.HI":       alu("ULEA.HI", UnitInt, 2),

	// --- Vector INT Operations ---
	"VIADDMNMX":     alu("VIADDMNMX", UnitInt, 2),
	"VIADDMNMX.U32": alu("VIADDMNMX.U32", UnitInt, 2),
	"VIMNMX":        alu("VIMNMX", UnitInt, 1),
	"VIMNMX.U32":    alu("VIMNMX.U32", UnitInt, 1),
	"VIMNMX3":       alu("VIMNMX3", UnitInt, 2),

	// --- Integer Predicates / Compare ---
	"ISETP.EQ.OR":         alu("ISETP.EQ.OR", UnitSpecial, 1),
	"ISETP.GE.AND":        alu("ISETP.GE.AND", UnitSpecial, 1),
	"ISETP.GE.OR":         alu("ISETP.GE.OR", UnitSpecial, 1),
	"ISETP.GE.U32.AND":    alu("ISETP.GE.U32.AND", UnitSpecial, 1),
	"ISETP.GE.U32.AND.EX": alu("ISETP.GE.U32.AND.EX", UnitSpecial, 1),
	"ISETP.GT.AND":        alu("ISETP.GT.AND", UnitSpecial, 1),
	"ISETP.GT.AND.EX":     alu("ISETP.GT.AND.EX", UnitSpecial, 1),
	"ISETP.GT.U32.AND":    alu("ISETP.GT.U32.AND", UnitSpecial, 1),
	"ISETP.GT.U32.AND.EX": alu("ISETP.GT.U32.AND.EX", UnitSpecial, 1),
	"ISETP.GT.U32.OR":     alu("ISETP.GT.U32.OR", UnitSpecial, 1),
	"ISETP.LE.AND":        alu("ISETP.LE.AND", UnitSpecial, 1),
	"ISETP.LE.OR":         alu("ISETP.LE.OR", UnitSpecial, 1),
	"ISETP.LE.U32.AND":    alu("ISETP.LE.U32.AND", UnitSpecial, 1),
	"ISETP.LT.OR":         alu("ISETP.LT.OR", UnitSpecial, 1),
	"ISETP.LT.U32.AND":    alu("ISETP.LT.U32.AND", UnitSpecial, 1),
	"ISETP.NE.AND":        alu("ISETP.NE.AND", UnitSpecial, 1),
	"ISETP.NE.OR":         alu("ISETP.NE.OR", UnitSpecial, 1),
	"ISETP.NE.U32.AND":    alu("ISETP.NE.U32.AND", UnitSpecial, 1),
	"UISETP.GE.AND":       alu("UISETP.GE.AND", UnitSpecial, 1),
	"UISETP.GT.AND":       alu("UISETP.GT.AND", UnitSpecial, 1),

	// --- Load / Store (Constant Cache) ---
	"LDC":     alu("LDC", UnitSpecial, 1),
	"LDC.64":  alu("LDC.64", UnitSpecial, 1),
	"ULDC":    alu("ULDC", UnitSpecial, 1),
	"ULDC.64": alu("ULDC.64", UnitSpecial, 1),

	// --- Load / Store (Global) ---
	"LDG.E":             memRead("LDG.E"),
	"LDG.E.64.CONSTANT": memRead("LDG.E.64.CONSTANT"),
	"LDG.E.128":         memRead("LDG.E.128"),
	"LDG.E.CONSTANT":    memRead("LDG.E.CONSTANT"),
	"LDG.E.U8":          memRead("LDG.E.U8"),
	"LDG.E.U8.CONSTANT": memRead("LDG.E.U8.CONSTANT"),
	"LDG.E.STRONG.SYS":  memRead("LDG.E.STRONG.SYS"),
	"STG.E":             memWrite("STG.E"),
	"STG.E.64":          memWrite("STG.E.64"),
	"STG.E.128":         memWrite("STG.E.128"),
	"STG.E.U8":          memWrite("STG.E.U8"),

	// --- Load / Store (Shared) ---
	"LDS":     smem("LDS"),
	"LDS.64":  smem("LDS.64"),
	"LDS.128": smem("LDS.128"),
	"STS":     smem("STS"),
	"STS.64":  smem("STS.64"),
	"STS.128": smem("STS.128"),

	// --- Load / Store (Local) ---
	"LDL":    localMem("LDL"),
	"STL.64": localMem("STL.64"),

	// --- Atomic / Reduction ---
	"REDG.E.ADD.F32.FTZ.RN.STRONG.GPU": alu("REDG.E.ADD.F32.FTZ.RN.STRONG.GPU", UnitSpecial, 1),

	// --- Logic / Bit ---
	"LOP3.LUT":  alu("LOP3.LUT", UnitInt, 1),
	"ULOP3.LUT": alu("ULOP3.LUT", UnitInt, 1),
	"PLOP3.LUT": alu("PLOP3.LUT", UnitSpecial, 1),

	// --- Move & Special ---
	"MOV":  issueOnly("MOV", UnitNone, 1),
	"UMOV": issueOnly("UMOV", UnitNone, 1),
	"SEL":  issueOnly("SEL", UnitInt, 1),
	"PRMT": alu("PRMT", UnitInt, 1),

	// --- Special Register Access ---
	"S2R":  alu("S2R", UnitSpecial, 1),
	"S2UR": alu("S2UR", UnitSpecial, 1),
	"R2UR": alu("R2UR", UnitSpecial, 1),
	"CS2R": alu("CS2R", UnitSpecial, 1),

	// --- Multi-Function Special Unit (MUFU) ---
	"MUFU.RCP": alu("MUFU.RCP", UnitSpecial, 11),
	"MUFU.RSQ": alu("MUFU.RSQ", UnitSpecial, 11),
	"MUFU.EX2": alu("MUFU.EX2", UnitSpecial, 11),

	// --- Shift / Bitfield ---
	"SHF.L.U32":     alu("SHF.L.U32", UnitSpecial, 1),
	"SHF.L.U64.HI":  alu("SHF.L.U64.HI", UnitSpecial, 2),
	"SHF.R.S32.HI":  alu("SHF.R.S32.HI", UnitSpecial, 1),
	"SHF.R.S64":     alu("SHF.R.S64", UnitSpecial, 2),
	"SHF.R.U32.HI":  alu("SHF.R.U32.HI", UnitSpecial, 1),
	"USHF.L.U32":    alu("USHF.L.U32", UnitSpecial, 1),
	"USHF.L.U64.HI": alu("USHF.L.U64.HI", UnitSpecial, 2),
	"USHF.R.S32.HI": alu("USHF.R.S32.HI", UnitSpecial, 1),
	"USHF.R.U32.HI": alu("USHF.R.U32.HI", UnitSpecial, 1),

	// --- Bit Scan / Count ---
	"FLO.U32":  alu("FLO.U32", UnitSpecial, 2),
	"UFLO.U32": alu("UFLO.U32", UnitSpecial, 2),
}

// levenshteinDistance returns the Levenshtein edit distance between a and b.
func levenshteinDistance(a, b string) int {
	la := len(a)
	lb := len(b)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}

	prev := make([]int, lb+1)
	cur := make([]int, lb+1)

	for j := 0; j <= lb; j++ {
		prev[j] = j
	}

	for i := 1; i <= la; i++ {
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 0
			if a[i-1] != b[j-1] {
				cost = 1
			}
			deletion := prev[j] + 1
			insertion := cur[j-1] + 1
			subst := prev[j-1] + cost
			min := deletion
			if insertion < min {
				min = insertion
			}
			if subst < min {
				min = subst
			}
			cur[j] = min
		}
		prev, cur = cur, prev
	}
	return prev[lb]
}

// normalizedSimilarity computes a 0..1 similarity score based on
// normalized Levenshtein distance: 1 - dist / maxLen.
func normalizedSimilarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	la := len(a)
	lb := len(b)
	maxLen := la
	if lb > maxLen {
		maxLen = lb
	}
	if maxLen == 0 {
		return 1.0
	}
	dist := levenshteinDistance(a, b)
	return 1.0 - float64(dist)/float64(maxLen)
}
