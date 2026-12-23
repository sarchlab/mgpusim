package instcache

import (
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"testing"
)

func TestStreamRestartKeepsTheEntryLineAndWaitsForAnotherLine(t *testing.T) {
	cfg := DefaultSpec()
	r := newRig(t, cfg)
	// The earlier launch brought in these consecutive lines. Starting a
	// new stream must leave the lines resident, without an extra miss.
	for _, addr := range []uint64{0x2000, 0x2040} {
		dir := &r.c.State.Directory
		set := cfg.Lines.SetID(addr)
		way := Victim(dir, set)
		Install(dir, set, way, 1, addr)
		r.c.Resources.Storage.Write(dir.Sets[set].Blocks[way].CacheAddress, lineData(addr))
	}
	r.control(memcontrolprotocol.CmdEnable)
	a, b := r.read(0x2000), r.read(0x2020)
	r.step(cfg.HitLatency + 2)
	if len(r.lower) > 0 || r.done[a].ID == 0 || r.done[b].ID == 0 || r.c.State.Counts.Misses != 0 {
		t.Fatalf("entry lookup issued unexpected reads: %#v; counts %+v", r.lowerLines(), r.c.State.Counts)
	}
	r.read(0x2040)
	r.step(1 + cfg.MissLatency)
	if len(r.lower) == 0 || r.lowerLines()[0] != 0x2080 {
		t.Fatalf("read-ahead after the second line: %#v", r.lowerLines())
	}
}

func TestStreamRestartColdDemandReadsAheadImmediately(t *testing.T) {
	cfg := DefaultSpec()
	r := newRig(t, cfg)
	r.control(memcontrolprotocol.CmdEnable)
	r.read(0x2000)
	r.step(1 + cfg.MissLatency)
	if want := sequence(0x2000, cfg.NumReqPerCycle); !equal(r.lowerLines(), want) {
		t.Fatalf("cold fetch issued %#v, want %#v", r.lowerLines(), want)
	}
}
