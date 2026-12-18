package mi300x

import (
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/cdna"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi355x"
)

// Deprecated: use mi355x.NumShaderArray.
const MI355XShaderArrays = mi355x.NumShaderArray

// Deprecated: use mi355x.MakeBuilder.
func MakeMI355XBuilder() Builder { return mi355x.MakeBuilder() }

// Network is the interconnect shared by CDNA devices.
type Network = cdna.Network

// NewNetwork creates the shared CDNA network.
func NewNetwork(s modeling.Simulation, numGPUs, pcieLatency, rootLatency int) *Network {
	return cdna.NewNetwork(s, numGPUs, pcieLatency, rootLatency)
}
