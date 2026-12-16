package scalaratomic

import (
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

func TestModelingContract(t *testing.T) {
	modelingtest.CheckTicking(t, (*Comp)(nil), DefaultSpec())
}

func atomicFixture(t *testing.T) (*sim.Simulation, *Comp) {
	t.Helper()
	g := gomega.NewWithT(t)
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() { g.Expect(s.Terminate()).To(gomega.Succeed()) })
	spec := DefaultSpec()
	spec.Memory = "AT.Top"
	c := modeling.MakeBuilder[*Comp](spec).WithSimulation(s).Build("Atomic")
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

func TestAtomicSerializesPollingAcrossCheckpoint(t *testing.T) {
	g := gomega.NewWithT(t)
	s, c := atomicFixture(t)
	dec := messaging.Msg{ID: c.NewID(), Src: "CU0", Payload: Request{PID: 1, Address: 32, Op: Decrement, Value: 3}}
	poll := messaging.Msg{ID: c.NewID(), Src: "CU1", Payload: Request{PID: 1, Address: 32, Op: Load}}
	c.Ports.Top.Deliver(dec)
	c.Ports.Top.Deliver(poll)
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	read, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(modelingtest.Tick(c)).To(gomega.BeFalse())
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: read.ID,
		Payload: memprotocol.DataReadyRsp{Data: []byte{2, 0, 0, 0}}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	path := filepath.Join(t.TempDir(), "write.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
	s, c = atomicFixture(t)
	g.Expect(s.LoadCheckpoint(path)).To(gomega.Succeed())
	write, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(write.Payload).To(gomega.Equal(memprotocol.WriteReq{PID: 1, Address: 32, Data: []byte{1, 0, 0, 0}}))
	g.Expect(modelingtest.Tick(c)).To(gomega.BeFalse())
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: write.ID, Payload: memprotocol.WriteDoneRsp{}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	rsp, ok := c.Ports.Top.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(rsp.RspTo).To(gomega.Equal(dec.ID))
	g.Expect(rsp.Payload).To(gomega.Equal(Response{Value: 2}))
	read, ok = c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(read.Payload).To(gomega.Equal(memprotocol.ReadReq{PID: 1, Address: 32, AccessByteSize: 4}))
}

func TestPairWaitsForUpperWordAtomic(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := atomicFixture(t)
	add := messaging.Msg{ID: c.NewID(), Src: "CU0", Payload: Request{PID: 1, Address: 36, Op: Add, Value: 2}}
	load := messaging.Msg{ID: c.NewID(), Src: "CU1", Payload: Request{PID: 1, Address: 32, Op: LoadPair}}
	c.Ports.Top.Deliver(add)
	c.Ports.Top.Deliver(load)
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	read, _ := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(modelingtest.Tick(c)).To(gomega.BeFalse())
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: read.ID,
		Payload: memprotocol.DataReadyRsp{Data: []byte{255, 255, 255, 255}}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	write, _ := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(write.Payload).To(gomega.Equal(memprotocol.WriteReq{PID: 1, Address: 36, Data: []byte{1, 0, 0, 0}}))
	g.Expect(modelingtest.Tick(c)).To(gomega.BeFalse())
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: write.ID, Payload: memprotocol.WriteDoneRsp{}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	rsp, _ := c.Ports.Top.RetrieveOutgoing()
	g.Expect(rsp.Payload).To(gomega.Equal(Response{Value: 0xffffffff}))
	read, _ = c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(read.Payload).To(gomega.Equal(memprotocol.ReadReq{PID: 1, Address: 32, AccessByteSize: 8}))
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: read.ID,
		Payload: memprotocol.DataReadyRsp{Data: []byte{4, 0, 0, 0, 1, 0, 0, 0}}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	rsp, _ = c.Ports.Top.RetrieveOutgoing()
	g.Expect(rsp.Payload).To(gomega.Equal(Response{Value: 4, High: 1}))
}

func TestStorePairWritesBothDwords(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := atomicFixture(t)
	req := Request{PID: 3, Address: 64, Op: StorePair, Value: 0x11223344, High: 0x55667788}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU0", Payload: req})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	write, ok := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(write.Payload).To(gomega.Equal(memprotocol.WriteReq{
		PID: 3, Address: 64, Data: []byte{0x44, 0x33, 0x22, 0x11, 0x88, 0x77, 0x66, 0x55},
	}))
}

func TestF32Atomic(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := atomicFixture(t)
	// Add 0.5 to 1.0. The atomic response must retain the pre-add value.
	r := Request{PID: 1, Address: 32, Op: AddF32, Value: 0x3f000000}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU0", Payload: r})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	read, _ := c.Ports.Bottom.RetrieveOutgoing()
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: read.ID,
		Payload: memprotocol.DataReadyRsp{Data: []byte{0, 0, 0x80, 0x3f}}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	write, _ := c.Ports.Bottom.RetrieveOutgoing()
	g.Expect(write.Payload).To(gomega.Equal(memprotocol.WriteReq{PID: 1, Address: 32, Data: []byte{0, 0, 0xc0, 0x3f}}))
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: write.ID, Payload: memprotocol.WriteDoneRsp{}})
	g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
	rsp, _ := c.Ports.Top.RetrieveOutgoing()
	g.Expect(rsp.Payload).To(gomega.Equal(Response{Value: 0x3f800000}))
}

func TestAtomicMinAndCompareSwap(t *testing.T) {
	for _, tc := range []struct {
		op                   Operation
		value, compare, want uint32
	}{
		{UnsignedMin, 0xffffffff, 0, 5},
		{UnsignedMin, 4, 0, 4},
		{CompareSwap, 11, 5, 11},
		{CompareSwap, 11, 7, 5},
	} {
		g := gomega.NewWithT(t)
		_, c := atomicFixture(t)
		r := Request{PID: 1, Address: 36, Op: tc.op, Value: tc.value, High: tc.compare}
		c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU0", Payload: r})
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		read, _ := c.Ports.Bottom.RetrieveOutgoing()
		g.Expect(read.Payload).To(gomega.Equal(memprotocol.ReadReq{PID: 1, Address: 36, AccessByteSize: 4}))
		c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: read.ID,
			Payload: memprotocol.DataReadyRsp{Data: []byte{5, 0, 0, 0}}})
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		write, _ := c.Ports.Bottom.RetrieveOutgoing()
		g.Expect(write.Payload).To(gomega.Equal(memprotocol.WriteReq{
			PID: 1, Address: 36, Data: []byte{byte(tc.want), 0, 0, 0}}))
		c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: write.ID, Payload: memprotocol.WriteDoneRsp{}})
		g.Expect(modelingtest.Tick(c)).To(gomega.BeTrue())
		rsp, _ := c.Ports.Top.RetrieveOutgoing()
		g.Expect(rsp.Payload).To(gomega.Equal(Response{Value: 5}))
	}
}

// Parallel lookback polls may all observe the same pair. The next writer
// must still wait for the last reader, even if responses cross in flight.
func TestCoherentReadersCanOverlapButHoldOffAWriter(t *testing.T) {
	_, c := atomicFixture(t)
	for i, op := range []Operation{LoadPair, Load, StorePair} {
		req := Request{PID: 1, Address: 32, Op: op}
		if i == 1 {
			req.Address = 36
		}
		c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: req})
	}
	var id [2]uint64
	for i := range id {
		modelingtest.Tick(c)
		msg, ok := c.Ports.Bottom.RetrieveOutgoing()
		if !ok {
			t.Fatal("reader blocked", i)
		}
		id[i] = msg.ID
	}
	for i := 1; i >= 0; i-- {
		c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: id[i],
			Payload: memprotocol.DataReadyRsp{Data: make([]byte, 8)}})
		modelingtest.Tick(c)
		_, ok := c.Ports.Bottom.RetrieveOutgoing()
		if ok != (i == 0) {
			t.Fatal("incorrect writer admission", i)
		}
	}
}
