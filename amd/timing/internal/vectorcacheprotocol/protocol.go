// Package vectorcacheprotocol defines the physical link between a vector AT and L1V.
package vectorcacheprotocol

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// Temporal accesses use ordinary memory payloads. These types carry the gfx942
// wave-scope non-temporal hint as far as the L1 that consumes it. A store
// with a sector selection carries the hint in its SectorWriteReq.
type NTReadReq memprotocol.ReadReq
type NTWriteReq memprotocol.WriteReq

// ScopeReadReq bypasses resident L1 data. Only members of the same dynamic
// instruction may share the lower read of a physical line.
type ScopeReadReq struct {
	Read memprotocol.ReadReq
	Inst uint64
}

// StoreSectorBytes is the write-request granularity of the MI300X vector L1
// egress. A cache configured with smaller blocks never combines across blocks.
const StoreSectorBytes = 64

// StoreSector identifies the participants from one vector instruction that
// write the same sector. Offset is relative to the member's cache line; ID
// survives translation and the ROB's replacement of individual request IDs.
// Store names the instruction, which has StoreMembers line members in all.
// Lanes is the number of lanes of the instruction whose data begin in the
// sector.
type StoreSector struct {
	ID           uint64
	Offset       int
	Members      int
	Store        uint64
	StoreMembers int
	Lanes        int
	DeviceScope  bool // SC1 set and SC0 clear
}

type SectorWriteReq struct {
	Write       memprotocol.WriteReq
	Sectors     []StoreSector
	Flush       bool
	NonTemporal bool
	ScopeInst   uint64
}

// FlushStoreMembers releases already-present bytes for the specified physical
// requests when the upstream cannot deliver more contributors.
type FlushStoreMembers struct{ IDs []uint64 }

var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{Name: "requester", Sends: []any{
		memprotocol.ReadReq{}, memprotocol.WriteReq{}, NTReadReq{}, NTWriteReq{}, ScopeReadReq{},
		SectorWriteReq{}, FlushStoreMembers{},
	}},
	messaging.RoleDef{Name: "responder", Sends: []any{memprotocol.DataReadyRsp{}, memprotocol.WriteDoneRsp{}}},
)
