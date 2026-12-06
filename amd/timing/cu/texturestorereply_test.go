package cu

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem/batchmemprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
)

func (f *textureFixture) acknowledgeStores() {
	for _, req := range f.p.sent {
		var replies []messaging.Msg
		for _, member := range req.Payload.(vectorbatch.SectorWriteReq).Members {
			replies = append(replies, messaging.Msg{ID: f.u.cu.comp.NewID(), RspTo: member.ID,
				Src: req.Dst, Dst: req.Src, Payload: memprotocol.WriteDoneRsp{}})
		}
		f.p.Deliver(batchmemprotocol.NewWriteDoneRsp(f.u.cu.comp.NewID(), req.ID, replies))
	}
}

// A temporal store with a single reply completes through one TD token. The
// earlier batch acknowledgements only return their slots, TD waits for the
// store from its last handoff, and a zero-count wait sees it after the notice.
func TestStoreReplyUsesOneTDCompletion(t *testing.T) {
	spec := DefaultSpec()
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 16,
		StoreReply: true, StoreNoticeLatency: 3}
	f := configuredTextureFixture(t, spec, false)
	w := f.wave(26, ^uint64(0), 0, 0)
	f.u.AcceptWave(w)
	s := f.u.state()
	cycle := 0
	for ; len(f.p.sent) < 4; cycle++ {
		if s.TDCacheWaiting || s.StoreReplies != 0 {
			t.Fatalf("TD waited for the store after only %d of 4 batches", len(f.p.sent))
		}
		f.at(cycle)
		f.u.Run()
	}
	f.at(cycle)
	f.u.Run()
	if s.StoreReplies != 1 || !s.TDCacheWaiting || s.InFlight != 4 {
		t.Fatalf("after the last handoff: replies %d, waiting %v, in flight %d",
			s.StoreReplies, s.TDCacheWaiting, s.InFlight)
	}
	f.acknowledgeStores()
	for left := 3; left >= 1; left-- {
		cycle++
		f.at(cycle)
		f.u.Run()
		if s.TD.Size() != 0 || !s.TDCacheWaiting || s.InFlight != left {
			t.Fatalf("an early acknowledgement entered TD (size %d, in flight %d, want %d)",
				s.TD.Size(), s.InFlight, left)
		}
	}
	cycle++
	f.at(cycle)
	f.u.Run()
	if s.TD.Size() != 1 || s.TDCacheWaiting || s.StoreReplies != 0 || w.execution().OutstandingVectorMemAccess != 1 {
		t.Fatal("the last acknowledgement must be the store's only TD reply")
	}
	cycle++
	f.at(cycle)
	f.u.Run()
	// The fixture clocks only the pipelines; the notice counts from the CU's time.
	notice := f.u.cu.CurrentTime() + 3*f.u.cu.comp.Spec.Freq.Period()
	if w.execution().OutstandingVectorMemAccess != 0 || w.state().VectorReadVisibleAt != notice || !f.u.IsIdle() {
		t.Fatalf("store completed with count %d, visible at %d, want %d",
			w.execution().OutstandingVectorMemAccess, w.state().VectorReadVisibleAt, notice)
	}
}

// Without StoreReply every store batch still takes its own TD slot.
func TestStoreBatchesEnterTDWithoutStoreReply(t *testing.T) {
	spec := DefaultSpec()
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 16}
	f := configuredTextureFixture(t, spec, false)
	f.u.AcceptWave(f.wave(26, ^uint64(0), 0, 0))
	cycle := 0
	for ; len(f.p.sent) < 4; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	f.acknowledgeStores()
	cycle++
	f.at(cycle)
	f.u.Run()
	if s := f.u.state(); s.TD.Size() != 1 || s.StoreReplies != 0 || len(s.Outstanding) != 3 {
		t.Fatalf("first acknowledgement did not enter TD: size %d, outstanding %d", s.TD.Size(), len(s.Outstanding))
	}
}
