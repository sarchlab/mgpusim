package timingconfig

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/vm/addresstranslator"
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
		for slice := range 16 {
			want := fmt.Sprintf("GPU[1].XCD[%d].L2Cache[%d].Top", sa/19, slice)
			if got := bottom.Find(deviceBytes + uint64(slice*128)); string(got) != want {
				t.Fatalf("%s slice %d: %s, want %s", c.Name(), slice, got, want)
			}
		}
		paths++
	}
	if paths != 8*19*4 {
		t.Fatalf("checked %d paths, want two vector, one scalar and one instruction path per shader array", paths)
	}
}
