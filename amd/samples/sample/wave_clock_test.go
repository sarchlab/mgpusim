//go:build calibration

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
	if flag.Lookup("report-wave-clock") == nil || reportPlacementLaunchID() {
		t.Fatal("wave tracing must be opt-in")
	}
	*reportWaveClock = true
	t.Cleanup(func() { *reportWaveClock = false })
	if _, err := (Config{}).installHooks(nil, nil); err == nil || !reportPlacementLaunchID() {
		t.Fatal("accepted a wave trace without a manifest")
	}
	oldPath := *waveClock
	*waveClock = "missing.json"
	t.Cleanup(func() { *waveClock = oldPath })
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
		_, err := cfg.installHooks(nil, r)
		if err == nil || !strings.Contains(err.Error(), "-wave-clock requires -timing -verify") {
			t.Fatalf("unexpected result for %+v: %v", tc, err)
		}
	}
	*unifiedGPUFlag = ""
	for _, gpu := range []string{gpuTypeMI300X, gpuTypeMI355X} {
		cfg := Config{Timing: true, Verify: true, GPUType: gpu, GPUIDs: []int{1}}
		if _, err := cfg.installHooks(nil, r); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to reach manifest loading, got %v", gpu, err)
		}
	}
}
