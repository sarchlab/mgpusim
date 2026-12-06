package cu

import "testing"

func TestTemporalStoreDataUsesWordPositionsPerTagRound(t *testing.T) {
	// A wave touching the same word in different lines consumes more data
	// rounds even when the lines fan out across different tag banks.
	for _, tc := range []struct{ stride, batches, rounds int }{
		{0, 4, 4}, {4, 4, 4}, {8, 16, 16}, {12, 16, 16}, {16, 16, 32},
		{20, 16, 16}, {24, 16, 16}, {28, 16, 16}, {32, 16, 64}, {40, 16, 28},
		{64, 16, 64}, {128, 16, 64}, {160, 16, 64},
	} {
		f := newTextureFixture(t, 7)
		batches := f.u.plan(f.wave(28, ^uint64(0), 0, tc.stride))
		rounds := 0
		for _, b := range batches {
			rounds += storeDataRounds(b.Members, 4, 7)
		}
		if len(batches) != tc.batches || rounds != tc.rounds {
			t.Fatalf("stride %d: got %d batches, %d data rounds", tc.stride, len(batches), rounds)
		}
	}
}

func TestUnrelatedAccessesSkipStorePayloadService(t *testing.T) {
	for _, tc := range []struct{ read, nt, enable bool }{
		{read: true, enable: true}, {nt: true, enable: true}, {},
	} {
		f := newTextureFixture(t, 7)
		spec := &f.u.cu.comp.Spec.Texture
		spec.AddressTagBanks = 4 // address geometry alone must not activate payload timing
		if tc.enable {
			spec.StoreIssueQuarters, spec.StoreDataContexts = 7, 2
		}
		op := byte(28)
		if tc.read {
			op = 20
		}
		w := f.wave(op, ^uint64(0), 0, 32)
		w.Inst().NonTemporal = tc.nt
		for _, b := range f.u.plan(w) {
			f.u.reserveStoreData(&b)
			if b.StoreDataReadyAt != 0 || len(f.u.state().StoreDataFreeQuarter) != 0 {
				t.Fatalf("unrelated batch reserved temporal store bandwidth: %+v", tc)
			}
		}
	}
}
