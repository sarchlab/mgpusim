package timingconfig

import (
	"strings"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectortlb"
)

// Exercise the ordered vector TLB replacement path with geometry copied from
// a built MI300X. This test ticks at a fixed instant to isolate replacement.
// Disable the pipeline delay and downstream issue interval here. The
// kernel timing tests exercise both delays on the running GPU clock.
func TestMI300XVectorTLBResidentBoundary(t *testing.T) {
	gpu := buildStandaloneGPU(t, "mi300x", 21, false, nil)
	for _, c := range gpu.sim.Components() {
		v, ok := c.(*vectortlb.Comp)
		if !ok || !strings.Contains(c.Name(), ".L1VTLB[") {
			continue
		}
		spec := v.Spec
		if spec.Log2PageSize != 21 || spec.NumSets != 1 || spec.NumWays != 32 {
			t.Fatalf("incorrect L1V TLB geometry: %+v", spec)
		}
		for _, ws := range []int{32, 33} {
			misses := cyclicVectorTLBMisses(t, spec, ws)
			want := 0
			if ws == 33 {
				want = 33
			}
			if misses != want {
				t.Fatalf("%d pages: second lap had %d misses, want %d", ws, misses, want)
			}
		}
		return
	}
	t.Fatal("missing L1V TLB")
}

func cyclicVectorTLBMisses(t *testing.T, spec vectortlb.Spec, ws int) int {
	t.Helper()
	g := gomega.NewWithT(t)
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() { g.Expect(s.Terminate()).To(gomega.Succeed()) })
	spec.Latency = 0
	spec.MissIssueInterval = 0
	spec.Bottom.Destinations = []messaging.RemotePort{"L2.Top"}
	v := modeling.MakeBuilder[*vectortlb.Comp](spec).WithSimulation(s).Build("TLB")
	conn := direct.NewConnection("Link", s, spec.Freq)
	for _, name := range []string{"Top", "Bottom", "Control"} {
		port := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 1, OutgoingCapacity: 1}).Build()
		v.BindPort(name, port)
		conn.BindPort(port)
	}
	g.Expect(s.Initialize()).To(gomega.Succeed())
	misses := 0
	for i := range 2 * ws {
		addr := uint64(i%ws) << spec.Log2PageSize
		req := messaging.Msg{ID: v.NewID(), Src: "AT.Translation", Dst: v.Ports.Top.AsRemote(),
			Payload: addrtransprotocol.Req{PID: 1, VAddr: addr}}
		v.Ports.Top.Deliver(req)
		for tick := 0; ; tick++ {
			modelingtest.Tick(v)
			if q, ok := v.Ports.Bottom.RetrieveOutgoing(); ok {
				if i >= ws {
					misses++
				}
				v.Ports.Bottom.Deliver(messaging.Msg{ID: v.NewID(), RspTo: q.ID,
					Payload: addrtransprotocol.Rsp{Page: vm.Page{PID: 1, VAddr: addr, PAddr: addr, Valid: true}}})
			}
			if r, ok := v.Ports.Top.RetrieveOutgoing(); ok {
				g.Expect(r.RspTo).To(gomega.Equal(req.ID))
				break
			}
			if tick > 10 {
				t.Fatal("lookup failed to complete")
			}
		}
	}
	return misses
}
