// Package vectorat models virtual tag-bank issue and translation sharing for
// MI300X vector memory. Batch boundaries are preserved through the ROB.
package vectorat

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/storedata"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

type Spec struct {
	Freq                                        timing.Freq
	Bottom, Translation                         mem.AddressMapper
	DeviceID                                    uint64
	Log2LineSize, Log2PageSize, Log2CombineSize uint64
	NumBanks, Width, BatchWidth                 int
	StorePairEntries                            int // Completed payloads that can wait for matching addresses.
	StoreAddressEntries                         int // Addresses that can wait for the later write data.
	StoreDataEntries                            int // Payload assembly contexts sharing the dword input banks.
	// StoreDataSerial keeps StoreDataEntries payloads in arrival order and
	// acknowledges each to TA on entry. One payload at a time takes a cycle
	// per line at its busiest dword position, starting StoreBankLatency
	// cycles after its address batch has translated.
	StoreDataSerial  bool
	StoreBankLatency int
	// A serial payload also needs a cycle per StoreLanesPerBeat lanes; zero ignores lanes.
	StoreLanesPerBeat int
	ReadBanks         int // one dword per bank per cycle on the L1 return path
	ReadReplayCycles  int // additional assembly latency per conflicting word in a batch
}

func DefaultSpec() Spec {
	return Spec{Freq: timing.GHz, Log2LineSize: 7, Log2PageSize: 21, Log2CombineSize: 12,
		NumBanks: 4, Width: 32, BatchWidth: 4}
}

type Ports struct {
	StoreData []messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/internal/storedata.receiver"`
	Top       messaging.Port   `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch.responder"`

	Bottom messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol.requester"`

	Translation messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol.requester"`
	Control     messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memcontrolprotocol.responder"`
}

type slot struct {
	Req, Reply             messaging.Msg
	InTask, MemID, MemTask uint64
	PhysicalAddress        uint64
	Words                  []uint64
	Sectors                []vectorcacheprotocol.StoreSector
	NonTemporal            bool
	ScopeInst              uint64
	FlushStore             bool
}

type lookupPhase uint8

const (
	waitingBank lookupPhase = iota
	needsTranslation
	translating
	translated
	issued
)

type lookup struct {
	Round                      int
	PID                        vm.PID
	Region, Page               uint64
	Members                    []int
	Phase                      lookupPhase
	TranslationID, Task, PAddr uint64
}

type group struct {
	PayloadID                    uint64 // cleared once its separately arriving data are paired
	ID, InTask                   uint64
	Src                          messaging.RemotePort
	Slots                        []slot
	Lookups                      []lookup
	NextRound, Rounds, Completed int
	DataReadyAt                  timing.VTimeInPicoSec
	TranslatedAt                 timing.VTimeInPicoSec // latest translation of this batch's lookups
	Quad                         bool                  // four consecutive lanes of a multi-dword load
}

// issued reports that every member has left for L1 (or has already replied).
func (g *group) issued() bool {
	for _, s := range g.Slots {
		if s.MemID == 0 && s.Reply.ID == 0 {
			return false
		}
	}
	return true
}

func (g *group) translated() bool {
	for _, q := range g.Lookups {
		if q.Phase < translated {
			return false
		}
	}
	return true
}

type State struct {
	// All lookups in this prefix have issued. Replies and retirements still scan it.
	IssuedPrefix   int
	StoreIngress   storeIngress
	Groups         []group
	StoreFlushes   []messaging.Msg
	ReadBankFreeAt []timing.VTimeInPicoSec
	QuadReadFreeAt timing.VTimeInPicoSec // the return path has finished the quads it has taken
	ControlState   controlState
	PausedAt       timing.VTimeInPicoSec
	Drain          messaging.Msg
	Held           []pageSpan
	Holds          []pendingHold
	NumFaults      uint64
}

type Comp = ticking.Component[Spec, State, modeling.None, Ports, Middlewares]
type Middlewares struct{ Pipeline *pipeline }

type pipeline struct{ c *Comp }

func (m *Middlewares) Initialize(c *Comp) {
	s := c.Spec
	if !storedata.ValidCapacities(s.StorePairEntries, s.StoreAddressEntries, s.StoreDataEntries) ||
		(s.StorePairEntries > 0) != (len(c.Ports.StoreData) == 1) || len(c.Ports.StoreData) > 1 {
		panic("vector AT: invalid store-data port configuration")
	}
	if s.StoreBankLatency < 0 || (s.StoreDataSerial && s.StorePairEntries == 0) ||
		(s.StoreBankLatency > 0 && !s.StoreDataSerial) {
		panic("vector AT: invalid serial store-data configuration")
	}
	if s.ReadReplayCycles < 0 || (s.ReadReplayCycles > 0 && s.ReadBanks == 0) || s.ReadBanks < 0 ||
		s.NumBanks < 1 || s.Width < 1 || s.BatchWidth < 1 ||
		s.Log2PageSize >= 64 || s.Log2CombineSize >= 64 || s.Log2LineSize > min(s.Log2CombineSize, s.Log2PageSize) {
		panic("invalid vector AT configuration")
	}
	if err := s.Bottom.Validate(); err != nil {
		panic(err)
	}
	if err := s.Translation.Validate(); err != nil {
		panic(err)
	}
	m.Pipeline = &pipeline{c}
}

func address(req messaging.Msg) (vm.PID, uint64) {
	switch p := req.Payload.(type) {
	case memprotocol.ReadReq:
		return p.PID, p.Address
	case memprotocol.WriteReq:
		return p.PID, p.Address
	default:
		panic("invalid vector memory request")
	}
}

// plan assigns one line per tag bank in each round, preserving lane-group
// order within a bank. Sharing is local to one round, PID and combine region;
// the actual address sent for translation always names the real system page.
func plan(spec Spec, env messaging.Msg, reqs []messaging.Msg) group {
	if len(reqs) == 0 || len(reqs) > spec.BatchWidth {
		panic("invalid vector AT batch width")
	}
	g := group{ID: env.ID, Src: env.Src, Slots: make([]slot, len(reqs))}
	if masked, ok := env.Payload.(vectorbatch.ReadReq); ok && masked.Words != nil {
		if len(masked.Words) != len(reqs) {
			panic("vector read word selections do not match its members")
		}
		for i, words := range masked.Words {
			if len(words) == 0 {
				panic("empty vector read word selection")
			}
			g.Slots[i].Words = words
		}
		g.Quad = masked.Quad
	}
	if w, ok := env.Payload.(vectorbatch.SectorWriteReq); ok {
		g.PayloadID = w.PayloadID
		if len(w.Sectors) != len(reqs) {
			panic("vector store sector selections do not match its members")
		}
		for i, sectors := range w.Sectors {
			g.Slots[i].Sectors = sectors
		}
	}
	perBank := make([]int, spec.NumBanks)
	for i, req := range reqs {
		g.Slots[i].Req = req
		g.Slots[i].NonTemporal = vectorbatch.IsNonTemporal(env)
		g.Slots[i].ScopeInst = vectorbatch.ScopeInst(env)
		pid, addr := address(req)
		bank := (addr >> spec.Log2LineSize) % uint64(spec.NumBanks)
		round := perBank[bank]
		perBank[bank]++
		g.Rounds = max(g.Rounds, round+1)
		key := addr >> min(spec.Log2CombineSize, spec.Log2PageSize)
		idx := -1
		for j, q := range g.Lookups {
			if q.PID == pid && q.Round == round && q.Region == key {
				idx = j
				break
			}
		}
		if idx < 0 {
			idx = len(g.Lookups)
			g.Lookups = append(g.Lookups, lookup{Round: round, PID: pid, Region: key,
				Page: addr >> spec.Log2PageSize << spec.Log2PageSize})
		}
		g.Lookups[idx].Members = append(g.Lookups[idx].Members, i)
	}
	return g
}
