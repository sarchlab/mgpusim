package cu

import (
	"fmt"

	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/emu/gcn3"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// DefaultSpec returns a copy of the default compute-unit configuration.
// Callers obtain it, tweak the fields they care about, and pass it to
// WithSpec.
func DefaultSpec() Spec {
	return Spec{
		ExecutionModel: "pipeline",
		InstMem:        "", ScalarMem: "", IsCDNA3: false,
		Freq:                         1 * timing.GHz,
		SIMDCount:                    4,
		WfPoolSize:                   10,
		VGPRCounts:                   []int{16384, 16384, 16384, 16384},
		SGPRCount:                    3200,
		LDSBytes:                     64 * 1024,
		LDSReturnCycles:              44,
		Log2CachelineSize:            6,
		NumSinglePrecisionUnits:      16,
		VecMemInstPipelineStages:     6,
		VecMemTransPipelineStages:    10,
		VecMemTransPipelineWidth:     1,
		MemPipelineBufferSize:        8,
		MaxCoalescingPenalty:         0,
		RegisterScoreboard:           false,
		InFlightVectorMemAccessLimit: 512,
		InstBufByteSize:              DefaultInstBufByteSize,
	}
}

// A Builder can construct a fully functional Compute Unit. Configuration is
// supplied as a whole through WithSpec; shared references (decoder, ALU,
// sampler) through WithResources; wiring through
// WithSimulation. The component declares its "Top", "InstMem",
// "ScalarMem", and "VectorMem" ports; the port instances are supplied
// externally after Build with BindPort. The destinations of instruction,
// scalar, and vector memory accesses are supplied in Spec before Build.
type Builder struct {
	spec      Spec
	resources Resources
	registrar modeling.Simulation
}

// MakeBuilder returns a builder seeded with the default spec.
func MakeBuilder() Builder {
	return Builder{spec: DefaultSpec()}
}

// WithSimulation supplies the simulation that owns the component and its clock.
func (b Builder) WithSimulation(reg modeling.Simulation) Builder {
	b.registrar = reg
	return b
}

// WithSpec sets the entire configuration. Start from DefaultSpec() and tweak.
func (b Builder) WithSpec(spec Spec) Builder {
	b.spec = spec
	return b
}

// WithResources sets the shared references of the compute unit. Decoder and
// ALU default to insts.NewDisassembler() and gcn3.NewALU(nil) when left nil.
func (b Builder) WithResources(resources Resources) Builder {
	b.resources = resources
	return b
}

// Build returns a newly constructed compute unit according to the
// configuration.
func (b Builder) Build(name string) *Comp {
	if b.registrar == nil {
		panic("cu: WithSimulation is required")
	}

	b.mustHaveValidSpec()
	b.fillResourceDefaults()
	if d, ok := b.resources.Decoder.(*insts.Disassembler); ok {
		b.spec.IsCDNA3 = d.IsCDNA3
	}

	comp := modeling.MakeBuilder[*Comp](b.spec).WithSimulation(b.registrar).WithResources(b.resources).Build(name)

	return comp
}

func validateExecutionModel(model string) {
	switch model {
	case "", "pipeline", "issue":
	default:
		panic("cu: ExecutionModel must be pipeline or issue")
	}
}

func (b *Builder) mustHaveValidSpec() {
	validateExecutionModel(b.spec.ExecutionModel)
	if b.spec.LDSReturnCycles < 0 {
		panic("cu: LDSReturnCycles must be non-negative")
	}
	if len(b.spec.VGPRCounts) != b.spec.SIMDCount {
		panic("cu: VGPRCounts must have a length that equals to the SIMDCount")
	}
	if b.spec.IssueRotation && b.spec.SIMDCount != numWfPools {
		panic("cu: IssueRotation requires SIMDCount to equal the number of wavefront pools, 4")
	}
	if b.spec.SCCToBranchCycles < 0 {
		panic("cu: SCCToBranchCycles must be non-negative")
	}
	b.validateBlockFetch()
	b.spec.IssueTiming.validate(b.spec.IssueRotation, b.spec.InstBlockByteSize)
}

func (b *Builder) validateBlockFetch() {
	block := b.spec.InstBlockByteSize
	if block < 0 || b.spec.InstBlockFetchCycles < 0 || b.spec.InstPrefetchLines < 0 {
		panic("cu: InstBlockByteSize, InstBlockFetchCycles, and InstPrefetchLines must be non-negative")
	}
	if b.spec.IndirectJumpFetchCycles < 0 || (block == 0 && b.spec.IndirectJumpFetchCycles != 0) {
		panic("cu: IndirectJumpFetchCycles must be non-negative and requires InstBlockByteSize")
	}
	if b.spec.InstPrefetchLines > 0 && b.spec.InstPrefetchMem == "" {
		panic("cu: InstPrefetchLines requires InstPrefetchMem")
	}
	if block == 0 {
		if b.spec.InstBlockFetchCycles != 0 || b.spec.InstPrefetchLines != 0 {
			panic("cu: InstBlockFetchCycles and InstPrefetchLines require InstBlockByteSize")
		}
		return
	}
	// Instructions are 4-byte aligned and at most 8 bytes long, so with whole
	// 4-byte multiples an instruction spans at most two blocks, and a buffer
	// of two blocks can always hold the next one. A block must lie in one
	// cache line, which the instruction cache serves whole. The multiples of 4
	// that divide a power of two are powers of two, as the alignment needs.
	line := 1 << b.spec.Log2CachelineSize
	if block%4 != 0 || line%block != 0 {
		panic("cu: InstBlockByteSize must be a multiple of 4 that divides the cache line size")
	}
	if b.spec.InstBufByteSize%block != 0 || b.spec.InstBufByteSize < 2*block {
		panic("cu: with block fetch, InstBufByteSize must be a multiple of InstBlockByteSize " +
			"and hold at least two blocks")
	}
}

func (b *Builder) fillResourceDefaults() {
	if b.resources.Decoder == nil {
		b.resources.Decoder = insts.NewDisassembler()
	}

	if b.resources.ALU == nil {
		b.resources.ALU = gcn3.NewALU(nil)
	}
}

func (b *Builder) equipScheduler(cu *ComputeUnit) {
	fetchArbitor := new(FetchArbiter)
	fetchArbitor.InstBufByteSize = b.spec.InstBufByteSize
	issueArbitor := NewIssueArbiter(cu)
	issueArbitor.scoreboardEnabled = b.spec.RegisterScoreboard
	issueArbitor.rotation = b.spec.IssueRotation
	issueArbitor.fairVectorMem = b.spec.Texture.FairIssue
	scheduler := NewScheduler(cu, fetchArbitor, issueArbitor)
	scheduler.scoreboardEnabled = b.spec.RegisterScoreboard
	scheduler.uniformVALUCycles = b.spec.UniformVALUCycles
	scheduler.issueRotation = b.spec.IssueRotation
	scheduler.sccToBranchCycles = b.spec.SCCToBranchCycles
	cu.Scheduler = scheduler
}

func (b *Builder) equipScalarUnits(cu *ComputeUnit) {
	branchUnit := NewBranchUnit(cu, b.resources.ALU)
	cu.BranchUnit = branchUnit

	scalarDecoder := NewDecodeUnit(cu)
	scalarDecoder.stage = "decode_scalar"
	scalarDecoder.index = 0
	cu.ScalarDecoder = scalarDecoder
	scalarUnit := NewScalarUnit(cu, b.resources.ALU)
	scalarUnit.log2CachelineSize = b.spec.Log2CachelineSize
	cu.ScalarUnit = scalarUnit
	for i := 0; i < b.spec.SIMDCount; i++ {
		scalarDecoder.AddExecutionUnit(scalarUnit)
	}
}

func (b *Builder) equipSIMDUnits(cu *ComputeUnit, name string) {
	vectorDecoder := NewDecodeUnit(cu)
	vectorDecoder.stage = "decode_vector"
	vectorDecoder.index = 1
	cu.VectorDecoder = vectorDecoder
	for i := 0; i < b.spec.SIMDCount; i++ {
		simdName := fmt.Sprintf(name+".SIMD%d", i)
		simdUnit := NewSIMDUnit(cu, simdName, b.resources.ALU)
		simdUnit.index = i
		simdUnit.NumSinglePrecisionUnit = b.spec.NumSinglePrecisionUnits
		simdUnit.scoreboardEnabled = b.spec.RegisterScoreboard
		simdUnit.uniformCycles = b.spec.UniformVALUCycles
		if b.spec.RegisterScoreboard {
			simdUnit.pipelineCapacity = 1
			if b.spec.IssueRotation {
				// The instructions of one issue turn execute together.
				simdUnit.pipelineCapacity = simdTurnVALUSlots
			}
			simdUnit.issueOverlap = b.spec.VALUIssueOverlap
		}
		vectorDecoder.AddExecutionUnit(simdUnit)
		cu.SIMDUnit = append(cu.SIMDUnit, simdUnit)
	}
}

func (b *Builder) equipLDSUnit(cu *ComputeUnit) {
	ldsDecoder := NewDecodeUnit(cu)
	ldsDecoder.stage = "decode_lds"
	ldsDecoder.index = 2
	cu.LDSDecoder = ldsDecoder

	cu.LDSUnit = NewLDSUnit(cu, b.resources.ALU)
	if b.spec.IsCDNA3 {
		cu.LDSUnit = &cdna3LDSUnit{cu: cu, alu: b.resources.ALU}
	}

	for i := 0; i < b.spec.SIMDCount; i++ {
		ldsDecoder.AddExecutionUnit(cu.LDSUnit)
	}
}

func (b *Builder) equipVectorMemoryUnit(cu *ComputeUnit, name string) {
	vectorLine := b.spec.Log2VectorCachelineSize
	if vectorLine == 0 {
		vectorLine = b.spec.Log2CachelineSize
	}
	coalescer := &defaultCoalescer{
		ids:               cu.comp,
		log2CacheLineSize: vectorLine,
	}
	if b.spec.Texture.enabled() {
		cu.VectorMemUnit = &textureUnit{cu: cu, addresses: *coalescer}
	} else {
		unit := NewVectorMemoryUnit(cu, coalescer)
		unit.maxCoalescingPenalty = b.spec.MaxCoalescingPenalty
		unit.sharedAperture = b.resources.ALU.ArchName() == "CDNA3"
		cu.VectorMemUnit = unit
	}

	if cu.issue != nil {
		return
	}
	vectorMemDecoder := NewDecodeUnit(cu)
	vectorMemDecoder.stage = "decode_vmem"
	vectorMemDecoder.index = 3
	cu.VectorMemDecoder = vectorMemDecoder
	for i := 0; i < b.spec.SIMDCount; i++ {
		vectorMemDecoder.AddExecutionUnit(cu.VectorMemUnit)
	}
}

func (b *Builder) equipRegisterFiles(cu *ComputeUnit) {
	sRegFile := &SimpleRegisterFile{owner: cu.comp, vectorIndex: -1}
	cu.SRegFile = sRegFile

	const lanesPerWave, bytesPerRegister = 64, 4
	for i, registerCount := range b.spec.VGPRCounts {
		vRegFile := &SimpleRegisterFile{
			owner: cu.comp, vectorIndex: i,
			ByteSizePerLane: registerCount / lanesPerWave * bytesPerRegister,
		}
		cu.VRegFile = append(cu.VRegFile, vRegFile)
	}
}

func (cu *ComputeUnit) initializeUnits() {
	b := Builder{spec: cu.comp.Spec, resources: cu.comp.Resources}
	cu.InFlightVectorMemAccessLimit = b.spec.InFlightVectorMemAccessLimit
	dispatcher := NewWfDispatcher(cu)
	dispatcher.scoreboardEnabled = b.spec.RegisterScoreboard
	cu.WfDispatcher = dispatcher
	for i := 0; i < numWfPools; i++ {
		cu.WfPools = append(cu.WfPools, NewWavefrontPool(cu, i, b.spec.WfPoolSize))
	}
	b.equipScheduler(cu)
	if b.spec.ExecutionModel == "issue" {
		cu.issue = newIssueEngine(cu)
	}
	if cu.issue == nil {
		b.equipScalarUnits(cu)
		b.equipSIMDUnits(cu, cu.comp.Name())
		b.equipLDSUnit(cu)
	} else if b.spec.IsCDNA3 {
		cu.LDSUnit = &cdna3LDSUnit{cu: cu, alu: b.resources.ALU}
	}
	b.equipVectorMemoryUnit(cu, cu.comp.Name())
	b.equipRegisterFiles(cu)
}
