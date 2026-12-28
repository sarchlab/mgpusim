package cdna

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
)

func TestStoreReturnFollowsSliceAndEngine(t *testing.T) {
	b := testBuilder()
	b.device.NumShaderArray, b.device.NumCUPerShaderArray = 20*NumXCD, 2
	b.device.CrossGroupWriteCycles = 29
	routes := mem.AddressMapper{InterleavingSize: 128, XORMasks: b.l2SliceMasks(), RangeHigh: 1 << 24, Fallback: "Host"}
	for i := range l2SlicesPerXCD {
		routes.Destinations = append(routes.Destinations, messaging.RemotePort(fmt.Sprintf("Input%d", i)))
	}
	for i := range b.device.NumShaderArray {
		spec := lineadapter.Spec{LowerMemory: routes}
		b.configureStoreReturn(&spec, i)
		if spec.WriteReturnCycles != 29 || len(spec.DistantWritePorts) != 8 {
			t.Fatalf("array %d missing link", i)
		}
		group := i % 20 / 10
		for slot, port := range routes.Destinations {
			if slices.Contains(spec.DistantWritePorts, port) != (slot/8 != group) {
				t.Fatalf("wrong route for array %d slice %d", i, slot)
			}
		}
		for addr, far := range map[uint64]bool{8191: group == 0, 8191 + 2048: group == 1,
			8191 + 4096: group == 0, 8191 + (1 << 18): group == 1, 1 << 24: false,
		} {
			if slices.Contains(spec.DistantWritePorts, routes.Find(addr)) != far {
				t.Fatalf("array %d, address %x", i, addr)
			}
		}
	}
	for _, custom := range []Builder{
		b.WithL2CacheSize(2 * mem.MB), b.WithNumShaderArray(19 * NumXCD), b.WithNumCUPerShaderArray(1),
	} {
		spec := lineadapter.Spec{LowerMemory: routes}
		custom.configureStoreReturn(&spec, 0)
		if spec.WriteReturnCycles != 0 || len(spec.DistantWritePorts) != 0 {
			t.Fatal("unexpected delay on custom geometry")
		}
	}
}
