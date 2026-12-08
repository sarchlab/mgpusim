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
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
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

func TestROBForwardsSelectedWordsWithShadowReads(t *testing.T) {
	g := gomega.NewWithT(t)
	c := testROB(t)
	members := []messaging.Msg{
		{ID: c.NewID(), Src: "CU.VectorBatch[0]", Dst: c.Ports.Top.AsRemote(),
			Payload: memprotocol.ReadReq{Address: 128, AccessByteSize: 128}},
		{ID: c.NewID(), Src: "CU.VectorBatch[0]", Dst: c.Ports.Top.AsRemote(),
			Payload: memprotocol.ReadReq{Address: 256, AccessByteSize: 128}},
	}
	words := [][]uint64{{0, 12, 16}, {31}}
	req := vectorbatch.WithNonTemporal(vectorbatch.WithReadWords(vectorbatch.Request(c.NewID(), members), words))
	c.Ports.Top.Deliver(req)
	modelingtest.Tick(c)
	shadow, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(shadow.ID).NotTo(gomega.Equal(req.ID))
	out, ok := shadow.Payload.(vectorbatch.ReadReq)
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(out.NonTemporal).To(gomega.BeTrue())
	g.Expect(out.Words).To(gomega.Equal(words))
	got := vectorbatch.Requests(shadow)
	g.Expect(got).To(gomega.HaveLen(len(members)))
	for i, m := range got {
		g.Expect(m.Payload).To(gomega.Equal(members[i].Payload))
		g.Expect(m.ID).NotTo(gomega.Equal(members[i].ID))
	}
}

func TestStoreSectorsSurviveShadowIDs(t *testing.T) {
	c := testROB(t)
	g := gomega.NewWithT(t)
	m := messaging.Msg{ID: c.NewID(), Src: "CU.Vector", Dst: c.Ports.Top.AsRemote(),
		Payload: memprotocol.WriteReq{Data: []byte{1}}}
	sectors := [][]vectorcacheprotocol.StoreSector{{{ID: c.NewID(), Members: 2}}}
	env := vectorbatch.WithStoreSectors(vectorbatch.Request(c.NewID(), []messaging.Msg{m}), sectors, 0)
	c.Ports.Top.Deliver(env)
	modelingtest.Tick(c)
	sh, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(sh.Payload.(vectorbatch.SectorWriteReq).Sectors).To(gomega.Equal(sectors))
	g.Expect(vectorbatch.IsNonTemporal(sh)).To(gomega.BeFalse())
	g.Expect(vectorbatch.Requests(sh)[0].ID).NotTo(gomega.Equal(m.ID))

	// A non-temporal store keeps both its sectors and its hint.
	c.Ports.Top.Deliver(vectorbatch.WithNonTemporal(env))
	modelingtest.Tick(c)
	sh, ok = c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(sh.Payload.(vectorbatch.SectorWriteReq).Sectors).To(gomega.Equal(sectors))
	g.Expect(vectorbatch.IsNonTemporal(sh)).To(gomega.BeTrue())
}

func TestPressureNoticeWaitsForDownstream(t *testing.T) {
	for _, cause := range []string{"CU", "ROB"} {
		t.Run(cause, func(t *testing.T) {
			c := testROB(t)
			env := fullStoreBatch(c)
			c.Ports.Top.Deliver(env)
			modelingtest.Tick(c)
			next := env
			next.ID = c.NewID()
			if cause == "CU" {
				next.Payload = vectorbatch.FlushStoreMembers{}
			}
			c.Ports.Top.Deliver(next)
			modelingtest.Tick(c)
			if head, ok := c.Ports.Top.PeekIncoming(); !ok || head.ID != next.ID {
				t.Fatal("blocked lower port lost notice or next batch")
			}
			sh, _ := c.Ports.Bottom.RetrieveOutgoing()
			modelingtest.Tick(c)
			q, ok := c.Ports.Bottom.RetrieveOutgoing()
			if _, flush := q.Payload.(vectorbatch.FlushStoreMembers); !ok || !flush {
				t.Fatal("missing pressure release")
			}
			modelingtest.Tick(c)
			if _, ok := c.Ports.Bottom.PeekOutgoing(); ok {
				t.Fatal("repeated pressure notice")
			}
			var replies []messaging.Msg
			for _, m := range vectorbatch.Requests(sh) {
				replies = append(replies, messaging.Msg{ID: c.NewID(), RspTo: m.ID, Src: sh.Dst, Dst: sh.Src,
					Payload: memprotocol.WriteDoneRsp{}})
			}
			c.Ports.Bottom.Deliver(vectorbatch.Reply(c.NewID(), sh.ID, replies))
			modelingtest.Tick(c)
			modelingtest.Tick(c)
			if r, ok := c.Ports.Top.RetrieveOutgoing(); !ok || r.RspTo != env.ID {
				t.Fatal("old group never retired")
			}
			if cause == "ROB" {
				if _, ok := c.Ports.Bottom.RetrieveOutgoing(); !ok || c.State.PressureSent {
					t.Fatal("next batch not admitted or pressure still latched")
				}
			}
		})
	}
}

func fullStoreBatch(c *Comp) messaging.Msg {
	var members []messaging.Msg
	var selections [][]vectorcacheprotocol.StoreSector
	for range 4 {
		members = append(members, messaging.Msg{ID: c.NewID(), Src: "CU.Vector", Dst: c.Ports.Top.AsRemote(),
			Payload: memprotocol.WriteReq{Data: []byte{1}}})
		selections = append(selections, []vectorcacheprotocol.StoreSector{{ID: c.NewID(), Members: 2}})
	}
	return vectorbatch.WithStoreSectors(vectorbatch.Request(c.NewID(), members), selections, 0)
}
