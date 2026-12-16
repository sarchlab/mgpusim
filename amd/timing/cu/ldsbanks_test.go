package cu

import (
	"bytes"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

func TestLDSBankPhases(t *testing.T) {
	const full = ^uint64(0)
	b32 := insts.CDNA3LDSAccess{Bytes: 4, Count: 1}
	for _, tc := range []struct {
		stride  uint32
		replays int
	}{{4, 0}, {8, 2}, {16, 6}, {32, 14}, {64, 30}, {128, 62}} {
		var bases [64]uint32
		for i := range bases {
			bases[i] = uint32(i) * tc.stride
		}
		rounds, replays := bankRounds(b32, full, &bases, 32)
		if replays != tc.replays || rounds != tc.replays+2 {
			t.Fatalf("stride %d: got %d rounds, %d replays", tc.stride, rounds, replays)
		}
	}
	// Lanes 0 and 20 share one b128 read phase and use two write phases.
	bases := [64]uint32{20: 128, 32: 128}
	for _, tc := range []struct {
		name            string
		access          insts.CDNA3LDSAccess
		exec            uint64
		rounds, replays int
	}{
		{"broadcast", b32, 7, 1, 0},
		{"distinct phases", b32, 1 | 1<<32, 2, 0},
		{"inactive", b32, 0, 0, 0},
		{"b128 load", insts.CDNA3LDSAccess{Bytes: 16, Count: 1}, 1 | 1<<20, 2, 1},
		{"b128 store", insts.CDNA3LDSAccess{Bytes: 16, Count: 1, Write: true}, 1 | 1<<20, 2, 0},
		{"b32 store", insts.CDNA3LDSAccess{Bytes: 4, Count: 1, Write: true}, 7, 3, 2},
		{"paired b64", insts.CDNA3LDSAccess{Bytes: 8, Count: 2, Offsets: [2]uint32{8, 16}}, 1 | 1<<20, 4, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rounds, replays := bankRounds(tc.access, tc.exec, &bases, 32); rounds != tc.rounds || replays != tc.replays {
				t.Fatalf("got (%d,%d), want (%d,%d)", rounds, replays, tc.rounds, tc.replays)
			}
		})
	}
}

func TestLDSWritebackAfterCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raw   []byte
		base  uint64
		vmcnt int
	}{
		// ds_read_b64 v[4:5], v0 offset:8
		{"DS", []byte{8, 0, 0xec, 0xd8, 0, 0, 0, 4}, 0, 0},
		// flat_load_dwordx2 v[4:5], v[0:1] offset:8
		{"shared FLAT", []byte{8, 0, 0x54, 0xdc, 0, 0, 0, 4}, insts.CDNA3SharedApertureBase, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.IsCDNA3 = true
			spec.IssueTiming.ReadResumeCycles = 12
			f := newVMUFixture(t, spec)
			w := checkpointGroup(f.c).waves()[0]
			i := lifecycleInstruction(t, f.c, tc.raw)
			w.setTestInst(i)
			w.execution().State = wavefront.WfRunning
			f.c.beginInstruction(w, i.ID)
			w.SetEXEC(1<<2 | 1<<51)
			w.group().state().LDS = make([]byte, 32)
			copy(w.group().state().LDS[8:], []byte{7, 6, 5, 4, 3, 2, 1, 9})
			w.WriteOperand(i.Addr, 2, tc.base)
			w.WriteOperand(i.Addr, 51, tc.base)
			f.c.LDSUnit.AcceptWave(w)
			if !f.c.LDSUnit.Run() || w.execution().OutstandingScalarMemAccess != 1 ||
				w.execution().OutstandingVectorMemAccess != tc.vmcnt || w.execution().State != wavefront.WfReady {
				t.Fatal("LDS issue did not free the wave with the expected wait counters")
			}
			if w.ReadOperand(i.Dst, 2) != 0 {
				t.Fatal("load result visible at issue")
			}
			// A later instruction can change EXEC, VGPR sources and wave PC.
			// Neither that mask nor later LDS writes may change the saved result.
			w.SetEXEC(1)
			w.SetInstID(0)
			clear(w.group().state().LDS)
			var component, engine bytes.Buffer
			if err := f.c.comp.SaveCheckpoint(&component); err != nil {
				t.Fatal(err)
			}
			if err := f.engine.SaveCheckpoint(&engine); err != nil {
				t.Fatal(err)
			}
			r := newVMUFixture(t, spec)
			if err := r.c.comp.LoadCheckpoint(&component); err != nil {
				t.Fatal(err)
			}
			if err := r.engine.LoadCheckpoint(&engine); err != nil {
				t.Fatal(err)
			}
			assertLifecycleHolders(t, r.c)
			r.run()
			restored := r.c.wave(w.handle)
			checkLDSResult(t, restored, i)
			if got, want := restored.state().Issue.DSReady != 0, tc.base == 0; got != want {
				t.Fatalf("dedicated DS read notice present=%v, want %v", got, want)
			}
		})
	}
}

func checkLDSResult(t *testing.T, w *Wavefront, i *testInstruction) {
	t.Helper()
	const data = 0x0901020304050607
	if w.ReadOperand(i.Dst, 2) != data || w.ReadOperand(i.Dst, 51) != data || w.ReadOperand(i.Dst, 0) != 0 {
		t.Fatal("writeback lost the original mask, offset or data")
	}
	if w.execution().OutstandingScalarMemAccess != 0 || w.execution().OutstandingVectorMemAccess != 0 ||
		w.execution().InFlightInsts != 0 || !w.cu.LDSUnit.IsIdle() {
		t.Fatal("LDS and wait counters did not drain")
	}
	assertLifecycleHolders(t, w.cu)
}

func TestLDSPortTransferCycles(t *testing.T) {
	for _, tc := range []struct {
		bytes    int
		write    bool
		ds, flat int
	}{
		{4, false, 4, 8}, {4, true, 8, 12},
		{16, false, 16, 16}, {16, true, 20, 24},
	} {
		access := insts.CDNA3LDSAccess{Count: 1, Bytes: tc.bytes, Write: tc.write}
		ds, flat := ldsPortCycles(insts.DS, access), ldsPortCycles(insts.FLAT, access)
		if ds != tc.ds || flat != tc.flat {
			t.Fatalf("bytes=%d write=%v: DS/FLAT took %d/%d cycles, want %d/%d",
				tc.bytes, tc.write, ds, flat, tc.ds, tc.flat)
		}
	}
}

func TestLDSOrdersSameWaveReturnsAcrossWidths(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	f := newVMUFixture(t, spec)
	w := checkpointGroup(f.c).waves()[0]
	w.group().state().LDS = make([]byte, 64*128)
	// ds_write_b128 v0, v[4:7]. Each phase sends eight distinct words
	// per bank, requiring 64 bank cycles and 56 replays across the wave.
	store := lifecycleInstruction(t, f.c, []byte{0, 0, 0xbe, 0xd9, 0, 4, 0, 0})
	w.setTestInst(store)
	f.c.beginInstruction(w, store.ID)
	w.SetEXEC(^uint64(0))
	for i := range 64 {
		w.WriteOperand(store.Addr, i, uint64(i)*128)
	}
	value := [16]byte{7}
	w.WriteOperandBytes(store.Data, 0, value[:])
	f.c.LDSUnit.AcceptWave(w)
	f.c.LDSUnit.Run()
	// ds_read_b32 v8, v0. Only lane zero is active. After the bank frees
	// at cycle 64 this needs just four transfer cycles and zero replays.
	load := lifecycleInstruction(t, f.c, []byte{0, 0, 0x6c, 0xd8, 0, 0, 0, 8})
	w.setTestInst(load)
	w.SetEXEC(1)
	f.c.beginInstruction(w, load.ID)
	f.c.LDSUnit.AcceptWave(w)
	f.c.LDSUnit.Run()
	f.runUntilCycle(63)
	s := &f.c.comp.State.BankedLDS
	if len(s.Waiting) != 1 || len(s.Returns) != 1 {
		t.Fatal("younger load bypassed the bank reservation")
	}
	f.runUntilCycle(64)
	due := uint64(spec.LDSReturnCycles + 20 + 56)
	if len(s.Waiting) != 0 || len(s.Returns) != 2 || spec.Freq.Cycle(s.Returns[0].Ready) != due ||
		s.Returns[1].Ready != s.Returns[0].Ready {
		t.Fatalf("expected both results at cycle %d; pending=%v", due, s.Returns)
	}
	f.runUntilCycle(due - 1)
	if w.ReadOperand(load.Dst, 0) != 0 || w.execution().OutstandingScalarMemAccess != 2 {
		t.Fatal("younger load became visible before the older store completed")
	}
	f.runUntilCycle(due)
	if w.ReadOperand(load.Dst, 0) != 7 || w.execution().OutstandingScalarMemAccess != 0 {
		t.Fatal("ordered return lost the store's value or left waitcnt outstanding")
	}
}

func TestLDSCompareAndStoreReturnsAfterContention(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	f := newVMUFixture(t, spec)
	w := checkpointGroup(f.c).waves()[0]
	lds := []byte{7, 0, 0, 0}
	w.group().state().LDS = lds
	cas := lifecycleInstruction(t, f.c, []byte{0, 0, 0x60, 0xd8, 0, 2, 3, 1})
	w.setTestInst(cas)
	f.c.beginInstruction(w, cas.ID)
	w.SetEXEC(3)
	for lane := range 2 {
		w.WriteOperand(cas.Addr, lane, 0)
		w.WriteOperand(cas.Data, lane, 7)
		w.WriteOperand(cas.Data1, lane, 9)
	}
	f.c.LDSUnit.AcceptWave(w)
	f.c.LDSUnit.Run()
	// Address and two data operands take 12 port cycles. Two updates to
	// one bank are serialized, even though they target the same word.
	due := uint64(spec.LDSReturnCycles + 12 + 1)
	f.runUntilCycle(due - 1)
	if lds[0] != 9 || w.ReadOperand(cas.Dst, 0) != 0 || w.execution().OutstandingScalarMemAccess != 1 {
		t.Fatal("early return")
	}
	f.runUntilCycle(due)
	if w.ReadOperand(cas.Dst, 0) != 7 || w.ReadOperand(cas.Dst, 1) != 9 || w.execution().OutstandingScalarMemAccess != 0 {
		t.Fatal("lost old values or wait count")
	}
}

func TestCDNA4BankPhases(t *testing.T) {
	var bases [64]uint32
	for i := range bases {
		bases[i] = 4 * uint32(i)
	}
	access := insts.CDNA3LDSAccess{Bytes: 4, Count: 1}
	if phases, replays := bankRounds(access, ^uint64(0), &bases, 64); phases != 1 || replays != 0 {
		t.Fatalf("read %d/%d", phases, replays)
	}
	access.Write = true
	if phases, replays := bankRounds(access, ^uint64(0), &bases, 64); phases != 2 || replays != 0 {
		t.Fatalf("write %d/%d", phases, replays)
	}
}
