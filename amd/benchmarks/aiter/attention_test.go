package aiter

import (
	"encoding/binary"
	"os"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

func TestAttentionShape(t *testing.T) {
	for _, p := range []Parameters{
		{Operation: Flash, Rows: 512, KVHeads: 8, Batch: 1, DType: "bf16"},
		{Operation: Paged, Rows: 2048, KVHeads: 1, Batch: 4, DType: "bf16"},
	} {
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		grid, group := p.geometry()
		if p.Operation == Flash && (grid != [3]uint32{512, 8, 1} || group != [3]uint16{512, 1, 1} ||
			p.elements() != 512*8*128) {
			t.Fatal("invalid prefill geometry")
		}
		if p.Operation == Paged && (grid != [3]uint32{256, 4, 1} || group != [3]uint16{256, 1, 1} ||
			p.elements() != 4*8*128) {
			t.Fatal("invalid decode geometry")
		}
		if path := os.Getenv("AITER_" + strings.ToUpper(p.Operation) + "_HSACO"); path != "" {
			co, err := p.code(path)
			if err != nil || co.KernargSegmentByteSize != uint64(p.attentionArgSize()) {
				t.Fatalf("bad ABI: %v", err)
			}
		}
		p.DType = "fp16"
		if p.Validate() == nil {
			t.Fatal("accepted a non-BF16 attention kernel")
		}
	}
}

func TestPhysicalPages(t *testing.T) {
	p := Parameters{Operation: Paged, Rows: 17, KVHeads: 1, Batch: 4, DType: "bf16"}
	table, lengths := p.tables()
	for i, want := range []uint32{4, 0, 5, 1, 6, 2, 7, 3} {
		if binary.LittleEndian.Uint32(table[4*i:]) != want || binary.LittleEndian.Uint32(lengths[4*(i/2):]) != 17 {
			t.Fatal("incorrect table or context length")
		}
	}
	key, val := p.cache(true), p.cache(false)
	// Batch 1 token 16 is slot 0 of physical block 1. Inspect channel 9.
	index := (1*17+16)*128 + 9
	ko, vo := 16*128+16*8+1, 16*128+9*8
	if librarydata.OutputValue(key[2*ko:], "bf16") != attentionValue(index, 2) ||
		librarydata.OutputValue(val[2*vo:], "bf16") != attentionValue(index, 3) ||
		binary.LittleEndian.Uint16(key[2*(ko+8):]) != 0 || binary.LittleEndian.Uint16(val[2*(vo+1):]) != 0 {
		t.Fatal("incorrect packed K/V or nonzero page padding")
	}
}

func TestSingleKeyAttention(t *testing.T) {
	p := Parameters{Operation: Paged, Rows: 1, KVHeads: 1, Batch: 4, DType: "bf16"}
	v := librarydata.ScaledInput("bf16", 4*128, 3, 2, 0)
	var out []byte
	for b := range 4 {
		for range 8 {
			out = append(out, v[b*256:(b+1)*256]...)
		}
	}
	if err := p.verify(out); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint16(out[len(out)-2:], 0x7fff)
	if err := p.verify(out); err == nil || !strings.Contains(err.Error(), " mismatch:") {
		t.Fatal("accepted corrupt last head")
	}
}
