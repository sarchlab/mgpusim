package cu

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem/batchmemprotocol"
)

func TestTextureReadRuns(t *testing.T) {
	for _, desc := range []bool{false, true} {
		f := newTextureFixture(t, 7)
		spec := &f.u.cu.comp.Spec.Texture
		spec.DescendingGroups = desc
		spec.ReadNoticeAfterLastWrite = 4
		w := f.wave(20, 0xffff, 0, 4)
		for lane := 8; lane < 16; lane++ {
			w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(256+(lane-8)*4))
		}
		plan := f.u.plan(w)
		if len(plan) != 1 || !plan[0].FirstRead || plan[0].ReadDepth == 0 {
			t.Fatalf("unexpected read completion boundaries: %+v", plan)
		}
		f.u.AcceptWave(w)
		for cycle := 0; cycle <= 25; cycle++ {
			f.at(cycle)
			f.u.Run()
			if cycle < 25 && len(f.p.sent) > 0 {
				t.Fatal("line sent before TA latency elapsed")
			}
		}
		if len(f.p.sent) != 1 || f.u.state().InFlight != 2 ||
			len(f.p.sent[0].Payload.(batchmemprotocol.BatchReadReq).Members) != 2 {
			t.Fatal("expected a single two-line batch with two credits")
		}
		f.p.Deliver(f.reply(f.p.sent[0]))
		for cycle := 26; cycle <= 54; cycle++ {
			f.at(cycle)
			f.u.Run()
			if cycle < 54 && f.u.IsIdle() {
				t.Fatal("bypassed VGPR writeback budget")
			}
		}
		for lane := 0; lane < 16; lane++ {
			want := uint64(0x03020100 + 0x04040404*(lane%8))
			if got := w.emulation().ReadOperand(w.Inst().Dst, lane); got != want {
				t.Fatalf("lane %d got %x want %x", lane, got, want)
			}
		}
		if !f.u.IsIdle() || w.execution().OutstandingVectorMemAccess != 0 {
			t.Fatal("read failed to retire")
		}
	}
}

func TestTextureReadRunsKeepSeparateTransactions(t *testing.T) {
	for _, mode := range []string{"store", "sc1", "nt", "strided"} {
		f := newTextureFixture(t, 7)
		op := byte(20)
		if mode == "store" {
			op = 28
		}
		w := f.wave(op, 0xffff, 0, 4)
		w.Inst().SC1 = mode == "sc1"
		w.Inst().NonTemporal = mode == "nt"
		for lane := 8; lane < 16; lane++ {
			stride := 4
			if mode == "strided" {
				stride = 8
			}
			w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(256+(lane-8)*stride))
		}
		plan := f.u.plan(w)
		members := 0
		for _, b := range plan {
			members += len(b.Members)
		}
		want := 8
		if mode == "strided" {
			want = 5
		}
		if len(plan) != 4 || members != want {
			t.Fatalf("%s: got %d groups and %d members, want 4 and %d", mode, len(plan), members, want)
		}
	}
}
