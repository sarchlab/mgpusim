package instcache

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// Spec configures the instruction cache component. The cache serves the
// instruction blocks that compute units request and reads whole lines from the
// level below. It reads ahead by itself, so a compute unit in front of it
// requests only the blocks it executes.
type Spec struct {
	Freq   timing.Freq       `json:"freq"`
	Bottom mem.AddressMapper `json:"bottom"`
	// Lines is the geometry, set index and read-ahead of the cache.
	Lines Organization `json:"lines"`
	// NumReqPerCycle is the number of requests the cache takes, of responses
	// it returns and of lines it requests below in one cycle.
	NumReqPerCycle int `json:"num_req_per_cycle"`
	// HitLatency is the number of cycles from taking a request for a resident
	// line to its response.
	HitLatency int `json:"hit_latency"`
	// MissLatency is the number of cycles from taking a request to the read
	// of the lines it needs on the lower port.
	MissLatency int `json:"miss_latency"`
	// FillLatency is the number of cycles from the arrival of a line to the
	// responses of the requests that waited for it.
	FillLatency int `json:"fill_latency"`
	// MaxFillsInFlight limits read-ahead fills per page. Demand reads
	// always go first. Zero sets no limit.
	MaxFillsInFlight int `json:"max_fills_in_flight"`
	// SharedFillWindow limits outstanding lower reads, including demands,
	// triggered in the same group of ReadAheadLines offsets across pages.
	// With no page or read-ahead, all reads share a single window.
	// Zero disables this limit.
	SharedFillWindow int `json:"shared_fill_window"`
	// BlocksPerWave scales each limit by the minimum number of waves needed
	// for the pending block requests on that page. The shared window uses
	// the busiest page. Zero keeps both limits fixed.
	BlocksPerWave int `json:"blocks_per_wave"`
}

// DefaultSpec provides generic instruction cache defaults. The platform builder applies the device preset.
func DefaultSpec() Spec {
	return Spec{
		Freq: timing.GHz,
		Lines: Organization{
			Log2BlockSize:      6,
			NumSets:            256,
			NumWays:            4,
			IndexFoldShift:     6,
			ReadAheadLines:     16,
			ReadAheadPageBytes: 4096,
		},
		NumReqPerCycle:   4,
		HitLatency:       11,
		MissLatency:      1,
		FillLatency:      9,
		MaxFillsInFlight: 10,
	}
}

// Resources holds the bytes of the cached lines.
type Resources struct{ Storage *mem.Storage }

// Ports are the cache's connections.
type Ports struct {
	// Top receives block reads and returns their data.
	Top messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.responder"`
	// Bottom reads whole lines from the level below.
	Bottom messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
	// Control receives pause, drain, invalidate and reset commands.
	Control messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memcontrolprotocol.responder"`
}

// request is a block read taken from the top port.
type request struct {
	Msg     messaging.Msg
	PID     vm.PID
	Address uint64
	Line    uint64
	Size    uint64
	Task    uint64
	// Waiting marks a request whose line is still being read below.
	Waiting bool
	// ReadyAt is the cycle of the response once the request has its data.
	ReadyAt uint64
	Data    []byte
}

// fill is a line that the cache reads from the level below. It owns its way
// from the cycle the line is asked for, so later lookups find the line, until
// the line arrives or another line takes the way.
type fill struct {
	PID  vm.PID
	Line uint64
	Set  int
	Way  int
	// Window belongs to the request that started this fill. A later
	// demand for a line read ahead keeps the original window.
	Window uint64
	// Fetched marks a line that a request waits for; such lines go to the
	// lower port before the lines read ahead.
	Fetched bool
	// IssueAt is the first cycle the line may go to the lower port.
	IssueAt uint64
	// LowerID is the read on the lower port, 0 until it is sent.
	LowerID uint64
	Task    uint64
	// Parent is the task of the request that asked for the line.
	Parent uint64
	// Dropped marks a line that lost its way while it was read, to another
	// line or to an invalidation: the requests that wait for it still get
	// it, the cache does not keep it.
	Dropped bool
}

// Counts are the cache's events since it was built or reset, in the units of
// the MI300X instruction-cache counters.
type Counts struct {
	// BlockReads is the number of block reads taken from the top port.
	BlockReads uint64
	// Misses is the number of block reads of an absent line (SQC_ICACHE_MISSES).
	Misses uint64
	// MissesInFlight is the number of block reads of a line that was being
	// read already (SQC_ICACHE_MISSES_DUPLICATE).
	MissesInFlight uint64
	// LineReads is the number of lines requested below (SQC_TC_INST_REQ).
	LineReads uint64
}

// State is the cache's lines and the work in progress.
type State struct {
	Directory cache.DirectoryState
	// After a restart, the cache serves a resident entry immediately.
	// It extends read-ahead once the stream requests a distinct line.
	AwaitingEntry bool
	EntryHit      bool
	EntryLine     uint64
	EntryPID      vm.PID
	Counts        Counts
	// Requests are the block reads in progress, oldest first.
	Requests []request
	// Fills are the lines being read below, in the order they were asked for.
	Fills    []fill
	Paused   bool
	PausedAt uint64
	// Control is the drain, or the invalidation of a running cache, in
	// progress, if any.
	Control messaging.Msg
	// ControlDoneAt is the cycle at which an invalidation of a running cache
	// has looked up its lines; 0 while it waits for requests on those lines.
	ControlDoneAt uint64
}

// Comp is the instruction cache component.
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]

// Middlewares holds the cache's one middleware.
type Middlewares struct{ Pipeline *pipeline }

type pipeline struct{ c *Comp }

// Initialize checks the configuration and empties the cache.
func (s *State) Initialize(c *Comp) {
	v := c.Spec
	if err := v.Lines.Validate(); err != nil {
		panic(err)
	}
	if v.Freq <= 0 || v.NumReqPerCycle < 1 || v.HitLatency < 1 || v.MissLatency < 0 ||
		v.FillLatency < 0 || v.MaxFillsInFlight < 0 || v.SharedFillWindow < 0 || v.BlocksPerWave < 0 {
		panic("instcache: invalid configuration")
	}
	if err := v.Bottom.Validate(); err != nil {
		panic(err)
	}
	cache.DirectoryReset(&s.Directory, v.Lines.NumSets, v.Lines.NumWays, int(v.Lines.LineBytes()))
}

// Initialize creates the pipeline middleware.
func (m *Middlewares) Initialize(c *Comp) {
	if c.Resources.Storage == nil {
		panic("instcache: requires storage")
	}
	m.Pipeline = &pipeline{c}
}

func (m *pipeline) decode(msg messaging.Msg) request {
	read, ok := msg.Payload.(memprotocol.ReadReq)
	if !ok {
		panic("instcache: the instruction cache serves reads only")
	}
	lines := m.c.Spec.Lines
	r := request{Msg: msg, PID: read.PID, Address: read.Address, Size: read.AccessByteSize}
	r.Line = lines.LineOf(r.Address)
	if r.Size == 0 || r.Size > lines.LineBytes()-(r.Address-r.Line) {
		panic("instcache: a block read must fit in one line")
	}

	return r
}
