package cp

import (
	"reflect"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func TestAtomicControlParticipatesOnlyInPublicationSteps(t *testing.T) {
	_, c := checkpointCP(t, "per-die", func(spec *Spec) {
		spec.WritebackL2OnKernelCompletion = true
		spec.L2Caches = []messaging.RemotePort{"XCD0.Control", "XCD1.Control"}
		spec.AtomicControl = "Atomic.Control"
	})
	m := &ctrlMiddleware{comp: c}
	fence := []memcontrolprotocol.Req{{Command: memcontrolprotocol.CmdDrain},
		{Command: memcontrolprotocol.CmdFlush}, {Command: memcontrolprotocol.CmdEnable}}
	ranged := []memcontrolprotocol.Req{{Command: memcontrolprotocol.CmdFlush, HasRange: true,
		Range: memcontrolprotocol.AddressRange{Start: 8192, End: 8256}}}
	test := func(name string, steps int, fn func(int) int, want []memcontrolprotocol.Req) {
		t.Helper()
		var got []memcontrolprotocol.Req
		for i := range steps {
			count := fn(i)
			if count != len(c.State.PendingCacheReqs) {
				t.Fatalf("%s[%d] acknowledgments %d", name, i, count)
			}
			for _, r := range c.State.PendingCacheReqs {
				if r.Dst == c.Spec.AtomicControl {
					got = append(got, r.Payload.(memcontrolprotocol.Req))
				}
			}
			c.State.PendingCacheReqs = nil
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s commands %v, want %v", name, got, want)
		}
	}
	test("release", 4, m.execL2FenceStep, fence)
	test("driver flush", 7, m.execFlushStep, fence)
	for _, read := range []bool{true, false} {
		test("host copy", 4, func(i int) int {
			return m.execCopyStep(i, protocol.FlushReq{Address: 8192, ByteSize: 64, ReadOnly: read})
		}, ranged)
	}
}
