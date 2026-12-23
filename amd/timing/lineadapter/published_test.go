package lineadapter

import (
	"path/filepath"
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
			local, shared := s.NewID(), s.NewID()
			epoch := d.BeginStore(memprotocol.WriteReq{Address: addr, Data: make([]byte, 128)}, "L1.Through", local, shared)
			d.RecordReply("L1.Through", addr, shared)
			d.RecordReply("L1.Through", addr+64, shared)
			d.ConfirmStore(addr, epoch, local)
		}
		return Resources{XCDDirectory: d}
	})
}

func (a combining) queueWrite(src messaging.RemotePort, address uint64, size int) uint64 {
	id := a.c.NewID()
	a.c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: src,
		Payload: memprotocol.WriteReq{Address: address, Data: make([]byte, size)}})
	return id
}

// A pair of private writebacks can use the last beat of one publication
// and the first beat of the next, without leaving the lower link idle.
func TestPublishedWritebacksBetweenTwoPublications(t *testing.T) {
	a := withPublishedLines(t)
	first := a.queueWrite("L1.Through", 256, 128)
	x := a.queueWrite("L2.Bottom", 0, 128)
	y := a.queueWrite("L2.Bottom", 128, 128)
	last := a.queueWrite("L1.Through", 384, 128)
	var beats []messaging.Msg
	for i, replies := range [][]uint64{nil, {x}, {y}, nil} {
		modelingtest.Tick(a.c)
		msg, w := a.lower()
		if w.Address != uint64(256+64*i) || len(w.Data) != 64 {
			t.Fatalf("unexpected beat %d at %d with %d bytes", i, w.Address, len(w.Data))
		}
		beats = append(beats, msg)
		a.mustSendNothing("only one lower beat per tick")
		if got := a.answered(); !slices.Equal(got, replies) {
			t.Fatalf("beat %d answered %v, want %v", i, got, replies)
		}
	}
	for _, beat := range beats {
		a.answer(beat)
	}
	if got := a.answered(); !slices.Equal(got, []uint64{first, last}) {
		t.Fatalf("unexpected publication replies %v", got)
	}
	a.mustBeIdle()
}

func TestPublicationCannotReuseLocalReplySlot(t *testing.T) {
	a := withPublishedLines(t)
	first := a.queueWrite("L2.Bottom", 0, 128)
	a.queueWrite("L1.Through", 256, 64)
	last := a.queueWrite("L2.Bottom", 128, 128)
	modelingtest.Tick(a.c)
	a.lower()
	if got := a.answered(); !slices.Equal(got, []uint64{first}) {
		t.Fatalf("first tick answered %v", got)
	}
	modelingtest.Tick(a.c)
	if got := a.answered(); !slices.Equal(got, []uint64{last}) {
		t.Fatalf("second tick answered %v", got)
	}
	a.mustSendNothing("both writebacks should retire locally")
}

func TestNewHeadCannotPassJustIssuedSector(t *testing.T) {
	a := withPublishedLines(t)
	a.queueWrite("RDMA", 64, 64)
	a.queueWrite("L2.Bottom", 0, 128)
	modelingtest.Tick(a.c)
	if _, w := a.lower(); w.Address != 64 || len(a.answered()) != 0 {
		t.Fatal("writeback passed the older write to its second sector")
	}
	modelingtest.Tick(a.c)
	if _, w := a.lower(); w.Address != 0 {
		t.Fatal("writeback should use ordinary forwarding")
	}
}

func TestCheckpointKeepsLocalReplyAfterLastFragment(t *testing.T) {
	a := withPublishedLines(t)
	a.queueWrite("L1.Through", 256, 128)
	id := a.queueWrite("L2.Bottom", 0, 128)
	modelingtest.Tick(a.c)
	a.lower()
	path := filepath.Join(t.TempDir(), "publication.zip")
	if err := a.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	b := withPublishedLines(t)
	if err := b.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	modelingtest.Tick(b.c)
	if _, w := b.lower(); w.Address != 320 || !slices.Equal(b.answered(), []uint64{id}) {
		t.Fatal("restored last fragment did not share its tick with the local reply")
	}
	b.mustSendNothing("restored writeback should retire locally")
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

// The old private eviction becomes visible before either lower sector
// replies. A racing confirmation cannot make that eviction eligible again.
func TestRealEvictionBlocksPublicationAtAdmission(t *testing.T) {
	a := withPublishedLines(t)
	d := a.c.Resources.XCDDirectory
	w := memprotocol.WriteReq{Data: make([]byte, 128)}
	local, shared := a.c.NewID(), a.c.NewID()
	epoch := d.BeginStore(w, "L1.Through", local, shared)
	if epoch == 0 {
		t.Fatal("failed to start a second version")
	}
	d.RecordReply("L1.Through", 0, shared)
	d.RecordReply("L1.Through", 64, shared)
	eviction := a.request("L2.Bottom", w)
	lo, _ := a.lower()
	d.ConfirmStore(0, epoch, local)
	if d.RetirePublished("L2.Bottom", w) || len(a.answered()) != 0 {
		t.Fatal("admitted eviction still eligible")
	}
	modelingtest.Tick(a.c)
	hi, _ := a.lower()
	a.answer(hi)
	a.answer(lo)
	if !slices.Equal(a.answered(), []uint64{eviction}) {
		t.Fatal("lost lower acknowledgement")
	}
	a.mustBeIdle()
}
