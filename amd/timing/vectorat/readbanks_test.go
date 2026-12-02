package vectorat

import (
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
)

func TestL1ReadBanksArbitrateOnlyReadyWordsAcrossBatches(t *testing.T) {
	spec := DefaultSpec()
	spec.ReadBanks = 8
	s, a := testAT(t, spec, 8)
	// Both lines use bank 0. The third line selects bank 1 and can
	// finish in the same cycle as the first bank-0 word.
	for i, word := range []uint64{0, 8, 1} {
		req := messaging.Msg{ID: a.NewID(), Src: "ROB.Bottom", Dst: a.Ports.Top.AsRemote(),
			Payload: memprotocol.ReadReq{Address: uint64(i) * 128, AccessByteSize: 128}}
		env := vectorbatch.WithReadWords(vectorbatch.Request(a.NewID(), []messaging.Msg{req}), [][]uint64{{word}})
		a.Ports.Top.Deliver(env)
		modelingtest.Tick(a)
		q := outgoing(t, a.Ports.Translation)
		translatedReply(a, q, 0)
		modelingtest.Tick(a)
	}
	if len(a.State.ReadBankFreeAt) != 0 {
		t.Fatal("reserved a data bank before any L1 data arrived")
	}
	// Queue all three data responses on the same cycle. A checkpoint at
	// this boundary must retain the exact word offsets.
	var ids []uint64
	for _, g := range a.State.Groups {
		ids = append(ids, g.ID)
	}
	for range 3 {
		msg := outgoing(t, a.Ports.Bottom)
		memoryReply(a, msg, byte(msg.Payload.(memprotocol.ReadReq).Address/128))
	}
	path := filepath.Join(t.TempDir(), "return.zip")
	if err := s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	rs, c := testAT(t, spec, 8)
	if err := rs.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	modelingtest.Tick(c)
	first := outgoing(t, c.Ports.Top)
	if first.RspTo != ids[0] {
		t.Fatalf("first bank-0 read replied to %d, want %d", first.RspTo, ids[0])
	}
	modelingtest.Tick(c) // manual ticks leave engine time fixed
	other := outgoing(t, c.Ports.Top)
	if other.RspTo != ids[2] || vectorbatch.Replies(other)[0].Payload.(memprotocol.DataReadyRsp).Data[0] != 2 {
		t.Fatal("ready bank-1 data did not bypass the conflicting bank-0 read")
	}
	if len(c.State.Groups) != 1 || c.State.Groups[0].DataReadyAt != c.CurrentTime()+spec.Freq.Period() {
		t.Fatalf("bank-0 conflict did not reserve exactly one more cycle: %+v", c.State.Groups)
	}
}

func TestBatchReadReplayTiming(t *testing.T) {
	spec := DefaultSpec()
	spec.ReadBanks, spec.ReadReplayCycles = 8, 5
	_, c := testAT(t, spec, 8)
	// Different tags in the same bank, selecting matching dword positions.
	var reqs []messaging.Msg
	for _, addr := range []uint64{0, 512, 1024} {
		reqs = append(reqs, messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom", Dst: c.Ports.Top.AsRemote(),
			Payload: memprotocol.ReadReq{Address: addr, AccessByteSize: 128}})
	}
	env := vectorbatch.WithReadWords(vectorbatch.Request(c.NewID(), reqs), [][]uint64{{1}, {1}, {1}})
	c.Ports.Top.Deliver(env)
	for range reqs {
		modelingtest.Tick(c)
		translatedReply(c, outgoing(t, c.Ports.Translation), 0)
	}
	modelingtest.Tick(c)
	for range reqs {
		memoryReply(c, outgoing(t, c.Ports.Bottom), 1)
	}
	modelingtest.Tick(c)
	period := spec.Freq.Period()
	g := c.State.Groups[0]
	if g.DataReadyAt != c.CurrentTime()+12*period || c.State.ReadBankFreeAt[1] != c.CurrentTime()+3*period {
		t.Fatalf("3 bank accesses plus 2 assembly replays: ready=%d, bank free=%d", g.DataReadyAt, c.State.ReadBankFreeAt[1])
	}
	g.Slots[1].Words = []uint64{2}
	g.Slots[2].PhysicalAddress = 128
	if n := batchReadReplays(spec, &g); n != 0 {
		t.Fatalf("distinct positions or tag banks caused %d replays", n)
	}
}
