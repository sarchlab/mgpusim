// Package shaderarray provides a builder for a shader array.
package shaderarray

import (
	"fmt"

	"github.com/sarchlab/mgpusim/v5/amd/sampling"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache"
	writethroughcache "github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/rob"
	"github.com/sarchlab/akita/v5/mem/vm/addresstranslator"
	"github.com/sarchlab/akita/v5/mem/vm/tlb"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/queueing"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/instcache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorat"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorcache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorrob"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectortlb"
)

// Port buffer sizes. The CU port sizes mirror the v4 CU builder; the other
// sizes mirror the buffer sizes the v4 Akita component builders used when
// they created their ports internally (caches/ATs/TLBs: NumReqPerCycle;
// ROBs: 2*NumReqPerCycle; control ports: 1).
const (
	cuTopBufSize       = 4
	cuInstMemBufSize   = 4
	cuScalarMemBufSize = 32
	cuVectorMemBufSize = 64

	vectorROBRequestDepth = 2
	ctrlPortBufSize       = 1
)

// ShaderArray is the externally visible handle of a built shader array. It
// replaces the v4 sim.Domain: the GPU builders reach the components directly
// and fetch the ports they need with GetPortByName.
type ShaderArray struct {
	Name string

	CUs []*cu.Comp

	L1VROBs       []*rob.Comp
	L1VBatchROBs  []*vectorrob.Comp
	L1VATs        []*addresstranslator.Comp
	L1VBatchATs   []*vectorat.Comp
	L1VCaches     []*writethroughcache.Comp
	TextureCaches []*vectorcache.Comp
	// Only one vector TLB slice is populated. Use VectorTLBPorts to wire it.
	L1VTLBs    []*tlb.Comp
	VectorTLBs []*vectortlb.Comp

	L1SROB   *rob.Comp
	L1SAT    *addresstranslator.Comp
	L1SCache *writethroughcache.Comp
	L1STLB   *tlb.Comp

	L1IROB *rob.Comp // nil when the CUs order their own instruction streams
	L1IAT  *addresstranslator.Comp
	// L1ICache is the instruction cache, unless the builder was given an
	// instruction cache of its own (WithInstructionCache): then InstCache is.
	L1ICache  *writethroughcache.Comp
	InstCache *instcache.Comp
	L1ITLB    *tlb.Comp
}

// InstructionCachePorts returns the Top, Bottom and Control ports of the
// instruction cache.
func (sa *ShaderArray) InstructionCachePorts() (top, bottom, control messaging.Port) {
	if sa.InstCache != nil {
		p := sa.InstCache.Ports
		return p.Top, p.Bottom, p.Control
	}
	p := sa.L1ICache.Ports

	return p.Top, p.Bottom, p.Control
}

// VectorCachePorts returns the selected vector cache's Top, Bottom and Control ports.
func (sa *ShaderArray) VectorCachePorts(i int) (top, bottom, control messaging.Port) {
	if len(sa.TextureCaches) > 0 {
		p := sa.TextureCaches[i].Ports
		return p.Top, p.Bottom, p.Control
	}
	p := sa.L1VCaches[i].Ports
	return p.Top, p.Bottom, p.Control
}

// VectorTLBPorts returns the selected vector TLB's Top, Bottom and Control ports.
func (sa *ShaderArray) VectorTLBPorts(i int) (top, bottom, control messaging.Port) {
	if len(sa.VectorTLBs) > 0 {
		p := sa.VectorTLBs[i].Ports
		return p.Top, p.Bottom, p.Control
	}
	p := sa.L1VTLBs[i].Ports
	return p.Top, p.Bottom, p.Control
}

// Builder builds a shader array.
type Builder struct {
	coherentScalar  messaging.RemotePort
	atomicDirectory *scalaratomic.Directory
	atomicWindow    int
	sampler         *sampling.SampledEngine
	simulation      *simulation.Simulation

	gpuID                     uint64
	name                      string
	numCUs                    int
	freq                      timing.Freq
	log2CacheLineSize         uint64
	log2VectorCacheLineSize   uint64
	log2PageSize              uint64
	wfPoolSize                int
	vgprCount                 []int
	numSinglePrecisionUnits   int
	vecMemInstPipelineStages  int
	vecMemTransPipelineStages int
	vecMemTransPipelineWidth  int
	cuMemPipelineBufferSize   int
	l1vSetIndexing            cache.SetIndexing
	l1vNumWays                int
	l1vTLBSets, l1vTLBWays    int
	vectorTLB                 *vectortlb.Spec
	l1vCacheSize              uint64
	l1vBankLatency            int
	l1vReadSlots, l1vMSHRs    int
	l1vStoreTarget            messaging.RemotePort
	l1vThroughMemory          mem.AddressMapper
	l1vThroughEntries         int
	l1vTagBanks               cache.TagBanks
	l1vTagWindow              int
	l1vTagCapacity            int
	memPipelineBufferSize     int
	maxCoalescingPenalty      int
	texture                   cu.TextureSpec
	registerScoreboard        bool
	issueRotation             bool
	valuIssueOverlap          bool
	uniformVALUCycles         bool
	matrixCoreTiming          bool
	sccToBranchCycles         int
	indirectJumpFetchCycles   int
	instBlockByteSize         int
	instBlocks                int
	issueTiming               cu.IssueTimingSpec
	instBlockFetchCycles      int
	instPrefetchLines         int
	fetchProbe                bool
	directInstFetch           bool
	l1iCacheSize              uint64
	l1iNumWays                int
	l1iBankLatency            int
	instCache                 *instcache.Spec
	l1AddressMapper           *mem.AddressMapper
	l1TLBAddressMapper        *mem.AddressMapper
	aluBuilder                func() emu.ALU
	decoderBuilder            func() emu.Decoder

	sa *ShaderArray

	connectionCount int
}

// WithSampler shares the simulation's recoverable wavefront sampling state.
func (b Builder) WithSampler(s *sampling.SampledEngine) Builder { b.sampler = s; return b }

// MakeBuilder creates a new builder.
func MakeBuilder() Builder {
	return Builder{
		numCUs:                  4,
		freq:                    1 * timing.GHz,
		log2CacheLineSize:       6,
		log2VectorCacheLineSize: 6,
		l1vNumWays:              4,
		l1vReadSlots:            128,
		l1vMSHRs:                128,
		l1vTLBSets:              4,
		l1vTLBWays:              64,
		l1iCacheSize:            32 * mem.KB,
		l1iNumWays:              4,
		log2PageSize:            12,
	}
}

// WithSimulation sets the simulation to use.
func (b Builder) WithSimulation(sim *simulation.Simulation) Builder {
	b.simulation = sim
	return b
}

// WithGPUID sets the GPU ID to use.
func (b Builder) WithGPUID(gpuID uint64) Builder {
	b.gpuID = gpuID
	return b
}

// WithNumCUs sets the number of CUs to use.
func (b Builder) WithNumCUs(numCUs int) Builder {
	b.numCUs = numCUs
	return b
}

// WithFreq sets the frequency to use.
func (b Builder) WithFreq(freq timing.Freq) Builder {
	b.freq = freq
	return b
}

// WithLog2CacheLineSize sets the log2 cache line size to use.
func (b Builder) WithLog2CacheLineSize(log2CacheLineSize uint64) Builder {
	b.log2CacheLineSize = log2CacheLineSize
	b.log2VectorCacheLineSize = log2CacheLineSize
	return b
}

// WithLog2VectorCacheLineSize sets the line size of both the coalescer and L1V.
func (b Builder) WithLog2VectorCacheLineSize(size uint64) Builder {
	b.log2VectorCacheLineSize = size
	return b
}

// WithLog2PageSize sets the log2 page size to use.
func (b Builder) WithLog2PageSize(log2PageSize uint64) Builder {
	b.log2PageSize = log2PageSize
	return b
}

// WithL1AddressMapper sets the L1 address mapper to use. The mapper must be
// fully populated before Build is called: the v5 caches snapshot the mapper
// contents at build time.
func (b Builder) WithL1AddressMapper(
	l1AddressMapper *mem.AddressMapper,
) Builder {
	b.l1AddressMapper = l1AddressMapper
	return b
}

// WithL1TLBAddressMapper sets the L1 TLB address mapper to use.
func (b Builder) WithL1TLBAddressMapper(
	l1TLBAddressMapper *mem.AddressMapper,
) Builder {
	b.l1TLBAddressMapper = l1TLBAddressMapper
	return b
}

// WithWfPoolSize sets the wavefront pool size for the CU builder.
func (b Builder) WithWfPoolSize(n int) Builder {
	b.wfPoolSize = n
	return b
}

// WithVGPRCount sets the VGPR counts for the CU builder.
func (b Builder) WithVGPRCount(counts []int) Builder {
	b.vgprCount = counts
	return b
}

// WithALUBuilder sets the function used to create the ALU of each compute
// unit. This allows using different ALU implementations (e.g., GCN3 vs
// CDNA3). It replaces the v4 WithALUFactory option.
func (b Builder) WithALUBuilder(f func() emu.ALU) Builder {
	b.aluBuilder = f
	return b
}

// WithDecoderBuilder sets the function used to create the instruction decoder
// of each compute unit. This allows using an architecture-specific decoder
// (e.g. one with IsCDNA3 set) instead of the default GCN3 disassembler, so that
// architecture-dependent decoding such as FLAT/GLOBAL SADDR addressing is
// resolved correctly in timing mode.
func (b Builder) WithDecoderBuilder(f func() emu.Decoder) Builder {
	b.decoderBuilder = f
	return b
}

// WithNumSinglePrecisionUnits sets the number of single-precision units per
// SIMD in each CU.
func (b Builder) WithNumSinglePrecisionUnits(n int) Builder {
	b.numSinglePrecisionUnits = n
	return b
}

// WithVecMemInstPipelineStages sets the vector memory instruction pipeline
// depth for each CU.
func (b Builder) WithVecMemInstPipelineStages(n int) Builder {
	b.vecMemInstPipelineStages = n
	return b
}

// WithVecMemTransPipelineStages sets the vector memory transaction pipeline
// depth for each CU.
func (b Builder) WithVecMemTransPipelineStages(n int) Builder {
	b.vecMemTransPipelineStages = n
	return b
}

// WithVecMemTransPipelineWidth sets the width (items per cycle) of the
// vector memory transaction pipeline for each CU. Default is 1.
func (b Builder) WithVecMemTransPipelineWidth(n int) Builder {
	b.vecMemTransPipelineWidth = n
	return b
}

// WithCUMemPipelineBufferSize sets the CU-internal post-pipeline buffer
// size for vector memory transactions. Default is 8.
func (b Builder) WithCUMemPipelineBufferSize(n int) Builder {
	b.cuMemPipelineBufferSize = n
	return b
}

// WithVectorTLB selects an ordered vector TLB in place of the generic one.
// The shader array supplies frequency, page size and downstream routing.
func (b Builder) WithVectorTLB(spec vectortlb.Spec) Builder {
	b.vectorTLB = &spec
	return b
}

// WithL1VTLBGeometry sets the generic vector L1 TLB geometry. WithVectorTLB
// takes precedence in either call order and uses its own Spec's sets and ways.
func (b Builder) WithL1VTLBGeometry(sets, ways int) Builder {
	if sets < 1 || ways < 1 {
		panic("invalid vector L1 TLB geometry")
	}
	b.l1vTLBSets, b.l1vTLBWays = sets, ways
	return b
}

// WithL1VSetIndexing selects how vector L1 maps a cache line to a set.
func (b Builder) WithL1VSetIndexing(indexing cache.SetIndexing) Builder {
	b.l1vSetIndexing = indexing
	return b
}

// WithL1VNumWays sets the associativity of each vector L1 cache.
func (b Builder) WithL1VNumWays(ways int) Builder {
	if ways <= 0 {
		panic("nonpositive L1V associativity")
	}
	b.l1vNumWays = ways
	return b
}

// WithL1VCacheSize sets the L1V cache size per CU in bytes.
func (b Builder) WithL1VCacheSize(size uint64) Builder {
	b.l1vCacheSize = size
	return b
}

// WithL1VTagBanks configures vector directory lookup and input arbitration.
// Enabled tag banks take over the CU coalescing timing for single-dword reads.
func (b Builder) WithL1VTagBanks(banks cache.TagBanks, window, capacity int) Builder {
	b.l1vTagBanks = banks
	b.l1vTagWindow = window
	b.l1vTagCapacity = capacity
	return b
}

// WithL1VThroughMemory connects device-scope stores to shared memory.
func (b Builder) WithL1VThroughMemory(dst mem.AddressMapper, entries int) Builder {
	b.l1vThroughMemory, b.l1vThroughEntries = dst, entries
	return b
}

// WithL1VStoreTarget routes gathered store sectors through a common link.
func (b Builder) WithL1VStoreTarget(target messaging.RemotePort) Builder {
	b.l1vStoreTarget = target
	return b
}

// WithL1VReadCapacity sets the vector request slots and outstanding line fills.
func (b Builder) WithL1VReadCapacity(slots, fills int) Builder {
	if slots < 1 || fills < 1 {
		panic("nonpositive vector cache capacity")
	}
	b.l1vReadSlots, b.l1vMSHRs = slots, fills
	return b
}

// WithL1VBankLatency sets the L1V cache bank latency in cycles.
func (b Builder) WithL1VBankLatency(latency int) Builder {
	b.l1vBankLatency = latency
	return b
}

// WithMemPipelineBufferSize sets the buffer size for memory pipeline
// connections (CU→ROB→AT→L1V). Larger values allow more concurrent
// memory transactions, improving throughput for bandwidth-limited workloads.
func (b Builder) WithMemPipelineBufferSize(size int) Builder {
	b.memPipelineBufferSize = size
	return b
}

// WithTexture configures the CU TA/TD pipelines and the matching vector ROB.
func (b Builder) WithTexture(spec cu.TextureSpec) Builder {
	b.texture = spec
	return b
}

// WithMaxCoalescingPenalty sets the maximum coalescing penalty in cycles
// for poorly-coalesced read transactions in each CU.
func (b Builder) WithMaxCoalescingPenalty(n int) Builder {
	b.maxCoalescingPenalty = n
	return b
}

// WithRegisterScoreboard enables or disables the register scoreboard and
// SIMD pipelining feature in each CU.
func (b Builder) WithRegisterScoreboard(enabled bool) Builder {
	b.registerScoreboard = enabled
	return b
}

// WithIssueTiming configures the CU issue interlocks and paired VALU slots.
func (b Builder) WithIssueTiming(spec cu.IssueTimingSpec) Builder {
	b.issueTiming = spec
	return b
}

// WithIssueRotation makes each CU serve one SIMD's wavefronts per cycle, in
// rotation. By default a turn issues two fast VALU instructions or one slow one.
func (b Builder) WithIssueRotation(enabled bool) Builder {
	b.issueRotation = enabled
	return b
}

// WithVALUIssueOverlap lets a wavefront issue its next instruction during
// the last execute cycle of a VALU instruction.
func (b Builder) WithVALUIssueOverlap(enabled bool) Builder {
	b.valuIssueOverlap = enabled
	return b
}

// WithUniformVALUCycles gives f64 VALU instructions the same execution time
// as other VALU instructions.
func (b Builder) WithUniformVALUCycles(enabled bool) Builder {
	b.uniformVALUCycles = enabled
	return b
}

// WithMatrixCoreTiming makes each SIMD execute one MFMA at a time, for the
// instruction's passes, while its wavefronts issue other instructions.
func (b Builder) WithMatrixCoreTiming(enabled bool) Builder {
	b.matrixCoreTiming = enabled
	return b
}

// WithSCCToBranchCycles sets the number of cycles from issuing a scalar ALU
// instruction to the earliest issue of a conditional branch on SCC.
func (b Builder) WithSCCToBranchCycles(n int) Builder {
	b.sccToBranchCycles = n
	return b
}

// WithIndirectJumpFetchCycles sets the number of cycles an indirect jump waits
// after its redirect before its target block is requested. It requires
// WithInstBlockFetch.
func (b Builder) WithIndirectJumpFetchCycles(n int) Builder {
	b.indirectJumpFetchCycles = n
	return b
}

// WithInstBlockFetch makes each wavefront fetch its instructions in blocks of
// blockBytes, into an instruction buffer of the given number of blocks, with
// at least the given number of cycles between two block requests.
func (b Builder) WithInstBlockFetch(blockBytes, blocks, cycles int) Builder {
	b.instBlockByteSize = blockBytes
	b.instBlocks = blocks
	b.instBlockFetchCycles = cycles
	return b
}

// WithInstructionTranslationProbe enables the two-level code mapping experiment.
// It requires WithInstBlockFetch.
func (b Builder) WithInstructionTranslationProbe(enabled bool) Builder {
	b.fetchProbe = enabled
	return b
}

// WithInstPrefetchLines makes each CU read n instruction lines ahead of a
// wavefront's block fetches into the L1 instruction cache. It requires
// WithInstBlockFetch.
func (b Builder) WithInstPrefetchLines(n int) Builder {
	b.instPrefetchLines = n
	return b
}

// WithL1IGeometry sets the byte capacity and associativity of the shared instruction cache.
func (b Builder) WithL1IGeometry(bytes uint64, ways int) Builder {
	if ways <= 0 || bytes == 0 {
		panic("invalid L1I geometry")
	}
	b.l1iCacheSize, b.l1iNumWays = bytes, ways
	return b
}

// WithInstructionCache replaces the L1 instruction cache with an
// instcache.Comp of the given configuration, which holds its lines in its own
// organization and reads ahead by itself. Its Freq and Bottom are set by the
// builder. It excludes WithInstPrefetchLines: the compute units then request
// only the blocks they execute.
func (b Builder) WithInstructionCache(spec instcache.Spec) Builder {
	b.instCache = &spec
	return b
}

// WithDirectInstFetch connects compute units to the instruction cache
// directly. Each wave orders its own instruction blocks at the CU.
func (b Builder) WithDirectInstFetch(enabled bool) Builder {
	b.directInstFetch = enabled
	return b
}

// WithL1IBankLatency sets the bank latency, in cycles, of the L1 instruction
// cache. Zero keeps the default of one cycle.
func (b Builder) WithL1IBankLatency(n int) Builder {
	b.l1iBankLatency = n
	return b
}

// Build builds the shader array.
func (b Builder) Build(name string) *ShaderArray {
	if b.directInstFetch && (b.instCache == nil || b.instBlockByteSize <= 0) {
		panic("shaderarray: direct instruction fetch requires block fetch and an instruction cache")
	}
	b.name = name
	b.sa = &ShaderArray{Name: name}

	b.buildComponents()
	b.connectComponents()

	return b.sa
}

// buildPort creates a port instance for a declared port and assigns it to the
// component.
func (b *Builder) buildPort(
	comp interface{ BindPort(string, messaging.Port) },
	name string,
	bufSize int,
) messaging.Port {
	return b.buildDirectionalPort(comp, name, bufSize, bufSize)
}

func (b *Builder) buildDirectionalPort(
	comp interface{ BindPort(string, messaging.Port) },
	name string, incoming, outgoing int,
) messaging.Port {
	port := twowaybuffered.MakeBuilder().
		WithSimulation(b.simulation).
		WithSpec(twowaybuffered.Spec{IncomingCapacity: incoming, OutgoingCapacity: outgoing}).
		Build()
	comp.BindPort(name, port)

	return port
}

// buildComponents builds the components in bottom-up dataflow order so that
// every mapper and Spec destination is known at build time (the v5 caches
// and reorder buffers resolve their downstream targets at Build).
func (b *Builder) buildComponents() {
	b.buildL1VCaches()
	b.buildL1VTLBs()
	b.buildL1VAddressTranslators()
	b.buildL1VReorderBuffers()

	b.buildL1SCache()
	b.buildL1STLB()
	b.buildL1SAddressTranslator()
	b.buildL1SReorderBuffer()

	b.buildL1ITLB()
	b.buildL1IAddressTranslator()
	b.buildL1ICache()
	if !b.directInstFetch {
		b.buildL1IReorderBuffer()
	}

	b.buildCUs()
}

func (b *Builder) connectComponents() {
	b.connectVectorMem()
	b.connectScalarMem()
	b.connectInstMem()
}

func (b *Builder) connectVectorMem() {
	for i := range b.numCUs {
		cuComp := b.sa.CUs[i]
		robTop, robBottom := b.vectorROBPorts(i)
		atTop, atBottom, atTranslation := b.vectorATPorts(i)
		tlbTop, _, _ := b.sa.VectorTLBPorts(i)
		l1v, _, _ := b.sa.VectorCachePorts(i)

		vectorPort := cuComp.Ports.VectorMem
		if len(cuComp.Ports.VectorBatch) != 0 {
			vectorPort = cuComp.Ports.VectorBatch[0]
		}
		b.connectWithDirectConnection(vectorPort, robTop)
		if b.texture.StorePairEntries > 0 {
			b.connectWithDirectConnection(cuComp.Ports.StoreData[0], b.sa.L1VBatchATs[i].Ports.StoreData[0])
		}

		b.connectWithDirectConnection(
			robBottom, atTop)

		b.connectWithDirectConnection(
			atTranslation, tlbTop)

		b.connectWithDirectConnection(
			l1v, atBottom)
	}
}

func (b *Builder) connectScalarMem() {
	robComp := b.sa.L1SROB
	atComp := b.sa.L1SAT
	tlbComp := b.sa.L1STLB
	l1s := b.sa.L1SCache

	b.connectWithDirectConnection(
		robComp.Ports.Bottom, atComp.Ports.Top)
	b.connectWithDirectConnection(
		atComp.Ports.Translation, tlbComp.Ports.Top)
	b.connectWithDirectConnection(
		l1s.Ports.Top, atComp.Ports.Bottom)

	conn := directconnection.NewConnection(b.name+".ScalarMemConn", b.simulation, b.freq)

	robTopPort := robComp.Ports.Top
	conn.BindPort(robTopPort)

	for i := range b.numCUs {
		cuComp := b.sa.CUs[i]
		conn.BindPort(cuComp.Ports.ScalarMem)
	}
}

func (b *Builder) connectInstMem() {
	robComp := b.sa.L1IROB
	atComp := b.sa.L1IAT
	tlbComp := b.sa.L1ITLB
	l1iTopPort, l1iBottomPort, _ := b.sa.InstructionCachePorts()

	// Instruction prefetches go to the L1I directly: their responses are
	// dropped, so they do not wait in the reorder buffer behind fetches.
	var l1iTop []messaging.Port
	if robComp != nil {
		l1iTop = append(l1iTop, robComp.Ports.Bottom)
	}
	l1iTop = append(l1iTop, l1iTopPort)
	for _, cuComp := range b.sa.CUs {
		if robComp == nil {
			l1iTop = append(l1iTop, cuComp.Ports.InstMem)
		}
		l1iTop = append(l1iTop, cuComp.Ports.InstPrefetch...)
	}
	b.connectWithDirectConnection(l1iTop...)
	b.connectWithDirectConnection(
		l1iBottomPort, atComp.Ports.Top)
	b.connectWithDirectConnection(
		atComp.Ports.Translation, tlbComp.Ports.Top)

	if robComp == nil {
		return
	}
	conn := directconnection.NewConnection(b.name+".InstMemConn", b.simulation, b.freq)

	robTopPort := robComp.Ports.Top
	conn.BindPort(robTopPort)

	for i := range b.numCUs {
		cuComp := b.sa.CUs[i]
		conn.BindPort(cuComp.Ports.InstMem)
	}
}

func (b *Builder) connectWithDirectConnection(ports ...messaging.Port) {
	name := fmt.Sprintf("%s.Conn[%d]", b.name, b.connectionCount)
	b.connectionCount++

	conn := directconnection.NewConnection(name, b.simulation, b.freq)

	for _, port := range ports {
		conn.BindPort(port)
	}
}

func (b *Builder) cuSpec() cu.Spec {
	spec := cu.DefaultSpec()
	spec.Freq = b.freq
	spec.Log2CachelineSize = b.log2CacheLineSize
	spec.Log2VectorCachelineSize = b.log2VectorCacheLineSize

	if b.wfPoolSize > 0 {
		spec.WfPoolSize = b.wfPoolSize
	}

	if b.vgprCount != nil {
		spec.VGPRCounts = b.vgprCount
	}

	if b.numSinglePrecisionUnits > 0 {
		spec.NumSinglePrecisionUnits = b.numSinglePrecisionUnits
	}

	if b.vecMemInstPipelineStages > 0 {
		spec.VecMemInstPipelineStages = b.vecMemInstPipelineStages
	}

	if b.vecMemTransPipelineStages > 0 {
		spec.VecMemTransPipelineStages = b.vecMemTransPipelineStages
	}

	if b.vecMemTransPipelineWidth > 0 {
		spec.VecMemTransPipelineWidth = b.vecMemTransPipelineWidth
	}

	if b.cuMemPipelineBufferSize > 0 {
		spec.MemPipelineBufferSize = b.cuMemPipelineBufferSize
	}

	if b.maxCoalescingPenalty > 0 {
		spec.MaxCoalescingPenalty = b.maxCoalescingPenalty
	}

	spec.Texture = b.texture
	spec.DwordCoalescingAtL1 = b.l1vTagBanks.Enabled()
	spec.RegisterScoreboard = b.registerScoreboard
	spec.IssueRotation = b.issueRotation
	spec.VALUIssueOverlap = b.valuIssueOverlap
	spec.UniformVALUCycles = b.uniformVALUCycles
	spec.MatrixCoreTiming = b.matrixCoreTiming
	spec.SCCToBranchCycles = b.sccToBranchCycles
	// The CU validates the fetch settings: prefetch without block fetch, for
	// example, is rejected there rather than quietly dropped here.
	spec.IssueTiming = b.issueTiming
	spec.InstBlockByteSize = b.instBlockByteSize
	spec.InstBlockFetchCycles = b.instBlockFetchCycles
	spec.IndirectJumpFetchCycles = b.indirectJumpFetchCycles
	spec.InstPrefetchLines = b.instPrefetchLines
	if b.fetchProbe {
		// Rounded effective costs from the independent MI300X branch probes.
		// They are not measured hardware page-table timings.
		spec.InstructionTranslation = cu.InstructionTranslationSpec{
			PageBits: b.log2PageSize, RegionCycles: 100, WindowCycles: 635, OnlyPartialWindows: true,
		}
	}
	if b.instBlockByteSize > 0 {
		spec.InstBufByteSize = b.instBlockByteSize * b.instBlocks
	}

	return spec
}

func (b *Builder) buildCUs() {
	spec := b.cuSpec()
	if b.directInstFetch {
		spec.InstMem = b.sa.InstCache.Ports.Top.AsRemote()
	} else {
		spec.InstMem = b.sa.L1IROB.Ports.Top.AsRemote()
	}
	if spec.InstPrefetchLines > 0 {
		top, _, _ := b.sa.InstructionCachePorts()
		spec.InstPrefetchMem = top.AsRemote()
	}
	spec.ScalarMem = b.sa.L1SROB.Ports.Top.AsRemote()
	spec.CoherentScalar = b.coherentScalar
	spec.AtomicWindow = b.atomicWindow

	for i := 0; i < b.numCUs; i++ {
		cuName := fmt.Sprintf("%s.CU[%d]", b.name, i)

		robTop, _ := b.vectorROBPorts(i)
		spec.VectorMemModules = mem.AddressMapper{Destinations: []messaging.RemotePort{robTop.AsRemote()}}
		if b.texture.StorePairEntries > 0 {
			spec.StoreDataTarget = b.sa.L1VBatchATs[i].Ports.StoreData[0].AsRemote()
		}
		resources := cu.Resources{Sampler: b.sampler, AtomicDirectory: b.atomicDirectory}
		if b.aluBuilder != nil {
			resources.ALU = b.aluBuilder()
		}
		if b.decoderBuilder != nil {
			resources.Decoder = b.decoderBuilder()
		}

		computeUnit := cu.MakeBuilder().
			WithSimulation(b.simulation).
			WithSpec(spec).
			WithResources(resources).
			Build(cuName)

		b.buildPort(computeUnit, cu.DispatchPortName, cuTopBufSize)
		b.buildPort(computeUnit, cu.InstMemPortName, cuInstMemBufSize)
		if spec.InstPrefetchLines > 0 {
			b.buildPort(computeUnit, cu.InstPrefetchPortName, cuInstMemBufSize)
		}
		b.buildPort(computeUnit, cu.ScalarMemPortName, cuScalarMemBufSize)
		if spec.CoherentScalar != "" {
			b.buildPort(computeUnit, "CoherentScalar[0]", cuScalarMemBufSize)
		}
		b.buildPort(computeUnit, cu.VectorMemPortName, cuVectorMemBufSize)
		if b.texture != (cu.TextureSpec{}) {
			computeUnit.BindPort(cu.VectorBatchPortName, cu.NewTAOutputPort(b.simulation, cuVectorMemBufSize))
		}

		if b.texture.StorePairEntries > 0 {
			b.buildPort(computeUnit, "StoreData[0]", 1)
		}
		b.sa.CUs = append(b.sa.CUs, computeUnit)
	}
}

func (b *Builder) buildROB(
	name string,
	bufferSize, numReqPerCycle int,
	bottomUnit messaging.RemotePort,
) *rob.Comp {
	spec := rob.DefaultSpec()
	spec.Freq = b.freq
	spec.BufferSize = bufferSize
	spec.NumReqPerCycle = numReqPerCycle
	spec.Bottom = bottomUnit

	robComp := modeling.MakeBuilder[*rob.Comp](spec).WithSimulation(b.simulation).
		Build(name)

	// v4 ROB ports were 2*NumReqPerCycle deep; the control port was 1 deep.
	b.buildPort(robComp, "Top", 2*numReqPerCycle)
	b.buildPort(robComp, "Bottom", 2*numReqPerCycle)
	b.buildPort(robComp, "Control", ctrlPortBufSize)

	return robComp
}

func (b *Builder) vectorROBPorts(i int) (messaging.Port, messaging.Port) {
	if len(b.sa.L1VBatchROBs) != 0 {
		ports := b.sa.L1VBatchROBs[i].Ports
		return ports.Top, ports.Bottom
	}
	ports := b.sa.L1VROBs[i].Ports
	return ports.Top, ports.Bottom
}

func (b *Builder) buildL1VReorderBuffers() {
	for i := 0; i < b.numCUs; i++ {
		name := fmt.Sprintf("%s.L1VROB[%d]", b.name, i)
		if b.texture != (cu.TextureSpec{}) {
			spec := vectorrob.DefaultSpec()
			spec.Freq, spec.BufferSize, spec.NumReqPerCycle = b.freq, 512, b.texture.BatchWidth
			spec.Bottom = b.sa.L1VBatchATs[i].Ports.Top.AsRemote()
			r := modeling.MakeBuilder[*vectorrob.Comp](spec).WithSimulation(b.simulation).Build(name)
			replyDepth := 2 * spec.NumReqPerCycle
			b.buildDirectionalPort(r, "Top", vectorROBRequestDepth, replyDepth)
			b.buildDirectionalPort(r, "Bottom", replyDepth, vectorROBRequestDepth)
			b.buildPort(r, "Control", ctrlPortBufSize)
			b.sa.L1VBatchROBs = append(b.sa.L1VBatchROBs, r)
			continue
		}
		robComp := b.buildROB(name, 512, 32,
			b.sa.L1VATs[i].Ports.Top.AsRemote())
		b.sa.L1VROBs = append(b.sa.L1VROBs, robComp)
	}
}

func (b *Builder) buildAT(
	name string,
	numReqPerCycle int,
	memMapper, transMapper *mem.AddressMapper,
) *addresstranslator.Comp {
	spec := addresstranslator.DefaultSpec()
	spec.Freq = b.freq
	spec.DeviceID = b.gpuID
	spec.Log2PageSize = b.log2PageSize
	spec.NumReqPerCycle = numReqPerCycle
	spec.Bottom = *memMapper
	spec.Translation = *transMapper

	at := modeling.MakeBuilder[*addresstranslator.Comp](spec).WithSimulation(b.simulation).
		Build(name)

	// v4 AT data ports were NumReqPerCycle deep; the control port was 1 deep.
	b.buildPort(at, "Top", numReqPerCycle)
	b.buildPort(at, "Bottom", numReqPerCycle)
	b.buildPort(at, "Translation", numReqPerCycle)
	b.buildPort(at, "Control", ctrlPortBufSize)

	return at
}

func (b *Builder) vectorATPorts(i int) (messaging.Port, messaging.Port, messaging.Port) {
	if len(b.sa.L1VBatchATs) > 0 {
		p := b.sa.L1VBatchATs[i].Ports
		return p.Top, p.Bottom, p.Translation
	}
	p := b.sa.L1VATs[i].Ports
	return p.Top, p.Bottom, p.Translation
}

// A store payload meets its address at the L1 data banks: the AT-to-L1 link,
// the directory, and the bank latency with its queue cycle after translation.
func (b *Builder) l1vStoreBankLatency() int {
	bank := 20
	if b.l1vBankLatency > 0 {
		bank = b.l1vBankLatency
	}
	const link, directory, queue = 1, 2, 1
	return link + directory + bank + queue
}

func (b *Builder) buildL1VAddressTranslators() {
	for i := 0; i < b.numCUs; i++ {
		name := fmt.Sprintf("%s.L1VAddrTrans[%d]", b.name, i)
		tlbTop, _, _ := b.sa.VectorTLBPorts(i)
		if b.texture != (cu.TextureSpec{}) {
			spec := vectorat.DefaultSpec()
			spec.Freq, spec.DeviceID = b.freq, b.gpuID
			spec.Log2LineSize, spec.Log2PageSize = b.log2VectorCacheLineSize, b.log2PageSize
			spec.BatchWidth = b.texture.BatchWidth
			spec.StorePairEntries = b.texture.StorePairEntries
			spec.StoreAddressEntries = b.texture.StoreAddressEntries
			spec.StoreDataEntries = b.texture.StoreDataEntries
			spec.StoreDataSerial = b.texture.StoreDataSerial
			spec.StoreLanesPerBeat = b.texture.StoreLanesPerBeat
			if spec.StoreDataSerial {
				spec.StoreBankLatency = b.l1vStoreBankLatency()
			}
			spec.ReadBanks = b.texture.L1ReadBanks
			spec.ReadReplayCycles = b.texture.L1ReadReplayCycles
			spec.Bottom = mem.AddressMapper{Destinations: []messaging.RemotePort{b.sa.TextureCaches[i].Ports.Top.AsRemote()}}
			spec.Translation = mem.AddressMapper{Destinations: []messaging.RemotePort{tlbTop.AsRemote()}}
			at := modeling.MakeBuilder[*vectorat.Comp](spec).WithSimulation(b.simulation).Build(name)
			b.buildPort(at, "Top", 1)
			b.buildPort(at, "Bottom", spec.Width)
			b.buildPort(at, "Translation", spec.Width)
			b.buildPort(at, "Control", ctrlPortBufSize)
			if spec.StorePairEntries > 0 {
				b.buildPort(at, "StoreData[0]", 1)
			}
			b.sa.L1VBatchATs = append(b.sa.L1VBatchATs, at)
			continue
		}
		at := b.buildAT(name, 32,
			&mem.AddressMapper{Destinations: []messaging.RemotePort{b.sa.L1VCaches[i].Ports.Top.AsRemote()}},
			&mem.AddressMapper{Destinations: []messaging.RemotePort{tlbTop.AsRemote()}})
		b.sa.L1VATs = append(b.sa.L1VATs, at)
	}
}

func (b *Builder) buildTLB(
	name string,
	numSets, numWays, numMSHREntry, numReqPerCycle, latency int,
) *tlb.Comp {
	spec := tlb.DefaultSpec()
	spec.Freq = b.freq
	spec.NumSets = numSets
	spec.NumWays = numWays
	spec.NumMSHREntries = numMSHREntry
	spec.NumReqPerCycle = numReqPerCycle
	spec.Latency = latency
	spec.Log2PageSize = b.log2PageSize
	spec.Bottom = *b.l1TLBAddressMapper

	tlbComp := modeling.MakeBuilder[*tlb.Comp](spec).WithSimulation(b.simulation).
		Build(name)

	// v4 TLB data ports were NumReqPerCycle deep; the control port was 1
	// deep.
	b.buildPort(tlbComp, "Top", numReqPerCycle)
	b.buildPort(tlbComp, "Bottom", numReqPerCycle)
	b.buildPort(tlbComp, "Control", ctrlPortBufSize)

	return tlbComp
}

func (b *Builder) buildL1VTLBs() {
	for i := 0; i < b.numCUs; i++ {
		name := fmt.Sprintf("%s.L1VTLB[%d]", b.name, i)
		if b.vectorTLB != nil {
			spec := *b.vectorTLB
			spec.Freq, spec.Log2PageSize, spec.Bottom = b.freq, b.log2PageSize, *b.l1TLBAddressMapper
			comp := modeling.MakeBuilder[*vectortlb.Comp](spec).WithSimulation(b.simulation).Build(name)
			b.buildPort(comp, "Top", spec.NumReqPerCycle)
			b.buildPort(comp, "Bottom", spec.NumReqPerCycle)
			b.buildPort(comp, "Control", ctrlPortBufSize)
			b.sa.VectorTLBs = append(b.sa.VectorTLBs, comp)
			continue
		}
		tlbComp := b.buildTLB(name, b.l1vTLBSets, b.l1vTLBWays, 64, 32, 2)
		b.sa.L1VTLBs = append(b.sa.L1VTLBs, tlbComp)
	}
}

func (b *Builder) buildL1Cache(
	name string,
	spec writethroughcache.Spec,
	mapper *mem.AddressMapper,
) *writethroughcache.Comp {
	spec.Bottom = *mapper
	cache := modeling.MakeBuilder[*writethroughcache.Comp](spec).WithSimulation(b.simulation).
		WithResources(writethroughcache.Resources{
			Storage: mem.MakeStorageBuilder().
				WithSimulation(b.simulation).
				WithCapacity(spec.ByteSize()).
				Build(name + ".Storage"),
		}).
		Build(name)

	// v4 writethrough/writearound cache ports were NumReqPerCycle deep.
	b.buildPort(cache, "Top", spec.NumReqPerCycle)
	b.buildPort(cache, "Bottom", spec.NumReqPerCycle)
	b.buildPort(cache, "Control", spec.NumReqPerCycle)

	return cache
}

func (b *Builder) buildL1VCaches() {
	l1vSize := 16 * mem.KB
	if b.l1vCacheSize > 0 {
		l1vSize = b.l1vCacheSize
	}

	l1vBankLatency := 20
	if b.l1vBankLatency > 0 {
		l1vBankLatency = b.l1vBankLatency
	}

	spec := writethroughcache.DefaultSpec()
	spec.Freq = b.freq
	spec.WritePolicy = "write-around" // v4: writearound package
	spec.BankLatency = l1vBankLatency
	spec.NumBanks = 4
	spec.Log2BlockSize = b.log2VectorCacheLineSize
	spec.NumWays = b.l1vNumWays
	if b.l1vSetIndexing != (cache.SetIndexing{}) {
		spec.SetIndexing = b.l1vSetIndexing
	}
	spec.NumMSHREntries = b.l1vMSHRs
	spec.NumReqPerCycle = 8
	spec.DirectoryWidth = spec.NumReqPerCycle
	if b.l1vTagBanks.Enabled() && b.texture == (cu.TextureSpec{}) {
		spec.TagBanks = b.l1vTagBanks
		spec.DirAdmitWindow = b.l1vTagWindow
		spec.DirAdmitQueueCapacity = b.l1vTagCapacity
		spec.DirPipelineStall = queueing.PipelineStallLastStageBlocking
	}
	spec.BankWidth = spec.NumReqPerCycle
	spec.MaxInFlightRequests = b.l1vReadSlots
	spec.NumSets = int((l1vSize) / (uint64(spec.NumWays) * (1 << spec.Log2BlockSize)))
	spec.DirLatency = 2 // v4 writearound default

	for i := 0; i < b.numCUs; i++ {
		name := fmt.Sprintf("%s.L1VCache[%d]", b.name, i)
		if b.texture != (cu.TextureSpec{}) {
			b.sa.TextureCaches = append(b.sa.TextureCaches, b.buildTextureCache(name, spec))
			continue
		}
		cache := b.buildL1Cache(name, spec, b.l1AddressMapper)
		b.sa.L1VCaches = append(b.sa.L1VCaches, cache)
	}
}

// The texture path retains the geometry and timing of the physical L1 it replaces.
// Its directory and each storage bank accept NumReqPerCycle requests per cycle,
// the same width configured for BankWidth and DirectoryWidth in buildL1VCaches.
func (b *Builder) buildTextureCache(name string, spec writethroughcache.Spec) *vectorcache.Comp {
	cfg := vectorcache.Spec{
		Freq: spec.Freq, Bottom: *b.l1AddressMapper, Log2BlockSize: spec.Log2BlockSize,
		NumSets: spec.NumSets, NumWays: spec.NumWays, NumBanks: spec.NumBanks, SetIndexing: spec.SetIndexing,
		DirLatency: spec.DirLatency, BankLatency: spec.BankLatency, NumReqPerCycle: spec.NumReqPerCycle,
		MaxInFlightRequests: spec.MaxInFlightRequests, NumMSHREntries: spec.NumMSHREntries,
		StoreTarget: b.l1vStoreTarget, ThroughMemory: b.l1vThroughMemory,
		ThroughEntries:     b.l1vThroughEntries,
		PackStoreLines:     b.l1vStoreTarget != "" && spec.Log2BlockSize == 7,
		StoreBufferEntries: b.texture.StoreBufferEntries, SectorIssueInterval: b.texture.StoreSectorInterval,
		StoreAcksPerCycle:  b.texture.StoreAcksPerCycle,
		SetPortStoreCycles: b.texture.SetPortStoreCycles, SetPortReadCycles: b.texture.SetPortReadCycles,
		SetPortTemporalMiss:  b.texture.SetPortTemporalMiss,
		NTReadReturnPipeline: b.texture.NTReadReturnPipeline,
	}
	storage := mem.MakeStorageBuilder().WithSimulation(b.simulation).WithCapacity(cfg.ByteSize()).Build(name + ".Storage")
	l1 := modeling.MakeBuilder[*vectorcache.Comp](cfg).WithSimulation(b.simulation).
		WithResources(vectorcache.Resources{Storage: storage}).Build(name)
	for _, p := range []string{"Top", "Bottom", "Control"} {
		b.buildPort(l1, p, cfg.NumReqPerCycle)
	}
	if len(cfg.ThroughMemory.Destinations) > 0 {
		b.buildPort(l1, "Through[0]", cfg.NumReqPerCycle)
	}
	return l1
}

func (b *Builder) buildL1SReorderBuffer() {
	name := fmt.Sprintf("%s.L1SROB", b.name)
	b.sa.L1SROB = b.buildROB(name, 512, 32,
		b.sa.L1SAT.Ports.Top.AsRemote())
}

func (b *Builder) buildL1SAddressTranslator() {
	name := fmt.Sprintf("%s.L1SAddrTrans", b.name)
	b.sa.L1SAT = b.buildAT(name, 32,
		&mem.AddressMapper{Destinations: []messaging.RemotePort{b.sa.L1SCache.Ports.Top.AsRemote()}},
		&mem.AddressMapper{Destinations: []messaging.RemotePort{b.sa.L1STLB.Ports.Top.AsRemote()}})
}

func (b *Builder) buildL1STLB() {
	name := fmt.Sprintf("%s.L1STLB", b.name)
	b.sa.L1STLB = b.buildTLB(name, 1, 64, 64, 32, 4)
}

func (b *Builder) buildL1SCache() {
	spec := writethroughcache.DefaultSpec()
	spec.Freq = b.freq
	spec.WritePolicy = "write-through" // v4: writethrough package
	spec.BankLatency = 1
	spec.NumBanks = 1
	spec.Log2BlockSize = b.log2CacheLineSize
	spec.NumWays = 4
	spec.NumMSHREntries = 128
	spec.NumReqPerCycle = 32
	spec.DirectoryWidth = spec.NumReqPerCycle
	spec.BankWidth = spec.NumReqPerCycle
	spec.NumSets = int((16 * mem.KB) / (uint64(spec.NumWays) * (1 << spec.Log2BlockSize)))
	spec.MaxInFlightRequests = 16 // v4 writethrough default
	// v4 writethrough had a 0-cycle directory stage. The v5 directory
	// pipeline needs at least 1 stage (a 0-stage pipeline never releases
	// items), so this adds one cycle of directory latency vs v4.
	spec.DirLatency = 1

	name := fmt.Sprintf("%s.L1SCache", b.name)
	b.sa.L1SCache = b.buildL1Cache(name, spec, b.l1AddressMapper)
}

func (b *Builder) buildL1IReorderBuffer() {
	name := fmt.Sprintf("%s.L1IROB", b.name)
	top, _, _ := b.sa.InstructionCachePorts()
	b.sa.L1IROB = b.buildROB(name, 128, 4, top.AsRemote())
}

func (b *Builder) buildL1IAddressTranslator() {
	name := fmt.Sprintf("%s.L1IAddrTrans", b.name)
	b.sa.L1IAT = b.buildAT(name, 16,
		b.l1AddressMapper,
		&mem.AddressMapper{Destinations: []messaging.RemotePort{b.sa.L1ITLB.Ports.Top.AsRemote()}})
}

func (b *Builder) buildL1ITLB() {
	name := fmt.Sprintf("%s.L1ITLB", b.name)
	b.sa.L1ITLB = b.buildTLB(name, 1, 64, 4, 4, 4)
}

func (b *Builder) buildL1ICache() {
	name := fmt.Sprintf("%s.L1ICache", b.name)
	if b.instCache != nil {
		b.sa.InstCache = b.buildInstructionCache(name, *b.instCache)
		return
	}

	spec := writethroughcache.DefaultSpec()
	spec.Freq = b.freq
	spec.WritePolicy = "write-through" // v4: writethrough package
	spec.BankLatency = 1
	if b.l1iBankLatency > 0 {
		spec.BankLatency = b.l1iBankLatency
	}
	spec.NumBanks = 1
	spec.Log2BlockSize = b.log2CacheLineSize
	spec.NumWays = b.l1iNumWays
	spec.NumMSHREntries = 16
	spec.NumReqPerCycle = 4
	spec.DirectoryWidth = spec.NumReqPerCycle
	spec.BankWidth = spec.NumReqPerCycle
	spec.NumSets = int(b.l1iCacheSize / (uint64(spec.NumWays) * (1 << spec.Log2BlockSize)))
	spec.MaxInFlightRequests = 16 // v4 writethrough default
	// v4 writethrough had a 0-cycle directory stage. The v5 directory
	// pipeline needs at least 1 stage (a 0-stage pipeline never releases
	// items), so this adds one cycle of directory latency vs v4.
	spec.DirLatency = 1

	b.sa.L1ICache = b.buildL1Cache(name, spec,
		&mem.AddressMapper{Destinations: []messaging.RemotePort{b.sa.L1IAT.Ports.Top.AsRemote()}})
}

func (b *Builder) buildInstructionCache(name string, spec instcache.Spec) *instcache.Comp {
	if b.instPrefetchLines > 0 {
		panic("shaderarray: an instruction cache that reads ahead excludes compute-unit prefetch")
	}
	spec.Freq = b.freq
	spec.Bottom = mem.AddressMapper{Destinations: []messaging.RemotePort{b.sa.L1IAT.Ports.Top.AsRemote()}}
	storage := mem.MakeStorageBuilder().WithSimulation(b.simulation).
		WithCapacity(spec.Lines.ByteSize()).Build(name + ".Storage")
	l1i := modeling.MakeBuilder[*instcache.Comp](spec).WithSimulation(b.simulation).
		WithResources(instcache.Resources{Storage: storage}).Build(name)
	// The lower port holds a whole read-ahead window with its fetched line.
	b.buildPort(l1i, "Top", spec.NumReqPerCycle)
	b.buildPort(l1i, "Bottom", max(spec.NumReqPerCycle, spec.Lines.ReadAheadLines+1))
	b.buildPort(l1i, "Control", spec.NumReqPerCycle)

	return l1i
}

// WithAtomicWindow sets the per-wave capacity for pipelined atomic packets.
func (b Builder) WithAtomicWindow(n int, d *scalaratomic.Directory) Builder {
	b.atomicDirectory = d
	b.atomicWindow = n
	return b
}

// WithCoherentScalar supplies a shared destination for device-scope scalar operations.
func (b Builder) WithCoherentScalar(dst messaging.RemotePort) Builder {
	b.coherentScalar = dst
	return b
}
