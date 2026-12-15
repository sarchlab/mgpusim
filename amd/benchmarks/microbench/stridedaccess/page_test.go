package stridedaccess

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestPageSweep(t *testing.T) {
	b := Benchmark{State: &State{NumBlocks: 304, NumWaves: 4, Sweep: "page", WaveLayout: "private",
		LoadMode: "global", LaneStrideBytes: 512 << 10, ReadsPerLane: 64}}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if b.groupSize() != 256 || b.threads() != 304*256 || b.pitch() != 63*524288+128 {
		t.Fatal("incorrect page geometry")
	}
	for _, nt := range []bool{false, true} {
		b.NonTemporal = nt
		code := insts.LoadKernelCodeObjectFromBytes(b.codeObject(), kernelName)
		if code == nil || !code.EnableSgprWorkGroupIDX() ||
			binary.Size(pageKernelArgs{}) != 32 || code.KernargSegmentByteSize != 32+256 {
			t.Fatal("page code object must consume workgroup id and 32 bytes of explicit arguments")
		}
	}
	b.NumBlocks = 1
	for _, waves := range []int{2, 4, 8, 16} {
		b.NumWaves = waves
		b.LaneStrideBytes = (4 << 20) / waves
		if err := b.Validate(); err != nil {
			t.Fatal(err)
		}
		pages := map[int]bool{}
		for i := range b.threads() {
			offset := b.pageOffset(i)
			if i > 0 && offset <= b.pageOffset(i-1) {
				t.Fatal("overlapping wave regions")
			}
			pages[offset>>21] = true
		}
		if len(pages) != 127 {
			t.Fatalf("%d pages for %d waves", len(pages), waves)
		}
	}
	b.LoadMode = "buffer"
	if b.Validate() == nil {
		t.Fatal("page mode accepted a buffer descriptor")
	}
	b.LoadMode = "global"
	b.Sweep = "bytes"
	if b.Validate() == nil {
		t.Fatal("private wave layout accepted outside page mode")
	}
}
