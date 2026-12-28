package lineadapter

import (
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
)

func returnSpec() Spec {
	s := DefaultSpec()
	s.Width = 1
	s.LowerMemory = mem.AddressMapper{
		Destinations:     []messaging.RemotePort{"Near", "Far"},
		InterleavingSize: 64, RangeHigh: 1024, Fallback: "Host",
	}
	s.DistantWritePorts = []messaging.RemotePort{"Far"}
	s.WriteReturnCycles = 2
	return s
}

func sendStore(t *testing.T, c *Comp, address uint64) (uint64, messaging.Msg) {
	t.Helper()
	g := gomega.NewWithT(t)
	id := c.NewID()
	c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: "L1",
		Payload: memprotocol.WriteReq{Address: address, Data: make([]byte, 64)},
	})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	req, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	return id, messaging.Msg{ID: c.NewID(), RspTo: req.ID, Src: req.Dst, Payload: memprotocol.WriteDoneRsp{}}
}

func TestDistantWritesAcrossCheckpoint(t *testing.T) {
	g := gomega.NewWithT(t)
	s, c := newAdapterWithSpec(t, false, returnSpec(), nil)
	first, a := sendStore(t, c, 64)
	second, b := sendStore(t, c, 64)
	third, d := sendStore(t, c, 64)
	near, e := sendStore(t, c, 0)
	for _, rsp := range []messaging.Msg{a, b, d, e} {
		c.Ports.Bottom.Deliver(rsp)
	}
	for range 2 {
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		_, ok := c.Ports.Top.PeekOutgoing()
		g.Expect(ok).To(gomega.BeFalse())
	}
	path := filepath.Join(t.TempDir(), "distant.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
	s2, c2 := newAdapterWithSpec(t, false, returnSpec(), nil)
	g.Expect(s2.LoadCheckpoint(path)).To(gomega.Succeed())
	// Resume with two delayed replies and two more queued at Bottom.
	// At most one reply leaves per cycle, including the merge with Near.
	// The second reply ties Near at tick 3. The third is due after both.
	for _, id := range []uint64{first, second, near, third} {
		g.Expect(modelingtest.Tick(c2)).To(gomega.BeTrue())
		rsp, ok := c2.Ports.Top.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		g.Expect(rsp.RspTo).To(gomega.Equal(id))
		_, ok = c2.Ports.Top.PeekOutgoing()
		g.Expect(ok).To(gomega.BeFalse())
	}
	g.Expect(modelingtest.Tick(c2)).To(gomega.BeFalse())
	g.Expect(c2.State.Parents).To(gomega.BeEmpty())
}

func TestWriteReturnBackpressure(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := newAdapterWithSpec(t, false, returnSpec(), nil)
	id, a := sendStore(t, c, 64)
	_, b := sendStore(t, c, 0)
	for c.Ports.Top.CanSend() {
		c.Ports.Top.Send(messaging.Msg{ID: c.NewID(), Src: c.Ports.Top.AsRemote(), Dst: "L1",
			Payload: memprotocol.WriteDoneRsp{},
		})
	}
	c.Ports.Bottom.Deliver(a)
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	c.Ports.Bottom.Deliver(b)
	g.Expect(modelingtest.Tick(c)).To(gomega.BeFalse())
	pending, ok := c.Ports.Bottom.PeekIncoming()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(pending.ID).To(gomega.Equal(b.ID))
	for _, more := c.Ports.Top.RetrieveOutgoing(); more; _, more = c.Ports.Top.RetrieveOutgoing() {
	}
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	rsp, ok := c.Ports.Top.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(rsp.RspTo).To(gomega.Equal(id))
}

func TestDirectRepliesBypassExtraStages(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := newAdapterWithSpec(t, false, returnSpec(), nil)
	far, a := sendStore(t, c, 64)
	near, b := sendStore(t, c, 0)
	host, d := sendStore(t, c, 1024)
	for _, r := range []messaging.Msg{a, b, d} {
		c.Ports.Bottom.Deliver(r)
	}
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	for _, id := range []uint64{near, far, host} {
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		rsp, ok := c.Ports.Top.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		g.Expect(rsp.RspTo).To(gomega.Equal(id))
	}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "L1",
		Payload: memprotocol.ReadReq{Address: 64, AccessByteSize: 1},
	})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	req, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(req.Dst).To(gomega.Equal(messaging.RemotePort("Far")))
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: req.ID, Src: req.Dst,
		Payload: memprotocol.DataReadyRsp{Data: []byte{7}},
	})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	rsp, ok := c.Ports.Top.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(rsp.Payload).To(gomega.Equal(memprotocol.DataReadyRsp{Data: []byte{7}}))
}

// Once a full pipeline starts draining, a mixed stream can continue to
// accept and release one write per cycle, including a far/near collision.
func TestMixedWriteReturnRate(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := newAdapterWithSpec(t, false, returnSpec(), nil)
	const count = 32
	d := c.Spec.WriteReturnCycles
	pending := make(map[uint64]bool)
	for i := range count + d {
		if i < count {
			address := uint64(64)
			if i >= d && i%3 == 2 {
				address = 0
			}
			id := c.NewID()
			c.Ports.Top.Deliver(messaging.Msg{
				ID: id, Src: "L1", Payload: memprotocol.WriteReq{Address: address, Data: make([]byte, 64)},
			})
			pending[id] = true
		}
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		if i < count {
			req, ok := c.Ports.Bottom.RetrieveOutgoing()
			g.Expect(ok).To(gomega.BeTrue())
			c.Ports.Bottom.Deliver(messaging.Msg{
				ID: c.NewID(), Src: req.Dst, RspTo: req.ID, Payload: memprotocol.WriteDoneRsp{},
			})
		}
		rsp, ok := c.Ports.Top.RetrieveOutgoing()
		g.Expect(ok).To(gomega.Equal(i > d))
		if ok {
			g.Expect(pending).To(gomega.HaveKey(rsp.RspTo))
			delete(pending, rsp.RspTo)
		}
		g.Expect(len(c.State.WriteReturns[0]) + len(c.State.WriteReturns[1])).To(gomega.BeNumerically("<=", d))
	}
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	last, ok := c.Ports.Top.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(pending).To(gomega.Equal(map[uint64]bool{last.RspTo: true}))
	g.Expect(modelingtest.Tick(c)).To(gomega.BeFalse())
}
