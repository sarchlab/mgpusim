package timingconfig

import (
	"fmt"
	"github.com/sarchlab/akita/v5/mem/simplebankedmemory"
	"os"
	"path/filepath"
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
	"github.com/sarchlab/mgpusim/v5/amd/timing/instcache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/l2cache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorat"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorcache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorrob"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectortlb"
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
			Destinations:     []messaging.RemotePort{cpuMemoryTop, "GPU[1].RDMA.RDMADataOutside"},
		}).
		Build("GPU[1]")

	conn := directconnection.NewConnection("InterDeviceConn", s, timing.GHz)
	conn.BindPort(mmuComp.Ports.Top)
	memory := modeling.MakeBuilder[*simplebankedmemory.Comp](R9NanoHostMemorySpec().bankedSpec()).
		WithSimulation(s).WithResources(simplebankedmemory.Resources{Storage: storage}).
		Build("CPU.Memory")
	conn.BindPort(port(memory, "Top"))
	port(memory, "Control")

	// A caller connects either every port that the GPU hands out, or only
	// the required ports for user copies and kernels.
	external := gpu.ExternalPorts()
	if basePortsOnly {
		external = append([]messaging.Port{
			gpu.CommandProcessorPort, gpu.RDMARequestPort, gpu.RDMADataPort, gpu.HostCopyPort,
		}, gpu.TranslationPorts...)
	}

	for _, p := range external {
		conn.BindPort(p)
	}

	// The driver of a platform whose GPUs cannot migrate pages.
	spec := driver.DefaultSpec()
	spec.PageMigration.Policy = driver.PageMigrationNone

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
// migration mover, and every port that it hands out is a port. Whether the caller
// connects all of them or only the required ports, a host
// uploads to the GPU, a kernel runs on it, and the host downloads the result.
func TestAGPUBuiltOnItsOwnNeedsNoPageMigrationConfiguration(t *testing.T) {
	for _, g := range gpuTypes {
		for _, ports := range []string{"every-port", "required-ports"} {
			t.Run(g.name+"/"+ports, func(t *testing.T) {
				p := buildStandaloneGPU(t, g.name, g.log2PageSize, ports == "required-ports", nil)
				if err := p.sim.Initialize(); err != nil {
					t.Fatal(err)
				}
				p.mustHaveNoMigrationMover(t)
				p.mustRunAKernel(t, g.name)
			})
		}
	}
}

func (p standaloneGPU) mustHaveNoMigrationMover(t *testing.T) {
	t.Helper()

	for _, c := range p.sim.Components() {
		if mover, ok := c.(*datamover.Comp); ok && mover.Ports.Outside != p.gpu.HostCopyPort {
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
	var units, vectors int
	for _, component := range p.sim.Components() {
		switch v := component.(type) {
		case *cu.Comp:
			units++
		case *vectortlb.Comp:
			s := v.Spec
			if !mi300x || !strings.Contains(v.Name(), ".L1VTLB[") ||
				s.NumSets != 1 || s.NumWays != 32 || s.NumMSHREntries != 24 ||
				s.NumReqPerCycle != 32 || s.Latency != 2 || s.LookupWidth != 1 || s.MissIssueInterval != 5 || s.ReplayLatency != 8 {
				t.Fatalf("%s: unexpected ordered vector TLB: %+v", v.Name(), s)
			}
			vectors++
		case *tlb.Comp:
			if !strings.Contains(v.Name(), ".L1VTLB[") {
				continue
			}
			if mi300x || v.Spec.NumSets != 4 || v.Spec.NumWays != 64 || v.Spec.NumMSHREntries != 64 {
				t.Fatalf("%s: unexpected generic vector TLB: %+v", v.Name(), v.Spec)
			}
			vectors++
		}
	}
	if units == 0 || vectors != units {
		t.Fatalf("got %d vector TLBs for %d CUs", vectors, units)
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
	if s := c.Spec; s.MaxInFlightRequests != 352 || s.NumMSHREntries != 256 {
		t.Errorf("%s: vector request slots %d, fills %d", c.Name(), s.MaxInFlightRequests, s.NumMSHREntries)
	}
	if s := c.Spec; s.StoreBufferEntries != 256 || s.SectorIssueInterval != 1 || s.StoreAcksPerCycle != 2 {
		t.Errorf("%s: unexpected store buffer %d, sector interval %d, acks %d",
			c.Name(), s.StoreBufferEntries, s.SectorIssueInterval, s.StoreAcksPerCycle)
	}
	// One port per set: four cycles for a stored line, two for a line read around the cache.
	if !c.Spec.NTReadReturnPipeline || !c.Spec.SetPortTemporalMiss {
		t.Errorf("%s: missing NT return pipeline or allocating-read set turn", c.Name())
	}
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

func expectedMI300XTexture() cu.TextureSpec {
	return cu.TextureSpec{
		WideQuads: true, DescendingGroups: true,
		StorePairEntries: 1, StoreAddressEntries: 32, StoreDataEntries: 6, StoreDataWaitEntries: 16,
		TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 16,
		L1ReadBanks: 8, L1ReadReplayCycles: 5,
		ReadNoticeAfterHandoff: 76, ReadNoticeAfterFirstWrite: 24, ReadNoticeAfterLastWrite: 4, ExtraWordHalfCycles: 3,
		FairIssue: true, StoreDataLatency: 8, StoreDataSerial: true, StoreLanesPerBeat: 4,
		StoreReply: true, StoreNoticeLatency: 24,
		StoreBufferEntries: 256, StoreSectorInterval: 1, StoreAcksPerCycle: 2,
		SetPortStoreCycles: 4, SetPortReadCycles: 2,
		SetPortTemporalMiss: true, NTReadReturnPipeline: true, SC1ReadLimit: 128,
	}
}

func checkTextureWiring(t *testing.T, c *cu.Comp, mi300x bool) {
	t.Helper()
	if mi300x {
		want := expectedMI300XTexture()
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
			if l1.Spec.MaxInFlightRequests != 512 {
				t.Errorf("%s: conventional read capacity = %d, want 512", l1.Name(), l1.Spec.MaxInFlightRequests)
			}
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
		case *l2cache.Comp:
			log2, ways, bytes = c.Spec.Log2BlockSize, c.Spec.NumWays, c.Spec.ByteSize()
		case *writeback.Comp:
			log2, ways, bytes = c.Spec.Log2BlockSize, c.Spec.NumWays, c.Spec.ByteSize()
		case *writethrough.Comp:
			log2, ways, bytes = c.Spec.Log2BlockSize, c.Spec.NumWays, c.Spec.ByteSize()
		case *instcache.Comp:
			log2, ways, bytes = c.Spec.Lines.Log2BlockSize, c.Spec.Lines.NumWays, c.Spec.Lines.ByteSize()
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
		{"L1ICache", 6, 4, 64 * mem.KB}, {"L1SCache", 6, 4, 16 * mem.KB}, {"L1VCache", 7, 64, 32 * mem.KB},
		{"L2Cache", 7, 16, 4 * mem.MB / 16}, {"MALL", 6, 16, 2 * mem.MB},
	})
	checkMALLReadPolicy(t, p)
	var adapters, banks int
	links := make(map[messaging.RemotePort]*lineadapter.Comp)
	inputs := make(map[messaging.RemotePort]*lineadapter.Comp)
	for _, component := range p.sim.Components() {
		switch c := component.(type) {
		case *lineadapter.Comp:
			if strings.HasSuffix(c.Name(), ".StoreLink") {
				links[c.Ports.Top.AsRemote()] = c
				continue
			}
			if strings.Contains(c.Name(), ".L2StoreInput[") {
				inputs[c.Ports.Top.AsRemote()] = c
				continue
			}
			adapters++
			if c.Spec.Width != 1 || c.Spec.Freq != 700*timing.MHz {
				t.Errorf("%s: unexpected MALL transfer rate", c.Name())
			}
			if c.Spec.LowerLineBytes != 64 || len(c.Spec.LowerMemory.Destinations) != 128 {
				t.Errorf("%s: incorrect fragment size or MALL destination: %+v", c.Name(), c.Spec)
			}
			if !c.Spec.CombineWrites {
				t.Errorf("%s: several XCDs' writes to one MALL line are not combined", c.Name())
			}
		case *l2cache.Comp:
			banks++
			checkPrivateL2(t, c)
		}
	}
	checkStoreRoutes(t, p, links, inputs)
	if adapters != 128 || banks != 128 {
		t.Errorf("%d adapters for %d L2 banks", adapters, banks)
	}
}

// The active CUs of an array share a link. All arrays on the XCD write each
// private slice through one input, while reads go directly to that slice.
func checkStoreRoutes(t *testing.T, p standaloneGPU, links, inputs map[messaging.RemotePort]*lineadapter.Comp) {
	t.Helper()
	if len(links) != mi300x.NumShaderArray || len(inputs) != 128 {
		t.Fatalf("got %d array links and %d L2 store inputs", len(links), len(inputs))
	}
	for _, group := range []map[messaging.RemotePort]*lineadapter.Comp{links, inputs} {
		for _, c := range group {
			if c.Spec.Width != 1 || c.Spec.LowerLineBytes != 128 || c.Spec.WriteBeatBytes != 64 || c.Spec.CombineWrites {
				t.Errorf("%s: expected one sector per cycle without combining", c.Name())
			}
		}
	}
	users := make(map[messaging.RemotePort]int)
	for _, comp := range p.sim.Components() {
		l1, ok := comp.(*vectorcache.Comp)
		if !ok {
			continue
		}
		users[l1.Spec.StoreTarget]++
		link := links[l1.Spec.StoreTarget]
		if link == nil {
			t.Fatalf("%s: store link missing", l1.Name())
		}
		reads, writes := l1.Spec.Bottom, link.Spec.LowerMemory
		if len(reads.Destinations) != 16 || len(writes.Destinations) != 16 ||
			writes.InterleavingSize != reads.InterleavingSize ||
			!slices.Equal(writes.XORMasks, reads.XORMasks) || reads.RangeLow != writes.RangeLow ||
			reads.RangeHigh != writes.RangeHigh || writes.Fallback != reads.Fallback {
			t.Fatalf("%s: read and store slice selection differ", l1.Name())
		}
		for i, dst := range writes.Destinations {
			input := inputs[dst]
			if input == nil || input.Spec.Freq != 1050*timing.MHz || input.Spec.Destination != reads.Destinations[i] {
				t.Fatalf("%s: incorrect store input for L2 slice %d", l1.Name(), i)
			}
		}
	}
	singles := 0
	for dst := range links {
		if users[dst] == 1 {
			singles++
		} else if users[dst] != 2 {
			t.Errorf("%s: store link serves %d CUs, want one or two", dst, users[dst])
		}
	}
	if singles != 16 {
		t.Errorf("%d links serve one CU, want 16", singles)
	}
}

func checkMALLReadPolicy(t *testing.T, p standaloneGPU) {
	t.Helper()
	malls := 0
	for _, comp := range p.sim.Components() {
		c, ok := comp.(*writethrough.Comp)
		if !ok {
			continue
		}
		mall := strings.Contains(c.Name(), ".MALL[")
		if mall {
			malls++
		}
		if c.Spec.DiscardNonTemporalFills != mall {
			t.Errorf("%s: DiscardNonTemporalFills = %v, want %v", c.Name(), c.Spec.DiscardNonTemporalFills, mall)
		}
	}
	if malls != 128 {
		t.Errorf("%d MALL caches, want 128", malls)
	}
}

func checkPrivateL2(t *testing.T, c *l2cache.Comp) {
	t.Helper()
	if tags := c.Spec.TagBanks; tags.NumBanks != 1 || tags.PortsPerBank != 1 {
		t.Errorf("%s: expected one L2 lookup port", c.Name())
	}
	if c.Spec.Freq != 1470*timing.MHz || c.Spec.BankLatency != 88 || c.Spec.SameLineWriteHitInterval != 1 {
		t.Errorf("%s: L2 rate %d, bank latency %d, same-line write-hit interval %d",
			c.Name(), c.Spec.Freq, c.Spec.BankLatency, c.Spec.SameLineWriteHitInterval)
	}
	if !c.Spec.InsertNonTemporalAtLRU {
		t.Errorf("%s: expected low-priority non-temporal insertion", c.Name())
	}
	checkFoldedSets(t, c)
	for channel := range 128 {
		want := fmt.Sprintf("%s.IOD[%d].HBM[%d].MALL[%d].MALLInterface.Top",
			strings.Split(c.Name(), ".XCD[")[0], channel%4, channel/64, channel/4%16)
		if dst := c.Spec.Bottom.Find(uint64(channel * 128)); string(dst) != want {
			t.Fatalf("%s: stripe %d maps to %s, want %s", c.Name(), channel, dst, want)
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

				if len(p.movers) != 2 || mover == nil || cpComp.Spec.DataMover != mover.Ports.Top.AsRemote() {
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

// checkInstPrefetch checks that every compute unit fetches blocks of the given
// size and leaves the read-ahead to its instruction cache: every instruction
// cache reads the given number of lines ahead, in lines of the given size and
// within a 4 KiB page, which its index folds in. Instruction fetches keep
// their own size, whatever the cache line size. Zero lines means a platform
// without block fetch or read-ahead.
func checkInstPrefetch(t *testing.T, s *simulation.Simulation, blockBytes, lines int, log2Line uint64) {
	t.Helper()

	units, caches := 0, 0
	for _, c := range s.Components() {
		switch unit := c.(type) {
		case *cu.Comp:
			units++
			if unit.Spec.InstBlockByteSize != blockBytes || unit.Spec.InstPrefetchLines != 0 {
				t.Fatalf("%s fetches %d-byte blocks and reads %d lines ahead, want %d and none", unit.Name(),
					unit.Spec.InstBlockByteSize, unit.Spec.InstPrefetchLines, blockBytes)
			}
		case *instcache.Comp:
			caches++
			got := unit.Spec.Lines
			if got.ReadAheadLines != lines || got.ReadAheadPageBytes != 4096 || got.Log2BlockSize != log2Line ||
				got.IndexFoldShift != 12-log2Line || got.ByteSize() != 64*mem.KB || got.NumWays != 4 {
				t.Fatalf("%s: %+v, want %d lines of %d bytes read ahead", unit.Name(), got, lines, 1<<log2Line)
			}
		}
	}
	if units == 0 || (lines > 0) != (caches > 0) {
		t.Fatalf("%d compute units and %d instruction caches were built", units, caches)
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
				wantBlock, wantPrefetch = 32, 16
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
			checkInstPrefetch(t, s, wantBlock, wantPrefetch, 5)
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
	checkInstPrefetch(t, p.sim, 32, 16, 5)
	p.mustRunAKernel(t, "mi300x")
}
