package lineadapter

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// paceRig is an adapter on a 1 GHz clock between two L2s and a lower memory
// that gives a read fragment a turn every interval picoseconds. The test
// plays the L2s and the lower memory, and names the cycle of every step.
type paceRig struct {
	t *testing.T
	s *sim.Simulation
	c *Comp
	d *xcd.Directory
}

func newPaceRig(t *testing.T, interval int) paceRig {
	t.Helper()
	spec := DefaultSpec()
	spec.Destination, spec.ReadIntervalPicoseconds = "MALL.Top", interval
	var d *xcd.Directory
	s, c := newAdapterWithSpec(t, false, spec, func(s *sim.Simulation) Resources {
		d = xcd.NewDirectory(s, "XCDs", 2, 128, 128).WithPresence(64, 0)
		d.AddSlice(0, "X0.Bottom", "X0.Control")
		d.AddSlice(1, "X1.Bottom", "X1.Control")
		return Resources{XCDDirectory: d, Stores: d}
	})
	return paceRig{t, s, c, d}
}

// fill delivers the fill of the 128-byte line at address from the L2 src.
func (a paceRig) fill(src messaging.RemotePort, address uint64) uint64 {
	id := a.c.NewID()
	a.c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: src,
		Payload: memprotocol.ReadReq{Address: address, AccessByteSize: 128}})
	return id
}

// expect steps the adapter in the given cycle and checks what it sent to the
// lower memory: "r" or "w" for each request, and their addresses.
func (a paceRig) expect(cycle uint64, kinds string, addresses ...uint64) []messaging.Msg {
	a.t.Helper()
	a.c.Middlewares.Forward.step(cycle)
	var got string
	var at []uint64
	var msgs []messaging.Msg
	for {
		msg, ok := a.c.Ports.Bottom.RetrieveOutgoing()
		if !ok {
			break
		}
		switch r := msg.Payload.(type) {
		case memprotocol.ReadReq:
			got += "r"
			at = append(at, r.Address)
		case memprotocol.WriteReq:
			got += "w"
			at = append(at, r.Address)
		}
		msgs = append(msgs, msg)
	}
	ok := got == kinds && len(at) == len(addresses)
	for i := 0; ok && i < len(addresses); i++ {
		ok = at[i] == addresses[i]
	}
	if !ok {
		a.t.Fatalf("cycle %d: sent %q %v, want %q %v", cycle, got, at, kinds, addresses)
	}
	return msgs
}

func TestReadsTakeTurns(t *testing.T) {
	a := newPaceRig(t, 2500)
	a.fill("X0.Bottom", 0)
	a.fill("X1.Bottom", 128)
	// Four fragments arrive in cycle 20: turns at 20, 22.5, 25 and 27.5 ns, and
	// each leaves in the first cycle that is not before its turn.
	a.expect(20, "r", 0)
	a.expect(22, "")
	a.expect(23, "r", 64)
	a.expect(24, "")
	a.expect(25, "r", 128)
	a.expect(27, "")
	a.expect(28, "r", 192)
	if len(a.c.State.PacedReads) != 0 {
		t.Fatalf("paced reads left behind: %+v", a.c.State.PacedReads)
	}
}

func TestSeveralTurnsFitInOneCycle(t *testing.T) {
	a := newPaceRig(t, 400)
	a.fill("X0.Bottom", 0)
	a.fill("X0.Bottom", 128)
	// Turns at 5, 5.4, 5.8 and 6.2 ns.
	a.expect(5, "r", 0)
	a.expect(6, "rr", 64, 128)
	a.expect(7, "r", 192)
}

func TestAnIdleInterfaceSavesNoTurns(t *testing.T) {
	a := newPaceRig(t, 2500)
	a.fill("X0.Bottom", 0)
	a.expect(0, "r", 0)
	a.expect(3, "r", 64)
	// Long after the last turn, two fragments still leave one interval apart.
	a.fill("X0.Bottom", 128)
	a.expect(1000, "r", 128)
	a.expect(1002, "")
	a.expect(1003, "r", 192)
}

func TestWritesPassPacedReads(t *testing.T) {
	a := newPaceRig(t, 2500)
	a.fill("X0.Bottom", 0)
	a.fill("X0.Bottom", 128)
	a.c.Ports.Top.Deliver(messaging.Msg{ID: a.c.NewID(), Src: "X1.Bottom",
		Payload: memprotocol.WriteReq{Address: 256, Data: make([]byte, 128)}})
	// The writeback leaves as fast as the port takes it, before the read whose
	// turn is in this cycle; the reads keep their turns.
	a.expect(0, "wwr", 256, 320, 0)
	a.expect(3, "r", 64)
	a.expect(5, "r", 128)
	a.expect(8, "r", 192)
}

func TestFetchForAStoreTakesNoTurn(t *testing.T) {
	a := newPaceRig(t, 2500)
	// XCD 0 stores to the line at 128: its L2 fetches the line.
	a.d.Stores(0).StoreIssued(130)
	a.fill("X0.Bottom", 0)
	a.fill("X0.Bottom", 128)
	a.fill("X0.Bottom", 256)
	// The fetch of the stored line leaves at once and uses none of the turns
	// at 0, 2.5, 5 and 7.5 ns.
	a.expect(0, "rrr", 128, 192, 0)
	a.expect(3, "r", 64)
	a.expect(5, "r", 256)
	a.expect(8, "r", 320)
}

func TestPacedFillIsAnsweredWhole(t *testing.T) {
	a := newPaceRig(t, 2500)
	id := a.fill("X0.Bottom", 0)
	lower := a.expect(0, "r", 0)
	lower = append(lower, a.expect(3, "r", 64)...)
	for i, msg := range lower {
		a.c.Ports.Bottom.Deliver(messaging.Msg{ID: a.c.NewID(), RspTo: msg.ID,
			Payload: memprotocol.DataReadyRsp{Data: bytes.Repeat([]byte{byte(i + 1)}, 64)}})
	}
	a.c.Middlewares.Forward.step(4)
	rsp, ok := a.c.Ports.Top.RetrieveOutgoing()
	got, isData := rsp.Payload.(memprotocol.DataReadyRsp)
	want := append(bytes.Repeat([]byte{1}, 64), bytes.Repeat([]byte{2}, 64)...)
	if !ok || !isData || rsp.RspTo != id || rsp.Dst != "X0.Bottom" || !bytes.Equal(got.Data, want) {
		t.Fatalf("answer: %#v", rsp)
	}
	if len(a.c.State.Parents) != 0 || len(a.c.State.Fragments) != 0 || len(a.c.State.PacedReads) != 0 {
		t.Fatalf("state left behind: %+v", a.c.State)
	}
}

func TestNegativeReadIntervalIsRejected(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a negative read interval was accepted")
		}
	}()
	spec := DefaultSpec()
	spec.Destination, spec.ReadIntervalPicoseconds = "MALL.Top", -1
	newAdapterWithSpec(t, false, spec, nil)
}
