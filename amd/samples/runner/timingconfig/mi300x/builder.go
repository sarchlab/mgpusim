// Package mi300x contains the configuration of GPUs similar to AMD Instinct
// MI300X.
package mi300x

import (
	"fmt"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"

	monitoring2 "github.com/sarchlab/akita/v5/monitoring"
	"github.com/sarchlab/mgpusim/v5/amd/sampling"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/cache/writeback"
	writethroughcache "github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/datamover"
	"github.com/sarchlab/akita/v5/mem/simplebankedmemory"
	"github.com/sarchlab/akita/v5/mem/vm/mmu"
	"github.com/sarchlab/akita/v5/mem/vm/pagetablemmu"
	"github.com/sarchlab/akita/v5/mem/vm/tlb"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/queueing"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/emu"
	"github.com/sarchlab/mgpusim/v5/amd/emu/cdna3"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/gpubuilder"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/shaderarray"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/dma"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
	"github.com/sarchlab/mgpusim/v5/amd/timing/rdma"
)

// MI300X hardware configuration constants.
//
// The MI300X has 304 active compute units organized as 8 XCDs (accelerator
// complex dies) of 38 CUs each. Per the CDNA3 white paper a shader array holds
// 2 CUs (sharing one 64 KB L1 instruction cache), so each XCD is 19 shader
// arrays and the device is 8 x 19 x 2 = 304 CUs. We model that hierarchy
// directly: NumXCD dies, each NumShaderArrayPerXCD shader arrays, each
// NumCUPerShaderArray CUs. The XCD grouping is what the per-die dispatchers use.
//
// Each XCD owns an independent 4 MiB L2. Its misses reach the package's
// shared 256 MiB memory-side cache on the four I/O dies.
const (
	// NumCUPerShaderArray is the number of compute units per shader array
	// (CDNA3: 2 CUs share one L1 instruction cache).
	NumCUPerShaderArray = 2
	// NumShaderArrayPerXCD is the number of shader arrays in one XCD
	// (19 x 2 CU = 38 CUs per XCD).
	NumShaderArrayPerXCD = 19
	// NumXCD is the number of accelerator complex dies.
	NumXCD = 8
	// NumShaderArray is the total number of shader arrays in the GPU
	// (8 XCD x 19 SA = 152 SAs; 152 x 2 CU = 304 CUs).
	NumShaderArray = NumXCD * NumShaderArrayPerXCD
)

// An MI300X I/O die backs two HBM stacks, each with sixteen MALL channels.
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

// Port buffer sizes. The CP and DMA-to-CP ports mirror the v4 4096-deep
// buffers (v4 used 40M for DMA ToCP; 4096 is plenty). The other sizes mirror
// the v4 component builders' internal port sizes.
const (
	cpPortBufSize      = 4096
	dmaToCPBufSize     = 4096
	dmaToMemBufSize    = 64
	rdmaPortBufSize    = 128
	dramTopPortBufSize = 1024 // v4: WithTopPortBufferSize(1024)
	l2TLBPortBufSize   = 1024
	ctrlPortBufSize    = 1
	l2CachePortBufSize = 128 // v4 writeback: 2 * NumReqPerCycle(64)
)

// Builder builds a hardware platform for timing simulation.
type Builder struct {
	texture    cu.TextureSpec
	sampler    *sampling.SampledEngine
	simulation *simulation.Simulation
	monitor    *monitoring2.Monitor

	gpuID                          uint64
	name                           string
	freq                           timing.Freq
	numCUPerShaderArray            int
	numShaderArray                 int
	l2CacheSize                    uint64
	l2BankLatency                  int
	l2DirIssueWindow               int
	mallCacheSize                  uint64
	mallBankLatency                int
	mallReadPicoseconds            int
	hbmReadPicoseconds             int
	mallWriteBackPicoseconds       int
	mallUnwrittenEvery             int
	numMemoryBank                  int
	log2CacheLineSize              uint64
	log2DataCacheLineSize          uint64
	log2PageSize                   uint64
	log2MemoryBankInterleavingSize uint64
	memAddrOffset                  uint64
	dramSize                       uint64
	globalStorage                  *mem.Storage
	translation                    messaging.RemotePort
	walkerSpec                     *pagetablemmu.Spec
	walker                         *pagetablemmu.Comp
	rdmaAddressMapper              mem.AddressMapper
	driverPort                     messaging.RemotePort
	pageMigration                  gpubuilder.PageMigrationConfig

	gpu                *gpubuilder.GPU
	cp                 *cp.Comp
	rdmaEngine         *rdma.Comp
	dmaEngine          *dma.Comp
	dataMover          *datamover.Comp
	sas                []*shaderarray.ShaderArray
	l2Caches           []*writeback.Comp
	malls              []*writethroughcache.Comp
	lineAdapters       []*lineadapter.Comp
	l2TLBs             []*tlb.Comp
	drams              []*simplebankedmemory.Comp
	internalConn       *directconnection.Connection
	l2ToMALLConnection *directconnection.Connection

	xcdL2              [NumXCD]mem.AddressMapper
	walkerL2           mem.AddressMapper
	sharedMemory       mem.AddressMapper
	writeDirectory     *xcd.Directory
	l1TLBAddressMapper *mem.AddressMapper
	// mallChannels routes an address to its MALL channel.
	mallChannels *mem.AddressMapper
	// hbmInterfaces are the interfaces of the HBM channels, below the MALL.
	hbmInterfaces []*lineadapter.Comp
}

// WithSampler shares the simulation's recoverable wavefront sampling state.
func (b Builder) WithSampler(s *sampling.SampledEngine) Builder { b.sampler = s; return b }

// MakeBuilder creates a new builder with MI300X default configuration.
func MakeBuilder() Builder {
	return Builder{
		// The MI300X reference measurements ran with the core clock capped at 1680 MHz.
		// CUs, caches and command dispatch share this clock. The independent
		// DRAM controllers run at 1 GHz (see buildDRAMControllers).
		freq:                1680 * timing.MHz,
		numCUPerShaderArray: NumCUPerShaderArray,
		numShaderArray:      NumShaderArray,
		// MI300X L2 is a per-XCD 4 MB cache (16-way, 16x256 KB channels). A
		// single work-item touches only its own XCD's L2, so the cache_latency
		// pointer chase sees 4 MB here, not the device-wide aggregate.
		l2CacheSize: 4 * mem.MB,
		// Fitted with the vector read return path against the L2 pointer-chase plateau.
		l2BankLatency: 100,
		// MI300X adds a 256 MB MALL (Memory-Attached Last-Level / Infinity
		// Cache) on the IODs between the L2 and HBM. Modeling it gives the
		// cache_latency curve its third plateau (8 MB-256 MB working sets).
		mallCacheSize: 256 * mem.MB,
		// Calibrated against MI300X vector pointer chasing with 8–32 MiB working sets.
		mallBankLatency: 185,
		// The rates of the memory side (see buildHBMInterface).
		mallReadPicoseconds:      1550,
		hbmReadPicoseconds:       2150,
		mallWriteBackPicoseconds: 1500,
		mallUnwrittenEvery:       2,
		numMemoryBank:            numIODs * stacksPerIOD * channelsPerStack,
		texture: cu.TextureSpec{
			// wide_memory, sustained_memory and the lane-permutation probe: loads and
			// stores of two to four dwords per lane issue four consecutive lanes
			// together, and a stream of one-beat store batches keeps one batch per
			// cycle (32 addresses can wait for their data, 16 payloads behind a
			// held data exit).
			WideQuads:        true,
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
		},
		// KFD GC 9.4.3 cache topology reports 64 B for SQC and MALL,
		// and 128 B for vector L1 and L2.
		log2CacheLineSize:              6,
		log2DataCacheLineSize:          7,
		log2PageSize:                   21,
		log2MemoryBankInterleavingSize: 7,
		memAddrOffset:                  0,
		dramSize:                       4 * mem.GB,
	}
}

// WithTexture sets the per-CU vector pipeline timing, writeback bandwidth,
// and the admission width of each matching batching ROB.
func (b Builder) WithTexture(spec cu.TextureSpec) Builder {
	b.texture = spec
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
	b.freq = freq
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
	b.log2PageSize = size
	return b
}

// WithMemAddrOffset sets the memory address offset.
func (b Builder) WithMemAddrOffset(offset uint64) gpubuilder.GPUBuilder {
	b.memAddrOffset = offset
	return b
}

// WithNumCUPerShaderArray sets the number of CUs per shader array.
func (b Builder) WithNumCUPerShaderArray(numCUPerShaderArray int) Builder {
	b.numCUPerShaderArray = numCUPerShaderArray
	return b
}

// WithNumShaderArray sets the number of shader arrays.
func (b Builder) WithNumShaderArray(numShaderArray int) Builder {
	b.numShaderArray = numShaderArray
	return b
}

// WithL2CacheSize sets the total capacity of each XCD's private L2.
func (b Builder) WithL2CacheSize(size uint64) Builder {
	b.l2CacheSize = size
	return b
}

// WithL2DirIssueWindow sets the number of L2 directory output entries visible
// to arbitration. Zero selects the platform preset and one selects FIFO.
func (b Builder) WithL2DirIssueWindow(window int) Builder {
	b.l2DirIssueWindow = window
	return b
}

// WithL2BankLatency sets the L2 cache bank latency in cycles.
func (b Builder) WithL2BankLatency(latency int) Builder {
	b.l2BankLatency = latency
	return b
}

// WithMALLCacheSize sets the size of the MALL (Infinity Cache) last-level
// cache.
func (b Builder) WithMALLCacheSize(size uint64) Builder {
	b.mallCacheSize = size
	return b
}

// WithMALLBankLatency sets the MALL cache bank latency in cycles.
func (b Builder) WithMALLBankLatency(latency int) Builder {
	b.mallBankLatency = latency
	return b
}

// WithMALLReadPicoseconds sets the time between two 64-byte reads that the
// L2s send to one MALL channel. Zero does not limit the rate.
func (b Builder) WithMALLReadPicoseconds(ps int) Builder {
	b.mallReadPicoseconds = ps
	return b
}

// WithHBMReadPicoseconds sets the time between two 64-byte reads that a MALL
// channel sends to its HBM channel. Zero does not limit the rate.
func (b Builder) WithHBMReadPicoseconds(ps int) Builder {
	b.hbmReadPicoseconds = ps
	return b
}

// WithMALLWriteBack sets the time that a read from HBM waits when its line
// replaces an unwritten line of the MALL, and the MALL that the GPU starts
// with: full with one unwritten line in unwrittenEvery, or empty when that is
// zero. Zero picoseconds keeps no record of unwritten lines.
func (b Builder) WithMALLWriteBack(picoseconds, unwrittenEvery int) Builder {
	b.mallWriteBackPicoseconds, b.mallUnwrittenEvery = picoseconds, unwrittenEvery
	return b
}

// WithNumMemoryBank sets the number of shared MALL/HBM channels.
func (b Builder) WithNumMemoryBank(numMemoryBank int) Builder {
	b.numMemoryBank = numMemoryBank
	return b
}

// WithDramSize sets the size of the DRAM.
func (b Builder) WithDramSize(size uint64) Builder {
	b.dramSize = size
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
// GPU that is built without it counts nothing and has no data mover.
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
		panic("MI300X memory-bank interleaving must cover a complete L2 line")
	}

	if b.numShaderArray < NumXCD || b.numShaderArray%NumXCD != 0 {
		panic("mi300x: shader arrays must partition evenly across the eight XCDs")
	}
	router := mem.AddressMapper{InterleavingSize: 1 << b.log2MemoryBankInterleavingSize,
		RangeLow: b.memAddrOffset, RangeHigh: b.memAddrOffset + b.dramSize,
		Fallback: messaging.RemotePort(name + ".RDMA.RDMARequestInside")}
	for die := range b.xcdL2 {
		b.xcdL2[die] = router
	}
	b.walkerL2 = router
	b.sharedMemory = router
	// A written sector is one MALL line; one XCD's L2 holds l2CacheSize of lines.
	b.writeDirectory = xcd.NewDirectory(b.simulation, name+".L2ReleaseDirectory", NumXCD,
		1<<b.log2DataCacheLineSize, router.InterleavingSize).
		WithPresence(1<<b.log2CacheLineSize, int(b.l2CacheSize>>b.log2DataCacheLineSize))

	b.l1TLBAddressMapper = &mem.AddressMapper{}

	// Build order is bottom-up so the mappers the shader arrays snapshot at
	// build time (the v5 caches inline the mapper contents into their Spec)
	// are fully populated before the shader arrays are built.
	b.buildDRAMControllers()
	b.buildMALL()
	b.buildL2Caches()
	b.buildDMAEngine()
	b.buildDataMover()
	b.buildRDMAEngine()
	if b.walkerSpec != nil {
		spec := *b.walkerSpec
		spec.Memory = b.walkerL2
		spec.Log2PageSize = uint(b.log2PageSize)
		b.walker = gpubuilder.BuildLocalPageTableMMU(b.simulation, name+".GMMU", spec, b.log2DataCacheLineSize)
		b.translation = b.walker.Ports.Top.AsRemote()
	}
	b.buildL2TLB()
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

	if b.dataMover != nil {
		b.gpu.DataMoverPort = b.dataMover.Ports.Outside
	}

	for _, l2TLB := range b.l2TLBs {
		b.gpu.TranslationPorts = append(b.gpu.TranslationPorts,
			l2TLB.Ports.Bottom)
	}
}

func (b *Builder) connectCP() {
	b.internalConn = directconnection.NewConnection(b.name+".InternalConn", b.simulation, b.freq)

	b.internalConn.BindPort(b.cp.Ports.ToDMA)
	b.internalConn.BindPort(b.cp.Ports.ToCaches)
	b.internalConn.BindPort(b.cp.Ports.ToCUs)
	b.internalConn.BindPort(b.cp.Ports.ToRDMA)
	b.internalConn.BindPort(b.cp.Ports.ToTranslation)
	b.internalConn.BindPort(b.cp.Ports.ToDataMover)

	if b.dataMover != nil {
		b.internalConn.BindPort(b.dataMover.Ports.Top)
		b.internalConn.BindPort(b.dataMover.Ports.Control)
	}

	rdmaCtrlPort := b.rdmaEngine.Ports.Ctrl
	b.internalConn.BindPort(rdmaCtrlPort)

	dmaToCPPort := b.dmaEngine.Ports.ToCP
	b.internalConn.BindPort(dmaToCPPort)
	// The MALL control ports that the DMA engine addresses are on this connection.
	b.internalConn.BindPort(b.dmaEngine.Ports.ToCaches)

	b.connectCPWithCUs()
	b.connectCPWithCaches()
	b.connectCPWithMigrationPeers()
	b.connectCPWithDRAMControllers()
}

func (b *Builder) connectCPWithCUs() {
	arraysPerXCD := len(b.sas) / len(b.cp.Ports.XCDDispatch)
	for xcd, port := range b.cp.Ports.XCDDispatch {
		link := directconnection.NewConnection(fmt.Sprintf("%s.XCD[%d].Dispatch", b.name, xcd),
			b.simulation, b.freq)
		link.BindPort(port)
		for _, sa := range b.sas[xcd*arraysPerXCD : (xcd+1)*arraysPerXCD] {
			for _, cuComp := range sa.CUs {
				link.BindPort(cuComp.Ports.Top)
			}
		}
	}
}

func (b *Builder) connectCPWithCaches() {
	for _, sa := range b.sas {
		for i := range b.numCUPerShaderArray {
			_, _, ctrlPort := sa.VectorCachePorts(i)
			b.internalConn.BindPort(ctrlPort)
		}

		l1sCtrlPort := sa.L1SCache.Ports.Control
		b.internalConn.BindPort(l1sCtrlPort)

		l1iCtrlPort := sa.L1ICache.Ports.Control
		b.internalConn.BindPort(l1iCtrlPort)
	}

	for _, c := range b.l2Caches {
		ctrlPort := c.Ports.Control
		b.internalConn.BindPort(ctrlPort)
	}

	// The MALL is deliberately NOT registered in the CP control list: it is a
	// write-through cache backing authoritative DRAM, so it never needs draining
	// or flushing. Its Control port is still plugged into the internal
	// connection so the control protocol topology stays fully connected.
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
	l1ToL2Conn := directconnection.NewConnection(b.name+".L1ToL2", b.simulation, b.freq)

	if b.walker != nil {
		l1ToL2Conn.BindPort(b.walker.Ports.Memory)
	}
	l1ToL2Conn.BindPort(b.rdmaEngine.Ports.RDMARequestInside)

	for _, l2 := range b.l2Caches {
		l1ToL2Conn.BindPort(l2.Ports.Top)
	}

	for _, sa := range b.sas {
		for i := range b.numCUPerShaderArray {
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
	b.l2ToMALLConnection = directconnection.NewConnection(b.name+".L2ToMALL", b.simulation, b.freq)

	for _, l2 := range b.l2Caches {
		b.l2ToMALLConnection.BindPort(l2.Ports.Bottom)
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

	// Page copies go around the L2 on both ends but, like the accesses of
	// the L2s, through the MALL: the data mover of this GPU writes
	// the MALL, and those of the other GPUs read it through the RDMA
	// engine. The MALL stays coherent with DRAM (write-through).
	if b.dataMover != nil {
		b.l2ToMALLConnection.BindPort(b.dataMover.Ports.Inside)
	}

	b.l2ToMALLConnection.BindPort(b.rdmaEngine.Ports.MigrationInside)
	if b.walker != nil {
		local := directconnection.NewConnection(b.name+".Translation", b.simulation, b.freq)
		local.BindPort(b.walker.Ports.Top)
		for _, t := range b.l2TLBs {
			local.BindPort(t.Ports.Bottom)
		}
	}
}

func (b *Builder) connectMALLAndDRAM() {
	// The MALL channels and the DMA engine, which copies around the MALL,
	// reach the interfaces of the HBM channels.
	toHBM := directconnection.NewConnection(b.name+".MALLToHBM", b.simulation, b.freq)
	toHBM.BindPort(b.dmaEngine.Ports.ToMem)
	for channel, mall := range b.malls {
		toHBM.BindPort(mall.Ports.Bottom)
		toHBM.BindPort(b.hbmInterfaces[channel].Ports.Top)
	}
	for iod := 0; iod < min(numIODs, len(b.malls)); iod++ {
		conn := directconnection.NewConnection(fmt.Sprintf("%s.IOD[%d].HBM", b.name, iod), b.simulation, b.freq)
		for channel := iod; channel < len(b.malls); channel += numIODs {
			conn.BindPort(b.hbmInterfaces[channel].Ports.Bottom)
			conn.BindPort(b.drams[channel].Ports.Top)
		}
	}
}

func (b *Builder) connectL1TLBToL2TLB() {
	tlbConn := directconnection.NewConnection(b.name+".L1TLBToL2TLB", b.simulation, b.freq)

	tlbConn.BindPort(b.l2TLBs[0].Ports.Top)

	for _, sa := range b.sas {
		for i := range b.numCUPerShaderArray {
			tlbConn.BindPort(sa.L1VTLBs[i].Ports.Bottom)
		}

		tlbConn.BindPort(sa.L1STLB.Ports.Bottom)
		tlbConn.BindPort(sa.L1ITLB.Ports.Bottom)
	}
}

func (b *Builder) buildSAs() {
	// The conventional vector path includes the address and return timing in
	// its calibrated L1 delay. TA/TD model those stages explicitly.
	l1vBankLatency := 85
	if b.texture != (cu.TextureSpec{}) {
		l1vBankLatency = 13
	}

	saBuilder := shaderarray.MakeBuilder().WithSampler(b.sampler).
		WithSimulation(b.simulation).
		WithFreq(b.freq).
		WithGPUID(b.gpuID).
		WithNumCUs(b.numCUPerShaderArray).
		WithLog2CacheLineSize(b.log2CacheLineSize).
		WithLog2VectorCacheLineSize(b.log2DataCacheLineSize).
		WithLog2PageSize(b.log2PageSize).
		WithL1TLBAddressMapper(b.l1TLBAddressMapper).
		// Use the CDNA3 ALU for MI300X timing simulation.
		WithALUBuilder(func() emu.ALU { return cdna3.NewALU(nil) }).
		// Decode with CDNA3 semantics so FLAT/GLOBAL SADDR addressing is
		// resolved correctly (the default disassembler decodes as GCN3, which
		// mis-handles SADDR=0 -> wrong address / "page not found").
		WithDecoderBuilder(func() emu.Decoder {
			d := insts.NewDisassembler()
			d.IsCDNA3 = true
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
		// Model 64 ways (four sets), following the adjacent-generation design.
		WithL1VNumWays(64).
		WithL1VSetIndexing(cache.SetIndexing{Mapping: cache.SetMappingModulo, LineStride: 1}).
		WithL1VTLBGeometry(1, 32).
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
		// v_mul_lo_u32), or one of any other kind (v_fma_f32, v_mov_b64, a
		// scalar register or constant source), and any number of s_nop.
		WithIssueRotation(true).
		WithVALUIssueOverlap(true).
		WithUniformVALUCycles(true).
		// instruction_cost and loop_wait on MI300X: a wavefront buffers two
		// 32-byte instruction blocks and requests the next block once it has
		// issued the instruction holding the last byte of one, at most one
		// request every 16 cycles. With a bank latency of 7 cycles, a block
		// that hits in the L1 instruction cache reaches the CU 16 cycles after
		// its request and can issue in the cycle after. A taken branch requests
		// its target block 3 cycles after it issues, so the target issues on
		// the SIMD's turn 20 cycles after the branch. That holds with 16
		// wavefronts on the CU too (s_branch chains cost the same at 64 to
		// 1024 threads per block): of the CU's one block request per cycle, a
		// branch target goes before the blocks that wavefronts read ahead.
		WithInstBlockFetch(32, 2, 16).
		WithL1IGeometry(64*mem.KB, 8).
		WithL1IBankLatency(7).
		// A conditional branch on SCC issues no earlier than 8 cycles after the
		// scalar ALU instruction before it: one idle turn after s_cmp.
		WithSCCToBranchCycles(8).
		// code_fetch_latency on MI300X: the first pass over cold code costs
		// 11 to 16 ns per 64-byte line on top of executing it, far less than
		// one L2 and MALL round trip per line. The CU reads eight lines ahead
		// of a wavefront's block fetches into the L1 instruction cache, which
		// gives 13 to 14 ns per line; the depth is fitted to this benchmark.
		WithInstPrefetchLines(8)

	for i := 0; i < b.numShaderArray; i++ {
		saName := fmt.Sprintf("%s.SA[%d]", b.name, i)
		die := i / (b.numShaderArray / NumXCD)
		sa := saBuilder.WithL1AddressMapper(&b.xcdL2[die]).
			WithL1VStoreObserver(b.writeDirectory.Stores(die)).Build(saName)

		b.sas = append(b.sas, sa)
	}
}

func (b *Builder) buildL2Caches() {
	byteSize := b.l2CacheSize / l2SlicesPerXCD

	spec := writeback.DefaultSpec()
	// With one line per stripe, consecutive lines within a slice are
	// l2SlicesPerXCD global lines apart. Wider stripes keep the default hash.
	if b.log2MemoryBankInterleavingSize == b.log2DataCacheLineSize {
		spec.SetIndexing = cache.SetIndexing{
			Mapping:    cache.SetMappingModulo,
			LineStride: l2SlicesPerXCD,
		}
	}
	spec.Freq = b.freq
	spec.Log2BlockSize = b.log2DataCacheLineSize
	spec.NumWays = 16
	spec.NumSets = int((byteSize) / (uint64(spec.NumWays) * (1 << spec.Log2BlockSize)))
	spec.NumMSHREntries = 512
	spec.NumReqPerCycle = 64
	spec.DirectoryWidth = spec.NumReqPerCycle
	spec.BankWidth = spec.NumReqPerCycle
	spec.DirIssueWindow = b.l2DirIssueWindow
	if spec.DirIssueWindow == 0 {
		// The Gaussian calibration compared all windows in the 64-entry output queue.
		spec.DirIssueWindow = 31
	}
	spec.DirPipelineStall = queueing.PipelineStallLastStageBlocking
	// Issue consecutive write hits to a resident line on successive cache cycles.
	spec.SameLineWriteHitInterval = 1
	spec.BankLatency = b.l2BankLatency
	spec.DirLatency = 2
	spec.MaxInFlightFetches = 512
	spec.MaxInFlightEvictions = 512

	for _, mall := range b.malls {
		dst := b.buildLineAdapter(mall.Name())
		b.sharedMemory.Destinations = append(b.sharedMemory.Destinations, dst)
	}
	spec.Bottom = mem.AddressMapper{Destinations: b.sharedMemory.Destinations,
		InterleavingSize: b.sharedMemory.InterleavingSize}
	for die := range b.xcdL2 {
		b.buildPrivateL2(die, spec)
	}
	// The package GMMU consistently accesses each PTE through the same
	// physical L2 slice. Adjacent stripes spread the walker's accesses across
	// XCDs while preserving the same slice index used by each local L1.
	for n := range NumXCD * l2SlicesPerXCD {
		b.walkerL2.Destinations = append(b.walkerL2.Destinations, b.xcdL2[n/l2SlicesPerXCD].Destinations[n%l2SlicesPerXCD])
	}
}

func (b *Builder) buildPrivateL2(die int, spec writeback.Spec) {
	for slice := range l2SlicesPerXCD {
		name := fmt.Sprintf("%s.XCD[%d].L2Cache[%d]", b.name, die, slice)
		l2 := modeling.MakeBuilder[*writeback.Comp](spec).WithSimulation(b.simulation).
			WithResources(writeback.Resources{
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
	spec.Freq = b.freq
	spec.LowerLineBytes = 1 << b.log2CacheLineSize
	spec.LowerMemory = *b.mallChannels
	// Several XCDs write back the same line at a kernel release. The MALL
	// takes the writes to one of its lines one after another, so the later
	// ones leave the interface as a single write.
	spec.CombineWrites = true
	// A kernel reads what a kernel wrote from the MALL. The read kernel of
	// global_memory_concurrency takes 0.20 us for each further MiB of a cfd5
	// payload that the write kernel left in the MALL, from 48 to 112 MiB,
	// against 0.13 us for its control: 5.3 TB/s
	// (docs/mi300x-vector-memory.md, "Reads from the MALL and from HBM").
	// The simulated MALL answers as fast as it is asked, so the interface
	// gives the 64-byte reads of a channel one turn every
	// mallReadPicoseconds; 1.55 ns is 5.3 TB/s for the 128 channels. The
	// measurement spreads its reads evenly over the channels and does not
	// show how the device shares the rate.
	//
	// A store takes no turn: the L2 of MI300X sends no read for a store
	// (TCC_EA0_RDREQ stays at the few hundred of the control kernel while the
	// write kernel sends 1.3 million 64-byte writes). The simulated L2
	// fetches the line before it writes part of it.
	spec.ReadIntervalPicoseconds = b.mallReadPicoseconds
	adapter := modeling.MakeBuilder[*lineadapter.Comp](spec).WithSimulation(b.simulation).
		WithResources(lineadapter.Resources{XCDDirectory: b.writeDirectory, Stores: b.writeDirectory}).
		Build(name + ".MALLInterface")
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
// The MALL is modeled as a read- and write-allocating write-through cache
// rather than a write-back cache: a write allocates the line and also writes
// DRAM. DRAM stays authoritative, so a host copy can go around the MALL
// (buildDMAEngine). Write-through also means the MALL never holds dirty data,
// so it needs no flush and stays out of the CP control list; this avoids the
// deadlock that stacking two write-back caches (L2 over MALL) and flushing
// both at every kernel boundary would cause (the L2 writes back into a MALL
// that is itself flushing), and the O(256 MB) write-back scan per kernel. The
// interface of each HBM channel records which lines the MALL of the device
// would not have written yet (buildHBMInterface).
func (b *Builder) buildMALL() {
	byteSize := b.mallCacheSize / uint64(b.numMemoryBank)

	spec := writethroughcache.DefaultSpec()
	spec.Freq = b.freq
	spec.WritePolicy = "write-through"
	spec.Log2BlockSize = b.log2CacheLineSize
	spec.NumWays = 16
	spec.NumSets = int((byteSize) / (uint64(spec.NumWays) * (1 << spec.Log2BlockSize)))
	spec.NumMSHREntries = 512
	spec.NumReqPerCycle = 64
	spec.DirectoryWidth = spec.NumReqPerCycle
	spec.BankWidth = spec.NumReqPerCycle
	spec.NumBanks = 16
	spec.BankLatency = b.mallBankLatency
	spec.DirLatency = 2
	spec.MaxInFlightRequests = 512

	for i := 0; i < b.numMemoryBank; i++ {
		cacheName := fmt.Sprintf("%s.MALL[%d]", b.memoryStackName(i), i/numIODs%channelsPerStack)
		spec.Bottom = mem.AddressMapper{Destinations: []messaging.RemotePort{
			b.buildHBMInterface(cacheName, int(byteSize>>b.log2CacheLineSize), b.drams[i].Ports.Top.AsRemote())}}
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
		// The MALL is a memory-side cache: the L2s, the RDMA engine and the
		// page copies of the data mover reach it through the same
		// interleaving. Only the host copies of the DMA engine go around it.
		b.mallChannels.Destinations = append(b.mallChannels.Destinations, mall.Ports.Top.AsRemote())
	}
}

func (b *Builder) buildDRAMControllers() {
	b.mallChannels = &mem.AddressMapper{InterleavingSize: 1 << b.log2MemoryBankInterleavingSize}

	for i := 0; i < b.numMemoryBank; i++ {
		dramName := fmt.Sprintf("%s.DRAM[%d]", b.memoryStackName(i), i/numIODs%channelsPerStack)

		// Storage is global: all HBM channels share one mem.Storage and
		// read/write it at the request's address (no storage conversion).
		//
		// The L2->DRAM mapper interleaves addresses across the HBM channels
		// at log2MemoryBankInterleavingSize (128 B), so each controller sees a
		// strided address. The bank selector is a contiguous-bit modulo, so to
		// stripe finely across all 16 banks we first strip the inter-controller
		// interleave with the bank-selection conversion (BankAddrConv*);
		// BankSelectorLog2InterleaveSize=6 then stripes the resulting
		// controller-local address at 64 B granularity. The conversion affects
		// bank selection only — storage stays global.
		spec := simplebankedmemory.DefaultSpec()
		spec.Freq = 1 * timing.GHz
		spec.NumBanks = 16
		spec.BankPipelineWidth = 1
		// Model the extra round trip beyond MALL on a dependent HBM read.
		// The pipeline can still accept one request per bank per nanosecond.
		spec.BankPipelineDepth = 96
		spec.StageLatency = 1
		spec.BankSelectorLog2InterleaveSize = 6
		spec.PostPipelineBufSize = 128
		spec.BankAddressConversion.Kind = "interleaving"
		spec.BankAddressConversion.InterleavingSize = 1 << b.log2MemoryBankInterleavingSize
		spec.BankAddressConversion.NumElements = b.numMemoryBank
		spec.BankAddressConversion.ElementIndex = i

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

// buildHBMInterface builds the interface of the HBM channel below the MALL
// channel mall, which holds lines lines. The reads of the MALL for lines that
// it does not hold pass it, and the host copies of the DMA engine, which go
// around the MALL.
//
// The first read of global_memory_read, cfd5 grid, was measured on data that
// the MALL does not hold, with the memory side in different states
// (docs/mi300x-vector-memory.md, "Reads from the MALL and from HBM"). For
// each further MiB from 48 to 112 MiB the kernel takes
//
//   - 0.27 to 0.28 us when the lines that its reads replace in the MALL were
//     dropped by a host copy or were read from HBM themselves,
//   - 0.47 us when a kernel wrote them, and
//   - 0.34 to 0.35 us after the vector-add warmer, which reads two lines for
//     each line it writes; the reference measurements give 0.37 to 0.39 us.
//
// The interface therefore gives the reads of a MALL channel one turn every
// hbmReadPicoseconds (2.15 ns is 0.275 us per MiB), and a read whose line
// replaces a line that a kernel wrote and that has not been replaced since
// waits mallWriteBackPicoseconds longer (3.65 ns is 0.47 us per MiB). The
// simulated MALL writes every line through at once; the interface keeps the
// record of the lines that the device would not have written yet. That the
// device writes such a line to HBM when it replaces it is an inference from
// these times. The GPU starts with a MALL that fits the references, which
// ran the warmer: full, with one unwritten line in mallUnwrittenEvery (0.37 us
// per MiB with every second line).
func (b *Builder) buildHBMInterface(mall string, lines int, memory messaging.RemotePort) messaging.RemotePort {
	spec := lineadapter.DefaultSpec()
	spec.Freq = b.freq
	spec.LowerLineBytes = 1 << b.log2CacheLineSize
	spec.Destination = memory
	spec.ReadIntervalPicoseconds = b.hbmReadPicoseconds
	spec.Upper = messaging.RemotePort(mall + ".Bottom")
	if b.mallWriteBackPicoseconds > 0 {
		spec.UpperLines, spec.UpperUnwrittenEvery = lines, b.mallUnwrittenEvery
		spec.WriteBackPicoseconds = b.mallWriteBackPicoseconds
	}
	adapter := modeling.MakeBuilder[*lineadapter.Comp](spec).WithSimulation(b.simulation).
		WithResources(lineadapter.Resources{Stores: b.writeDirectory}).Build(mall + ".HBMInterface")
	b.buildPort(adapter, "Top", l2CachePortBufSize)
	b.buildPort(adapter, "Bottom", l2CachePortBufSize)
	b.hbmInterfaces = append(b.hbmInterfaces, adapter)
	return adapter.Ports.Top.AsRemote()
}

func (b *Builder) buildRDMAEngine() {
	name := fmt.Sprintf("%s.RDMA", b.name)

	spec := rdma.DefaultSpec()
	spec.Freq = 1 * timing.GHz
	spec.LocalModules = b.sharedMemory
	spec.RemoteRDMAAddressTable = b.rdmaAddressMapper
	spec.DeviceID = b.gpuID
	spec.Log2PageSize = b.log2PageSize
	spec.MigrationModules = *b.mallChannels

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

// buildDMAEngine builds the engine of the host copies. On the device the
// MALL holds no line of a host copy afterwards, in either direction: after a
// host write of data that the MALL held, and after a host read of them, a
// kernel reads the data from HBM (docs/mi300x-vector-memory.md, "Reads from
// the MALL and from HBM"). The engine therefore accesses the interfaces of
// the HBM channels and has the MALL channels of a copy drop its lines.
// Whether the copy of the device passes the MALL was not measured.
func (b *Builder) buildDMAEngine() {
	spec := dma.DefaultSpec()
	spec.LocalDataSource = mem.AddressMapper{InterleavingSize: b.mallChannels.InterleavingSize}
	for channel, mall := range b.malls {
		spec.LocalDataSource.Destinations = append(spec.LocalDataSource.Destinations,
			b.hbmInterfaces[channel].Ports.Top.AsRemote())
		spec.CopyInvalidates = append(spec.CopyInvalidates, mall.Ports.Control.AsRemote())
	}
	// The DMA engine accesses one MALL line at a time.
	spec.Log2AccessSize = b.log2CacheLineSize
	b.dmaEngine = dma.MakeBuilder().
		WithSimulation(b.simulation).
		WithSpec(spec).
		Build(fmt.Sprintf("%s.DMA", b.name))

	b.buildPort(b.dmaEngine, "ToCP", dmaToCPBufSize)
	b.buildPort(b.dmaEngine, "ToMem", dmaToMemBufSize)
	b.buildPort(b.dmaEngine, "ToCaches", dmaToMemBufSize)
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

func (b *Builder) buildCP() {
	spec := cp.DefaultSpec()
	spec.Freq = b.freq
	// This calibration changes the sustained dispatch rates only. The
	// fixed launch and completion delays are separate from those rates.
	spec.ConstantKernelLaunchOverhead = 0
	spec.SubsequentKernelLaunchOverhead = 0
	spec.ConstantKernelOverhead = 0

	// These per-XCD dispatch periods were calibrated in cycles using the
	// empty-kernel sweep. At 1680 MHz across eight XCDs, 10 and 21 cycles
	// correspond to about 0.74 and 1.56 ns, respectively, per work-group
	// for one- and sixteen-wave work-groups.
	spec.Alg = "per-die"
	b.setKernelRelease(&spec)
	spec.NumDies = NumXCD
	spec.WavefrontDispatchCycles = 21
	spec.WavefrontsPerDispatchPeriod = 16
	spec.MinWorkGroupDispatchCycles = 10

	spec.Driver = b.driverPort
	spec.DMAEngine = b.dmaEngine.Ports.ToCP.AsRemote()
	spec.RDMA = b.rdmaEngine.Ports.Ctrl.AsRemote()
	for _, sa := range b.sas {
		for _, c := range sa.CUs {
			spec.CUs = append(spec.CUs, cp.DescribeCU(cu.DispatcherView{CU: c}))
		}
		for i := range sa.CUs {
			_, _, ctrl := sa.VectorCachePorts(i)
			spec.L1VCaches = append(spec.L1VCaches, ctrl.AsRemote())
		}
		spec.L1SCaches = append(spec.L1SCaches, sa.L1SCache.Ports.Control.AsRemote())
		spec.L1ICaches = append(spec.L1ICaches, sa.L1ICache.Ports.Control.AsRemote())
	}
	for _, c := range b.l2Caches {
		spec.L2Caches = append(spec.L2Caches, c.Ports.Control.AsRemote())
	}
	ats, tlbs := gpubuilder.MigrationPeers(b.sas, b.l2TLBs)
	spec.AddressTranslators = gpubuilder.RemotePorts(ats)
	spec.TLBs = gpubuilder.RemotePorts(tlbs)
	if b.dataMover != nil {
		spec.DataMover = b.dataMover.Ports.Top.AsRemote()
	}

	b.cp = cp.MakeBuilder().WithSampler(b.sampler).WithXCDDirectory(b.writeDirectory).
		WithSimulation(b.simulation).
		WithSpec(spec).
		WithMonitor(b.monitor).
		Build(b.name + ".CommandProcessor")

	b.buildPort(b.cp, "ToDriver", cpPortBufSize)
	b.buildPort(b.cp, "ToDMA", cpPortBufSize)
	b.buildPort(b.cp, "ToCUs", cpPortBufSize)
	for die := range spec.NumDies {
		b.buildPort(b.cp, fmt.Sprintf("XCDDispatch[%d]", die), cpPortBufSize)
	}
	b.buildPort(b.cp, "ToCaches", cpPortBufSize)
	b.buildPort(b.cp, "ToRDMA", cpPortBufSize)
	b.buildPort(b.cp, "ToTranslation", cpPortBufSize)
	b.buildPort(b.cp, "ToDataMover", cpPortBufSize)
	b.buildPort(b.cp, "PageMigration", cpPortBufSize)
}

// buildDataMover builds the data mover, which pulls the pages that migrate
// to this GPU from the MALL of the other GPUs into its MALL. A GPU that is
// built on its own, without WithPageMigration and so without the memory of
// other GPUs, has none.
func (b *Builder) buildDataMover() {
	b.dataMover = gpubuilder.BuildDataMover(b.simulation,
		b.name, b.freq, 1<<b.log2CacheLineSize,
		*b.mallChannels, b.pageMigration)
}

// connectCPWithMigrationPeers connects the Control ports of the address
// translators and the TLBs, which the command processor controls during
// page migration.
func (b *Builder) connectCPWithMigrationPeers() {
	ats, tlbs := gpubuilder.MigrationPeers(b.sas, b.l2TLBs)
	for _, port := range append(ats, tlbs...) {
		b.internalConn.BindPort(port)
	}
}

func (b *Builder) buildL2TLB() {
	numWays := 64

	spec := tlb.DefaultSpec()
	spec.Freq = b.freq
	spec.NumWays = numWays
	spec.NumSets = 64
	spec.NumMSHREntries = 64
	spec.NumReqPerCycle = 1024
	// L1 vector TLB capacity probes measure roughly 58 ns of additional
	// latency for a resident L2 translation, including the return path.
	spec.Latency = 96
	spec.Log2PageSize = b.log2PageSize

	spec.Bottom = mem.AddressMapper{Destinations: []messaging.RemotePort{b.translation}}
	l2TLB := modeling.MakeBuilder[*tlb.Comp](spec).WithSimulation(b.simulation).
		Build(fmt.Sprintf("%s.L2TLB", b.name))

	b.buildPort(l2TLB, "Top", l2TLBPortBufSize)
	b.buildPort(l2TLB, "Bottom", l2TLBPortBufSize)
	b.buildPort(l2TLB, "Control", ctrlPortBufSize)

	b.l2TLBs = append(b.l2TLBs, l2TLB)

	b.l1TLBAddressMapper.Destinations = []messaging.RemotePort{l2TLB.Ports.Top.AsRemote()}
}
