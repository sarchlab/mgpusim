package stridedstore

import (
	"bytes"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestPrivatePitchAndUntouchedPadding(t *testing.T) {
	p := Parameters{NumWaves: 2, LaneStrideBytes: 8, WritesPerLane: 8, WaveLayout: "private", CachePolicy: "T"}
	if p.pitch() != 512 || p.size() != 1020 {
		t.Fatalf("pitch %d, size %d", p.pitch(), p.size())
	}
	// The tail of one wave, its padding, and the start of the next wave.
	words := []uint32{63<<16 | 7, fillWord, 7, fillWord, 1<<16 | 7}
	if err := p.verifyWords(504, words); err != nil {
		t.Fatal(err)
	}
	words[1] = 7
	if err := p.verifyWords(504, words); err == nil {
		t.Fatal("accepted a write to padding")
	}
}

func TestZeroStrideFinalRound(t *testing.T) {
	p := Parameters{NumWaves: 16, LaneStrideBytes: 0, WritesPerLane: 512, WaveLayout: "shared", CachePolicy: "NT"}
	if p.pitch() != 0 || p.size() != 4 {
		t.Fatalf("pitch %d, size %d", p.pitch(), p.size())
	}
	for _, lane := range []uint32{0, 63} {
		if err := p.verifyWords(0, []uint32{lane<<16 | 511}); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []uint32{510, 64<<16 | 511, fillWord} {
		if err := p.verifyWords(0, []uint32{invalid}); err == nil {
			t.Fatalf("accepted %#x", invalid)
		}
	}
}

func TestLargestPrivateRegion(t *testing.T) {
	p := Parameters{NumWaves: 16, LaneStrideBytes: 524288, WritesPerLane: 1, WaveLayout: "private", CachePolicy: "NT"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.pitch() != 33030272 || p.size() != 528484228 {
		t.Fatalf("pitch %d, size %d", p.pitch(), p.size())
	}
	if err := p.verifyWords(p.size()-8, []uint32{fillWord, 63 << 16}); err != nil {
		t.Fatal(err)
	}
}

func TestReadbackContinuation(t *testing.T) {
	p := Defaults()
	p.LaneStrideBytes = 524288
	state := &State{Parameters: p, ReadOffset: 2 << 20,
		Staging: gpuruntime.HostBuffer{Address: 128, ByteSize: 2 << 20}}
	state.Phase = 2
	checkpoint := benchmarks.NewCheckpoint(state, nil)
	var saved bytes.Buffer
	if err := checkpoint.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	*state = State{}
	if err := checkpoint.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	if state.Phase != 2 || state.ReadOffset != 2<<20 || state.Staging.Address != 128 ||
		state.Staging.ByteSize != 2<<20 || state.Parameters != p {
		t.Fatalf("restored continuation: %+v", state)
	}
}

func TestPageLayout(t *testing.T) {
	p := Parameters{NumWaves: 4, LaneStrideBytes: 524288 + 128, WritesPerLane: 64,
		WaveLayout: "private", CachePolicy: "T", Sweep: "page"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.pitch() != 63*p.LaneStrideBytes+128 {
		t.Fatal("unexpected page wave pitch")
	}
	if err := p.verifyWords(p.pitch()-4, []uint32{fillWord, 63, fillWord}); err != nil {
		t.Fatal(err)
	}
	p.WaveLayout = "shared"
	if p.Validate() == nil {
		t.Fatal("accepted shared page sweep")
	}
}

func TestTileReadback(t *testing.T) {
	p := Defaults()
	p.Sweep, p.TileWidth, p.RowStrideBytes, p.LaneOrder = "tile", 8, 448, "interleave"
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.size() != 3168 {
		t.Fatal(p.size())
	}
	if err := p.verifyWords(0, []uint32{511, 2<<16 | 511}); err != nil {
		t.Fatal(err)
	}
	if err := p.verifyWords(448, []uint32{1<<16 | 511}); err != nil {
		t.Fatal(err)
	}
	if err := p.verifyWords(32, []uint32{0}); err == nil {
		t.Fatal("padding modified")
	}
	p.NumWaves, p.WaveLayout, p.LaneOrder = 16, "private", "linear"
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.pitch() != 3200 || p.size() != 51168 {
		t.Fatal(p.pitch(), p.size())
	}
	if err := p.verifyWords(3196, []uint32{fillWord, 511}); err != nil {
		t.Fatal(err)
	}
}
