package timingconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/cache/writeback"
	"github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/datamover"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/mmu"
	pt "github.com/sarchlab/akita/v5/mem/vm/pagetableprotocol"
	"github.com/sarchlab/akita/v5/mem/vm/tlb"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/queueing"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/heteromark/fir"
	"github.com/sarchlab/mgpusim/v5/amd/driver"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/gpubuilder"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi300x"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/r9nano"
	"github.com/sarchlab/mgpusim/v5/amd/sampling"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/dma"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorat"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorcache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorrob"
)

// standaloneGPU is one GPU that a caller assembles itself with the exported
// builder of its type, without the platform builder of this package and as
// before page migration: the GPU builder gets no page-migration
// configuration, and the caller connects the ports that ExternalPorts
// returns, an MMU, and a driver that migrates nothing.
type standaloneGPU struct {
	sim    *simulation.Simulation
	rt     *gpuruntime.Runtime
	gpu    *gpubuilder.GPU
	driver *driver.Comp
}

//nolint:funlen // Keep the assembly of a caller in one place.
func buildStandaloneGPU(
	t *testing.T,
	gpuType string,
	log2PageSize uint64,
	basePortsOnly bool,
	configure func(gpubuilder.GPUBuilder) gpubuilder.GPUBuilder,
) standaloneGPU {
	t.Helper()

	s := simulation.MakeBuilder().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})

	port := func(owner interface {
		BindPort(string, messaging.Port)
	}, name string) messaging.Port {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 4096, OutgoingCapacity: 4096}).
			Build()
		owner.BindPort(name, p)

		return p
	}

	storage := mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(2 * deviceBytes).Build("GlobalStorage")
	pageTable := vm.MakePageTableBuilder().WithSimulation(s).WithLog2PageSize(log2PageSize).Build("PageTable")

	mmuSpec := mmu.DefaultSpec()
	mmuSpec.Freq = timing.GHz
	mmuSpec.Latency = 100
	mmuSpec.Log2PageSize = log2PageSize
	mmuComp := modeling.MakeBuilder[*mmu.Comp](mmuSpec).WithSimulation(s).
		WithResources(mmu.Resources{PageTable: pageTable}).
		Build("MMU")
	port(mmuComp, "Top")
	port(mmuComp, "Control")

	sampler := sampling.NewSimulationEngine(s, *sampling.SampledRunnerGranularyFlag,
		*sampling.SampledRunnerThresholdFlag, *sampling.SampledRunnerFlag)

	var builder gpubuilder.GPUBuilder
	if gpuType == "mi300x" {
		builder = mi300x.MakeBuilder().WithSampler(sampler).WithSimulation(s).WithMMU(mmuComp).
			WithLog2PageSize(log2PageSize).WithGlobalStorage(storage).WithDriverPort("Driver.GPU")
	} else {
		builder = r9nano.MakeBuilder().WithSampler(sampler).WithSimulation(s).WithMMU(mmuComp).
			WithLog2PageSize(log2PageSize).WithGlobalStorage(storage).WithDriverPort("Driver.GPU")
	}

	if configure != nil {
		builder = configure(builder)
	}
	gpu := builder.
		WithGPUID(1).
		WithMemAddrOffset(deviceBytes).
		WithRDMAAddressMapper(mem.AddressMapper{
			InterleavingSize: deviceBytes,
			Destinations:     []messaging.RemotePort{"CPU", "GPU[1].RDMA.RDMADataOutside"},
		}).
		Build("GPU[1]")

	conn := directconnection.NewConnection("InterDeviceConn", s, timing.GHz)
	conn.BindPort(mmuComp.Ports.Top)

	// A caller connects either every port that the GPU hands out, or only
	// the ports that a GPU had before page migration.
	external := gpu.ExternalPorts()
	if basePortsOnly {
		external = append([]messaging.Port{
			gpu.CommandProcessorPort, gpu.RDMARequestPort, gpu.RDMADataPort,
		}, gpu.TranslationPorts...)
	}

	for _, p := range external {
		conn.BindPort(p)
	}

	// The driver of a platform whose GPUs cannot migrate pages.
	spec := driver.DefaultSpec()
	spec.PageMigration.Policy = driver.PageMigrationNone
	spec.H2DCycles, spec.D2HCycles = 500, 300
	spec.GPUs = []messaging.RemotePort{gpu.CommandProcessorPort.AsRemote()}

	runtimeSpec := gpuruntime.DefaultRuntimeSpec()
	runtimeSpec.Log2PageSize = log2PageSize
	runtimeSpec.Devices = []gpuruntime.DeviceProperties{
		{CUCount: len(gpu.CommandProcessor.Spec.CUs), DRAMSize: deviceBytes},
	}

	rt := gpuruntime.NewRuntime(s, "Runtime", runtimeSpec, pageTable, storage)
	d := driver.MakeBuilder().WithSimulation(s).WithSpec(spec).
		WithResources(driver.Resources{Runtime: rt, PageTable: pageTable, GlobalStorage: storage}).
		Build("Driver")

	for _, name := range []string{
		driver.GPUPortName, driver.PageMigrationPortName, driver.MigrationNotificationPortName,
	} {
		conn.BindPort(port(d, name))
	}

	return standaloneGPU{sim: s, rt: rt, gpu: gpu, driver: d}
}

// copyKernel queues the FIR kernel with one tap of 1.0 on the GPU of a
// queue: the GPU reads floats at src and writes them at dst.
func copyKernel(
	t *testing.T,
	rt *gpuruntime.Runtime,
	ctx gpuruntime.Context,
	q gpuruntime.CommandQueue,
	gpuType string,
	dst, src gpuruntime.Ptr,
	floats int,
) {
	t.Helper()

	const group = 64

	file := "kernels.hsaco"
	if gpuType == "mi300x" {
		file = "kernels_gfx942.hsaco"
	}

	data, err := os.ReadFile(filepath.Join("..", "..", "..", "benchmarks", "heteromark", "fir", file))
	if err != nil {
		t.Fatal(err)
	}

	code := insts.LoadKernelCodeObjectFromBytes(data, "FIR")
	if code == nil {
		t.Fatal("missing FIR kernel")
	}

	one := rt.AllocateMemory(ctx, 4)
	history := rt.AllocateMemory(ctx, 4)
	benchmarks.Upload(rt, q, one, []float32{1})

	var args any = &fir.GCN3KernelArgs{Output: dst, Filter: one, Input: src, History: history, NumTaps: 1}
	if gpuType == "mi300x" {
		args = &fir.CDNA3KernelArgs{
			Output: dst, Filter: one, Input: src, History: history, NumTaps: 1,
			HiddenBlockCountX: uint32(floats / group), HiddenBlockCountY: 1, HiddenBlockCountZ: 1,
			HiddenGroupSizeX: group, HiddenGroupSizeY: 1, HiddenGroupSizeZ: 1,
		}
	}

	rt.EnqueueLaunchKernel(q, code, [3]uint32{uint32(floats), 1, 1}, [3]uint16{group, 1, 1}, args)
}

// The exported builders of R9 Nano and MI300X build a GPU that works on its
// own, with the configuration that they needed before page migration and no
// WithPageMigration: such a GPU has nothing to copy pages from, so it has no
// data mover, and every port that it hands out is a port. Whether the caller
// connects all of them or only the ports that a GPU had before, a host
// uploads to the GPU, a kernel runs on it, and the host downloads the result.
func TestAGPUBuiltOnItsOwnNeedsNoPageMigrationConfiguration(t *testing.T) {
	for _, g := range gpuTypes {
		for _, ports := range []string{"every-port", "ports-as-before"} {
			t.Run(g.name+"/"+ports, func(t *testing.T) {
				p := buildStandaloneGPU(t, g.name, g.log2PageSize, ports == "ports-as-before", nil)
				if err := p.sim.Initialize(); err != nil {
					t.Fatal(err)
				}
				p.mustHaveNoDataMover(t)
				p.mustRunAKernel(t, g.name)
			})
		}
	}
}

func (p standaloneGPU) mustHaveNoDataMover(t *testing.T) {
	t.Helper()

	for _, c := range p.sim.Components() {
		if mover, ok := c.(*datamover.Comp); ok {
			t.Fatalf("a GPU without peers has the data mover %s", mover.Name())
		}
	}

	if p.gpu.DataMoverPort != nil || p.gpu.CommandProcessor.Spec.DataMover != "" ||
		slices.Contains(p.gpu.ExternalPorts(), nil) {
		t.Fatalf("the GPU hands out a data mover that it does not have: %q",
			p.gpu.CommandProcessor.Spec.DataMover)
	}
}

// The resource belongs to the MI300X vector L1, while other L1 paths and GPU
// models keep their directory admission and CU coalescing timing.
func TestVectorTagTimingIsScopedToMI300X(t *testing.T) {
	for _, g := range gpuTypes {
		t.Run(g.name, func(t *testing.T) {
			p := buildStandaloneGPU(t, g.name, g.log2PageSize, false, nil)
			checkVectorBatchPath(t, p, g.name == "mi300x")
			checkVectorTLBGeometry(t, p, g.name == "mi300x")
			checkVectorCacheTypes(t, p, g.name == "mi300x")
		})
	}
}

func checkVectorCacheTypes(t *testing.T, p standaloneGPU, mi300x bool) {
	t.Helper()
	var units, vectorCaches, otherCaches int
	for _, component := range p.sim.Components() {
		switch c := component.(type) {
		case *cu.Comp:
			units++
			if c.Spec.DwordCoalescingAtL1 != mi300x {
				t.Errorf("%s: unexpected CU timing", c.Name())
			}
		case *vectorcache.Comp:
			if !mi300x {
				t.Fatalf("%s: unexpected MI300X vector L1", c.Name())
			}
			vectorCaches++
			checkTextureCache(t, c)
		case *writethrough.Comp:
			vector := strings.Contains(c.Name(), ".L1VCache[")
			if vector {
				vectorCaches++
			} else {
				otherCaches++
			}
			if vector && mi300x {
				t.Errorf("generic L1 on texture path")
			} else if c.Spec.TagBanks.Enabled() {
				t.Errorf("%s: unexpected tag bank configuration %+v", c.Name(), c.Spec.TagBanks)
			}
		}
	}
	if units == 0 || vectorCaches == 0 || otherCaches == 0 {
		t.Fatalf("missing components: %d CUs, %d vector and %d other L1s", units, vectorCaches, otherCaches)
	}
}

func checkVectorTLBGeometry(t *testing.T, p standaloneGPU, mi300x bool) {
	t.Helper()
	sets, ways := 4, 64
	if mi300x {
		sets, ways = 1, 32
	}
	for _, component := range p.sim.Components() {
		if v, ok := component.(*tlb.Comp); ok && strings.Contains(v.Name(), ".L1VTLB[") {
			if v.Spec.NumSets != sets || v.Spec.NumWays != ways {
				t.Fatalf("%s: TLB geometry %d × %d, want %d × %d", v.Name(), v.Spec.NumSets, v.Spec.NumWays, sets, ways)
			}
		}
	}
}

func checkTextureCache(t *testing.T, c *vectorcache.Comp) {
	t.Helper()
	if got := c.Spec.SetIndexing; got.Mapping != cache.SetMappingModulo || got.LineStride != 1 {
		t.Errorf("%s: want single-cache modulo indexing, got %+v", c.Name(), got)
	}
	if c.Spec.BankLatency != 13 {
		t.Errorf("%s: vector L1 bank latency = %d cycles, want 13", c.Name(), c.Spec.BankLatency)
	}
	if s := c.Spec; s.StoreBufferEntries != 256 || s.SectorIssueInterval != 1 || s.StoreAcksPerCycle != 2 {
		t.Errorf("%s: unexpected store buffer %d, sector interval %d, acks %d",
			c.Name(), s.StoreBufferEntries, s.SectorIssueInterval, s.StoreAcksPerCycle)
	}
	// One port per set: four cycles for a stored line, two for a line read around the cache.
	if s := c.Spec; s.NumSets != 4 || s.SetPortStoreCycles != 4 || s.SetPortReadCycles != 2 {
		t.Errorf("%s: %d sets, set port %d cycles per stored line and %d per bypass read",
			c.Name(), s.NumSets, s.SetPortStoreCycles, s.SetPortReadCycles)
	}
}

func checkVectorBatchPath(t *testing.T, p standaloneGPU, mi300x bool) {
	t.Helper()
	var units, robs, ats int
	for _, component := range p.sim.Components() {
		switch c := component.(type) {
		case *cu.Comp:
			units++
			checkTextureWiring(t, c, mi300x)
		case *vectorat.Comp:
			ats++
			if !mi300x || len(c.Ports.StoreData) != 1 || c.Ports.StoreData[0].Connection() == nil ||
				c.Spec.ReadBanks != 8 || c.Spec.ReadReplayCycles != 5 {
				t.Fatalf("%s: unexpected vector AT read return timing", c.Name())
			}
			// The payload meets its address after the link, directory and 13-cycle bank.
			if s := c.Spec; !s.StoreDataSerial || s.StoreDataEntries != 6 || s.StoreLanesPerBeat != 4 ||
				s.StoreBankLatency != 17 {
				t.Fatalf("%s: unexpected vector AT store data timing", c.Name())
			}
		case *vectorrob.Comp:
			robs++
			if !mi300x || !strings.Contains(c.Name(), ".L1VROB[") || c.Spec.NumReqPerCycle != 4 {
				t.Fatalf("%s: unexpected batch ROB", c.Name())
			}
		}
	}
	if mi300x && (robs != units || ats != units) {
		t.Fatalf("got %d batch ROBs and %d batch ATs for %d CUs", robs, ats, units)
	}
}

func checkTextureWiring(t *testing.T, c *cu.Comp, mi300x bool) {
	t.Helper()
	if mi300x {
		want := cu.TextureSpec{
			WideQuads:        true,
			StorePairEntries: 1, StoreAddressEntries: 32, StoreDataEntries: 6, StoreDataWaitEntries: 16,
			TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 16,
			L1ReadBanks: 8, L1ReadReplayCycles: 5,
			ReadNoticeAfterHandoff: 76, ReadNoticeAfterFirstWrite: 24, ReadNoticeAfterLastWrite: 4, ExtraWordHalfCycles: 3,
			FairIssue: true, StoreDataLatency: 8, StoreDataSerial: true, StoreLanesPerBeat: 4,
			StoreReply: true, StoreNoticeLatency: 24,
			StoreBufferEntries: 256, StoreSectorInterval: 1, StoreAcksPerCycle: 2,
			SetPortStoreCycles: 4, SetPortReadCycles: 2}
		if c.Spec.Texture != want || len(c.Ports.StoreData) != 1 || c.Spec.StoreDataTarget == "" ||
			c.Ports.StoreData[0].Connection() == nil || len(c.Ports.VectorBatch) != 1 ||
			c.Ports.VectorBatch[0].Connection() == nil ||
			c.Ports.VectorMem.Connection() != nil {
			t.Fatalf("%s: incorrect batch port or timing", c.Name())
		}
	} else if len(c.Ports.VectorBatch) != 0 || len(c.Ports.StoreData) != 0 || c.Ports.VectorMem.Connection() == nil {
		t.Fatalf("%s: incorrect scalar vector-memory path", c.Name())
	}
}

func TestMI300XConventionalVectorTiming(t *testing.T) {
	p := buildStandaloneGPU(t, "mi300x", 12, false, func(b gpubuilder.GPUBuilder) gpubuilder.GPUBuilder {
		return b.(mi300x.Builder).WithTexture(cu.TextureSpec{})
	})
	checkVectorBatchPath(t, p, false)
	checkVectorTLBGeometry(t, p, true)
	for _, component := range p.sim.Components() {
		if l1, ok := component.(*writethrough.Comp); ok && strings.Contains(l1.Name(), ".L1VCache[") {
			checkMI300XVectorTags(t, l1.Spec, 85)
		}
		c, ok := component.(*cu.Comp)
		if !ok {
			continue
		}
		s := c.Spec
		if s.VecMemInstPipelineStages != 2 || s.VecMemTransPipelineStages != 4 || s.VecMemTransPipelineWidth != 8 ||
			s.MemPipelineBufferSize != 64 || s.MaxCoalescingPenalty != 3 || !s.DwordCoalescingAtL1 {
			t.Errorf("%s: zero TextureSpec must restore the conventional MI300X vector timing", c.Name())
		}
	}
}

func checkMI300XVectorTags(t *testing.T, spec writethrough.Spec, wantLatency int) {
	t.Helper()
	if spec.BankLatency != wantLatency {
		t.Errorf("MI300X vector L1 bank latency = %d, want %d cycles", spec.BankLatency, wantLatency)
	}
	banks := spec.TagBanks
	if banks.NumBanks != 2 || banks.PortsPerBank != 1 || banks.Mapping != cache.TagBankMappingModulo ||
		banks.Shift != 0 || len(banks.Bits) != 0 {
		t.Errorf("unexpected MI300X vector tag banks: %+v", banks)
	}
	if spec.DirAdmitWindow != 2 || spec.DirAdmitQueueCapacity != 32 ||
		spec.DirPipelineStall != queueing.PipelineStallLastStageBlocking {
		t.Errorf("unexpected MI300X directory arbitration: window %d, capacity %d, stall %q",
			spec.DirAdmitWindow, spec.DirAdmitQueueCapacity, spec.DirPipelineStall)
	}
}

type cacheGeometry struct {
	name  string
	log2  uint64
	ways  int
	bytes uint64
}

func checkBuiltGeometry(t *testing.T, p standaloneGPU, vectorLog2 uint64, geometry []cacheGeometry) {
	t.Helper()
	found := map[string]bool{}
	for _, component := range p.sim.Components() {
		var log2 uint64
		var ways int
		var bytes uint64
		switch c := component.(type) {
		case *cu.Comp:
			found["CU"] = true
			if c.Spec.Log2CachelineSize != 6 || c.Spec.Log2VectorCachelineSize != vectorLog2 {
				t.Errorf("%s: instruction/scalar line %d, vector line %d", c.Name(),
					1<<c.Spec.Log2CachelineSize, 1<<c.Spec.Log2VectorCachelineSize)
			}
			continue
		case *vectorcache.Comp:
			log2, ways, bytes = c.Spec.Log2BlockSize, c.Spec.NumWays, c.Spec.ByteSize()
		case *writeback.Comp:
			log2, ways, bytes = c.Spec.Log2BlockSize, c.Spec.NumWays, c.Spec.ByteSize()
		case *writethrough.Comp:
			log2, ways, bytes = c.Spec.Log2BlockSize, c.Spec.NumWays, c.Spec.ByteSize()
		default:
			continue
		}
		for _, want := range geometry {
			indexed := strings.Contains(component.Name(), "."+want.name+"[")
			if !indexed && !strings.HasSuffix(component.Name(), "."+want.name) {
				continue
			}
			found[want.name] = true
			if log2 != want.log2 || ways != want.ways || bytes != want.bytes {
				t.Errorf("%s: got %d B, %d B lines and %d ways; want %+v", component.Name(), bytes, 1<<log2, ways, want)
			}
		}
	}
	for _, want := range geometry {
		if !found[want.name] {
			t.Errorf("missing %s", want.name)
		}
	}
	if !found["CU"] {
		t.Error("missing CU")
	}
}

func TestCacheGeometryAndMALLRoutes(t *testing.T) {
	p := buildStandaloneGPU(t, "mi300x", 12, false, nil)
	checkBuiltGeometry(t, p, 7, []cacheGeometry{
		{"L1ICache", 6, 8, 64 * mem.KB}, {"L1SCache", 6, 4, 16 * mem.KB}, {"L1VCache", 7, 64, 32 * mem.KB},
		{"L2Cache", 7, 16, 4 * mem.MB / 16}, {"MALL", 6, 16, 2 * mem.MB},
	})
	var adapters, memories, banks int
	for _, component := range p.sim.Components() {
		switch c := component.(type) {
		case *lineadapter.Comp:
			if isMALLInterface(c) {
				adapters++
				checkMALLInterface(t, c)
			} else {
				memories++
				checkHBMInterface(t, c)
			}
		case *writethrough.Comp:
			checkMALLReadsItsHBMInterface(t, c)
		case *dma.Comp:
			checkHostCopyRoutes(t, c)
		case *writeback.Comp:
			banks++
			if c.Spec.BankLatency != 100 || c.Spec.SameLineWriteHitInterval != 1 {
				t.Errorf("%s: L2 bank latency %d, same-line write-hit interval %d; want 100 and 1 cycles",
					c.Name(), c.Spec.BankLatency, c.Spec.SameLineWriteHitInterval)
			}
			if got := c.Spec.SetIndexing; got.Mapping != cache.SetMappingModulo || got.LineStride != 16 {
				t.Errorf("%s: want slice-local modulo indexing across 16 L2 banks, got %+v", c.Name(), got)
			}
			for channel := range 128 {
				want := fmt.Sprintf("%s.IOD[%d].HBM[%d].MALL[%d].MALLInterface.Top",
					strings.Split(c.Name(), ".XCD[")[0], channel%4, channel/64, channel/4%16)
				if dst := c.Spec.Bottom.Find(uint64(channel * 128)); string(dst) != want {
					t.Fatalf("%s: stripe %d maps to %s, want %s", c.Name(), channel, dst, want)
				}
			}
		}
	}
	if adapters != 128 || banks != 128 || memories != 128 {
		t.Errorf("%d adapters for %d L2 banks, %d HBM interfaces", adapters, banks, memories)
	}
}

// The interface between the L2s and a MALL channel splits L2 lines into MALL
// lines, combines the writes of several XCDs, and paces the reads.
func checkMALLInterface(t *testing.T, c *lineadapter.Comp) {
	t.Helper()
	if c.Spec.LowerLineBytes != 64 || len(c.Spec.LowerMemory.Destinations) != 128 {
		t.Errorf("%s: incorrect fragment size or MALL destination: %+v", c.Name(), c.Spec)
	}
	if !c.Spec.CombineWrites {
		t.Errorf("%s: several XCDs' writes to one MALL line are not combined", c.Name())
	}
	if c.Spec.ReadIntervalPicoseconds != 1550 || c.Resources.Stores == nil || c.Spec.UpperLines != 0 {
		t.Errorf("%s: reads from the MALL are not paced at 1.55 ns: %+v", c.Name(), c.Spec)
	}
}

// A MALL channel reads the lines that it does not hold through the interface
// of its HBM channel, which knows the MALL by the port of these reads.
func checkMALLReadsItsHBMInterface(t *testing.T, c *writethrough.Comp) {
	t.Helper()
	if !strings.Contains(c.Name(), ".MALL[") {
		return
	}
	want := messaging.RemotePort(c.Name() + ".HBMInterface.Top")
	if len(c.Spec.Bottom.Destinations) != 1 || c.Spec.Bottom.Destinations[0] != want ||
		string(c.Ports.Bottom.AsRemote()) != c.Name()+".Bottom" {
		t.Errorf("%s reads %v from its port %s, want %s", c.Name(), c.Spec.Bottom.Destinations,
			c.Ports.Bottom.AsRemote(), want)
	}
}

// The interface of an HBM channel is below one MALL channel of 2 MiB. It
// paces the reads of that channel, records its unwritten lines from the MALL
// of the warmed references, and writes to the DRAM controller of the channel.
func checkHBMInterface(t *testing.T, c *lineadapter.Comp) {
	t.Helper()
	mall := strings.TrimSuffix(c.Name(), ".HBMInterface")
	want := lineadapter.DefaultSpec()
	want.Freq = c.Spec.Freq
	want.Destination = messaging.RemotePort(strings.Replace(mall, ".MALL[", ".DRAM[", 1) + ".Top")
	want.Upper = messaging.RemotePort(mall + ".Bottom")
	want.ReadIntervalPicoseconds, want.WriteBackPicoseconds = 2150, 1500
	want.UpperLines, want.UpperUnwrittenEvery = int(2*mem.MB/64), 2
	if !reflect.DeepEqual(c.Spec, want) || c.Resources.Stores == nil || c.Resources.XCDDirectory != nil {
		t.Errorf("%s: %+v, want %+v with the stores and without the record of the XCDs", c.Name(), c.Spec, want)
	}
}

// In the model a host copy goes around the MALL: the DMA engine accesses the
// interface of the HBM channel of each stripe and has the MALL channel above
// it drop the lines of the copy.
func checkHostCopyRoutes(t *testing.T, c *dma.Comp) {
	t.Helper()
	routes, caches := c.Spec.LocalDataSource, c.Spec.CopyInvalidates
	if routes.InterleavingSize != 128 || len(routes.Destinations) != 128 || len(caches) != 128 {
		t.Fatalf("%s: %d stripes of %d bytes, %d caches", c.Name(), len(routes.Destinations), routes.InterleavingSize,
			len(caches))
	}
	for channel := range 128 {
		mall := fmt.Sprintf("%s.IOD[%d].HBM[%d].MALL[%d]", strings.TrimSuffix(c.Name(), ".DMA"), channel%4, channel/64,
			channel/4%16)
		if string(routes.Destinations[channel]) != mall+".HBMInterface.Top" || string(caches[channel]) != mall+".Control" {
			t.Fatalf("%s: stripe %d is copied to %s and invalidates %s", c.Name(), channel, routes.Destinations[channel],
				caches[channel])
		}
	}
}

func TestR9NanoCacheGeometry(t *testing.T) {
	p := buildStandaloneGPU(t, "r9nano", 12, false, nil)
	checkBuiltGeometry(t, p, 6, []cacheGeometry{
		{"L1ICache", 6, 4, 32 * mem.KB}, {"L1SCache", 6, 4, 16 * mem.KB}, {"L1VCache", 6, 4, 16 * mem.KB},
		{"L2Cache", 6, 16, 2 * mem.MB / 16},
	})
	for _, c := range p.sim.Components() {
		if _, ok := c.(*lineadapter.Comp); ok {
			t.Errorf("%s: unexpected MALL adapter", c.Name())
		}
		if l2, ok := c.(*writeback.Comp); ok && l2.Spec.SameLineWriteHitInterval != 0 {
			t.Errorf("%s: R9 Nano must keep the default exclusive write-hit behavior", l2.Name())
		}
	}
}

// mustRunAKernel uploads floats to the GPU, lets a kernel copy them, and
// downloads the copy.
func (p standaloneGPU) mustRunAKernel(t *testing.T, gpuType string) {
	t.Helper()

	const floats = 256

	input := make([]float32, floats)
	for i := range input {
		input[i] = float32(i)*1.5 + 1
	}

	ctx := p.rt.Init()
	q := p.rt.CreateCommandQueue(ctx)
	source := p.rt.AllocateMemory(ctx, floats*4)
	result := p.rt.AllocateMemory(ctx, floats*4)

	benchmarks.Upload(p.rt, q, source, input)
	copyKernel(t, p.rt, ctx, q, gpuType, result, source, floats)
	download := benchmarks.Download(p.rt, q, result, floats*4)

	p.driver.TickLater()

	if err := p.sim.Run(); err != nil {
		t.Fatal(err)
	}

	if unfinished := p.rt.Unfinished(); unfinished[0] != 0 {
		t.Fatalf("the queue stalled with %d unfinished commands", unfinished[0])
	}

	got := make([]float32, floats)
	if err := benchmarks.Read(p.rt, download, got); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, input) {
		t.Fatalf("the kernel output is %v..., want %v...", got[:4], input[:4])
	}
}

// The platform builder of this package configures page migration for every
// GPU, so every GPU of a platform has one data mover, also the GPU of the
// standard platform of one GPU, with either migration policy or none. The
// data mover works: asked by the command processor, it copies a page below
// the L2 of the GPU, reading through the RDMA engine as it reads from a peer.
func TestThePlatformOfOneGPUHasAWorkingDataMover(t *testing.T) {
	policies := []string{driver.PageMigrationFault, driver.PageMigrationCounter, driver.PageMigrationNone}

	for _, g := range gpuTypes {
		for _, policy := range policies {
			t.Run(g.name+"/"+policy, func(t *testing.T) {
				spec := driver.DefaultPageMigrationSpec()
				spec.Policy = policy

				p := buildMigrationPlatform(t, g.name, func(b Builder) Builder {
					return b.WithNumGPUs(1).WithPageMigration(spec)
				})

				mover := p.movers["GPU[1].DataMover"]
				cpComp := p.cps["GPU[1].CommandProcessor"]

				if len(p.movers) != 1 || mover == nil || cpComp.Spec.DataMover != mover.Ports.Top.AsRemote() {
					t.Fatalf("%d data movers; the command processor copies with %q", len(p.movers), cpComp.Spec.DataMover)
				}

				for _, port := range []messaging.Port{
					mover.Ports.Top, mover.Ports.Control, mover.Ports.Inside, mover.Ports.Outside,
				} {
					if port.Connection() == nil {
						t.Fatalf("%s is not connected", port.Name())
					}
				}

				if got := mover.Spec.Outside.Find(deviceBytes); got != "GPU[1].RDMA.MigrationOutside" {
					t.Fatalf("the data mover reads the memory of GPU 1 through %s", got)
				}

				// Exercise the command and its reply from a separate test client.
				if policy == driver.PageMigrationNone {
					p.mustCopyAPageOfGPU1(t)
				}
			})
		}
	}
}

// mustCopyAPageOfGPU1 asks the command processor of GPU 1, as the driver
// does, to copy a page of GPU 1 to another frame of GPU 1, and checks the
// copy in the memory below the L2.
func (p migrationPlatform) mustCopyAPageOfGPU1(t *testing.T) {
	t.Helper()

	const (
		bytes        = 4096
		src   uint64 = deviceBytes + 16<<21
		dst          = src + 1<<21
	)

	page := make([]byte, bytes)
	for i := range page {
		page[i] = byte(1 + i%251)
	}

	storage := p.driver.Resources.GlobalStorage
	storage.Write(src, page)

	migration := p.cps["GPU[1].CommandProcessor"].Ports.PageMigration
	migration.Deliver(messaging.Msg{
		ID:      p.sim.NewID(),
		Src:     p.client.AsRemote(),
		Dst:     migration.AsRemote(),
		Payload: protocol.PageCopyReq{SrcAddress: src, DstAddress: dst, PageSize: bytes},
	})

	if err := p.sim.Run(); err != nil {
		t.Fatal(err)
	}

	if got := storage.Read(dst, bytes); !slices.Equal(got, page) {
		t.Fatalf("the data mover did not copy the page: % x...", got[:8])
	}

	if answers := p.client.IncomingBuf().Size(); answers != 1 {
		t.Fatalf("the command processor sent %d answers", answers)
	}
}

// checkInstPrefetch checks that every compute unit reads the given number of
// lines ahead of its block fetches, in blocks of the given size. Instruction
// fetches keep their own size, whatever the cache line size.
func checkInstPrefetch(t *testing.T, s *simulation.Simulation, blockBytes, lines int) {
	t.Helper()

	units := 0
	for _, c := range s.Components() {
		unit, ok := c.(*cu.Comp)
		if !ok {
			continue
		}
		units++
		if unit.Spec.InstBlockByteSize != blockBytes || unit.Spec.InstPrefetchLines != lines {
			t.Fatalf("%s fetches %d-byte blocks and reads %d lines ahead, want %d and %d", unit.Name(),
				unit.Spec.InstBlockByteSize, unit.Spec.InstPrefetchLines, blockBytes, lines)
		}
	}
	if units == 0 {
		t.Fatal("no compute unit was built")
	}
}

// Exercise each public builder with 32-byte L2 lines. The MI300X caller
// explicitly asks for an even smaller transaction on the same physical path.
func TestStandaloneWalkerWithSmallL2Lines(t *testing.T) {
	for _, g := range gpuTypes {
		t.Run(g.name, func(t *testing.T) {
			s := simulation.MakeBuilder().Build()
			t.Cleanup(func() {
				if err := s.Terminate(); err != nil {
					t.Error(err)
				}
			})
			b := MakeBuilder().WithSimulation(s).WithNumGPUs(1).WithGPUType(g.name)
			b.adjustConfigForGPUType()
			b.globalStorage = mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(2 * deviceBytes).Build("Storage")
			b.sampler = sampling.NewSimulationEngine(s, 1, 0, false)
			b.createRDMAAddressMapper()
			b.pageTable.GPU.MaxZeroWriteSize = 0
			wantSize := uint64(32)
			wantBlock, wantPrefetch := 0, 0
			if g.name == "mi300x" {
				b.pageTable.GPU.MaxZeroWriteSize = 16
				wantSize = 16
				wantBlock, wantPrefetch = 32, 8
			}
			builder := b.createGPUBuilder(nil, 1)
			switch gpu := builder.(type) {
			case r9nano.Builder:
				builder = gpu.WithLog2CacheLineSize(5)
			case mi300x.Builder:
				builder = gpu.WithLog2CacheLineSize(5)
			}
			conn := directconnection.NewConnection("External", s, timing.GHz)
			walker := b.createGPU(1, builder, directTestNetwork{conn: conn}).PageTableMMU
			client := twowaybuffered.MakeBuilder().WithSimulation(s).Build()
			pageTestClient{s}.BindPort("Requests", client)
			conn.BindPort(client)
			if err := s.Initialize(); err != nil {
				t.Fatal(err)
			}
			if walker.Spec.MaxZeroWriteSize != wantSize {
				t.Fatalf("zero write limit %d, want %d", walker.Spec.MaxZeroWriteSize, wantSize)
			}
			checkInstPrefetch(t, s, wantBlock, wantPrefetch)
			p := migrationPlatform{client: client, sim: s}
			pageSize := uint64(1) << g.log2PageSize
			page := vm.Page{PID: 1, VAddr: pageSize, PAddr: deviceBytes + 32<<20, PageSize: pageSize, DeviceID: 1, Valid: true}
			for _, req := range []pt.Req{
				{Command: pt.RegisterRoot, PID: 1, Root: walker.Spec.PoolBase},
				{Command: pt.Map, PID: 1, VAddr: page.VAddr, Mapping: page},
			} {
				id := s.NewID()
				walker.Ports.Control.Deliver(messaging.Msg{ID: id, Src: client.AsRemote(),
					Dst: walker.Ports.Control.AsRemote(), Payload: req})
				p.run(t)
				if msg, ok := client.RetrieveIncoming(); !ok || msg.RspTo != id || msg.Payload.(pt.Rsp).Error != "" {
					t.Fatalf("missing control ACK for %v: %+v", req.Command, msg)
				}
			}
			if rsp := p.translate(t, walker.Ports.FaultIn, 1, page.VAddr, 1); rsp.Mapping != page {
				t.Fatalf("unexpected small-line walk: %+v", rsp)
			}
		})
	}
}

// directTestNetwork places a GPU on a bare connection.
type directTestNetwork struct{ conn *directconnection.Connection }

func (n directTestNetwork) BindHostPort(port messaging.Port) { n.conn.BindPort(port) }

func (directTestNetwork) BindHostMemoryPort(messaging.Port)        {}
func (n directTestNetwork) BindGPUPort(_ int, port messaging.Port) { n.conn.BindPort(port) }
func (n directTestNetwork) Connect()                               {}

// An MI300X built with 32-byte cache lines reads instructions ahead in lines
// of that size: a kernel runs through its L1 instruction cache.
func TestMI300XPrefetchesWithSmallCacheLines(t *testing.T) {
	const log2PageSize = 21
	p := buildStandaloneGPU(t, "mi300x", log2PageSize, false,
		func(b gpubuilder.GPUBuilder) gpubuilder.GPUBuilder {
			return b.(mi300x.Builder).WithLog2CacheLineSize(5)
		})
	if err := p.sim.Initialize(); err != nil {
		t.Fatal(err)
	}
	checkInstPrefetch(t, p.sim, 32, 8)
	p.mustRunAKernel(t, "mi300x")
}
