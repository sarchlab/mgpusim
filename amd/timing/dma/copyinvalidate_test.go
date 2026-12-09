package dma

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// invalidationRig is an engine that copies to four memories, striped every
// 128 bytes, each below a cache. The test plays the Command Processor, the
// memories and the caches.
type invalidationRig struct {
	t *testing.T
	c *Comp
}

func newInvalidationRig(t *testing.T, caches ...messaging.RemotePort) invalidationRig {
	t.Helper()
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() { _ = s.Terminate() })
	spec := DefaultSpec()
	spec.LocalDataSource = mem.AddressMapper{InterleavingSize: 128,
		Destinations: []messaging.RemotePort{"M0.Top", "M1.Top", "M2.Top", "M3.Top"}}
	spec.CopyInvalidates = caches
	c := MakeBuilder().WithSimulation(s).WithSpec(spec).Build("DMA")
	for _, name := range []string{"ToCP", "ToMem", "ToCaches"} {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 64, OutgoingCapacity: 64}).Build()
		c.BindPort(name, p)
		(&noopConn{}).BindPort(p)
	}
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	return invalidationRig{t, c}
}

// copy delivers a copy and answers its memory accesses. It returns the
// invalidations that the engine sent.
func (r invalidationRig) copy(payload any) []messaging.Msg {
	r.t.Helper()
	c := r.c
	c.Ports.ToCP.Deliver(messaging.Msg{ID: c.NewID(), Src: "CP.ToDMA", Dst: c.Ports.ToCP.AsRemote(), Payload: payload})
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	for {
		req, ok := c.Ports.ToMem.RetrieveOutgoing()
		if !ok {
			break
		}
		var rsp any = memprotocol.WriteDoneRsp{}
		if read, isRead := req.Payload.(memprotocol.ReadReq); isRead {
			rsp = memprotocol.DataReadyRsp{Data: make([]byte, read.AccessByteSize)}
		}
		c.Ports.ToMem.Deliver(messaging.Msg{ID: c.NewID(), RspTo: req.ID, Payload: rsp})
		modelingtest.Tick(c)
		modelingtest.Tick(c)
	}
	// The engine sends one invalidation in a cycle.
	for len(c.State.ToSendToCaches) > 0 {
		modelingtest.Tick(c)
	}
	var sent []messaging.Msg
	for {
		msg, ok := c.Ports.ToCaches.RetrieveOutgoing()
		if !ok {
			return sent
		}
		sent = append(sent, msg)
	}
}

func (r invalidationRig) answered() bool {
	modelingtest.Tick(r.c)
	_, ok := r.c.Ports.ToCP.RetrieveOutgoing()
	return ok
}

func (r invalidationRig) acknowledge(msg messaging.Msg) {
	r.c.Ports.ToCaches.Deliver(messaging.Msg{ID: r.c.NewID(), RspTo: msg.ID,
		Payload: memcontrolprotocol.Rsp{Command: memcontrolprotocol.CmdInvalidate, Success: true}})
	modelingtest.Tick(r.c)
}

func TestACopyIsAnsweredAfterTheCachesOfItsStripesDroppedItsLines(t *testing.T) {
	r := newInvalidationRig(t, "C0.Control", "C1.Control", "C2.Control", "C3.Control")
	// 100 bytes at 130 lie in the stripes of memories 1 (128 to 255) and no
	// other: lines 128 and 192.
	sent := r.copy(protocol.MemCopyH2DReq{SrcBuffer: make([]byte, 100), DstAddress: 130})
	if len(sent) != 1 || sent[0].Dst != "C1.Control" {
		t.Fatalf("invalidations: %+v", sent)
	}
	want := memcontrolprotocol.Req{Command: memcontrolprotocol.CmdInvalidate, HasRange: true,
		Range: memcontrolprotocol.AddressRange{Start: 128, End: 256}}
	if got := sent[0].Payload.(memcontrolprotocol.Req); got.Command != want.Command || !got.HasRange ||
		got.Range != want.Range {
		t.Fatalf("invalidation %+v, want %+v", got, want)
	}
	if r.answered() {
		t.Fatal("the copy was answered before the cache dropped its lines")
	}
	r.acknowledge(sent[0])
	if !r.answered() || len(r.c.State.ProcessingReqs) != 0 || len(r.c.State.Invalidating) != 0 {
		t.Fatalf("the copy was not answered after the acknowledgement: %+v", r.c.State)
	}
}

func TestACopyFromTheDeviceInvalidatesToo(t *testing.T) {
	r := newInvalidationRig(t, "C0.Control", "C1.Control", "C2.Control", "C3.Control")
	// 200 bytes at 250: stripes of memories 1, 2 and 3.
	sent := r.copy(protocol.MemCopyD2HReq{SrcAddress: 250, ByteSize: 200})
	var caches []messaging.RemotePort
	for _, msg := range sent {
		caches = append(caches, msg.Dst)
		if got := msg.Payload.(memcontrolprotocol.Req).Range; got.Start != 192 || got.End != 512 {
			t.Fatalf("invalidated range %+v", got)
		}
	}
	if len(caches) != 3 || caches[0] != "C1.Control" || caches[1] != "C2.Control" || caches[2] != "C3.Control" {
		t.Fatalf("invalidated caches %v", caches)
	}
	for i, msg := range sent {
		if r.answered() {
			t.Fatalf("the copy was answered after %d of 3 acknowledgements", i)
		}
		r.acknowledge(msg)
	}
	if !r.answered() {
		t.Fatal("the copy was not answered")
	}
}

func TestACopyThatWaitsForItsCachesSurvivesACheckpoint(t *testing.T) {
	caches := []messaging.RemotePort{"C0.Control", "C1.Control", "C2.Control", "C3.Control"}
	r := newInvalidationRig(t, caches...)
	sent := r.copy(protocol.MemCopyD2HReq{SrcAddress: 250, ByteSize: 200})
	r.acknowledge(sent[0])
	var checkpoint bytes.Buffer
	if err := r.c.SaveCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	restored := newInvalidationRig(t, caches...)
	if err := restored.c.LoadCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	restored.acknowledge(sent[1])
	if restored.answered() {
		t.Fatal("the restored copy was answered before the last cache dropped its lines")
	}
	restored.acknowledge(sent[2])
	modelingtest.Tick(restored.c)
	rsp, ok := restored.c.Ports.ToCP.RetrieveOutgoing()
	if data, isData := rsp.Payload.(protocol.MemCopyD2HRsp); !ok || !isData || len(data.Data) != 200 ||
		rsp.Dst != "CP.ToDMA" {
		t.Fatalf("the restored copy was answered with %+v", rsp)
	}
}

func TestALongCopyInvalidatesEveryCacheOnce(t *testing.T) {
	r := newInvalidationRig(t, "C0.Control", "C1.Control", "C2.Control", "C3.Control")
	if sent := r.copy(protocol.MemCopyH2DReq{SrcBuffer: make([]byte, 2048), DstAddress: 4096}); len(sent) != 4 {
		t.Fatalf("%d invalidations for a copy over every stripe", len(sent))
	}
}

func TestOneCacheAboveSeveralMemoriesIsAlwaysAsked(t *testing.T) {
	r := newInvalidationRig(t, "LLC.Control")
	if sent := r.copy(protocol.MemCopyH2DReq{SrcBuffer: make([]byte, 4), DstAddress: 4096}); len(sent) != 1 ||
		sent[0].Dst != "LLC.Control" {
		t.Fatalf("invalidations: %+v", sent)
	}
}

func TestWithoutCachesACopyIsAnsweredAtOnce(t *testing.T) {
	r := newInvalidationRig(t)
	if sent := r.copy(protocol.MemCopyH2DReq{SrcBuffer: make([]byte, 100), DstAddress: 130}); len(sent) != 0 {
		t.Fatalf("invalidations without caches: %+v", sent)
	}
	if !r.answered() {
		t.Fatal("the copy was not answered")
	}
}
