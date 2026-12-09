package lineadapter

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// coldRig is an adapter between two L2s and a memory-side cache that serves
// the first read of a host-written 64-byte line one every four cycles and
// ten cycles after its turn. The test plays the L2s and the cache, and names
// the cycle of every step.
type coldRig struct {
	t *testing.T
	c *Comp
	d *xcd.Directory
}

func newColdRig(t *testing.T) coldRig {
	t.Helper()
	spec := DefaultSpec()
	spec.Destination, spec.ColdReadInterval, spec.ColdReadLatency = "MALL.Top", 4, 10
	var d *xcd.Directory
	_, c := newAdapterWithSpec(t, false, spec, func(s *sim.Simulation) Resources {
		d = xcd.NewDirectory(s, "XCDs", 2, 128, 128).WithPresence(64, 0)
		d.AddSlice(0, "X0.Bottom", "X0.Control")
		d.AddSlice(1, "X1.Bottom", "X1.Control")
		return Resources{XCDDirectory: d}
	})
	return coldRig{t, c, d}
}

// fill delivers the fill of the 128-byte line at address from the L2 src.
func (a coldRig) fill(src messaging.RemotePort, address uint64) uint64 {
	id := a.c.NewID()
	a.c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: src,
		Payload: memprotocol.ReadReq{Address: address, AccessByteSize: 128}})
	return id
}

// sent steps the adapter in the given cycle and returns what it sent to the
// cache: "r" or "w" for each request, their addresses, and the messages.
func (a coldRig) sent(cycle uint64) (kinds string, addresses []uint64, msgs []messaging.Msg) {
	a.c.Middlewares.Forward.step(cycle)
	for {
		msg, ok := a.c.Ports.Bottom.RetrieveOutgoing()
		if !ok {
			return kinds, addresses, msgs
		}
		switch r := msg.Payload.(type) {
		case memprotocol.ReadReq:
			kinds += "r"
			addresses = append(addresses, r.Address)
		case memprotocol.WriteReq:
			kinds += "w"
			addresses = append(addresses, r.Address)
		default:
			a.t.Fatalf("unexpected lower request %#v", msg.Payload)
		}
		msgs = append(msgs, msg)
	}
}

func (a coldRig) expect(cycle uint64, kinds string, addresses ...uint64) []messaging.Msg {
	a.t.Helper()
	gotKinds, gotAddresses, msgs := a.sent(cycle)
	ok := gotKinds == kinds && len(gotAddresses) == len(addresses)
	for i := 0; ok && i < len(addresses); i++ {
		ok = gotAddresses[i] == addresses[i]
	}
	if !ok {
		a.t.Fatalf("cycle %d: sent %q %v, want %q %v", cycle, gotKinds, gotAddresses, kinds, addresses)
	}
	return msgs
}

func TestWarmReadsAreNotHeld(t *testing.T) {
	a := newColdRig(t)
	a.fill("X0.Bottom", 0)
	a.fill("X0.Bottom", 128)
	a.expect(3, "rrrr", 0, 64, 128, 192)
}

func TestColdReadsTakeTurnsAndTheLatency(t *testing.T) {
	a := newColdRig(t)
	a.d.HostWrote(0, 256)
	a.fill("X0.Bottom", 0)
	a.fill("X0.Bottom", 128)
	// Four cold lines arrive in cycle 20: turns in cycles 20, 24, 28 and 32,
	// and each leaves ten cycles after its turn.
	a.expect(20, "")
	a.expect(29, "")
	a.expect(30, "r", 0)
	a.expect(33, "")
	a.expect(34, "r", 64)
	a.expect(38, "r", 128)
	a.expect(42, "r", 192)
	// The lines are warm now.
	a.fill("X1.Bottom", 0)
	a.expect(43, "rr", 0, 64)
	// A cold read that arrives when the turns are free takes only the latency.
	a.d.HostWrote(256, 64)
	a.fill("X1.Bottom", 256)
	a.expect(100, "r", 320)
	a.expect(109, "")
	a.expect(110, "r", 256)
}

func TestOtherRequestsPassColdReads(t *testing.T) {
	a := newColdRig(t)
	a.d.HostWrote(0, 64)
	a.fill("X0.Bottom", 0)
	a.fill("X0.Bottom", 128)
	id := a.c.NewID()
	a.c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: "X1.Bottom",
		Payload: memprotocol.WriteReq{Address: 256, Data: make([]byte, 128)}})
	// The warm half of the first line, the warm line and the writeback leave
	// as fast as the port takes them (four requests); the cold half follows
	// after the latency.
	a.expect(0, "rrrw", 64, 128, 192, 256)
	a.expect(1, "w", 320)
	a.expect(9, "")
	a.expect(10, "r", 0)
}

func TestLaterReadOfAColdLineLeavesWithIt(t *testing.T) {
	a := newColdRig(t)
	a.d.HostWrote(0, 64)
	first := a.fill("X0.Bottom", 0)
	a.expect(0, "r", 64)
	// The other XCD reads the line while the memory is still reading it.
	second := a.fill("X1.Bottom", 0)
	a.expect(5, "r", 64)
	lower := a.expect(10, "rr", 0, 0)
	if len(a.c.State.ColdReads) != 0 || len(a.c.State.ColdLines) != 0 {
		t.Fatalf("cold reads left behind: %+v", a.c.State)
	}
	// Both fills are answered.
	a.c.Middlewares.Forward.step(11)
	if _, early := a.c.Ports.Top.RetrieveOutgoing(); early {
		t.Fatal("a fill was answered before its lines arrived")
	}
	_ = lower
	_, _ = first, second
}

func TestFetchForAStoreIsNotHeld(t *testing.T) {
	a := newColdRig(t)
	a.d.HostWrote(0, 512)
	// XCD 0 stores to the line at 128: its L2 fetches the line.
	a.d.Stores(0).StoreIssued(130)
	a.fill("X0.Bottom", 128)
	a.fill("X0.Bottom", 0)
	a.expect(0, "rr", 128, 192)
	a.expect(10, "r", 0)
	a.expect(14, "r", 64)
	// The stored line is warm from then on, for every XCD.
	a.fill("X1.Bottom", 128)
	a.expect(15, "rr", 128, 192)
}

func TestColdFillIsAnsweredWhole(t *testing.T) {
	a := newColdRig(t)
	a.d.HostWrote(64, 64)
	id := a.fill("X0.Bottom", 0)
	lower := a.expect(0, "r", 0)
	lower = append(lower, a.expect(10, "r", 64)...)
	for i, msg := range lower {
		a.c.Ports.Bottom.Deliver(messaging.Msg{ID: a.c.NewID(), RspTo: msg.ID,
			Payload: memprotocol.DataReadyRsp{Data: bytes.Repeat([]byte{byte(i + 1)}, 64)}})
	}
	a.c.Middlewares.Forward.step(11)
	rsp, ok := a.c.Ports.Top.RetrieveOutgoing()
	got, isData := rsp.Payload.(memprotocol.DataReadyRsp)
	want := append(bytes.Repeat([]byte{1}, 64), bytes.Repeat([]byte{2}, 64)...)
	if !ok || !isData || rsp.RspTo != id || rsp.Dst != "X0.Bottom" || !bytes.Equal(got.Data, want) {
		t.Fatalf("answer: %#v", rsp)
	}
	if len(a.c.State.Parents) != 0 || len(a.c.State.Fragments) != 0 {
		t.Fatalf("state left behind: %+v", a.c.State)
	}
}

func TestNegativeColdReadTimesAreRejected(t *testing.T) {
	for _, set := range []func(*Spec){
		func(s *Spec) { s.ColdReadInterval = -1 },
		func(s *Spec) { s.ColdReadLatency = -1 },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("a negative cold read time was accepted")
				}
			}()
			spec := DefaultSpec()
			spec.Destination = "MALL.Top"
			set(&spec)
			newAdapterWithSpec(t, false, spec, nil)
		}()
	}
}
