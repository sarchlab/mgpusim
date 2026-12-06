// Package storedata carries temporal store bytes from TA to vector-cache ingress.
// The independently routed address envelope names the same payload ID.
package storedata

import "github.com/sarchlab/akita/v5/sim/messaging"

// Line carries a cache block and its per-byte write enables.
type Line struct {
	Data      []byte
	DirtyMask []bool
}

// Batch orders the payload lines exactly as their address members. Lanes is
// the number of wave lanes whose values the batch carries.
type Batch struct {
	Lines []Line
	Lanes int
}

// Accepted completes this data handshake; the memory write still needs its L2 ACK.
type Accepted struct{}

var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{Name: "sender", Sends: []any{Batch{}}},
	messaging.RoleDef{Name: "receiver", Sends: []any{Accepted{}}},
)

// ValidCapacities accepts a single-channel path or a fully configured split path.
func ValidCapacities(earlyData, earlyAddresses, assembly int) bool {
	return earlyData == 0 && earlyAddresses == 0 && assembly == 0 ||
		min(earlyData, earlyAddresses, assembly) > 0
}
