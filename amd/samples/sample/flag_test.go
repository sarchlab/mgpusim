package sample

import (
	"bytes"
	"flag"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
)

func TestResolveTarget(t *testing.T) {
	for _, c := range []struct {
		archName, gpuType string
		wantArch          arch.Type
		wantGPU           string
	}{
		// Neither flag set.
		{"", "", arch.CDNA3, "mi300x"},
		// Only -arch set.
		{"cdna3", "", arch.CDNA3, "mi300x"},
		{"gfx942", "", arch.CDNA3, "mi300x"},
		{"cdna4", "", arch.CDNA4, "mi355x"},
		{"GFX950", "", arch.CDNA4, "mi355x"},
		{"gcn3", "", arch.GCN3, "r9nano"},
		// Only -gpu set.
		{"", "mi300x", arch.CDNA3, "mi300x"},
		{"", "MI355X", arch.CDNA4, "mi355x"},
		{"", "r9nano", arch.GCN3, "r9nano"},
		{"", "waferscale", arch.GCN3, "waferscale"},
		{"", "waferscale-r9nano", arch.GCN3, "waferscale-r9nano"},
		// Both set: taken as given, also when they do not match.
		{"gcn3", "r9nano", arch.GCN3, "r9nano"},
		{"cdna3", "mi300x", arch.CDNA3, "mi300x"},
		{"gfx950", "mi355x", arch.CDNA4, "mi355x"},
		{"cdna3", "r9nano", arch.CDNA3, "r9nano"},
		{"gcn3", "mi300x", arch.GCN3, "mi300x"},
		{"gcn3", "waferscale", arch.GCN3, "waferscale"},
	} {
		gotArch, gotGPU := resolveTarget(c.archName, c.gpuType)
		if gotArch != c.wantArch || gotGPU != c.wantGPU {
			t.Errorf("resolveTarget(%q, %q) = %v, %q; want %v, %q",
				c.archName, c.gpuType, gotArch, gotGPU, c.wantArch, c.wantGPU)
		}
	}
}

func TestTargetFlags(t *testing.T) {
	for _, name := range []string{"arch", "gpu"} {
		if def := flag.Lookup(name).DefValue; def != "" {
			t.Errorf("-%s defaults to %q; want it unset so that the target can be inferred", name, def)
		}
	}
	if usage := flag.Lookup("gpu").Usage; !strings.Contains(usage, "r9nano (deprecated)") {
		t.Errorf("-gpu help does not mark r9nano deprecated: %q", usage)
	}

	oldArch, oldGPU := *archFlag, *gpuTypeFlag
	t.Cleanup(func() { *archFlag, *gpuTypeFlag = oldArch, oldGPU })

	for _, c := range []struct {
		archName, gpuType string
		wantArch          arch.Type
		wantGPU           string
	}{
		{"", "", arch.CDNA3, "mi300x"},
		{"gcn3", "", arch.GCN3, "r9nano"},
		{"", "mi355x", arch.CDNA4, "mi355x"},
		{"gcn3", "r9nano", arch.GCN3, "r9nano"},
	} {
		*archFlag, *gpuTypeFlag = c.archName, c.gpuType
		config := ParseConfig()
		if config.ArchType != c.wantArch || config.GPUType != c.wantGPU {
			t.Errorf("-arch=%q -gpu=%q parsed as %v, %q; want %v, %q",
				c.archName, c.gpuType, config.ArchType, config.GPUType, c.wantArch, c.wantGPU)
		}
	}
}

func TestR9NanoTimingWarning(t *testing.T) {
	var out bytes.Buffer
	oldOutput := deprecationOutput
	deprecationOutput, r9NanoWarningOnce = &out, new(sync.Once)
	t.Cleanup(func() { deprecationOutput, r9NanoWarningOnce = oldOutput, new(sync.Once) })

	for _, c := range []Config{
		{Timing: false, GPUType: "r9nano"},
		{Timing: true, GPUType: "mi300x"},
		{Timing: true, GPUType: "mi355x"},
		{Timing: true, GPUType: "waferscale"},
		{Timing: true, GPUType: "waferscale-r9nano"},
	} {
		c.warnDeprecatedTarget()
		if out.Len() != 0 {
			t.Fatalf("timing=%t gpu=%q warned: %q", c.Timing, c.GPUType, out.String())
		}
	}

	r9nano := Config{Timing: true, GPUType: "r9nano"}
	r9nano.warnDeprecatedTarget()
	r9nano.warnDeprecatedTarget()
	if got := out.String(); got != r9NanoDeprecationWarning+"\n" {
		t.Errorf("R9 Nano timing printed %q; want the warning once", got)
	}
}

func TestParseGPUList(t *testing.T) {
	for _, c := range []struct {
		list   string
		numAll int
		want   []int
	}{
		{"1", 0, []int{1}},
		{"1,2,3,4", 0, []int{1, 2, 3, 4}},
		{"1-4", 0, []int{1, 2, 3, 4}},
		{"1-4,5-7", 0, []int{1, 2, 3, 4, 5, 6, 7}},
		{"1,3-5,8", 0, []int{1, 3, 4, 5, 8}},
		{"5-7,1-2", 0, []int{5, 6, 7, 1, 2}},
		{" 2 , 4-5 ", 0, []int{2, 4, 5}},
		{"3-3", 0, []int{3}},
		{"all", 3, []int{1, 2, 3}},
		{"ALL", 2, []int{1, 2}},
		{"1-24", 24, nil},
	} {
		got, err := parseGPUList(c.list, c.numAll)
		want := c.want
		if want == nil {
			for i := 1; i <= 24; i++ {
				want = append(want, i)
			}
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("parseGPUList(%q, %d) = %v, %v; want %v", c.list, c.numAll, got, err, want)
		}
	}

	for _, c := range []struct {
		list   string
		numAll int
	}{
		{"", 0},
		{"a", 0},
		{"0", 0},
		{"-1", 0},
		{"5-3", 0},
		{"1-", 0},
		{"-4", 0},
		{"1--4", 0},
		{"1,,2", 0},
		{"1,2,", 0},
		{"1-4,3", 0},
		{"all", 0},
		{"1-25", 24},
		{"all,1", 24},
	} {
		if got, err := parseGPUList(c.list, c.numAll); err == nil {
			t.Errorf("parseGPUList(%q, %d) = %v; want an error", c.list, c.numAll, got)
		}
	}
}

func TestParseMeshShape(t *testing.T) {
	for _, c := range []struct {
		shape         string
		width, height int
	}{
		{"5x5", 5, 5},
		{"7X7", 7, 7},
		{"8x4", 8, 4},
	} {
		w, h, err := parseMeshShape(c.shape)
		if err != nil || w != c.width || h != c.height {
			t.Errorf("parseMeshShape(%q) = %d, %d, %v; want %d, %d",
				c.shape, w, h, err, c.width, c.height)
		}
	}

	for _, shape := range []string{"", "7", "7x", "x7", "0x5", "-1x5", "axb", "7x7x7"} {
		if _, _, err := parseMeshShape(shape); err == nil {
			t.Errorf("parseMeshShape(%q) must fail", shape)
		}
	}
}

func TestParseCUStart(t *testing.T) {
	const valid = "0,1,2,3,1,2,3,4,2,3,4,5,3,4,5,6,4,5,6,7,5,6,7,8,6,7,8,0,7,8,9,1"
	got := parseCUStart(valid)
	for die, engines := range got {
		want := [4]int{die, die + 1, die + 2, (die + 3) % 9}
		if engines != want {
			t.Fatalf("XCD %d: got %v, want %v", die, engines, want)
		}
	}
	for _, bad := range []string{valid[2:], valid + ",0", "-1" + valid[1:], "q" + valid[1:]} {
		t.Run(bad, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("invalid cursor list accepted")
				}
			}()
			parseCUStart(bad)
		})
	}
}
