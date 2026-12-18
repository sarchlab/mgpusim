package sm

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem"
	writethroughcache "github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/sim/messaging"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/nvidia/smsp"
	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

const portBufSize = 4096

// DefaultSpec returns the default component configuration.
func DefaultSpec() Spec {
	return Spec{Freq: 1 * timing.GHz}
}

// Defaults of the L1 vector cache that the SMSPs of an SM share.
const (
	DefaultL1CacheSize = 224 * mem.KB
	DefaultL1CacheWays = 64
)

// SMBuilder builds SMs. Each SM contains its SMSPs and one L1 vector cache
// that all of its SMSPs share, as on NVIDIA GPUs (the L1 is per SM).
type SMBuilder struct {
	traces    *trace.Store
	toGPU     messaging.RemotePort
	registrar modeling.Simulation
	freq      timing.Freq

	smspsCount        uint64
	log2CacheLineSize uint64
	l1AddressMapper   mem.AddressMapper
	l1CacheSize       uint64
	l1CacheWays       int

	SM2SMSPWarpIssueLatency uint64
	SMReceiveGPULatency     uint64
	SMSPResponseHandleWidth uint64
	MemResponseHandleWidth  uint64
}

// MakeBuilder creates an SMBuilder with default parameters.
func MakeBuilder() SMBuilder {
	return SMBuilder{
		freq:              DefaultSpec().Freq,
		smspsCount:        4,
		log2CacheLineSize: 7,
		l1CacheSize:       DefaultL1CacheSize,
		l1CacheWays:       DefaultL1CacheWays,
	}
}

// WithSimulation sets the simulation that components register to.
func (b SMBuilder) WithSimulation(r modeling.Simulation) SMBuilder {
	b.registrar = r
	return b
}

// WithFreq sets the frequency of the SM and its sub-components.
func (b SMBuilder) WithFreq(freq timing.Freq) SMBuilder {
	b.freq = freq
	return b
}

// WithSMSPsCount sets the number of SMSPs per SM.
func (b SMBuilder) WithSMSPsCount(count uint64) SMBuilder {
	b.smspsCount = count
	return b
}

// WithL1AddressMapper sets how the L1 caches find the L2 cache banks.
func (b SMBuilder) WithL1AddressMapper(m mem.AddressMapper) SMBuilder {
	b.l1AddressMapper = m
	return b
}

// WithL1Cache sets the capacity and associativity of the SM's shared L1
// vector cache; zero values keep the defaults.
func (b SMBuilder) WithL1Cache(size uint64, ways int) SMBuilder {
	if size > 0 {
		b.l1CacheSize = size
	}

	if ways > 0 {
		b.l1CacheWays = ways
	}

	return b
}

// WithLog2CacheLineSize sets the cache line size of the L1 caches.
func (b SMBuilder) WithLog2CacheLineSize(size uint64) SMBuilder {
	b.log2CacheLineSize = size
	return b
}

// WithSM2SMSPWarpIssueLatency sets the cycles between two warp dispatches.
func (b SMBuilder) WithSM2SMSPWarpIssueLatency(l uint64) SMBuilder {
	b.SM2SMSPWarpIssueLatency = l
	return b
}

// WithSMReceiveGPULatency sets the cycles to accept a thread block.
func (b SMBuilder) WithSMReceiveGPULatency(l uint64) SMBuilder {
	b.SMReceiveGPULatency = l
	return b
}

// WithSMSPResponseHandleWidth sets how many SMSP messages the SM handles per
// cycle.
func (b SMBuilder) WithSMSPResponseHandleWidth(w uint64) SMBuilder {
	b.SMSPResponseHandleWidth = w
	return b
}

// WithMemResponseHandleWidth sets how many memory responses each SMSP
// handles per cycle.
func (b SMBuilder) WithMemResponseHandleWidth(w uint64) SMBuilder {
	b.MemResponseHandleWidth = w
	return b
}

// WithGPURemotePort sets the immutable parent destination.
func (b SMBuilder) WithGPURemotePort(remote messaging.RemotePort) SMBuilder {
	b.toGPU = remote
	return b
}

// Build creates an SM with the given name. The SM exposes a "ToGPU" port and
// the L1 caches expose their "Bottom" ports for the connection to L2.
func (b SMBuilder) Build(name string) *SMController {
	spec := Spec{
		ToGPU:                   b.toGPU,
		Freq:                    b.freq,
		SM2SMSPWarpIssueLatency: b.SM2SMSPWarpIssueLatency,
		SMReceiveGPULatency:     b.SMReceiveGPULatency,
		SMSPResponseHandleWidth: b.SMSPResponseHandleWidth,
	}
	for i := range b.smspsCount {
		spec.SMSPs = append(spec.SMSPs, messaging.RemotePort(fmt.Sprintf("%s.SMSP[%d].ToSM", name, i)))
	}
	c := modeling.MakeBuilder[*Comp](spec).WithResources(Resources{Traces: b.traces}).
		WithSimulation(b.registrar).Build(name)
	s := &SMController{Comp: c}
	b.buildPort(s, "ToGPU", portBufSize)
	b.buildPort(s, "ToSMSPs", portBufSize)

	b.buildSMSPs(s)
	b.buildL1VCaches(s)
	b.connectSMSPs(s)

	return s
}

func (b SMBuilder) buildPort(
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

func (b SMBuilder) buildSMSPs(s *SMController) {
	smspBuilder := smsp.MakeBuilder().WithTraceStore(b.traces).
		WithSimulation(b.registrar).
		WithFreq(b.freq).
		WithSMRemotePort(s.Ports.ToSMSPs.AsRemote()).
		WithLog2CacheLineSize(b.log2CacheLineSize).
		WithMemResponseHandleWidth(b.MemResponseHandleWidth).
		WithSharedMemBanks(smsp.NewSharedMemBanks(b.registrar, s.Name()+".SharedMem"))

	memory := messaging.RemotePort(s.Name() + ".L1VCache.Top")
	for i := range b.smspsCount {
		sp := smspBuilder.WithVectorMemRemote(memory).Build(fmt.Sprintf("%s.SMSP[%d]", s.Name(), i))
		s.SMSPs = append(s.SMSPs, sp)
	}
}

func (b SMBuilder) buildL1VCaches(s *SMController) {
	spec := writethroughcache.DefaultSpec()
	spec.Freq = b.freq
	spec.WritePolicy = "write-around"
	spec.BankLatency = 27
	spec.Log2BlockSize = b.log2CacheLineSize
	spec.NumWays = b.l1CacheWays
	spec.NumSets = int(b.l1CacheSize / (uint64(spec.NumWays) << spec.Log2BlockSize))
	// One cache serves all SMSPs: keep the request rate, MSHRs and in-flight
	// requests the per-SMSP caches it replaces had together.
	n := int(max(b.smspsCount, 1))
	spec.NumBanks = n
	spec.NumMSHREntries = 16 * n
	spec.NumReqPerCycle = 4 * n
	spec.MaxInFlightRequests = 64 * n
	spec.Bottom = b.l1AddressMapper

	storage := mem.MakeStorageBuilder().
		WithSimulation(b.registrar).
		WithCapacity(spec.ByteSize()).
		Build(s.Name() + ".L1VCache.Storage")
	cache := modeling.MakeBuilder[*writethroughcache.Comp](
		spec,
	).WithResources(writethroughcache.Resources{Storage: storage}).
		WithSimulation(b.registrar).
		Build(s.Name() + ".L1VCache")

	b.buildPort(cache, "Top", spec.NumReqPerCycle)
	b.buildPort(cache, "Bottom", spec.NumReqPerCycle)
	b.buildPort(cache, "Control", spec.NumReqPerCycle)

	s.L1VCaches = append(s.L1VCaches, cache)
}

func (b SMBuilder) connectSMSPs(s *SMController) {
	smToSMSPs := directconnection.NewConnection(s.Name()+".SMToSMSPs", b.registrar, b.freq)
	smToSMSPs.BindPort(s.Ports.ToSMSPs)

	l1Top := s.L1VCaches[0].Ports.Top
	toL1 := directconnection.NewConnection(s.Name()+".SMSPsToL1V", b.registrar, b.freq)
	toL1.BindPort(l1Top)

	for i, sp := range s.SMSPs {
		if s.Spec.SMSPs[i] != sp.Ports.ToSM.AsRemote() ||
			sp.Spec.ToSM != s.Ports.ToSMSPs.AsRemote() || sp.Spec.ToVectorMem != l1Top.AsRemote() {
			panic("built SMSP does not match SM and memory peer configuration")
		}
		smToSMSPs.BindPort(sp.Ports.ToSM)
		toL1.BindPort(sp.Ports.ToVectorMem)
	}
}

// WithTraceStore supplies the shared checkpointed trace owner.
func (b SMBuilder) WithTraceStore(store *trace.Store) SMBuilder { b.traces = store; return b }
