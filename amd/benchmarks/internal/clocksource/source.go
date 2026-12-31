//go:build calibration

// Package clocksource selects an explicitly supplied measured code object
// for MI300X wave-clock replays. Existing samples and catalogs identify the
// pinned default image separately from the ELF used for the measurement.
package clocksource

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func Active() bool {
	clock, gpu := flag.Lookup("wave-clock"), flag.Lookup("gpu")
	return clock != nil && clock.Value.String() != "" && gpu != nil && gpu.Value.String() == "mi300x"
}

// A binding is scoped to the current case. The runtime hook separately
// checks SHA-256 of the actual measured input against each launch record.
func Object(dir, pinned string) (string, string) {
	path := os.Getenv("MGPUSIM_CLOCK_BINDINGS")
	if path == "" || !Active() {
		return dir, pinned
	}
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	var mapping map[string]string
	if err := json.Unmarshal(data, &mapping); err != nil {
		panic(err)
	}
	measured, ok := mapping[pinned]
	if !ok {
		return dir, pinned
	}
	if v, err := hex.DecodeString(measured); err != nil || len(v) != sha256.Size {
		panic("invalid clock source digest")
	}
	return filepath.Dir(path), measured
}

func Embedded(raw []byte) ([]byte, map[string]bool) {
	if !Active() || os.Getenv("MGPUSIM_CLOCK_BINDINGS") == "" {
		return raw, nil
	}
	pinned := fmt.Sprintf("%x", sha256.Sum256(raw))
	dir, measured := Object("", pinned)
	if measured == pinned {
		return raw, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, measured+".co"))
	if err != nil {
		panic(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != measured {
		panic("wrong measured source SHA-256")
	}
	// Older builds export the C name. A HIP capture may use the C++
	// spelling already declared by the sample for the same entry.
	image, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		panic(err)
	}
	defer image.Close()
	symbols, err := image.DynamicSymbols()
	if err != nil {
		panic(err)
	}
	names := map[string]bool{}
	for _, sym := range symbols {
		if sym.Section != elf.SHN_UNDEF {
			names[sym.Name] = true
		}
	}
	return data, names
}
