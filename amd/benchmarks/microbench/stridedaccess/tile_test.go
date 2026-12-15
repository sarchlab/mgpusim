package stridedaccess

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestTileRead(t *testing.T) {
	b := Benchmark{State: &State{Sweep: "tile", NumBlocks: 1, NumWaves: 16, WaveLayout: "shared",
		LoadMode: "global", LaneStrideBytes: 4, ReadsPerLane: 8}}
	b.TileWidth, b.RowStrideBytes = 8, 448
	for _, order := range []string{"linear", "interleave"} {
		b.LaneOrder = order
		if err := b.Validate(); err != nil {
			t.Fatal(err)
		}
		code := insts.LoadKernelCodeObjectFromBytes(b.codeObject(), kernelName)
		if code == nil || code.KernargSegmentByteSize != 32+256 || b.tilePitch() != 0 {
			t.Fatal("expected shared tile and 32 bytes of explicit arguments")
		}
	}
	b.WaveLayout, b.LaneOrder = "private", "linear"
	if b.tilePitch() != 3200 || b.threads() != 1024 {
		t.Fatal("incorrect private tile geometry")
	}
	b.NumBlocks = 2
	if b.Validate() == nil {
		t.Fatal("accepted multiblock tile")
	}
	b.NumBlocks, b.LoadMode = 1, "buffer"
	if b.Validate() == nil {
		t.Fatal("accepted buffer tile")
	}
}
