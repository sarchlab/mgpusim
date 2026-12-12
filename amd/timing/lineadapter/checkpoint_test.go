package lineadapter

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
)

func newAdapter(t *testing.T, tracking bool) (*sim.Simulation, *Comp) {
	t.Helper()
	spec := DefaultSpec()
	spec.Destination, spec.Width, spec.MaxOutstanding = "MALL.Top", 1, 1
	return newAdapterWithSpec(t, tracking, spec, nil)
}

func newAdapterWithSpec(
	t *testing.T, tracking bool, spec Spec, resources func(*sim.Simulation) Resources,
) (*sim.Simulation, *Comp) {
	t.Helper()
	g := gomega.NewWithT(t)
	builder := sim.MakeBuilder()
	if tracking {
		builder = builder.WithTaskTracking()
	}
	s := builder.Build()
	t.Cleanup(func() { g.Expect(s.Terminate()).To(gomega.Succeed()) })
	b := modeling.MakeBuilder[*Comp](spec).WithSimulation(s)
	if resources != nil {
		b = b.WithResources(resources(s))
	}
	c := b.Build("Adapter")
	conn := direct.NewConnection("Link", s, spec.Freq)
	for _, name := range []string{"Top", "Bottom"} {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 4, OutgoingCapacity: 4}).Build()
		c.BindPort(name, p)
		conn.BindPort(p)
	}
	g.Expect(s.Initialize()).To(gomega.Succeed())
	return s, c
}

func TestCheckpointPartialFillAndRejoin(t *testing.T) {
	g := gomega.NewWithT(t)
	s, a := newAdapter(t, false)
	request := messaging.Msg{ID: a.NewID(), Src: "L2.Bottom",
		Payload: memprotocol.ReadReq{Address: 256, AccessByteSize: 128, PID: 7}}
	a.Ports.Top.Deliver(request)
	g.Expect(modelingtest.Tick(a)).To(gomega.BeTrue())
	g.Expect(a.State.NextOffset).To(gomega.Equal(64))
	path := filepath.Join(t.TempDir(), "partial.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
	replay, b := newAdapter(t, false)
	g.Expect(replay.LoadCheckpoint(path)).To(gomega.Succeed())
	g.Expect(modelingtest.Tick(b)).To(gomega.BeTrue())
	first, ok := b.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	last, ok := b.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(first.Dst).To(gomega.Equal(messaging.RemotePort("MALL.Top")))
	g.Expect(last.Dst).To(gomega.Equal(first.Dst))
	g.Expect(first.Payload).To(gomega.Equal(memprotocol.ReadReq{Address: 256, AccessByteSize: 64, PID: 7}))
	g.Expect(last.Payload).To(gomega.Equal(memprotocol.ReadReq{Address: 320, AccessByteSize: 64, PID: 7}))

	// The upper half arrives first and is checkpointed while the lower half is outstanding.
	upper, lower := bytes.Repeat([]byte{1}, 64), bytes.Repeat([]byte{2}, 64)
	b.Ports.Bottom.Deliver(messaging.Msg{ID: b.NewID(), RspTo: last.ID, Payload: memprotocol.DataReadyRsp{Data: upper}})
	g.Expect(modelingtest.Tick(b)).To(gomega.BeTrue())
	_, ok = b.Ports.Top.PeekOutgoing()
	g.Expect(ok).To(gomega.BeFalse())
	path = filepath.Join(t.TempDir(), "partial-response.zip")
	g.Expect(replay.SaveCheckpoint(path)).To(gomega.Succeed())
	resumed, c := newAdapter(t, false)
	g.Expect(resumed.LoadCheckpoint(path)).To(gomega.Succeed())
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: first.ID, Payload: memprotocol.DataReadyRsp{Data: lower}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	rsp, ok := c.Ports.Top.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(rsp.Dst).To(gomega.Equal(request.Src))
	g.Expect(rsp.RspTo).To(gomega.Equal(request.ID))
	g.Expect(rsp.Payload).To(gomega.Equal(memprotocol.DataReadyRsp{Data: append(lower, upper...)}))
	g.Expect(c.State.Parents).To(gomega.BeEmpty())
	g.Expect(c.State.Fragments).To(gomega.BeEmpty())
}

func TestCheckpointWritebackWaitsForBothFragments(t *testing.T) {
	g := gomega.NewWithT(t)
	s, c := newAdapter(t, false)
	id := c.NewID()
	data := make([]byte, 128)
	mask := make([]bool, 128)
	for i := range mask {
		data[i], mask[i] = byte(i), i%7 == 0
	}
	c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: "L2.Bottom",
		Payload: memprotocol.WriteReq{Address: 128, PID: 9, Data: data, DirtyMask: mask}})
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "L2.Bottom",
		Payload: memprotocol.ReadReq{Address: 256, PID: 9, AccessByteSize: 128}})
	var ids []uint64
	for _, offset := range []int{0, 64} {
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		req, ok := c.Ports.Bottom.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		g.Expect(req.Payload).To(gomega.Equal(memprotocol.WriteReq{
			Address: uint64(128 + offset), PID: 9, Data: data[offset : offset+64], DirtyMask: mask[offset : offset+64],
		}))
		ids = append(ids, req.ID)
	}
	g.Expect(modelingtest.Tick(c)).To(gomega.BeFalse()) // one outstanding parent
	for i, fragmentID := range ids {
		c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: fragmentID, Payload: memprotocol.WriteDoneRsp{}})
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		rsp, ok := c.Ports.Top.RetrieveOutgoing()
		if i == 0 {
			g.Expect(ok).To(gomega.BeFalse())
			path := filepath.Join(t.TempDir(), "partial-writeback.zip")
			g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
			s, c = newAdapter(t, false)
			g.Expect(s.LoadCheckpoint(path)).To(gomega.Succeed())
			// Only reads own a data assembly buffer. A non-nil empty slice
			// here would turn the final write acknowledgment into a read.
			g.Expect(c.State.Parents[id].Data).To(gomega.BeNil())
			continue
		}
		g.Expect(ok).To(gomega.BeTrue())
		g.Expect(rsp.RspTo).To(gomega.Equal(id))
		g.Expect(rsp.Payload).To(gomega.Equal(memprotocol.WriteDoneRsp{}))
	}
	next, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(next.Payload).To(gomega.Equal(memprotocol.ReadReq{Address: 256, AccessByteSize: 64, PID: 9}))
}

func TestCheckpointStoreLinkOccupancy(t *testing.T) {
	g := gomega.NewWithT(t)
	spec := DefaultSpec()
	spec.Width, spec.LowerLineBytes, spec.WriteBeatBytes, spec.Destination = 1, 128, 64, "L2.Top"
	s, a := newAdapterWithSpec(t, false, spec, nil)
	for _, addr := range []uint64{0, 128} {
		a.Ports.Top.Deliver(messaging.Msg{ID: a.NewID(), Src: "L1.Bottom",
			Payload: memprotocol.WriteReq{Address: addr, Data: make([]byte, 128)}})
	}
	modelingtest.Tick(a)
	first, ok := a.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(first.Payload.(memprotocol.WriteReq).Data).To(gomega.HaveLen(128))
	path := filepath.Join(t.TempDir(), "beats.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
	replay, b := newAdapterWithSpec(t, false, spec, nil)
	g.Expect(replay.LoadCheckpoint(path)).To(gomega.Succeed())
	modelingtest.Tick(b)
	_, ok = b.Ports.Bottom.PeekOutgoing()
	g.Expect(ok).To(gomega.BeFalse())
	modelingtest.Tick(b)
	next, ok := b.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(next.Payload.(memprotocol.WriteReq).Address).To(gomega.Equal(uint64(128)))
}
