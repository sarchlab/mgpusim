// Package cdna assembles the GPU and network shared by CDNA device presets.
package cdna

import (
	"fmt"
	"slices"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache"
	writethroughcache "github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/datamover"
	"github.com/sarchlab/akita/v5/mem/simplebankedmemory"
	"github.com/sarchlab/akita/v5/mem/vm/addresstranslator"
	"github.com/sarchlab/akita/v5/mem/vm/mmu"
	"github.com/sarchlab/akita/v5/mem/vm/pagetablemmu"
	"github.com/sarchlab/akita/v5/mem/vm/tlb"
	monitoring2 "github.com/sarchlab/akita/v5/monitoring"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/queueing"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/emu/cdna3"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/gpubuilder"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/shaderarray"
	"github.com/sarchlab/mgpusim/v5/amd/sampling"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/hws"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/instcache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/l2cache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
	"github.com/sarchlab/mgpusim/v5/amd/timing/rdma"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectortlb"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// NumXCD is the number of compute dies in the shared CDNA topology.
const NumXCD = 8

// Each I/O die backs two HBM stacks, each with sixteen MALL channels.
// Channel numbers below are address-stripe indices; the low stripes rotate
// over I/O dies. AMD documents the geometry, not the physical address hash.
const (
	numIODs          = 4
	stacksPerIOD     = 2
	channelsPerStack = 16
	l2SlicesPerXCD   = 16
)

func (b *Builder) memoryStackName(channel int) string {
	return fmt.Sprintf("%s.IOD[%d].HBM[%d]", b.name, channel%numIODs, channel/numIODs/channelsPerStack)
}

// Port buffer sizes.
const (
	cpPortBufSize      = 4096
	rdmaPortBufSize    = 128
	dramTopPortBufSize = 1024 // v4: WithTopPortBufferSize(1024)
	l2TLBPortBufSize   = 1024
	ctrlPortBufSize    = 1
	l2CachePortBufSize = 128 // v4 writeback: 2 * NumReqPerCycle(64)
)

// Device holds the hardware parameters supplied by each CDNA preset.
// Cache sizes and DRAMSize are in bytes. L2CacheSize is per XCD.
type Device struct {
	// InstructionTranslationProbe enables an experimental instruction-only
	// timing model. Both CDNA presets leave it off.
	InstructionTranslationProbe bool

	NumACEs             int
	QueuesPerACE        int
	QueueStartXCD       int
	FirstSE             int // Index in issue order.
	FirstDelayNS        [NumXCD]uint64
	ReuseDelayNS        [NumXCD]uint64
	CUsPerSE            [4]int // In issue order. Zero selects the shader-array stride.
	ISA                 arch.Type
	Freq                timing.Freq
	NumCUPerShaderArray int // Maximum width. A pair at an SE boundary may have one active CU.
	NumShaderArray      int
	Log2PageSize        uint64
	L2CacheSize         uint64
	L2Freq              timing.Freq
	L2BankLatency       int
	MALLCacheSize       uint64
	MALLBankLatency     int
	MALLMSHREntries     int // Per channel. Zero keeps 512 outstanding fills.
	MALLDirIssueWindow  int // Directory output entries visible to arbitration. Zero keeps FIFO.
	DRAMSize            uint64
	HBMFreq             timing.Freq
	HBMPipelineDepth    int
}

// Builder assembles one CDNA GPU for timing simulation.
type Builder struct {
	aqlPrefetch       int
	aqlHost           bool
	device            Device
	atomicPacketWidth int
	coherentScalar    *scalaratomic.Comp
	coherentATs       []*addresstranslator.Comp
	texture           cu.TextureSpec
	issueTiming       cu.IssueTimingSpec
	sampler           *sampling.SampledEngine
	simulation        *simulation.Simulation
	monitor           *monitoring2.Monitor

	gpuID                          uint64
	name                           string
	l2DirIssueWindow               int
	profilerPass                   bool
	xcdSkew                        bool
	firstCU                        [NumXCD][4]int
	numMemoryBank                  int
	log2CacheLineSize              uint64
	log2DataCacheLineSize          uint64
	log2MemoryBankInterleavingSize uint64
	channelHash                    bool
	memAddrOffset                  uint64
	globalStorage                  *mem.Storage
	translation                    messaging.RemotePort
	walkerSpec                     *pagetablemmu.Spec
	walker                         *pagetablemmu.Comp
	rdmaAddressMapper              mem.AddressMapper
	driverPort                     messaging.RemotePort
	pageMigration                  gpubuilder.PageMigrationConfig

	gpu                *gpubuilder.GPU
	cp                 *cp.Comp
	schedulers         []*hws.Comp
	rdmaEngine         *rdma.Comp
	hostMover          *datamover.Comp
	dataMover          *datamover.Comp
	sas                []*shaderarray.ShaderArray
	l2Caches           []*l2cache.Comp
	malls              []*writethroughcache.Comp
	lineAdapters       []*lineadapter.Comp
	storeLinks         []*lineadapter.Comp
	l2TLBs             []*tlb.Comp
	drams              []*simplebankedmemory.Comp
	internalConn       *directconnection.Connection
	l2ToMALLConnection *directconnection.Connection

	xcdL2              [NumXCD]mem.AddressMapper
	xcdStores          [NumXCD]mem.AddressMapper
	walkerL2           mem.AddressMapper
	sharedMemory       mem.AddressMapper
	writeDirectory     *xcd.Directory
	l1TLBAddressMapper *mem.AddressMapper
	lowerMemory        *mem.AddressMapper
}

// WithSampler shares the simulation's recoverable wavefront sampling state.
func (b Builder) WithSampler(s *sampling.SampledEngine) Builder { b.sampler = s; return b }

// Device returns a copy of the current device parameters, including overrides.
func (b Builder) Device() Device { return b.device }

// MakeBuilder configures the shared CDNA pipeline for a device.
func MakeBuilder(device Device) Builder {
	if !device.ISA.IsCDNA() {
		panic("cdna: expected a CDNA instruction set")
	}
	if device.MALLMSHREntries < 0 || device.MALLDirIssueWindow < 0 {
		panic("cdna: MALL fill capacity and issue window must be non-negative")
	}
	b := Builder{
		device:            device,
		atomicPacketWidth: 8,
		numMemoryBank:     numIODs * stacksPerIOD * channelsPerStack,
		channelHash:       true,
		issueTiming:       issueTimingSpec(),
		texture: cu.TextureSpec{
			// wide_memory, sustained_memory and the lane-permutation probe: loads and
			// stores of two to four dwords per lane issue four consecutive lanes
			// together, and a stream of one-beat store batches keeps one batch per
			// cycle (32 addresses can wait for their data, 16 payloads behind a
			// held data exit).
			WideQuads: true, DescendingGroups: true,
			StorePairEntries: 1, StoreAddressEntries: 32, StoreDataEntries: 6,
			StoreDataWaitEntries: 16,
			TALatency:            25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 16,
			L1ReadBanks: 8, L1ReadReplayCycles: 5,
			ReadNoticeAfterHandoff: 76, ReadNoticeAfterFirstWrite: 24, ReadNoticeAfterLastWrite: 4, ExtraWordHalfCycles: 3,
			// strided_store on MI300X (docs/mi300x-vector-memory.md): TA busy and data
			// stall give the payload stages, the six-entry payload queue and four
			// lanes per beat; TD busy and stall give one reply per store and the
			// notice; 16-wave throughput gives one sector per cycle on the L1's
			// write port and the acknowledgements. Lane strides of 1 to 256 lines
			// give the port of each L1 set: four cycles for a stored line and two
			// for a line read around the cache (strided_access, non-temporal).
			FairIssue:        true,
			StoreDataLatency: 8, StoreDataSerial: true, StoreLanesPerBeat: 4,
			StoreReply: true, StoreNoticeLatency: 24,
			StoreBufferEntries: 256, StoreSectorInterval: 1, StoreAcksPerCycle: 2,
			SetPortStoreCycles: 4, SetPortReadCycles: 2,
			SetPortTemporalMiss:  true,
			NTReadReturnPipeline: true,
		},
		// KFD GC 9.4.3 cache topology reports 64 B for SQC and MALL,
		// and 128 B for vector L1 and L2.
		log2CacheLineSize:              6,
		log2DataCacheLineSize:          7,
		log2MemoryBankInterleavingSize: 7,
		memAddrOffset:                  0,
	}
	if device.ISA == arch.CDNA3 {
		// Effective return window for SC1 reads through TA. Eight full
		// waves of packed buffer_load_dwordx2 use 128 four-lane quads.
		// Aligned global_load_dwordx2 uses the ordered path instead.
		b.texture.SC1ReadLimit = 128
		// MI300X, one wave streaming global loads or stores. Four NOPs
		// between instructions give 20 cycles per instruction. Replacing
		// just the last NOP with an independent scalar move gives 24.
		// A NOP after the move restores 20. Only that wave loses a turn.
		b.issueTiming.ScalarToVMemCycles = 8
	}
	return b
}

// WithAtomicPacketWidth sets the shared service admission width. Zero
// selects individual lane requests without a virtual write buffer.
func (b Builder) WithAtomicPacketWidth(width int) Builder {
	b.atomicPacketWidth = width
	return b
}

// WithTexture sets the per-CU vector pipeline timing, writeback bandwidth,
// and the admission width of each matching batching ROB.
func (b Builder) WithTexture(spec cu.TextureSpec) Builder {
	b.texture = spec
	return b
}

// WithReadResumption sets the delay from a DS or vector read notice to
// resumed issue and the priority window after a vector read, in CU cycles.
// Set both to zero to disable these two effects.
func (b Builder) WithReadResumption(delay, vectorPriority int) Builder {
	b.issueTiming.ReadResumeCycles = delay
	b.issueTiming.VectorResumePriorityCycles = vectorPriority
	return b
}

// WithMonitor sets the optional dispatch progress monitor.
func (b Builder) WithMonitor(m *monitoring2.Monitor) Builder { b.monitor = m; return b }

// WithSimulation sets the simulation to use.
func (b Builder) WithSimulation(sim *simulation.Simulation) Builder {
	b.simulation = sim
	return b
}

// WithGPUID sets the GPU ID to use.
func (b Builder) WithGPUID(id uint64) gpubuilder.GPUBuilder {
	b.gpuID = id
	return b
}

// WithFreq sets the frequency that the GPU works at.
func (b Builder) WithFreq(freq timing.Freq) Builder {
	b.device.Freq = freq
	return b
}

// WithChannelHash enables or disables the modeled XOR channel selection
// for the standard 128 channels and 128-byte stripes. Other geometries
// keep modulo interleaving. The private L2 slice mapping is independent.
func (b Builder) WithChannelHash(enabled bool) Builder {
	b.channelHash = enabled
	return b
}

// WithLog2MemoryBankInterleavingSize sets the log2 memory bank interleaving
// size.
func (b Builder) WithLog2MemoryBankInterleavingSize(size uint64) Builder {
	b.log2MemoryBankInterleavingSize = size
	return b
}

// WithLog2CacheLineSize overrides both the vector/L2 and instruction/scalar/MALL
// log2 line sizes, giving callers a uniform geometry.
func (b Builder) WithLog2CacheLineSize(size uint64) Builder {
	b.log2CacheLineSize = size
	b.log2DataCacheLineSize = size
	return b
}

// WithLog2PageSize sets the log2 page size.
func (b Builder) WithLog2PageSize(size uint64) Builder {
	b.device.Log2PageSize = size
	return b
}

// WithMemAddrOffset sets the memory address offset.
func (b Builder) WithMemAddrOffset(offset uint64) gpubuilder.GPUBuilder {
	b.memAddrOffset = offset
	return b
}

// WithNumCUPerShaderArray sets the maximum number of CUs per shader array.
func (b Builder) WithNumCUPerShaderArray(numCUPerShaderArray int) Builder {
	b.device.NumCUPerShaderArray = numCUPerShaderArray
	return b
}

// WithNumShaderArray sets the number of shader arrays.
func (b Builder) WithNumShaderArray(numShaderArray int) Builder {
	b.device.NumShaderArray = numShaderArray
	return b
}

// WithL2CacheSize sets the total capacity of each XCD's private L2.
func (b Builder) WithL2CacheSize(size uint64) Builder {
	b.device.L2CacheSize = size
	return b
}

// WithAQLFetch sets the read-ahead window per queue and selects PCIe
// or the local HBM connection for packet reads.
func (b Builder) WithAQLFetch(prefetch int, host bool) Builder {
	b.aqlPrefetch, b.aqlHost = prefetch, host
	return b
}

// WithPlacement sets initial CU cursors in issue order. The measured
// first and reuse delays are optional, independently of CU placement.
func (b Builder) WithPlacement(firstCU [NumXCD][4]int, skew bool) Builder {
	b.firstCU, b.xcdSkew = firstCU, skew
	return b
}

// WithInstructionTranslationProbe controls the empirical code region delays.
func (b Builder) WithInstructionTranslationProbe(on bool) Builder {
	b.device.InstructionTranslationProbe = on
	return b
}

// WithProfilerPass makes every kernel start as it does between two
// instrumented dispatches of a rocprofv3 PMC or ATT pass (see buildCP).
func (b Builder) WithProfilerPass(on bool) Builder {
	b.profilerPass = on
	return b
}

// WithL2DirIssueWindow sets the number of L2 directory output entries visible
// to arbitration. Zero selects the platform preset and one selects FIFO.
func (b Builder) WithL2DirIssueWindow(window int) Builder {
	b.l2DirIssueWindow = window
	return b
}

// WithL2BankLatency sets the L2 cache bank latency in L2 cycles.
func (b Builder) WithL2BankLatency(latency int) Builder {
	b.device.L2BankLatency = latency
	return b
}

// WithMALLCacheSize sets the size of the MALL (Infinity Cache) last-level
// cache.
func (b Builder) WithMALLCacheSize(size uint64) Builder {
	b.device.MALLCacheSize = size
	return b
}

// WithMALLBankLatency sets the MALL cache bank latency in cycles.
func (b Builder) WithMALLBankLatency(latency int) Builder {
	b.device.MALLBankLatency = latency
	return b
}

// WithNumMemoryBank sets the number of shared MALL/HBM channels.
func (b Builder) WithNumMemoryBank(numMemoryBank int) Builder {
	b.numMemoryBank = numMemoryBank
	return b
}

// WithDramSize sets the size of the DRAM.
func (b Builder) WithDramSize(size uint64) Builder {
	b.device.DRAMSize = size
	return b
}

// WithMMU sets the MMU that can provide the ultimate address translation.
func (b Builder) WithMMU(mmu *mmu.Comp) Builder {
	b.walkerSpec = nil
	b.translation = mmu.Ports.Top.AsRemote()
	return b
}

// WithPageTableMMU builds a local walker whose PTE requests use this GPU's
// ordinary L2 banks. The platform configures its pool and fault handler.
func (b Builder) WithPageTableMMU(spec pagetablemmu.Spec) Builder {
	b.walkerSpec = &spec
	return b
}

// WithGlobalStorage sets the global storage.
func (b Builder) WithGlobalStorage(
	globalStorage *mem.Storage,
) Builder {
	b.globalStorage = globalStorage
	return b
}

// WithRDMAAddressMapper sets the RDMA address mapper.
func (b Builder) WithRDMAAddressMapper(
	mapper mem.AddressMapper,
) gpubuilder.GPUBuilder {
	b.rdmaAddressMapper = mapper
	return b
}

// WithDriverPort sets the driver port that the command processor responds
// to.
func (b Builder) WithDriverPort(
	port messaging.RemotePort,
) gpubuilder.GPUBuilder {
	b.driverPort = port
	return b
}

// WithPageMigration sets how the GPU takes part in page migration: the
// access counters of its RDMA engine and its data mover. It is optional: a
// GPU that is built without it counts nothing and has no migration mover.
func (b Builder) WithPageMigration(
	cfg gpubuilder.PageMigrationConfig,
) gpubuilder.GPUBuilder {
	b.pageMigration = cfg
	return b
}

// Build builds the hardware platform.
func (b Builder) Build(name string) *gpubuilder.GPU {
	b.name = name
	// All bytes in one L2 line must belong to its bank and backing MALL.
	if b.log2MemoryBankInterleavingSize < b.log2DataCacheLineSize {
		panic("cdna: memory-bank interleaving must cover a complete L2 line")
	}

	if b.device.NumShaderArray < NumXCD || b.device.NumShaderArray%NumXCD != 0 {
		panic("cdna: shader arrays must partition evenly across the eight XCDs")
	}
	b.configureMemoryRouting()
	b.l1TLBAddressMapper = &mem.AddressMapper{}

	// Build order is bottom-up so the mappers the shader arrays snapshot at
	// build time (the v5 caches inline the mapper contents into their Spec)
	// are fully populated before the shader arrays are built.
	b.buildDRAMControllers()
	b.buildMALL()
	b.buildL2Caches()
	b.buildHostMover()
	b.buildDataMover()
	b.buildRDMAEngine()
	if b.walkerSpec != nil {
		spec := *b.walkerSpec
		spec.Memory = b.walkerL2
		spec.Log2PageSize = uint(b.device.Log2PageSize)
		b.walker = gpubuilder.BuildLocalPageTableMMU(b.simulation, name+".GMMU", spec, b.log2DataCacheLineSize)
		b.translation = b.walker.Ports.Top.AsRemote()
	}
	b.buildL2TLB()
	b.buildCoherentScalar()
	b.buildSAs()
	b.buildCP()

	b.connectCP()
	b.connectL2AndMALL()
	b.connectMALLAndDRAM()
	b.connectL1ToL2()
	b.connectL1TLBToL2TLB()

	b.populateGPU()

	return b.gpu
}

func (b *Builder) configureMemoryRouting() {
	router := mem.AddressMapper{InterleavingSize: 1 << b.log2MemoryBankInterleavingSize,
		RangeLow: b.memAddrOffset, RangeHigh: b.memAddrOffset + b.device.DRAMSize,
		Fallback: messaging.RemotePort(b.name + ".RDMA.RDMARequestInside")}
	sliceMasks := b.l2SliceMasks()
	for die := range b.xcdL2 {
		b.xcdL2[die] = router
		b.xcdL2[die].XORMasks = sliceMasks
	}
	b.walkerL2 = router
	if len(sliceMasks) > 0 {
		// Preserve the walker's original three XCD bits above the
		// four independently selected slice bits.
		b.walkerL2.XORMasks = append(sliceMasks[:len(sliceMasks):len(sliceMasks)], 1<<4, 1<<5, 1<<6)
	}
	b.sharedMemory = router
	b.sharedMemory.XORMasks = b.channelRouting().XORMasks
	// A written sector is one MALL line; one XCD's L2 holds l2CacheSize of lines.
	b.writeDirectory = xcd.NewDirectory(b.simulation, b.name+".L2ReleaseDirectory", NumXCD,
		1<<b.log2DataCacheLineSize, router.InterleavingSize).
		WithPresence(1<<b.log2CacheLineSize, int(b.device.L2CacheSize>>b.log2DataCacheLineSize))

	b.writeDirectory.SetSliceXORMasks(sliceMasks)
}

// buildPort creates a port instance for a declared port and assigns it to
// the component.
func (b *Builder) buildPort(
	comp interface{ BindPort(string, messaging.Port) },
	name string,
	bufSize int,
) messaging.Port {
	port := twowaybuffered.MakeBuilder().
		WithSimulation(b.simulation).
		WithSpec(twowaybuffered.Spec{IncomingCapacity: bufSize, OutgoingCapacity: bufSize}).
		Build()
	comp.BindPort(name, port)

	return port
}

func (b *Builder) populateGPU() {
	b.gpu = &gpubuilder.GPU{
		Name:                 b.name,
		PageTableMMU:         b.walker,
		CommandProcessor:     b.cp,
		HostCopyPort:         b.hostMover.Ports.Outside,
		CommandProcessorPort: b.cp.Ports.ToDriver,
		RDMARequestPort:      b.rdmaEngine.Ports.RDMARequestOutside,
		RDMADataPort:         b.rdmaEngine.Ports.RDMADataOutside,
		PageMigrationPort:    b.cp.Ports.PageMigration,
		AccessCounterPort:    b.rdmaEngine.Ports.AccessCounter,
		MigrationDataPort:    b.rdmaEngine.Ports.MigrationOutside,
		// The vector L1 and L2 line, or the instruction, scalar and MALL line
		// when that is larger.
		CacheLineBytes: uint64(1) << max(b.log2CacheLineSize, b.log2DataCacheLineSize),
	}

	if b.aqlPrefetch > 0 && b.aqlHost {
		b.gpu.QueuePort = b.cp.Ports.ToQueue[0]
	}
	if b.dataMover != nil {
		b.gpu.DataMoverPort = b.dataMover.Ports.Outside
	}

	for _, l2TLB := range b.l2TLBs {
		b.gpu.TranslationPorts = append(b.gpu.TranslationPorts,
			l2TLB.Ports.Bottom)
	}
}

func (b *Builder) connectCP() {
	b.internalConn = directconnection.NewConnection(b.name+".InternalConn", b.simulation, b.device.Freq)

	b.internalConn.BindPort(b.cp.Ports.ToHostMover)
	b.internalConn.BindPort(b.cp.Ports.ToCaches)
	b.internalConn.BindPort(b.cp.Ports.ToCUs)
	for _, port := range b.coherentScalar.Ports.Control {
		b.internalConn.BindPort(port)
	}
	b.internalConn.BindPort(b.cp.Ports.ToRDMA)
	b.internalConn.BindPort(b.cp.Ports.ToTranslation)
	b.internalConn.BindPort(b.cp.Ports.ToDataMover)

	if b.dataMover != nil {
		b.internalConn.BindPort(b.dataMover.Ports.Top)
		b.internalConn.BindPort(b.dataMover.Ports.Control)
	}

	rdmaCtrlPort := b.rdmaEngine.Ports.Ctrl
	b.internalConn.BindPort(rdmaCtrlPort)

	b.internalConn.BindPort(b.hostMover.Ports.Top)
	b.internalConn.BindPort(b.hostMover.Ports.Control)

	b.connectCPWithCUs()
	b.connectCPWithCaches()
	b.connectCPWithMigrationPeers()
	b.connectCPWithDRAMControllers()
}

func (b *Builder) connectCPWithCUs() {
	arraysPerXCD := len(b.sas) / len(b.cp.Ports.XCDDispatch)
	for xcd, port := range b.cp.Ports.XCDDispatch {
		link := directconnection.NewConnection(fmt.Sprintf("%s.XCD[%d].Dispatch", b.name, xcd),
			b.simulation, b.device.Freq)
		scheduler := b.schedulers[xcd]
		control := directconnection.NewConnection(fmt.Sprintf("%s.XCD[%d].Launch", b.name, xcd), b.simulation, b.device.Freq)
		control.BindPort(port)
		control.BindPort(scheduler.Ports.ToCP)
		link.BindPort(scheduler.Ports.ToCUs)
		for _, sa := range b.sas[xcd*arraysPerXCD : (xcd+1)*arraysPerXCD] {
			for _, cuComp := range sa.CUs {
				link.BindPort(cuComp.Ports.Top)
			}
		}
	}
}

func (b *Builder) connectCPWithCaches() {
	for _, sa := range b.sas {
		for i := range sa.CUs {
			_, _, ctrlPort := sa.VectorCachePorts(i)
			b.internalConn.BindPort(ctrlPort)
		}

		l1sCtrlPort := sa.L1SCache.Ports.Control
		b.internalConn.BindPort(l1sCtrlPort)

		_, _, l1iCtrlPort := sa.InstructionCachePorts()
		b.internalConn.BindPort(l1iCtrlPort)
	}

	for _, c := range b.l2Caches {
		ctrlPort := c.Ports.Control
		b.internalConn.BindPort(ctrlPort)
	}

	// Host writes to HBM invalidate matching lines in the write-through MALL.
	for _, c := range b.malls {
		b.internalConn.BindPort(c.Ports.Control)
	}
}

// connectCPWithDRAMControllers binds unused DRAM control ports for lifecycle validation.
func (b *Builder) connectCPWithDRAMControllers() {
	for _, dramComp := range b.drams {
		ctrlPort := dramComp.Ports.Control
		b.internalConn.BindPort(ctrlPort)
	}
}

func (b *Builder) connectL1ToL2() {
	l1ToL2Conn := directconnection.NewConnection(b.name+".L1ToL2", b.simulation, b.device.Freq)

	if b.walker != nil {
		l1ToL2Conn.BindPort(b.walker.Ports.Memory)
	}
	l1ToL2Conn.BindPort(b.rdmaEngine.Ports.RDMARequestInside)
	for _, link := range b.storeLinks {
		l1ToL2Conn.BindPort(link.Ports.Top)
		l1ToL2Conn.BindPort(link.Ports.Bottom)
	}

	for _, l2 := range b.l2Caches {
		l1ToL2Conn.BindPort(l2.Ports.Top)
	}

	for _, sa := range b.sas {
		for i := range sa.CUs {
			_, bottom, _ := sa.VectorCachePorts(i)
			l1ToL2Conn.BindPort(bottom)
		}

		l1ToL2Conn.BindPort(sa.L1SCache.Ports.Bottom)
		// The instruction path egress to L2 is the L1I address translator's
		// bottom port (the L1I cache sits above its AT).
		l1ToL2Conn.BindPort(sa.L1IAT.Ports.Bottom)
	}
}

func (b *Builder) connectL2AndMALL() {
	b.l2ToMALLConnection = directconnection.NewConnection(b.name+".L2ToMALL", b.simulation, b.device.Freq)

	for _, l2 := range b.l2Caches {
		b.l2ToMALLConnection.BindPort(l2.Ports.Bottom)
	}

	for _, sa := range b.sas {
		for _, l1 := range sa.TextureCaches {
			for _, port := range l1.Ports.Through {
				b.l2ToMALLConnection.BindPort(port)
			}
		}
	}

	for _, adapter := range b.lineAdapters {
		b.l2ToMALLConnection.BindPort(adapter.Ports.Top)
		b.l2ToMALLConnection.BindPort(adapter.Ports.Bottom)
	}

	for _, mall := range b.malls {
		topPort := mall.Ports.Top
		b.l2ToMALLConnection.BindPort(topPort)
	}

	b.l2ToMALLConnection.BindPort(b.rdmaEngine.Ports.RDMADataInside)
	for _, at := range b.coherentATs {
		b.l2ToMALLConnection.BindPort(at.Ports.Bottom)
	}

	// Page copies go around the L2 on both ends but still go
	// through the MALL: the data mover of this GPU writes
	// the MALL, and those of the other GPUs read it through the RDMA
	// engine. The MALL stays coherent with DRAM (write-through).
	if b.dataMover != nil {
		b.l2ToMALLConnection.BindPort(b.dataMover.Ports.Inside)
	}

	b.l2ToMALLConnection.BindPort(b.rdmaEngine.Ports.MigrationInside)
	if b.walker != nil {
		local := directconnection.NewConnection(b.name+".Translation", b.simulation, b.device.Freq)
		local.BindPort(b.walker.Ports.Top)
		for _, t := range b.l2TLBs {
			local.BindPort(t.Ports.Bottom)
		}
	}
}

func (b *Builder) connectMALLAndDRAM() {
	// Each HBM channel retains its own endpoint and bank pipeline. A shared
	// direct connection lets the host mover address channels on every die.
	conn := directconnection.NewConnection(b.name+".MALLToHBM", b.simulation, b.device.Freq)
	conn.BindPort(b.hostMover.Ports.Inside)
	if b.aqlPrefetch > 0 && !b.aqlHost {
		conn.BindPort(b.cp.Ports.ToQueue[0])
	}
	for channel, mall := range b.malls {
		conn.BindPort(mall.Ports.Bottom)
		conn.BindPort(b.drams[channel].Ports.Top)
	}
}

func (b *Builder) connectL1TLBToL2TLB() {
	tlbConn := directconnection.NewConnection(b.name+".L1TLBToL2TLB", b.simulation, b.device.Freq)

	tlbConn.BindPort(b.l2TLBs[0].Ports.Top)
	for _, at := range b.coherentATs {
		tlbConn.BindPort(at.Ports.Translation)
	}
	tlbConn.BindPort(b.cp.Ports.ToKernelObjectTLB[0])

	for _, sa := range b.sas {
		for i := range sa.CUs {
			_, bottom, _ := sa.VectorTLBPorts(i)
			tlbConn.BindPort(bottom)
		}

		tlbConn.BindPort(sa.L1STLB.Ports.Bottom)
		tlbConn.BindPort(sa.L1ITLB.Ports.Bottom)
	}
}

func (b *Builder) makeALU() emu.ALU {
	if b.device.ISA == arch.CDNA4 {
		return cdna3.NewCDNA4ALU(nil)
	}
	return cdna3.NewALU(nil)
}

func (b *Builder) buildSAs() {
	// The conventional vector path includes the address and return timing in
	// its calibrated L1 delay. TA/TD model those stages explicitly.
	l1vBankLatency, l1vReadSlots := 85, 512
	if b.texture != (cu.TextureSpec{}) {
		// A packed dwordx4 read uses one slot for each 64 B quad, even
		// when two quads share a 128 B request. Model a 22 KiB window
		// for this stream. SC1 reads bypass the separate fill MSHRs.
		l1vBankLatency, l1vReadSlots = 13, 352
	}

	saBuilder := shaderarray.MakeBuilder().WithSampler(b.sampler).
		WithCoherentScalar(b.coherentScalar.Ports.Top.AsRemote()).
		WithAtomicWindow(b.atomicWindow(), b.coherentScalar.Resources.Directory).
		WithSimulation(b.simulation).
		WithFreq(b.device.Freq).
		WithGPUID(b.gpuID).
		WithLog2CacheLineSize(b.log2CacheLineSize).
		WithLog2VectorCacheLineSize(b.log2DataCacheLineSize).
		WithLog2PageSize(b.device.Log2PageSize).
		WithL1TLBAddressMapper(b.l1TLBAddressMapper).
		// Share the CDNA pipeline and select the device ISA.
		WithALUBuilder(b.makeALU).
		// Decode with CDNA semantics so FLAT/GLOBAL SADDR addressing is
		// resolved correctly (the default disassembler decodes as GCN3, which
		// mis-handles SADDR=0 -> wrong address / "page not found").
		WithDecoderBuilder(func() emu.Decoder {
			d := insts.NewDisassembler()
			d.IsCDNA3 = b.device.ISA == arch.CDNA3
			d.IsCDNA4 = b.device.ISA == arch.CDNA4
			return d
		}).
		WithWfPoolSize(8).
		WithVGPRCount([]int{32768, 32768, 32768, 32768}).
		WithNumSinglePrecisionUnits(16).
		WithTexture(b.texture).
		// Conventional vector timing when the caller explicitly disables TA/TD.
		WithVecMemInstPipelineStages(2).
		WithVecMemTransPipelineStages(4).
		WithVecMemTransPipelineWidth(8).
		WithCUMemPipelineBufferSize(64).
		WithMaxCoalescingPenalty(3).
		WithL1VCacheSize(32*mem.KB).
		WithL1VReadCapacity(l1vReadSlots, 256).
		// Model 64 ways (four sets), following the adjacent-generation design.
		WithL1VNumWays(64).
		WithL1VSetIndexing(cache.SetIndexing{Mapping: cache.SetMappingModulo, LineStride: 1}).
		// Independent pages can overlap. A repeated pending page holds
		// younger lookups until replay. See docs/mi300x-vector-memory.md.
		WithVectorTLB(vectortlb.Spec{
			NumSets: 1, NumWays: 32, NumMSHREntries: 24, NumReqPerCycle: 32,
			Latency: 2, LookupWidth: 1, MissIssueInterval: 5, ReplayLatency: 8,
		}).
		WithL1VTagBanks(cache.TagBanks{NumBanks: 2, PortsPerBank: 1, Mapping: cache.TagBankMappingModulo}, 2, 32).
		WithL1VBankLatency(l1vBankLatency).
		WithMemPipelineBufferSize(64).
		WithRegisterScoreboard(true).
		// instruction_cost on MI300X: a wavefront issues one instruction every
		// 4 cycles whatever the instruction, f64 included, and a dependent
		// instruction is not delayed. A CU accepts one SIMD instruction per
		// clock, so its four SIMDs take turns. A VALU instruction is one
		// operand stage and four execute cycles; the last one overlaps the
		// operand stage of the wavefront's next instruction.
		// instruction_cost at 512 and 1024 threads per block, with two and
		// four wavefronts on a SIMD: in its turn a SIMD issues two VALU
		// instructions that read two 32-bit vector registers (v_add_f32,
		// v_mul_lo_u32), or one v_fma_f32 or v_mov_b64, and any number of
		// s_nop. Mixed turns are configured below.
		WithIssueRotation(true).
		WithVALUIssueOverlap(true).
		WithUniformVALUCycles(true).
		// An MFMA occupies its SIMD's matrix core for four cycles per pass
		// (MI300 ISA guide). The 16 fp16 and 32 fp32 cycles of the 16x16
		// forms bound the hipBLASLt GEMMs measured on MI300X at 1680 MHz:
		// 0.80 and 0.94 of the kernel time at most.
		WithMatrixCoreTiming(true)
	saBuilder = b.withInstructionFetch(saBuilder).
		// A conditional branch on SCC issues no earlier than 8 cycles after the
		// scalar ALU instruction before it: one idle turn after s_cmp. The
		// same wait holds s_setpc_b64 after the scalar ALU instructions that
		// compute its target; instruction_pointer_chase hops (three scalar ALU
		// instructions and s_setpc_b64) take 40 to 42 cycles on MI300X at
		// every footprint, against 32 without the wait.
		WithSCCToBranchCycles(8).
		WithIssueTiming(b.issueTiming).
		// With that wait a hop takes 36 cycles, nine of the 4-cycle issue
		// turns in which instruction_cost shows MI300X to issue (36, 40 and
		// 48 cycles for loops of 1, 2 and 4 s_add_u32; 20 more for every
		// taken s_branch). The large sequential chases converge to 40.0 to
		// 40.3 cycles a hop: ten turns. The scalar ALU instructions and the
		// direct branch are fitted elsewhere, which leaves the turn to the
		// indirect jump, whose target comes from SGPRs when it executes and
		// not from the instruction. Which of its stages takes the turn is not
		// measured; the model requests the target block one turn later.
		WithIndirectJumpFetchCycles(4)

	widths := b.device.shaderArrayWidths()
	for i := range b.device.NumShaderArray {
		b.buildSA(saBuilder.WithNumCUs(widths[i%len(widths)]), i)
	}
	b.connectCoherentScalar()
}

func (b *Builder) withInstructionFetch(sa shaderarray.Builder) shaderarray.Builder {
	directFetch := b.device.ISA == arch.CDNA3
	// instruction_cost and loop_wait on MI300X: a wavefront buffers two
	// 32-byte instruction blocks and requests the next block once it has
	// issued the instruction holding the last byte of one, at most one
	// request every 16 cycles. A block that hits in the L1
	// instruction cache reaches the CU 16 cycles after
	// its request and can issue in the cycle after. A taken branch requests
	// its target block 3 cycles after it issues, so the target issues on
	// the SIMD's turn 20 cycles after the branch. That holds with 16
	// wavefronts on the CU too (s_branch chains cost the same at 64 to
	// 1024 threads per block): of the CU's one block request per cycle, a
	// branch target goes before the blocks that wavefronts read ahead.
	return sa.WithInstBlockFetch(32, instructionBlocksPerWave, 16).
		WithInstructionTranslation(b.instructionTranslationSpec()).
		WithInstructionCache(b.instructionCacheSpec(directFetch)).
		WithDirectInstFetch(directFetch)
}

// These shared CDNA costs are fitted to MI300X branch probes. They do
// not measure the hardware page walk or establish MI355X timings.
func (b *Builder) instructionTranslationSpec() cu.InstructionTranslationSpec {
	if !b.device.InstructionTranslationProbe {
		return cu.InstructionTranslationSpec{}
	}
	return cu.InstructionTranslationSpec{
		PageBits: b.device.Log2PageSize, RegionCycles: 100, WindowCycles: 635, OnlyPartialWindows: true,
	}
}

// Vector-to-scalar results hold up scalar issue even when a different
// SGPR is read. Mask branches wait one more turn. See docs/mi300x-cu-issue.md
// for the matched controls, model assumptions and remaining discrepancies.
func issueTimingSpec() cu.IssueTimingSpec {
	return cu.IssueTimingSpec{
		ReciprocalIssueCycles:      16,
		RealtimeWaitCycles:         40,
		ScalarResultCycles:         20,
		MaskBranchCycles:           24,
		ExecBranchCycles:           8,
		MaskFallthroughCycles:      20,
		ReadResumeCycles:           12,
		AsymmetricVALU:             true,
		VectorResumePriorityCycles: 64,
	}
}

const instructionBlocksPerWave = 2

// instructionCacheSpec is the measured MI300X instruction cache (see
// instcache.Organization) in lines of the configured size: 64 KiB in four
// ways, indexed by the line number folded with the 4 KiB page number, reading
// 16 lines ahead within the page. A hit reaches the CU 16 cycles after
// its request, including the two link cycles on the direct path or five
// cycles with the shared reorder buffer. Both CDNA presets use the same
// per-page fill window inferred from MI300X instruction-fetch measurements.
// See docs/mi300x-cu-issue.md for the evidence and limits of this assumption.
func (b *Builder) instructionCacheSpec(directFetch bool) instcache.Spec {
	const pageLog2 = 12
	spec := instcache.DefaultSpec()
	if directFetch {
		// Direct delivery removes three cycles of shared ROB and link
		// latency. Preserve the measured 16-cycle hit round trip.
		spec.HitLatency = 14
		spec.FillLatency = 12
	}
	// A demand and all its read-ahead lines fit without counting waves.
	// Demands retain priority over speculative reads.
	spec.MaxFillsInFlight = spec.Lines.ReadAheadLines + 1
	spec.Lines.Log2BlockSize = b.log2CacheLineSize
	spec.Lines.NumSets = int(64 * mem.KB >> b.log2CacheLineSize / uint64(spec.Lines.NumWays))
	spec.Lines.IndexFoldShift = pageLog2 - b.log2CacheLineSize

	return spec
}
func (b *Builder) buildSA(saBuilder shaderarray.Builder, i int) {
	saName := fmt.Sprintf("%s.SA[%d]", b.name, i)
	die := i / (b.device.NumShaderArray / NumXCD)
	array := saBuilder.WithL1AddressMapper(&b.xcdL2[die])
	if b.texture != (cu.TextureSpec{}) {
		array = array.WithL1VStoreTarget(b.buildStoreLink(saName, b.xcdStores[die])).
			// Limit concurrent publications independently of the local L2.
			// At roughly 90 GB/s per CU and a 110-120 ns round trip this
			// corresponds to about 80 full lines. The depth is inferred.
			WithL1VThroughMemory(b.sharedMemory, 80)
	}
	sa := array.Build(saName)
	b.writeDirectory.AddInstructionSource(die, sa.L1IAT.Ports.Bottom.AsRemote())
	for _, l1 := range sa.TextureCaches {
		for _, port := range l1.Ports.Through {
			b.writeDirectory.AddWriter(die, port.AsRemote())
		}
	}

	b.sas = append(b.sas, sa)
}

// One 64 B store beat per shader array per cycle. This is a hypothesis
// from the change in per-CU throughput from 107 GB/s on an independent CU
// to 54 GB/s with both CUs active. Reads still use their own return paths.
func (b *Builder) buildStoreLink(name string, l2 mem.AddressMapper) messaging.RemotePort {
	spec := lineadapter.DefaultSpec()
	spec.Freq, spec.Width, spec.LowerMemory = b.device.Freq, 1, l2
	// A complete L2 overwrite needs no read for ownership. Still charge
	// one beat per 64 B, including the second beat of a packed line.
	spec.LowerLineBytes, spec.WriteBeatBytes = 1<<b.log2DataCacheLineSize, 64
	return b.buildStoreAdapter(name+".StoreLink", spec)
}

// Each private L2 slice has one shared store input. The 1050 MHz rate is
// a throughput fit (8.60 TB/s total), see docs/mi300x-streaming-calibration.md.
func (b *Builder) buildStoreInputs(die int) {
	routes := b.xcdL2[die]
	routes.Destinations = make([]messaging.RemotePort, l2SlicesPerXCD)
	for slice, dst := range b.xcdL2[die].Destinations {
		spec := lineadapter.DefaultSpec()
		spec.Freq, spec.Width, spec.Destination = 1050*timing.MHz, 1, dst
		spec.LowerLineBytes, spec.WriteBeatBytes = 1<<b.log2DataCacheLineSize, 64
		name := fmt.Sprintf("%s.XCD[%d].L2StoreInput[%d]", b.name, die, slice)
		routes.Destinations[slice] = b.buildStoreAdapter(name, spec)
	}
	b.xcdStores[die] = routes
}

func (b *Builder) buildStoreAdapter(name string, spec lineadapter.Spec) messaging.RemotePort {
	link := modeling.MakeBuilder[*lineadapter.Comp](spec).WithSimulation(b.simulation).Build(name)
	b.buildPort(link, "Top", 8)
	b.buildPort(link, "Bottom", 8)
	b.storeLinks = append(b.storeLinks, link)
	return link.Ports.Top.AsRemote()
}

// Model the default MI300X geometry only. Keep other cache sizes,
// stripe widths and line sizes on the established indexing policy.
func (b *Builder) pairedL2() bool {
	return b.log2DataCacheLineSize == 7 && b.log2MemoryBankInterleavingSize == 7 && b.device.L2CacheSize == 4*mem.MB
}

// Fold a 57-bit absolute stripe number seven bits at a time. Within
// each aligned window of 128 stripes the high bits permute all 128
// channels. Rows a power of two stripes apart also span the channels.
// The high-bit fold is a hypothesis based on the private L2 slice model.
func foldedStripeMasks() []uint64 {
	masks := make([]uint64, 7)
	for i := range masks {
		for bit := i; bit < 57; bit += 7 {
			masks[i] |= 1 << bit
		}
	}
	return masks
}

// Keep the same routing on the L2 miss, direct MALL and host HBM paths.
func (b *Builder) channelRouting() mem.AddressMapper {
	route := mem.AddressMapper{InterleavingSize: 1 << b.log2MemoryBankInterleavingSize}
	if b.channelHash && b.numMemoryBank == 128 && route.InterleavingSize == 128 {
		route.XORMasks = foldedStripeMasks()
	}
	return route
}

func (b *Builder) l2SliceMasks() []uint64 {
	if !b.pairedL2() {
		return nil
	}
	// Bit zero distinguishes the two halves of a 256-byte pair.
	return foldedStripeMasks()[1:5:5]
}

func (b *Builder) l2SetIndexing() (cache.SetIndexing, []uint64) {
	if b.log2MemoryBankInterleavingSize != b.log2DataCacheLineSize {
		return cache.SetIndexing{Mapping: cache.SetMappingHash}, nil
	}
	if !b.pairedL2() {
		return cache.SetIndexing{Mapping: cache.SetMappingModulo, LineStride: l2SlicesPerXCD}, nil
	}
	// Mix the 128-byte half with A18, A25 and higher bits. Fold seven
	// page bits at a time, rotating only the first three tag bits.
	masks := make([]uint64, 7)
	masks[0] = 1
	for bit := 11; bit < 57; bit += 7 {
		masks[0] |= 1 << bit
	}
	for i, first := range [...]int{13, 14, 12, 15, 16, 17} {
		masks[i+1] = 1<<(5+i) | 1<<first
		for bit := 19 + i; bit < 57; bit += 7 {
			masks[i+1] |= 1 << bit
		}
	}
	return cache.SetIndexing{Mapping: cache.SetMappingXOR}, masks
}

func (b *Builder) buildL2Caches() {
	byteSize := b.device.L2CacheSize / l2SlicesPerXCD

	spec := l2cache.DefaultSpec()
	spec.Freq = b.device.L2Freq
	spec.Log2BlockSize = b.log2DataCacheLineSize
	spec.NumWays = 16
	spec.NumSets = int((byteSize) / (uint64(spec.NumWays) * (1 << spec.Log2BlockSize)))
	spec.SetIndexing, spec.SetXORMasks = b.l2SetIndexing()
	spec.InsertNonTemporalAtLRU = true

	spec.NumMSHREntries = 512
	spec.NumReqPerCycle = 64
	spec.DirectoryWidth = spec.NumReqPerCycle
	spec.BankWidth = spec.NumReqPerCycle
	// One tag lookup per slice per cycle. Keep the bank pipeline and
	// outstanding evictions independent of the demand lookup bandwidth.
	spec.TagBanks = cache.TagBanks{NumBanks: 1, PortsPerBank: 1, Mapping: cache.TagBankMappingModulo}
	spec.DirIssueWindow = b.l2DirIssueWindow
	if spec.DirIssueWindow == 0 {
		// The Gaussian calibration compared all windows in the 64-entry output queue.
		spec.DirIssueWindow = 31
	}
	spec.DirPipelineStall = queueing.PipelineStallLastStageBlocking
	// Issue consecutive write hits to a resident line on successive cache cycles.
	spec.SameLineWriteHitInterval = 1
	spec.BankLatency = b.device.L2BankLatency
	spec.DirLatency = 2
	spec.MaxInFlightFetches = 512
	spec.MaxInFlightEvictions = 512

	for _, mall := range b.malls {
		dst := b.buildLineAdapter(mall.Name())
		b.sharedMemory.Destinations = append(b.sharedMemory.Destinations, dst)
	}
	spec.Bottom = b.channelRouting()
	spec.Bottom.Destinations = b.sharedMemory.Destinations
	for die := range b.xcdL2 {
		b.buildPrivateL2(die, spec)
		if b.texture != (cu.TextureSpec{}) {
			b.buildStoreInputs(die)
		}
	}
	// The package GMMU consistently accesses each PTE through the same
	// physical L2 slice. Upper stripe bits spread the walker's accesses across
	// XCDs while preserving the same slice index used by each local L1.
	for n := range NumXCD * l2SlicesPerXCD {
		b.walkerL2.Destinations = append(b.walkerL2.Destinations, b.xcdL2[n/l2SlicesPerXCD].Destinations[n%l2SlicesPerXCD])
	}
}

func (b *Builder) buildPrivateL2(die int, spec l2cache.Spec) {
	for slice := range l2SlicesPerXCD {
		name := fmt.Sprintf("%s.XCD[%d].L2Cache[%d]", b.name, die, slice)
		l2 := modeling.MakeBuilder[*l2cache.Comp](spec).WithSimulation(b.simulation).
			WithResources(l2cache.Resources{
				XCDDirectory: b.writeDirectory,
				Storage: mem.MakeStorageBuilder().WithSimulation(b.simulation).
					WithCapacity(spec.ByteSize()).Build(name + ".Storage"),
			}).Build(name)
		b.buildPort(l2, "Top", l2CachePortBufSize)
		b.buildPort(l2, "Bottom", l2CachePortBufSize)
		b.buildPort(l2, "Control", l2CachePortBufSize)
		b.l2Caches = append(b.l2Caches, l2)
		b.xcdL2[die].Destinations = append(b.xcdL2[die].Destinations, l2.Ports.Top.AsRemote())
		b.writeDirectory.AddSlice(die, l2.Ports.Bottom.AsRemote(), l2.Ports.Control.AsRemote())
	}
}

func (b *Builder) buildLineAdapter(name string) messaging.RemotePort {
	spec := lineadapter.DefaultSpec()
	// One 64 B transfer per interface beat in each direction. 128
	// interfaces at an effective 700 MHz give 5.73 TB/s before imbalance.
	// The beat rate models link service, independent of the GFX clock.
	spec.Freq = 700 * timing.MHz
	spec.Width = 1
	spec.LowerLineBytes = 1 << b.log2CacheLineSize
	spec.LowerMemory = *b.lowerMemory
	// Several XCDs write back the same line at a kernel release. The MALL
	// takes the writes to one of its lines one after another, so the later
	// ones leave the interface as a single write.
	spec.CombineWrites = true
	adapter := modeling.MakeBuilder[*lineadapter.Comp](spec).WithSimulation(b.simulation).
		WithResources(lineadapter.Resources{XCDDirectory: b.writeDirectory}).Build(name + ".MALLInterface")
	b.buildPort(adapter, "Top", l2CachePortBufSize)
	b.buildPort(adapter, "Bottom", l2CachePortBufSize)
	b.lineAdapters = append(b.lineAdapters, adapter)
	return adapter.Ports.Top.AsRemote()
}

// buildMALL builds the 256 MB MALL (Memory-Attached Last-Level cache, a.k.a.
// Infinity Cache) that MI300X places on the IODs between the per-XCD L2 caches
// and HBM. There is one MALL slice per memory channel,
// each backing its own DRAM controller, so the slices together form a single
// device-wide last-level cache striped across the channels.
//
// GPU fills and write-through stores use the MALL. Host transfers go directly
// to HBM after the CP has maintained the overlapping cache lines.
func (b *Builder) buildMALL() {
	byteSize := b.device.MALLCacheSize / uint64(b.numMemoryBank)

	spec := writethroughcache.DefaultSpec()
	spec.Freq = b.device.Freq
	spec.WritePolicy = "write-through"
	spec.Log2BlockSize = b.log2CacheLineSize
	spec.NumWays = 16
	spec.NumSets = int((byteSize) / (uint64(spec.NumWays) * (1 << spec.Log2BlockSize)))
	spec.NumMSHREntries = b.device.MALLMSHREntries
	if spec.NumMSHREntries == 0 {
		spec.NumMSHREntries = 512
	}
	spec.DirIssueWindow = b.device.MALLDirIssueWindow
	spec.NumReqPerCycle = 64
	spec.DirectoryWidth = spec.NumReqPerCycle
	spec.BankWidth = spec.NumReqPerCycle
	spec.NumBanks = 16
	// With two sectors per stripe, both use the same set in the channel.
	// Index the following stripes locally so a contiguous footprint can
	// use the full cache without random hash collisions near capacity.
	if b.log2MemoryBankInterleavingSize == b.log2CacheLineSize+1 {
		spec.SetIndexing = cache.SetIndexing{Mapping: cache.SetMappingModulo, LineStride: uint64(2 * b.numMemoryBank)}
	}
	spec.DiscardNonTemporalFills = true
	spec.BankLatency = b.device.MALLBankLatency
	spec.DirLatency = 2
	spec.MaxInFlightRequests = 512

	for i := 0; i < b.numMemoryBank; i++ {
		cacheName := fmt.Sprintf("%s.MALL[%d]", b.memoryStackName(i), i/numIODs%channelsPerStack)
		spec.Bottom = mem.AddressMapper{Destinations: []messaging.RemotePort{b.drams[i].Ports.Top.AsRemote()}}
		mall := modeling.MakeBuilder[*writethroughcache.Comp](spec).WithSimulation(b.simulation).
			WithResources(writethroughcache.Resources{
				Storage: mem.MakeStorageBuilder().
					WithSimulation(b.simulation).
					WithCapacity(spec.ByteSize()).
					Build(cacheName + ".Storage"),
			}).
			Build(cacheName)

		b.buildPort(mall, "Top", l2CachePortBufSize)
		b.buildPort(mall, "Bottom", l2CachePortBufSize)
		b.buildPort(mall, "Control", l2CachePortBufSize)

		b.malls = append(b.malls, mall)
		b.lowerMemory.Destinations = append(b.lowerMemory.Destinations, mall.Ports.Top.AsRemote())
	}
}

func (b *Builder) buildDRAMControllers() {
	route := b.channelRouting()
	b.lowerMemory = &route

	for i := 0; i < b.numMemoryBank; i++ {
		dramName := fmt.Sprintf("%s.DRAM[%d]", b.memoryStackName(i), i/numIODs%channelsPerStack)

		// Storage is global: all HBM channels share one mem.Storage and
		// read/write it at the request's address (no storage conversion).
		//
		// Represent the shared HBM data bus as a single pipelined service
		// lane per channel. Independent bank lanes would multiply the data
		// bandwidth by the bank count.
		spec := simplebankedmemory.DefaultSpec()
		spec.Freq = b.device.HBMFreq
		spec.NumBanks = 1
		spec.BankPipelineWidth = 1
		spec.BankPipelineDepth = b.device.HBMPipelineDepth
		spec.StageLatency = 1
		spec.BankSelectorLog2InterleaveSize = 6

		dramComp := modeling.MakeBuilder[*simplebankedmemory.Comp](spec).WithSimulation(b.simulation).
			WithResources(simplebankedmemory.Resources{
				Storage: b.globalStorage,
			}).
			Build(dramName)

		b.buildPort(dramComp, "Top", dramTopPortBufSize)
		b.buildPort(dramComp, "Control", ctrlPortBufSize)

		b.drams = append(b.drams, dramComp)
	}
}

func (b *Builder) buildRDMAEngine() {
	name := fmt.Sprintf("%s.RDMA", b.name)

	spec := rdma.DefaultSpec()
	spec.Freq = 1 * timing.GHz
	spec.LocalModules = b.sharedMemory
	spec.RemoteRDMAAddressTable = b.rdmaAddressMapper
	spec.DeviceID = b.gpuID
	spec.Log2PageSize = b.device.Log2PageSize
	spec.MigrationModules = *b.lowerMemory

	if b.pageMigration.AccessCounterHandler != "" {
		spec.AccessCounterHandler = b.pageMigration.AccessCounterHandler
		spec.AccessCounterThreshold = b.pageMigration.AccessCounterThreshold
	}

	b.rdmaEngine = rdma.MakeBuilder().
		WithSimulation(b.simulation).
		WithSpec(spec).
		Build(name)

	b.buildPort(b.rdmaEngine, "RDMARequestInside", rdmaPortBufSize)
	b.buildPort(b.rdmaEngine, "RDMARequestOutside", rdmaPortBufSize)
	b.buildPort(b.rdmaEngine, "RDMADataInside", rdmaPortBufSize)
	b.buildPort(b.rdmaEngine, "RDMADataOutside", rdmaPortBufSize)
	b.buildPort(b.rdmaEngine, "Ctrl", rdmaPortBufSize)
	b.buildPort(b.rdmaEngine, "AccessCounter", rdmaPortBufSize)
	b.buildPort(b.rdmaEngine, "MigrationOutside", rdmaPortBufSize)
	b.buildPort(b.rdmaEngine, "MigrationInside", rdmaPortBufSize)
}

func (b *Builder) buildHostMover() {
	dram := b.channelRouting()
	for _, channel := range b.drams {
		dram.Destinations = append(dram.Destinations, channel.Ports.Top.AsRemote())
	}
	b.hostMover = gpubuilder.BuildHostMover(b.simulation, b.name, b.device.Freq,
		1<<b.log2CacheLineSize, dram, b.rdmaAddressMapper)
}

// setKernelRelease makes a kernel end with the release of the private L2s.
// Kernel-trace durations give the time an XCD takes per written 64-byte
// sector at a release (docs/mi300x-vector-memory.md has the data):
//   - 0.665 ns for a line a peer wrote. The Altis CFD update kernel takes
//     6.3 to 6.5 us longer at 75,000 cells than at 30,000 while each XCD
//     evicts 8,381 more peer sectors, and the same with the clock limits at
//     1200 MHz instead of 1680 MHz: a time, not cycles.
//   - 0.43 ns for a line it wrote and already held. The CFD copy kernel
//     takes 0.80 to 0.92 us longer at 100,000 cells than at 50,000 while
//     each XCD evicts 1,950 more such sectors; the update kernel's own
//     sectors give 0.42 to 0.45 ns.
//   - 0.105 ns for a line it wrote without holding it before, from the
//     write-only global_memory_concurrency kernel against its control
//     (1.5 MB to 16 MiB). That cost stops growing from 2 MiB per XCD.
//
// The 2 MiB limit was measured for such new lines only. That the lines the
// XCD already held share it, and count first, is an assumption.
//
// TCC_PROBE_EVICT equals the modelled number of evictions in all 25 measured
// CFD kernel and size combinations.
func (b *Builder) setKernelRelease(spec *cp.Spec) {
	spec.WritebackL2OnKernelCompletion = true
	spec.PeerEvictionPicoseconds = 665
	spec.HeldLineEvictionPicoseconds = 430
	spec.NewLineEvictionPicoseconds = 105
	spec.WriterEvictionSectorLimit = int(2 * mem.MB >> b.log2CacheLineSize)
}

// The measured kernel interval of an MI300X dispatch (rocprofv3 kernel trace,
// 1680 MHz) starts when the command processor admits the packet: a one-wave
// dispatch queued behind a 7 us kernel reports 4.3 us. The model's interval
// starts when the dispatch starts, after its kernel-start control sequence,
// for which no time was measured, and holds the measured parts:
//
//   - The first wave starts 32 cycles after the dispatch (ATT dispatch token
//     to wave start, 32 to 36 cycles in every decoded dispatch).
//   - A dispatch starts at once while the device is still busy with, or
//     warm from, the kernel before it: for about twice as long after that
//     kernel's waves as they ran. An empty one-wave dispatch after a
//     4096-work-group launch (waves for 2.46 us, ending 0.55 us before its
//     end stamp) takes the 0.8 us floor when it starts up to 4.24 us after
//     that stamp (40 of 56 launches) and not from 4.38 us on (1 of 79); after
//     2048 work-groups up to 2 to 3 us, after 1024 below 1 us, and after 512
//     or fewer at no gap (12 of 438). A relaunch after a synchronization (6
//     to 19 us) is 260 to 300 ns slower at 4096 work-groups and no slower at
//     32,768 or more. A dispatch that finds the device idle starts about
//     360 ns later at the 2 to 5 us gaps of back-to-back host launches
//     (290 to 460 ns; 460 to 640 ns after 17 us). The first dispatch of a
//     run follows the benchmark suite's clock warmer and is not delayed.
//   - The interval ends about 500 ns after the last wave. A one-wave kernel
//     whose code is in the instruction cache loads its arguments (~300 ns),
//     stores (~360 ns) and takes 1,210 ns; with 64 loop iterations (1,229 ns)
//     in place of the store it takes 2,038 ns; 4,096 empty work-groups, the
//     last issued 2.46 us in, take 3.05 us. The release of the kernel's L2
//     lines runs within that time.
//   - The interval is no shorter than about 822 ns: an empty one-wave launch
//     with its code in the instruction cache takes 802 to 842 ns.
//
// The cycle counts below are those times at 1680 MHz.
const (
	kernelLaunchCycles     = 32
	kernelCompletionCycles = 840  // 500 ns
	kernelFloorCycles      = 1381 // 822 ns
	idleExitCycles         = 605  // 360 ns
	idleHoldRatio          = 2
	// A profiler pass delays the first instruction read of a relaunched
	// kernel: its fetch takes memory latency + ~300 cycles (first-level TLB
	// hit) against memory latency + 110 to 130 cycles for a cold instruction
	// miss later in a kernel.
	profilerResumeCycles = 195
)

// setKernelBoundary sets what happens between two kernels.
//
// Kernels that only a kernel trace times keep the instruction caches, the L2
// contents and the translations of the kernels before them: a one-wave walk
// over 16 code pages takes 6.9 us cold, 2.4 us on another shader engine after
// one earlier launch (L2 hits), and 1.08 us, the time of an empty launch,
// after a launch on every CU (L1I hits), each across a synchronization.
// Successive dispatches start on successive shader engines of an XCC (the
// instruction counters of two one-wave dispatches are on engines 24 and 25),
// so the scheduler retains placement across launches. The fallback advances
// by one shader array on devices without a measured engine layout.
//
// Every XCC's command processor translates one address per dispatch
// (CPC_UTCL1_STALL_ON_TRANSLATION 150 cycles on each of the eight, and a
// walk on each at the first launch from an image, outside the interval), and
// the wave's own first translation near the kernel object is then cheap.
//
// A rocprofv3 PMC or ATT pass changes this between its instrumented
// dispatches: the instruction caches are cold and the L2s have dropped the
// code (1 miss, 17 line requests and 17 memory reads for the target of
// instruction_startup; 1,088 memory reads for the relaunched 64-page walk
// against none without the pass), the TLBs are busy 2,500 to 6,000 cycles
// per XCC against 87, and the first instruction read comes late.
func (b *Builder) setKernelBoundary(spec *cp.Spec) {
	spec.ConstantKernelLaunchOverhead = kernelLaunchCycles
	spec.SubsequentKernelLaunchOverhead = kernelLaunchCycles
	spec.ConstantKernelOverhead = kernelCompletionCycles
	spec.KernelFloorCycles = kernelFloorCycles
	spec.RestartInstructionStream = b.device.ISA == arch.CDNA3
	spec.IdleExitCycles = idleExitCycles
	spec.IdleHoldRatio = idleHoldRatio
	spec.PerDieCursorStride = b.device.NumCUPerShaderArray
	// Model cold translations when an application takes over from
	// driver copy kernels, leaving ordinary kernel-to-kernel reuse intact.
	spec.FlushTLBsAfterCopy = true
	spec.KernelObjectTLB = b.l2TLBs[0].Ports.Top.AsRemote()
	spec.KernelObjectLog2PageSize = b.device.Log2PageSize
	spec.DeviceID = b.gpuID

	if b.profilerPass {
		spec.InvalidateL1IOnKernelStart = true
		spec.InvalidateL2CodeOnKernelStart = true
		spec.FlushTLBsOnKernelStart = true
		spec.InstructionResumeCycles = profilerResumeCycles
	}
}

func (b *Builder) setQueueMemory(spec *cp.Spec) {
	if b.aqlPrefetch > 0 {
		spec.AQLPrefetch = b.aqlPrefetch
		spec.QueueMemory = b.hostMover.Spec.Inside
		if b.aqlHost {
			spec.QueueMemory = b.hostMover.Spec.Outside
		}
	}
}

func (b *Builder) buildCP() {
	spec := cp.DefaultSpec()
	if b.coherentScalar.Spec.Wave.Width != 0 {
		spec.AtomicControl = b.coherentScalar.Ports.Control[0].AsRemote()
	}
	spec.Freq = b.device.Freq
	// The sustained dispatch rates are below; the fixed launch and completion
	// delays are set with the kernel boundary.

	// The per-XCD dispatch periods are in cycles. At 1680 MHz across eight
	// XCDs, 8 and 20 cycles are about 0.60 and 1.49 ns per work-group for
	// one- and sixteen-wave work-groups.
	spec.Alg = "per-die"
	b.setKernelRelease(&spec)
	b.setKernelBoundary(&spec)
	spec.NumDies = NumXCD
	// Every XCC issues one one-wave work-group per 8 cycles: 4,136 cycles
	// from its dispatch token to its CS_PARTIAL_FLUSH for the 512
	// work-groups of a 4096-work-group launch (ATT, 131 launches), and 7.97
	// cycles per work-group and XCC in the kernel-trace durations from 32,768
	// to 262,144 work-groups. With sixteen waves it is 20 cycles (4096
	// work-groups: 6.3 to 7.0 us less the completion time).
	spec.WavefrontDispatchCycles = 20
	spec.WavefrontsPerDispatchPeriod = 16
	spec.MinWorkGroupDispatchCycles = 8

	spec.Driver = b.driverPort
	spec.MALLCaches = b.mallControlPorts()
	spec.HostMover = b.hostMover.Ports.Top.AsRemote()
	b.setQueueMemory(&spec)
	spec.RDMA = b.rdmaEngine.Ports.Ctrl.AsRemote()
	b.setComputePeers(&spec)
	ats, tlbs := gpubuilder.MigrationPeers(b.sas, b.l2TLBs)
	for _, at := range b.coherentATs {
		ats = append(ats, at.Ports.Control)
	}
	spec.AddressTranslators = gpubuilder.RemotePorts(ats)
	spec.TLBs = gpubuilder.RemotePorts(tlbs)
	if b.dataMover != nil {
		spec.DataMover = b.dataMover.Ports.Top.AsRemote()
	}

	b.buildSchedulers(&spec)
	b.cp = cp.MakeBuilder().WithSampler(b.sampler).WithXCDDirectory(b.writeDirectory).
		WithSimulation(b.simulation).
		WithSpec(spec).
		WithMonitor(b.monitor).
		Build(b.name + ".CommandProcessor")

	b.buildPort(b.cp, "ToDriver", cpPortBufSize)
	if b.aqlPrefetch > 0 {
		b.buildPort(b.cp, "ToQueue[0]", cpPortBufSize)
	}
	b.buildPort(b.cp, "ToHostMover", cpPortBufSize)
	b.buildPort(b.cp, "ToCUs", cpPortBufSize)
	for die := range spec.NumDies {
		b.buildPort(b.cp, fmt.Sprintf("XCDDispatch[%d]", die), cpPortBufSize)
	}
	b.buildPort(b.cp, "ToCaches", cpPortBufSize)
	b.buildPort(b.cp, "ToRDMA", cpPortBufSize)
	b.buildPort(b.cp, "ToTranslation", cpPortBufSize)
	b.buildPort(b.cp, "ToDataMover", cpPortBufSize)
	b.buildPort(b.cp, "PageMigration", cpPortBufSize)
	b.buildPort(b.cp, "ToKernelObjectTLB[0]", cpPortBufSize)
}

// buildDataMover builds the data mover, which pulls the pages that migrate
// to this GPU from the MALL of the other GPUs into its MALL. A GPU that is
// built on its own, without WithPageMigration and so without the memory of
// other GPUs, has none.
func (b *Builder) buildDataMover() {
	b.dataMover = gpubuilder.BuildDataMover(b.simulation,
		b.name, b.device.Freq, 1<<b.log2CacheLineSize,
		*b.lowerMemory, b.pageMigration)
}

// connectCPWithMigrationPeers connects the Control ports of the address
// translators and the TLBs, which the command processor controls during
// page migration.
func (b *Builder) connectCPWithMigrationPeers() {
	ats, tlbs := gpubuilder.MigrationPeers(b.sas, b.l2TLBs)
	for _, at := range b.coherentATs {
		ats = append(ats, at.Ports.Control)
	}
	for _, port := range append(ats, tlbs...) {
		b.internalConn.BindPort(port)
	}
}

func (b *Builder) buildL2TLB() {
	numWays := 64

	spec := tlb.DefaultSpec()
	spec.Freq = b.device.Freq
	spec.NumWays = numWays
	spec.NumSets = 64
	spec.NumMSHREntries = 64
	spec.NumReqPerCycle = 1024
	// L1 vector TLB capacity probes measure roughly 58 ns of additional
	// latency for a resident L2 translation, including the return path.
	spec.Latency = 96
	spec.Log2PageSize = b.device.Log2PageSize

	spec.Bottom = mem.AddressMapper{Destinations: []messaging.RemotePort{b.translation}}
	l2TLB := modeling.MakeBuilder[*tlb.Comp](spec).WithSimulation(b.simulation).
		Build(fmt.Sprintf("%s.L2TLB", b.name))

	b.buildPort(l2TLB, "Top", l2TLBPortBufSize)
	b.buildPort(l2TLB, "Bottom", l2TLBPortBufSize)
	b.buildPort(l2TLB, "Control", ctrlPortBufSize)

	b.l2TLBs = append(b.l2TLBs, l2TLB)

	b.l1TLBAddressMapper.Destinations = []messaging.RemotePort{l2TLB.Ports.Top.AsRemote()}
}

func (b *Builder) mallControlPorts() []messaging.RemotePort {
	var ports []messaging.RemotePort
	for _, mall := range b.malls {
		ports = append(ports, mall.Ports.Control.AsRemote())
	}
	return ports
}

// shaderArrayWidths lists active CUs in one XCD, in scheduler order.
// KFD shows that MI300X cache pairs start over at each shader engine.
// Only use that partition when the configured array count matches it.
// Other geometries, including the original uniform pairs, stay uniform.
func (d Device) shaderArrayWidths() []int {
	count := d.NumShaderArray / NumXCD
	width := d.NumCUPerShaderArray
	if width == 2 {
		var pairs []int
		for _, active := range d.CUsPerSE {
			for remaining := active; remaining > 0; remaining -= width {
				pairs = append(pairs, min(width, remaining))
			}
		}
		if len(pairs) == count {
			return pairs
		}
	}
	return slices.Repeat([]int{width}, count)
}

// The scheduler partitions active CUs independently of their cache grouping.
// A custom geometry without the measured CU count uses the flat cursor.
func (d Device) shaderEngineSizes(activePerXCD int) []int {
	total := 0
	for _, n := range d.CUsPerSE {
		total += n
	}
	if d.NumCUPerShaderArray != 2 || total == 0 || total != activePerXCD {
		return nil
	}
	return d.CUsPerSE[:]
}

func (b *Builder) buildSchedulers(cpSpec *cp.Spec) {
	n := len(cpSpec.CUs) / NumXCD
	sizes := b.device.shaderEngineSizes(n)
	if len(sizes) != 0 {
		cpSpec.QueueStartXCD = b.device.QueueStartXCD
	}
	for die := range NumXCD {
		spec := hws.DefaultSpec()
		spec.Die, spec.NumDies = die, NumXCD
		spec.NumACEs, spec.QueuesPerACE = b.device.NumACEs, b.device.QueuesPerACE
		spec.Freq = b.device.Freq
		spec.CUs = cpSpec.CUs[die*n : (die+1)*n]
		spec.CUsPerSE = sizes
		if len(sizes) != 0 {
			spec.FirstSE = b.device.FirstSE
			spec.FirstCU = b.firstCU[die][:]
			if b.xcdSkew {
				spec.FirstDelayNS = b.device.FirstDelayNS[die]
				spec.ReuseDelayNS = b.device.ReuseDelayNS[die]
			}
		}
		spec.CursorStride = cpSpec.PerDieCursorStride
		spec.MinWGCycles = cpSpec.MinWorkGroupDispatchCycles
		spec.WaveCycles = cpSpec.WavefrontDispatchCycles
		spec.WavesPerPeriod = cpSpec.WavefrontsPerDispatchPeriod
		scheduler := modeling.MakeBuilder[*hws.Comp](spec).WithSimulation(b.simulation).
			WithResources(hws.Resources{Sampler: b.sampler}).Build(fmt.Sprintf("%s.XCD[%d].HWS", b.name, die))
		port := b.buildPort(scheduler, "ToCP", cpPortBufSize)
		b.buildPort(scheduler, "ToCUs", cpPortBufSize)
		cpSpec.HWS = append(cpSpec.HWS, port.AsRemote())
		b.schedulers = append(b.schedulers, scheduler)
	}
}

func (b *Builder) setComputePeers(spec *cp.Spec) {
	for _, sa := range b.sas {
		for _, c := range sa.CUs {
			spec.CUs = append(spec.CUs, cp.DescribeCU(cu.DispatcherView{CU: c}))
		}
		for i := range sa.CUs {
			_, _, ctrl := sa.VectorCachePorts(i)
			spec.L1VCaches = append(spec.L1VCaches, ctrl.AsRemote())
		}
		spec.L1SCaches = append(spec.L1SCaches, sa.L1SCache.Ports.Control.AsRemote())
		_, _, l1iCtrl := sa.InstructionCachePorts()
		spec.L1ICaches = append(spec.L1ICaches, l1iCtrl.AsRemote())
	}
	for _, c := range b.l2Caches {
		spec.L2Caches = append(spec.L2Caches, c.Ports.Control.AsRemote())
	}
}

func (b *Builder) atomicWindow() int {
	if b.coherentScalar.Spec.Wave.Width == 0 {
		return 0
	}
	return 32
}

// Scalar atomics and their polling loads share one serialization point
// across XCDs. Translation and memory service still use the GPU's TLB and MALL.
func (b *Builder) atomicWaveSpec() scalaratomic.WaveSpec {
	// The device-wide service works on 64 B MALL sectors. The issue,
	// same-word and fabric intervals are fitted independently from
	// atomic_operations. See docs/mi300x-atomics.md.
	spec := scalaratomic.WaveSpec{
		Width: b.atomicPacketWidth, MaxPending: 65536, LineBytes: 1 << b.log2CacheLineSize,
		// Calibrated posted FP32 service takes 1.25 times the integer
		// packet demand. Round up to occupy the final channel-cycle.
		PostedFloatPercent: 125, PostedSaturation: 65536,
		Capacity:  int(b.device.MALLCacheSize >> b.log2CacheLineSize),
		ClaimCost: 128, FloatClaimCost: 285, SharedReturnCost: 10, SharedFloatReturnCost: 6,
		PostedLatency: 340, AddressHalfCycles: 5, AddressOverlap: 3, ResponseSectorCycles: 5,
		SharedIssueGap: 5, SharedReturnCycles: 23,
		IntegerLineCycles: 50, FloatLineCycles: 66, CompareLineCycles: 130,
		ReturnQueuePerChannel: 16, ReturnSaturation: 24,
		PostedBurstCost: 33, PostedPacketCost: 37, PostedSpillCost: 15, PostedReplayCost: 41,
		ReturnPacketCost: 48, ComparePacketCost: 58,
		HotReturnCost: 76, HotFloatCost: 91, HotCompareCost: 266,
		PackedSectorCost: 11, PackedFloatCost: 12, PackedCompareCost: 27,
		BusySectorCost: 27, BusyFloatCost: 29, BusyCompareCost: 60,
		MemoryWidth: 48, IntegerCycles: 16, FloatCycles: 18, ReturnCycles: 535, IssueCycles: 16,
		SectorCycles: 7, FloatSectorCycles: 9, ReturnSectorCycles: 30, Channels: b.numMemoryBank,
	}
	if b.device.ISA == arch.CDNA3 {
		// Independent MI300X scalar service measurements at 1680 MHz.
		// See docs/mi300x-atomics.md for the aligned-address sweep.
		spec.IndependentScalarSectors = true
		spec.DecrementGroupCycles = 27
		spec.DecrementReturnCycles = 375
		spec.LoadReturnCycles = 300
	}
	return spec
}

func (b *Builder) buildCoherentScalar() {
	at := addresstranslator.DefaultSpec()
	at.Freq, at.DeviceID, at.Log2PageSize = b.device.Freq, b.gpuID, b.device.Log2PageSize
	at.Bottom = b.sharedMemory
	at.Translation = mem.AddressMapper{Destinations: []messaging.RemotePort{b.l2TLBs[0].Ports.Top.AsRemote()}}
	spec := scalaratomic.DefaultSpec()
	spec.Freq, spec.Wave = b.device.Freq, b.atomicWaveSpec()
	// All translators use the shared L2 TLB. Stripe fills and writebacks
	// across their ports so a single four-request translator does not cap
	// the aggregate service rate.
	translators := 32
	if spec.Wave.Width == 0 {
		translators = 1
	}
	for i := range translators {
		comp := modeling.MakeBuilder[*addresstranslator.Comp](at).WithSimulation(b.simulation).
			Build(fmt.Sprintf("%s.CoherentScalarAT[%d]", b.name, i))
		for _, name := range []string{"Top", "Bottom", "Translation", "Control"} {
			b.buildPort(comp, name, 64)
		}
		b.coherentATs = append(b.coherentATs, comp)
		spec.Translators.Destinations = append(spec.Translators.Destinations, comp.Ports.Top.AsRemote())
	}
	spec.Translators.InterleavingSize = spec.Wave.LineBytes
	spec.Memory = spec.Translators.Destinations[0]
	var directory *scalaratomic.Directory
	if spec.Wave.Width != 0 {
		directory = scalaratomic.NewDirectory(b.simulation, b.name+".AtomicDirectory", spec.Wave.LineBytes)
	}
	b.coherentScalar = modeling.MakeBuilder[*scalaratomic.Comp](spec).WithSimulation(b.simulation).
		WithResources(scalaratomic.Resources{Directory: directory}).
		Build(b.name + ".CoherentScalar")
	b.buildPort(b.coherentScalar, "Top", 256)
	b.buildPort(b.coherentScalar, "Bottom", 512)
	if spec.Wave.Width != 0 {
		b.buildPort(b.coherentScalar, "Control[0]", 8)
	}
}

func (b *Builder) connectCoherentScalar() {
	access := directconnection.NewConnection(b.name+".CoherentScalarConn", b.simulation, b.device.Freq)
	access.BindPort(b.coherentScalar.Ports.Top)
	for _, sa := range b.sas {
		for _, c := range sa.CUs {
			access.BindPort(c.Ports.CoherentScalar[0])
		}
	}
	translation := directconnection.NewConnection(b.name+".CoherentScalarToAT", b.simulation, b.device.Freq)
	translation.BindPort(b.coherentScalar.Ports.Bottom)
	for _, at := range b.coherentATs {
		translation.BindPort(at.Ports.Top)
	}
}
