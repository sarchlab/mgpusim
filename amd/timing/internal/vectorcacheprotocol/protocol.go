// Package vectorcacheprotocol defines the physical link between a vector AT and L1V.
package vectorcacheprotocol

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// Temporal accesses use ordinary memory payloads. These types carry the gfx942
// wave-scope non-temporal hint as far as the L1 that consumes it.
type NTReadReq memprotocol.ReadReq
type NTWriteReq memprotocol.WriteReq

var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{Name: "requester", Sends: []any{
		memprotocol.ReadReq{}, memprotocol.WriteReq{}, NTReadReq{}, NTWriteReq{},
	}},
	messaging.RoleDef{Name: "responder", Sends: []any{memprotocol.DataReadyRsp{}, memprotocol.WriteDoneRsp{}}},
)
