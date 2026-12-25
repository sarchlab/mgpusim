package timingconfig

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/vm/addresstranslator"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi300x"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorcache"
)

// All shader arrays on an XCD see the same sixteen private L2 slices. The
// same physical address on a different XCD reaches a different private slice.
func TestEveryXCDInstructionScalarAndVectorPathUsesItsPrivateL2(t *testing.T) {
	p := buildStandaloneGPU(t, "mi300x", 21, false, nil)
	var paths int
	for _, c := range p.sim.Components() {
		var sa int
		if _, err := fmt.Sscanf(c.Name(), "GPU[1].SA[%d]", &sa); err != nil {
			continue
		}
		var bottom mem.AddressMapper
		switch m := c.(type) {
		case *writethrough.Comp:
			if !strings.HasSuffix(c.Name(), ".L1SCache") {
				continue
			}
			bottom = m.Spec.Bottom
		case *addresstranslator.Comp:
			if !strings.HasSuffix(c.Name(), ".L1IAddrTrans") {
				continue
			}
			bottom = m.Spec.Bottom
		case *vectorcache.Comp:
			bottom = m.Spec.Bottom
		default:
			continue
		}
		for _, addr := range privateRouteAddresses() {
			slice := privateSlice(addr)
			want := fmt.Sprintf("GPU[1].XCD[%d].L2Cache[%d].Top", sa/mi300x.NumShaderArrayPerXCD, slice)
			if got := bottom.Find(addr); string(got) != want {
				t.Fatalf("%s address %#x: %s, want %s", c.Name(), addr, got, want)
			}
		}
		paths++
	}
	if paths != 304+2*mi300x.NumShaderArray {
		t.Fatalf("checked %d paths, want one vector per CU and one scalar and instruction path per array", paths)
	}
}

// Check both 128-byte halves of every pair on every private path.
// Also exercise each high routing bit inside this GPU's address range.
func privateRouteAddresses() []uint64 {
	var addrs []uint64
	for line := range 32 {
		addrs = append(addrs, deviceBytes+uint64(line)*128)
	}
	for bit := 15; bit < 32; bit++ {
		addrs = append(addrs, deviceBytes+1<<bit)
	}
	return addrs
}
