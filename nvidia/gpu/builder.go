package gpu

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache/writeback"
	"github.com/sarchlab/akita/v5/mem/idealmemcontroller"
	"github.com/sarchlab/akita/v5/sim/messaging"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/nvidia/delayline"
	"github.com/sarchlab/mgpusim/v5/nvidia/sm"
	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

const (
	portBufSize    = 4096
	memPortBufSize = 32

	// The trace carries the virtual addresses of the traced program, which
	// can be anywhere in the 47-bit user address space. The backing storage
	// is allocated lazily, so a large capacity costs nothing.
	storageCapacity = 1 << 48
)

// DefaultSpec returns the default component configuration.
func DefaultSpec() Spec {
	return Spec{Freq: 1 * timing.GHz, MaxCTAPerSM: 1}
}

// Config describes the GPU to build.
type Config struct {
	NumSMs        uint64
	NumSMSPsPerSM uint64
	L2CacheSize   uint64
	// L1CacheSize and L1CacheWays describe the L1 vector cache that the
	// SMSPs of one SM share. Zero keeps the SM builder's default.
	L1CacheSize uint64
	L1CacheWays int
	// NumMemoryBanks is the number of L2 banks. With L2Partitions > 1 it is
	// the number of home banks, and each partition also has
	// NumMemoryBanks/L2Partitions near banks; see Builder.
	NumMemoryBanks    int
	Log2CacheLineSize uint64
	// L2BankLatency is the hit latency of the L2 bank an SM talks to, in
	// cycles. L2FarLatency is the extra latency of the home banks behind the
	// near banks (L2Partitions > 1 only).
	L2BankLatency int
	L2FarLatency  int
	// L2ArrayLatency, if positive, is the part of L2BankLatency and
	// L2FarLatency spent in the bank itself, which is also how long the bank
	// keeps the accessed line locked. The rest is a fixed delay on the way to
	// the bank (a delayline in front of it), which does not hold the line, so
	// accesses to the same line can overlap. Zero puts all of it in the bank.
	L2ArrayLatency int
	// L2Partitions splits the L2 into partitions (H100: 2). Zero or one
	// builds a single L2.
	L2Partitions int
	// L2MSHREntries is the number of misses an L2 bank keeps in flight
	// (zero: 64).
	L2MSHREntries int
	// NumDRAMChannels is the number of memory controllers (zero: one per L2
	// bank). DRAMFreq is their clock (zero: the core clock); each serves one
	// cache line per DRAM cycle, which sets the memory bandwidth.
	// DRAMLatency is in core cycles.
	NumDRAMChannels  int
	DRAMFreq         timing.Freq
	DRAMLatency      int
	SMThreadCapacity uint64
	MaxCTAPerSM      uint64

	GPU2SMThreadBlockAllocationLatency uint64
	SMReceiveGPULatency                uint64
	SM2SMSPWarpIssueLatency            uint64
	GPUReceiveSMLatency                uint64
	GPUReceiveCTALatencyUnit           float64
	CWDIssueWidth                      uint64
	SMResponseHandleWidth              uint64
	SMSPResponseHandleWidth            uint64
	MemResponseHandleWidth             uint64
}

// Builder builds a GPU: a GPU controller, its SMs, the L2 cache banks, and the
// DRAM controllers.
//
// With one L2 partition, the L1 caches interleave cache lines over the
// NumMemoryBanks L2 banks, and the banks over the DRAM channels.
//
// With L2Partitions = P > 1 (H100 has two L2 partitions), the SMs are split
// evenly over the partitions. Each partition has NumMemoryBanks/P near banks
// holding L2CacheSize/P bytes; its SMs' L1 caches send every miss to them.
// A near bank misses to the home bank of the line: NumMemoryBanks home banks
// holding L2CacheSize together, which miss to DRAM. A near bank thus keeps a
// copy of whatever its SMs use, wherever the line lives, which is how an SM
// sees about half of the L2 at the near latency and the rest of it
// L2FarLatency cycles later (H100: 25 of 50 MB). Requests only flow from near
// to home banks to DRAM, so the two layers cannot deadlock each other.
type Builder struct {
	traces    *trace.Store
	toDriver  messaging.RemotePort
	registrar modeling.Simulation
	freq      timing.Freq
	cfg       Config
}

// MakeBuilder creates a GPU builder.
func MakeBuilder() Builder {
	return Builder{freq: DefaultSpec().Freq}
}

// WithSimulation sets the simulation that components register to.
func (b Builder) WithSimulation(r modeling.Simulation) Builder {
	b.registrar = r
	return b
}

// WithFreq sets the frequency of all the components in the GPU.
func (b Builder) WithFreq(freq timing.Freq) Builder {
	b.freq = freq
	return b
}

// WithConfig sets the GPU configuration.
func (b Builder) WithConfig(cfg Config) Builder {
	b.cfg = cfg
	return b
}

// WithDriverRemotePort sets the immutable parent destination.
func (b Builder) WithDriverRemotePort(remote messaging.RemotePort) Builder {
	b.toDriver = remote
	return b
}

// Build creates a GPU with the given name. The GPU controller exposes a
// "ToDriver" port.
func (b Builder) Build(name string) *GPUController {
	parts := max(b.cfg.L2Partitions, 1)
	if b.cfg.NumMemoryBanks <= 0 || b.cfg.NumMemoryBanks%parts != 0 {
		panic(fmt.Sprintf(
			"GPU: %d L2 banks must divide evenly across %d partitions",
			b.cfg.NumMemoryBanks, parts))
	}

	if line := uint64(1) << b.cfg.Log2CacheLineSize; line != trace.GlobalLineSize {
		panic(fmt.Sprintf("GPU: %d-byte cache lines are not supported, only %d-byte lines",
			line, trace.GlobalLineSize))
	}

	g := b.buildController(name)

	drams := b.buildDRAMs(name)
	line := uint64(1) << b.cfg.Log2CacheLineSize

	// Every bank's lower level: the home banks (or, with one partition, the
	// only banks) interleave lines over the DRAM channels.
	dramMapper := func(bank int) mem.AddressMapper {
		return mem.AddressMapper{Destinations: []messaging.RemotePort{
			drams[bank%len(drams)].Ports.Top.AsRemote()}}
	}

	var home []l2Bank
	var near [][]l2Bank

	if parts == 1 {
		near = [][]l2Bank{b.buildL2Banks(name+".L2Cache", b.cfg.NumMemoryBanks,
			b.cfg.L2CacheSize, b.cfg.L2BankLatency, dramMapper)}
	} else {
		home = b.buildL2Banks(name+".L2Home", b.cfg.NumMemoryBanks, b.cfg.L2CacheSize,
			b.cfg.L2FarLatency, dramMapper)
		homeMapper := mem.AddressMapper{InterleavingSize: line}
		for _, h := range home {
			homeMapper.Destinations = append(homeMapper.Destinations, h.top.AsRemote())
		}
		perPart := b.cfg.NumMemoryBanks / parts
		for p := range parts {
			near = append(near, b.buildL2Banks(fmt.Sprintf("%s.L2Part[%d]", name, p), perPart,
				b.cfg.L2CacheSize/uint64(parts), b.cfg.L2BankLatency,
				func(int) mem.AddressMapper { return homeMapper }))
		}
	}

	// The L1 caches copy the L2 port list when they are built, so the L2
	// caches must be built first.
	l1Mappers := make([]mem.AddressMapper, len(near))
	for p, banks := range near {
		l1Mappers[p] = mem.AddressMapper{InterleavingSize: line}
		for _, l2 := range banks {
			l1Mappers[p].Destinations = append(l1Mappers[p].Destinations, l2.top.AsRemote())
		}
	}

	b.buildSMs(g, l1Mappers)

	b.connectGPUAndSMs(g)
	b.connectMemory(name, g, near, home, drams)

	return g
}

func (b Builder) buildController(name string) *GPUController {
	spec := Spec{
		ToDriver:                           b.toDriver,
		Freq:                               b.freq,
		SMThreadCapacity:                   b.cfg.SMThreadCapacity,
		GPU2SMThreadBlockAllocationLatency: b.cfg.GPU2SMThreadBlockAllocationLatency,
		GPUReceiveSMLatency:                b.cfg.GPUReceiveSMLatency,
		GPUReceiveCTALatencyUnit:           b.cfg.GPUReceiveCTALatencyUnit,
		CWDIssueWidth:                      b.cfg.CWDIssueWidth,
		SMResponseHandleWidth:              b.cfg.SMResponseHandleWidth,
		MaxCTAPerSM:                        max(b.cfg.MaxCTAPerSM, 1),
	}
	for i := range b.cfg.NumSMs {
		child := fmt.Sprintf("%s.SM[%d]", name, i)
		spec.SMs = append(spec.SMs, SMPeer{Name: child, Port: messaging.RemotePort(child + ".ToGPU")})
	}
	c := modeling.MakeBuilder[*Comp](spec).WithResources(Resources{Traces: b.traces}).
		WithSimulation(b.registrar).Build(name)
	g := &GPUController{Comp: c}
	b.buildPort(g, "ToDriver", portBufSize)
	b.buildPort(g, "ToSMs", portBufSize)

	return g
}

func (b Builder) buildPort(
	comp interface{ BindPort(string, messaging.Port) },
	name string,
	bufSize int,
) messaging.Port {
	port := twowaybuffered.MakeBuilder().
		WithSimulation(b.registrar).
		WithSpec(twowaybuffered.Spec{IncomingCapacity: bufSize, OutgoingCapacity: bufSize}).
		Build()
	comp.BindPort(name, port)
	return port
}

// buildSMs builds the SMs; SM i belongs to L2 partition i*P/NumSMs and
// sends its L1 misses through l1Mappers of that partition.
func (b Builder) buildSMs(
	g *GPUController,
	l1Mappers []mem.AddressMapper,
) {
	smBuilder := sm.MakeBuilder().WithTraceStore(b.traces).
		WithSimulation(b.registrar).
		WithFreq(b.freq).
		WithGPURemotePort(g.Ports.ToSMs.AsRemote()).
		WithSMSPsCount(b.cfg.NumSMSPsPerSM).
		WithLog2CacheLineSize(b.cfg.Log2CacheLineSize).
		WithL1Cache(b.cfg.L1CacheSize, b.cfg.L1CacheWays).
		WithSM2SMSPWarpIssueLatency(b.cfg.SM2SMSPWarpIssueLatency).
		WithSMReceiveGPULatency(b.cfg.SMReceiveGPULatency).
		WithSMSPResponseHandleWidth(b.cfg.SMSPResponseHandleWidth).
		WithMemResponseHandleWidth(b.cfg.MemResponseHandleWidth)

	for i := range b.cfg.NumSMs {
		part := int(i * uint64(len(l1Mappers)) / max(b.cfg.NumSMs, 1))
		s := smBuilder.WithL1AddressMapper(l1Mappers[part]).Build(fmt.Sprintf("%s.SM[%d]", g.Name(), i))
		peer := g.Spec.SMs[i]
		if peer.Name != s.Name() || peer.Port != s.Ports.ToGPU.AsRemote() ||
			s.Spec.ToGPU != g.Ports.ToSMs.AsRemote() {
			panic("built SM does not match GPU peer configuration")
		}
		g.SMList = append(g.SMList, s)
	}
}

func (b Builder) buildDRAMs(gpuName string) []*idealmemcontroller.Comp {
	storage := mem.MakeStorageBuilder().
		WithCapacity(storageCapacity).
		WithSimulation(b.registrar).
		Build(gpuName + ".Storage")

	n := b.cfg.NumDRAMChannels
	if n <= 0 {
		n = b.cfg.NumMemoryBanks
	}

	spec := idealmemcontroller.DefaultSpec()
	spec.Freq = b.freq
	spec.Latency = b.cfg.DRAMLatency
	if b.cfg.DRAMFreq > 0 { // DRAMLatency is in core cycles
		spec.Freq = b.cfg.DRAMFreq
		spec.Latency = int(float64(b.cfg.DRAMLatency)*float64(b.cfg.DRAMFreq)/float64(b.freq) + 0.5)
	}

	drams := make([]*idealmemcontroller.Comp, 0, n)

	for i := range n {
		dram := modeling.MakeBuilder[*idealmemcontroller.Comp](spec).
			WithSimulation(b.registrar).
			WithResources(idealmemcontroller.Resources{Storage: storage}).
			Build(fmt.Sprintf("%s.DRAM[%d]", gpuName, i))

		b.buildPort(dram, "Top", memPortBufSize)
		b.buildPort(dram, "Control", memPortBufSize)

		drams = append(drams, dram)
	}

	return drams
}

// buildL2Banks builds n writeback L2 banks named prefix[i] that hold size
// bytes together; bank i sends its misses to bottom(i).
// l2Bank is an L2 cache bank and the port its requesters send to: the bank's
// Top, or the Top of the delayline in front of it.
type l2Bank struct {
	cache *writeback.Comp
	top   messaging.Port
}

func (b Builder) buildL2Banks(
	prefix string, n int, size uint64, latency int,
	bottom func(int) mem.AddressMapper,
) []l2Bank {
	wire := 0
	if a := b.cfg.L2ArrayLatency; a > 0 && a < latency {
		wire, latency = latency-a, a
	}

	mshr := b.cfg.L2MSHREntries
	if mshr <= 0 {
		mshr = 64
	}

	spec := writeback.DefaultSpec()
	spec.Freq = b.freq
	spec.BankLatency = latency
	spec.Log2BlockSize = b.cfg.Log2CacheLineSize
	spec.NumWays = 16
	spec.NumSets = int(size / uint64(n) / (uint64(spec.NumWays) << spec.Log2BlockSize))
	spec.NumMSHREntries = mshr
	spec.MaxInFlightFetches = mshr
	spec.MaxInFlightEvictions = mshr
	spec.NumReqPerCycle = 16
	spec.DirectoryWidth = 16
	spec.BankWidth = 16

	banks := make([]l2Bank, 0, n)

	for i := range n {
		spec.Bottom = bottom(i)
		name := fmt.Sprintf("%s[%d]", prefix, i)
		storage := mem.MakeStorageBuilder().
			WithSimulation(b.registrar).
			WithCapacity(spec.ByteSize()).
			Build(name + ".Storage")
		l2 := modeling.MakeBuilder[*writeback.Comp](spec).WithResources(writeback.Resources{Storage: storage}).
			WithSimulation(b.registrar).
			Build(name)

		b.buildPort(l2, "Top", memPortBufSize)
		b.buildPort(l2, "Bottom", memPortBufSize)
		b.buildPort(l2, "Control", memPortBufSize)

		bank := l2Bank{cache: l2, top: l2.Ports.Top}
		if wire > 0 {
			bank.top = b.buildDelayLine(name+".Link", wire, l2.Ports.Top)
		}

		banks = append(banks, bank)
	}

	return banks
}

// buildDelayLine builds a delayline of the given latency in front of port
// and returns the delayline's Top.
func (b Builder) buildDelayLine(name string, latency int, port messaging.Port) messaging.Port {
	spec := delayline.DefaultSpec()
	spec.Freq = b.freq
	spec.Latency = latency
	spec.Bottom = port.AsRemote()
	d := modeling.MakeBuilder[*delayline.Comp](spec).WithSimulation(b.registrar).Build(name)
	b.buildPort(d, "Top", memPortBufSize)
	b.buildPort(d, "Bottom", memPortBufSize)

	conn := b.newConnection(name + "ToBank")
	conn.BindPort(d.Ports.Bottom)
	conn.BindPort(port)

	return d.Ports.Top
}

func (b Builder) newConnection(name string) *directconnection.Connection {
	return directconnection.NewConnection(name, b.registrar, b.freq)
}

func (b Builder) connectGPUAndSMs(g *GPUController) {
	conn := b.newConnection(g.Name() + ".GPUToSMs")
	conn.BindPort(g.Ports.ToSMs)

	for _, s := range g.SMList {
		conn.BindPort(s.Ports.ToGPU)
	}
}

// connectMemory connects the memory side with connections that each carry
// only the ports that talk to each other, because a direct connection scans
// all its ports every cycle it is busy: the L1 caches of a partition and its
// near banks; the near and home banks of one bank index; and each DRAM
// channel with the banks that miss to it.
func (b Builder) connectMemory(
	gpuName string,
	g *GPUController,
	near [][]l2Bank,
	home []l2Bank,
	drams []*idealmemcontroller.Comp,
) {
	parts := len(near)
	for p, banks := range near {
		conn := b.newConnection(fmt.Sprintf("%s.L1ToL2[%d]", gpuName, p))
		for i, s := range g.SMList {
			if i*parts/len(g.SMList) != p {
				continue
			}
			for _, l1 := range s.L1VCaches {
				conn.BindPort(l1.Ports.Bottom)
			}
		}
		for _, l2 := range banks {
			conn.BindPort(l2.top)
		}
	}

	last := near[0] // the banks that miss to DRAM
	if home != nil {
		last = home
		perPart := len(near[0])
		for j := range perPart {
			conn := b.newConnection(fmt.Sprintf("%s.NearToHome[%d]", gpuName, j))
			for _, banks := range near {
				conn.BindPort(banks[j].cache.Ports.Bottom)
			}
			for k := j; k < len(home); k += perPart {
				conn.BindPort(home[k].top)
			}
		}
	}

	for d, dram := range drams {
		conn := b.newConnection(fmt.Sprintf("%s.L2ToDRAM[%d]", gpuName, d))
		conn.BindPort(dram.Ports.Top)
		for k := d; k < len(last); k += len(drams) {
			conn.BindPort(last[k].cache.Ports.Bottom)
		}
	}
}

// WithTraceStore supplies the shared checkpointed trace owner.
func (b Builder) WithTraceStore(store *trace.Store) Builder { b.traces = store; return b }
