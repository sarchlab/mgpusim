// Package vectorcache models the clean, write-through vector L1 on the MI300X
// texture path. The CU and vector AT model wave issue and grouped return ports;
// this component owns physical lines, outstanding fills and cache policy.
package vectorcache

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

type Spec struct {
	Freq                                                timing.Freq
	Bottom                                              mem.AddressMapper
	Log2BlockSize                                       uint64
	NumSets, NumWays, NumBanks                          int
	NumReqPerCycle, NumMSHREntries, MaxInFlightRequests int
	DirLatency, BankLatency                             int
	SetIndexing                                         cache.SetIndexing
	// Store egress. The zero values release each sector when its last
	// member arrives and issue and acknowledge NumReqPerCycle per cycle.
	ThroughMemory       mem.AddressMapper    // optional device-scope sector destination
	ThroughEntries      int                  // pending publications per L1, zero leaves the link unbounded
	PackStoreLines      bool                 // join complete adjacent sectors before sending them to L2
	StoreTarget         messaging.RemotePort // optional shared egress for gathered writes
	StoreBufferEntries  int                  // members of whole store instructions buffered before they drain
	SectorIssueInterval int                  // cycles between sector writes on the lower port
	StoreAcksPerCycle   int                  // acknowledgements per cycle for sectors that follow another store's write
	// Each set has one port for the lines it does not serve from a resident
	// copy. It takes them in arrival order while the lower cache works on them:
	// SetPortStoreCycles for a line of a store instruction and SetPortReadCycles
	// for a non-temporal line read. Zero leaves that kind of access off the port.
	SetPortStoreCycles int
	SetPortReadCycles  int
	// SetPortTemporalMiss lets an allocating read use one read turn.
	// A resident hit uses none. Merged reads share the original turn.
	SetPortTemporalMiss bool
	// NTReadReturnPipeline charges the bank response latency after a bypass
	// has received its lower response and completed its set turn.
	NTReadReturnPipeline bool
}

func (s Spec) ByteSize() uint64 { return uint64(s.NumSets) * uint64(s.NumWays) << s.Log2BlockSize }

// DefaultSpec describes the MI300X CU-local vector cache.
func DefaultSpec() Spec {
	return Spec{Freq: timing.GHz, Log2BlockSize: 7, NumSets: 4, NumWays: 64, NumBanks: 4,
		NumReqPerCycle: 8, NumMSHREntries: 128, MaxInFlightRequests: 128, DirLatency: 2, BankLatency: 13,
		SetIndexing: cache.SetIndexing{Mapping: cache.SetMappingModulo, LineStride: 1}}
}

type Resources struct {
	Storage      *mem.Storage
	XCDDirectory *xcd.Directory
}
type Ports struct {
	Through []messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`

	Top     messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol.responder"`
	Bottom  messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
	Control messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memcontrolprotocol.responder"`
}

type phase uint8

const (
	directory phase = iota
	waitingLower
	mergedRead
	bankQueue
	bank
	complete
)

type transaction struct {
	Request                         messaging.Msg
	ScopeInst                       uint64
	PID                             vm.PID
	Address, Line, Size             uint64
	Write, NT, Deferred, LookupDone bool
	PendingSectors                  int
	PortDoneAt                      uint64 // cycle its set's port has finished this line
	FollowAcks                      int    // acknowledgements at the store rate for its sectors that follow another store
	AckedSectors                    int    // of those, already acknowledged upward
	UnsentSectors                   int    // gathered sectors of this store member still in the store buffer
	FlushSectors                    bool
	WorkTask                        uint64
	WaitKind                        tasks.MilestoneKind
	WaitWhat                        string
	Phase                           phase
	ReadyAt                         uint64
	Set, Way                        int
	// A fill owns a replacement way until its bank write completes. Merged
	// readers may use the returning lower response before that bank write.
	Fill                             bool
	Leader, LowerID, InTask, OutTask uint64
	Data                             []byte
}

type State struct {
	Directory         cache.DirectoryState
	BankQueued        []int
	SectorWrites      []sectorWrite
	ThroughInFlight   int
	SectorIssueAt     uint64               // next cycle a sector may leave on the lower write port
	SetPortFreeAt     []uint64             // cycle each set's port has finished the accesses it has taken
	StorePorts        map[uint64]storePort // port turns of the store instructions whose members still arrive
	StoreIssueAt      map[uint64]uint64    // next cycle a store instruction may send a sector
	SectorMembersSeen map[uint64]int
	StoreMembersSeen  map[uint64]int // members of a whole-store gather that have arrived
	Active            []transaction
	Paused            bool
	PausedAt          uint64
	Control           messaging.Msg
	Maintenance       maintenance
}

type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Middlewares struct{ Pipeline *pipeline }
type pipeline struct{ c *Comp }

func (s *State) Initialize(c *Comp) {
	v := c.Spec
	if v.Freq <= 0 || v.NumSets < 1 || v.NumWays < 1 || v.NumBanks < 1 ||
		v.NumReqPerCycle < 1 || v.NumMSHREntries < 1 || v.MaxInFlightRequests < 1 ||
		v.DirLatency < 1 || v.BankLatency < 0 || v.Log2BlockSize >= 63 ||
		v.ThroughEntries < 0 || v.StoreBufferEntries < 0 || v.SectorIssueInterval < 0 || v.StoreAcksPerCycle < 0 ||
		v.SetPortStoreCycles < 0 || v.SetPortReadCycles < 0 {
		panic("invalid vector L1 configuration")
	}
	if uint64(v.NumSets) > ((^uint64(0) >> v.Log2BlockSize) / uint64(v.NumWays)) {
		panic("vector L1 capacity overflows uint64")
	}
	if err := v.SetIndexing.Validate(); err != nil {
		panic(err)
	}
	if err := v.Bottom.Validate(); err != nil {
		panic(err)
	}
	if len(v.ThroughMemory.Destinations) > 0 {
		if err := v.ThroughMemory.Validate(); err != nil {
			panic(err)
		}
		if len(c.Ports.Through) != 1 {
			panic("device-scope stores require one through port")
		}
	}
	s.BankQueued = make([]int, v.NumBanks)
	s.SetPortFreeAt = make([]uint64, v.NumSets)
	cache.DirectoryReset(&s.Directory, v.NumSets, v.NumWays, 1<<v.Log2BlockSize)
}
func (m *Middlewares) Initialize(c *Comp) {
	if c.Resources.Storage == nil {
		panic("vector L1 requires storage")
	}
	m.Pipeline = &pipeline{c}
}

func decode(msg messaging.Msg, log2 uint64) transaction {
	t := transaction{Request: msg}
	switch p := msg.Payload.(type) {
	case memprotocol.ReadReq:
		t.PID, t.Address, t.Size = p.PID, p.Address, p.AccessByteSize
	case vectorcacheprotocol.ScopeReadReq:
		t.PID, t.Address, t.Size = p.Read.PID, p.Read.Address, p.Read.AccessByteSize
		t.NT, t.ScopeInst = true, p.Inst
	case vectorcacheprotocol.NTReadReq:
		t.PID, t.Address, t.Size, t.NT = p.PID, p.Address, p.AccessByteSize, true
	case memprotocol.WriteReq:
		t.PID, t.Address, t.Size, t.Write = p.PID, p.Address, uint64(len(p.Data)), true
	case vectorcacheprotocol.SectorWriteReq:
		t.PID, t.Address, t.Size, t.Write = p.Write.PID, p.Write.Address, uint64(len(p.Write.Data)), true
		t.FlushSectors, t.NT, t.ScopeInst = p.Flush, p.NonTemporal || p.ScopeInst != 0, p.ScopeInst
	case vectorcacheprotocol.NTWriteReq:
		t.PID, t.Address, t.Size, t.Write, t.NT = p.PID, p.Address, uint64(len(p.Data)), true, true
	default:
		panic("unsupported vector L1 request")
	}
	t.Line = t.Address >> log2 << log2
	if t.Size == 0 || t.Size > (1<<log2)-(t.Address-t.Line) {
		panic("vector L1 request must fit in one line")
	}
	if t.Write {
		w := t.writeRequest()
		if w.DirtyMask != nil && len(w.DirtyMask) != len(w.Data) {
			panic("invalid vector write byte mask")
		}
	}
	return t
}
func (t *transaction) writeRequest() memprotocol.WriteReq {
	if w, ok := t.Request.Payload.(vectorcacheprotocol.SectorWriteReq); ok {
		return w.Write
	}
	if t.NT {
		return memprotocol.WriteReq(t.Request.Payload.(vectorcacheprotocol.NTWriteReq))
	}
	return t.Request.Payload.(memprotocol.WriteReq)
}
