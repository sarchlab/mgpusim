package lineadapter

import (
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

func withPublishedLines(t *testing.T) combining {
	t.Helper()
	spec := combiningSpec()
	spec.Width = 1
	return newCombining(t, spec, func(s *sim.Simulation) Resources {
		d := xcd.NewDirectory(s, "Directory", 1, 128, 128).WithPresence(64, 4)
		d.AddSlice(0, "L2.Bottom", "L2.Control")
		d.AddWriter(0, "L1.Through")
		d.TrackPublishedStores()
		for _, addr := range []uint64{0, 128} {
			epoch := d.BeginStore(memprotocol.WriteReq{Address: addr, Data: make([]byte, 128)}, true)
			d.Record("L1.Through", addr)
			d.Record("L1.Through", addr+64)
			d.ConfirmStore(addr, epoch)
		}
		return Resources{XCDDirectory: d}
	})
}

func TestOneLocalWritebackPerTickAlongsidePublication(t *testing.T) {
	a := withPublishedLines(t)
	for i, src := range []messaging.RemotePort{"L2.Bottom", "L2.Bottom", "L1.Through"} {
		a.c.Ports.Top.Deliver(messaging.Msg{ID: uint64(i + 1), Src: src,
			Payload: memprotocol.WriteReq{Address: uint64(i * 128), Data: make([]byte, 128)}})
	}
	modelingtest.Tick(a.c)
	if !slices.Equal(a.answered(), []uint64{1}) {
		t.Fatal("expected only the first writeback to retire")
	}
	a.mustSendNothing("second writeback needs the next turn")
	modelingtest.Tick(a.c)
	if !slices.Equal(a.answered(), []uint64{2}) {
		t.Fatal("expected the second writeback")
	}
	if _, w := a.lower(); w.Address != 256 {
		t.Fatal("publication should still use the lower link")
	}
}

func TestPublishedWritebackWithOlderWrites(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		a := withPublishedLines(t)
		other := memprotocol.WriteReq{Address: 64, Data: []byte{1}}
		a.request("RDMA", other)
		earlier, _ := a.lower()
		if waiting {
			a.request("RDMA", other)
			a.answer(earlier)
			a.lower()
		}
		a.request("L2.Bottom", memprotocol.WriteReq{Data: make([]byte, 128)})
		if _, w := a.lower(); w.Address != 0 || len(w.Data) != 64 {
			t.Fatal("writeback overtook an older write of its second sector")
		}
	}
}

func TestBlockedLocalWritebackUsesOrdinaryBuffering(t *testing.T) {
	a := withPublishedLines(t)
	for a.c.Ports.Top.CanSend() {
		a.c.Ports.Top.Send(messaging.Msg{ID: a.c.NewID(), Src: a.c.Ports.Top.AsRemote(), Dst: "L2.Bottom",
			Payload: memprotocol.WriteDoneRsp{}})
	}
	id := a.request("L2.Bottom", memprotocol.WriteReq{Data: make([]byte, 128)})
	lo, _ := a.lower()
	modelingtest.Tick(a.c)
	hi, _ := a.lower()
	a.answered()
	a.answer(hi)
	a.answer(lo)
	if !slices.Equal(a.answered(), []uint64{id}) {
		t.Fatal("missing buffered acknowledgement")
	}
	a.mustBeIdle()
}
