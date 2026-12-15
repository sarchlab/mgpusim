package xcdlinehandoff

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestBlockObjects(t *testing.T) {
	for _, name := range []string{"producer_write", "producer_read_write",
		"consumer_read", "consumer_write", "consumer_read_write"} {
		k := insts.LoadKernelCodeObjectFromBytes(blockObject, "xcd_block_"+name)
		if k == nil || k.KernargSegmentByteSize != uint64(binary.Size(blockArgs{})) || k.KernargSegmentAlign != 8 {
			t.Fatalf("bad kernel or ABI for %s", name)
		}
	}
}

func TestBlockGeometry(t *testing.T) {
	p := Parameters{PayloadKiB: 6144, Pattern: "block_handoff", BytesPerWave: 8192,
		ProducerOp: "read_write", ConsumerOp: "read", ConsumerBuffer: "same", WritersPerLine: 1, Rotation: 8}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	words := make([]uint32, p.PayloadKiB*256)
	expected := make([]uint32, p.laneCount())
	for i := range words {
		words[i] = uint32(i) + 1
	}
	// Forward mapping on a non-power-of-two grid, including the last eight groups.
	for lane := range expected {
		chunk := (lane/64 + 8) % 768
		for row := range 8 {
			start := chunk*2048 + row*256 + (lane%64)*4
			for _, v := range words[start : start+4] {
				expected[lane] += v
			}
		}
	}
	actual := make([]uint32, p.laneCount())
	if err := p.checkPayload(words, actual, "same"); err != nil || !slices.Equal(actual, expected) {
		t.Fatalf("lane checksum mismatch: %v", err)
	}
	words[0]++
	if err := p.checkPayload(words, actual, "same"); err == nil {
		t.Fatal("missed corrupted word")
	}
	p.ConsumerBuffer = "other"
	if p.Validate() == nil {
		t.Fatal("accepted rotation on control")
	}
	p.Rotation = 0
	p.ConsumerOp = "write"
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	p.Pattern = "line_handoff"
	if p.Validate() == nil {
		t.Fatal("accepted block-only parameters on line handoff")
	}
}

func TestBlockWriteOwnership(t *testing.T) {
	p := Parameters{PayloadKiB: 2048, Pattern: "block_handoff", BytesPerWave: 4096,
		ProducerOp: "write", ConsumerOp: "write", ConsumerBuffer: "same", WritersPerLine: 1, Rotation: 1}
	words := make([]uint32, p.PayloadKiB*256)
	for i := range words {
		words[i] = uint32(i + (i/1024+511)%512 + 3)
	}
	if err := p.checkPayload(words, nil, "same"); err != nil {
		t.Fatal(err)
	}
	p.ConsumerOp = "read_write"
	for i := range words {
		words[i]++
	}
	if err := p.checkPayload(words, nil, "same"); err != nil {
		t.Fatal(err)
	}
	p.Rotation = 0
	if p.checkPayload(words, nil, "same") == nil {
		t.Fatal("accepted incorrect ownership")
	}
}
