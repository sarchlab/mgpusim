package sample

import (
	"errors"
	"flag"
	"os"
	"strings"
	"testing"

	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestWaveClockFlagGating(t *testing.T) {
	t.Chdir(t.TempDir())
	option := flag.Lookup("wave-clock")
	if option == nil || option.DefValue != "" {
		t.Fatal("wave clock replay must be opt-in")
	}
	oldUnified := unifiedGPUFlag
	t.Cleanup(func() { unifiedGPUFlag = oldUnified })
	unifiedGPUFlag = new(string)
	r := new(gpuruntime.Runtime)
	for _, tc := range []struct {
		model          string
		timing, verify bool
		gpus           []int
		unified        string
	}{
		{gpuTypeMI300X, false, true, []int{1}, ""},
		{gpuTypeMI355X, true, false, []int{1}, ""},
		{"r9nano", true, true, []int{1}, ""},
		{gpuTypeMI300X, true, true, []int{1, 2}, ""},
		{gpuTypeMI355X, true, true, []int{3}, "1,2"},
	} {
		*unifiedGPUFlag = tc.unified
		cfg := Config{Timing: tc.timing, Verify: tc.verify, GPUType: tc.model, GPUIDs: tc.gpus}
		err := cfg.enableWaveClock(r, "missing.json")
		if err == nil || !strings.Contains(err.Error(), "-wave-clock requires -timing -verify") {
			t.Fatalf("unexpected result for %+v: %v", tc, err)
		}
	}
	*unifiedGPUFlag = ""
	for _, gpu := range []string{gpuTypeMI300X, gpuTypeMI355X} {
		cfg := Config{Timing: true, Verify: true, GPUType: gpu, GPUIDs: []int{1}}
		if err := cfg.enableWaveClock(r, "missing.json"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to reach manifest loading, got %v", gpu, err)
		}
	}
}

func TestWaveClockOutputProtection(t *testing.T) {
	t.Chdir(t.TempDir())
	r := new(gpuruntime.Runtime)
	if err := writeWaveClock(r); err == nil {
		t.Fatal("published an incomplete run")
	}
	if _, err := os.Stat(waveClockOutput); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an incomplete run should leave no report, got %v", err)
	}
	const previous = "previous run"
	if err := os.WriteFile(waveClockOutput, []byte(previous), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Timing: true, Verify: true, GPUType: gpuTypeMI300X, GPUIDs: []int{1}}
	if err := cfg.enableWaveClock(r, "missing.json"); err == nil || !strings.Contains(err.Error(), waveClockOutput) {
		t.Fatalf("expected refusal to overwrite existing output, got %v", err)
	}
	if got, err := os.ReadFile(waveClockOutput); err != nil || string(got) != previous {
		t.Fatalf("existing report changed to %q: %v", got, err)
	}
}
