package vectorrob

import (
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
)

func testROB(t *testing.T) *Comp {
	t.Helper()
	g := gomega.NewWithT(t)
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() { g.Expect(s.Terminate()).To(gomega.Succeed()) })
	spec := DefaultSpec()
	spec.Bottom, spec.BufferSize = "AT.Top", 4
	c := modeling.MakeBuilder[*Comp](spec).WithSimulation(s).Build("ROB")
	link := direct.NewConnection("Link", s, spec.Freq)
	for _, name := range []string{"Top", "Bottom", "Control"} {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 4, OutgoingCapacity: 1}).Build()
		c.BindPort(name, p)
		link.BindPort(p)
	}
	g.Expect(s.Initialize()).To(gomega.Succeed())
	return c
}

func TestCapacityAndInOrderRetirement(t *testing.T) {
	g := gomega.NewWithT(t)
	c := testROB(t)
	var reqs []messaging.Msg
	for range 3 {
		var members []messaging.Msg
		for range 2 {
			members = append(members, messaging.Msg{ID: c.NewID(), Src: "CU.Vector",
				Dst: c.Ports.Top.AsRemote(), Payload: memprotocol.ReadReq{AccessByteSize: 4}})
		}
		req := vectorbatch.Request(c.NewID(), members)
		reqs = append(reqs, req)
		c.Ports.Top.Deliver(req)
	}
	var replies []messaging.Msg
	for range 2 {
		modelingtest.Tick(c)
		sh, ok := c.Ports.Bottom.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		var rs []messaging.Msg
		for _, req := range vectorbatch.Requests(sh) {
			rs = append(rs, messaging.Msg{ID: c.NewID(), RspTo: req.ID, Src: sh.Dst, Dst: sh.Src,
				Payload: memprotocol.DataReadyRsp{}})
		}
		replies = append(replies, vectorbatch.Reply(c.NewID(), sh.ID, rs))
	}
	c.Ports.Bottom.Deliver(replies[1])
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	g.Expect(c.State.Used).To(gomega.Equal(4))
	_, early := c.Ports.Top.PeekOutgoing()
	g.Expect(early).To(gomega.BeFalse())
	c.Ports.Bottom.Deliver(replies[0])
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	modelingtest.Tick(c)                       // Top has capacity one. The second reply must remain queued.
	g.Expect(c.State.Used).To(gomega.Equal(4)) // the third group took the first group's slots
	for _, req := range reqs[:2] {
		out, ok := c.Ports.Top.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		g.Expect(out.RspTo).To(gomega.Equal(req.ID))
		for i, member := range vectorbatch.Replies(out) {
			g.Expect(member.RspTo).To(gomega.Equal(vectorbatch.Requests(req)[i].ID))
		}
		modelingtest.Tick(c)
	}
}
