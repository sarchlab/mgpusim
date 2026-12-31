//go:build calibration

package clocksource

import (
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestBindingRequiresMI300XClockAndExactSource(t *testing.T) {
	previous := flag.CommandLine
	flag.CommandLine = flag.NewFlagSet("sample", flag.ContinueOnError)
	t.Cleanup(func() { flag.CommandLine = previous })
	gpu := flag.String("gpu", "mi300x", "")
	clock := flag.String("wave-clock", "", "")
	dir := t.TempDir()
	original := []byte("pinned")
	raw, err := os.ReadFile("../../microbench/cachelatencyvector/kernels_gfx942.hsaco")
	if err != nil {
		t.Fatal(err)
	}
	pinned := fmt.Sprintf("%x", sha256.Sum256(original))
	measured := fmt.Sprintf("%x", sha256.Sum256(raw))
	file := filepath.Join(dir, measured+".co")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	mapping := filepath.Join(dir, "sources.json")
	data, err := json.Marshal(map[string]string{pinned: measured})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mapping, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MGPUSIM_CLOCK_BINDINGS", mapping)
	if _, names := Embedded(original); names != nil {
		t.Fatal("non-clocked replay rebound")
	}
	*clock, *gpu = "replay.json", "mi355x"
	if _, names := Embedded(original); names != nil {
		t.Fatal("MI355X rebound")
	}
	*gpu = "mi300x"
	actual, names := Embedded(original)
	if sha256.Sum256(actual) != sha256.Sum256(raw) || !names["vector_pointer_chase_kernel"] {
		t.Fatal("wrong measured input or symbol")
	}
	if err := os.WriteFile(file, original, 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("corrupt version accepted")
		}
	}()
	Embedded(original)
}
