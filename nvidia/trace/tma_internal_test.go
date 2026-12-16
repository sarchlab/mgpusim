package trace

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
)

// The lines follow the print statements of the Accel-Sim 2.0 tracer
// (tracer_tool.cu); they are not copied from a collected trace.
func TestExtractInstTMA(t *testing.T) {
	const pre = "1a80 00000001 0 "

	cases := []struct {
		name, line string
		want       TMATransfer
	}{
		{"mbarrier and merged elements",
			pre + "UTMALDG.2D 0 2 0x00000400 0 8 0 4 0x7f0000001000 4 2 2 4092 0 0 NoVal",
			TMATransfer{ElementBytes: 2, MbarAddress: 0x400, ByteCount: 8, ElementCount: 4,
				Ranges: []AddressRange{{0x7f0000001000, 6}, {0x7f0000002000, 2}}}},
		{"mbarrier at address 0",
			pre + "UTMALDG.2D 0 4 0x00000000 0 8 0 4 0x1000 2 4 0 0 NoVal",
			TMATransfer{ElementBytes: 4, ByteCount: 8, ElementCount: 2,
				Ranges: []AddressRange{{0x1000, 8}}}},
		{"elements outside the tensor have no delta",
			pre + "UTMALDG.2D 0 4 0x00000008 0 8 8 4 0x1000 4 4 0 0 NoVal",
			TMATransfer{ElementBytes: 4, MbarAddress: 8, ByteCount: 8, OOBByteCount: 8,
				ElementCount: 4, Ranges: []AddressRange{{0x1000, 8}}}},
		{"multicast",
			pre + "UTMALDG.2D 0 4 0x00000010 1 0x0003 8 0 4 0x1000 2 -4 0 0 NoVal",
			TMATransfer{ElementBytes: 4, MbarAddress: 0x10, IsMulticast: true, MulticastMask: 3,
				ByteCount: 8, ElementCount: 2,
				Ranges: []AddressRange{{0x1000, 4}, {0xffc, 4}}}},
		{"address list, register values",
			pre + "UBLKCP 0 1 0x00000000 0 2 0 3 2 0x0000000000001000 0x0000000000001001 -5 7 Val 1 0000000a",
			TMATransfer{ElementBytes: 1, ByteCount: 2, ElementCount: 2,
				Ranges: []AddressRange{{0x1000, 2}}}},
		{"one element, address not traced",
			pre + "UBLKCP 0 4 0x00000000 0 4 0 4 0x0 1 0 0 NoVal",
			TMATransfer{ElementBytes: 4, ByteCount: 4, ElementCount: 1}},
		{"no active thread",
			"1a80 00000000 0 UTMALDG.2D 0 0 0x0 0 0 0 4 0x0 0 0 0 NoVal",
			TMATransfer{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := extractInst(tc.line, 0)
			if inst.TMA == nil || !reflect.DeepEqual(*inst.TMA, tc.want) {
				t.Errorf("got %+v, want %+v", inst.TMA, tc.want)
			}

			if inst.MemWidth != 0 || inst.MemAddress != 0 {
				t.Errorf("a TMA copy must not look like a regular access: %+v", inst)
			}
		})
	}
}

// A tile load of cublas_hgemm has 4096 elements on one line.
func TestExtractInstLargeTMA(t *testing.T) {
	line := "1a80 00000001 0 UTMALDG.2D 0 2 0x00000400 0 8192 0 4 0x10000 4096 " +
		strings.Repeat("2 ", 4095) + "0 0 NoVal"

	got := extractInst(line, 0).TMA.Ranges
	if want := []AddressRange{{0x10000, 8192}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestExtractInstGMMACommitGroupFlag(t *testing.T) {
	for _, flag := range []string{"0", "1"} {
		inst := extractInst("0100 ffffffff 1 R4 HGMMA.64x64x16.F32.BF16.BF16 1 R4 "+
			flag+" 0 9 3 NoVal", 0)

		if inst.MemWidth != 0 || inst.Immediate != 9 {
			t.Errorf("flag %s: got width %d, immediate %d, want 0 and 9",
				flag, inst.MemWidth, inst.Immediate)
		}
	}
}

func TestStoreCopiesTMA(t *testing.T) {
	inst := extractInst("1a80 00000001 0 UBLKCP 0 4 0x00000000 0 8 0 4 0x1000 2 4 0 0 NoVal", 0)
	kernel := &KernelTrace{Threadblocks: []ThreadblockTrace{{
		Warps: []WarpTrace{{Instructions: []InstructionTrace{*inst}}}}}}

	store := NewStore(sim.MakeBuilder().Build(), "Traces")
	id := store.Add(kernel)
	inst.TMA.Ranges[0].Start = 99

	var checkpoint bytes.Buffer
	if err := store.SaveCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}

	if err := store.LoadCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}

	got := store.Kernel(id).Threadblocks[0].Warps[0].Instructions[0].TMA
	if got.Ranges[0].Start != 0x1000 {
		t.Errorf("the store does not keep its own TMA ranges: %+v", got)
	}
}
