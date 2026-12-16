package main

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func timedSymbols(t *testing.T) map[string]map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("kernels.tsv")
	if err != nil {
		t.Fatal(err)
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.Comma = '\t'
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	wanted := map[string]map[string]bool{}
	for _, r := range rows[1:] {
		if len(r[9]) != 64 {
			continue
		}
		if wanted[r[9]] == nil {
			wanted[r[9]] = map[string]bool{}
		}
		wanted[r[9]][r[10]] = true
	}
	return wanted
}

// Exercise every timed symbol without an LLVM or container dependency.
func TestTimedGFX950(t *testing.T) {
	wanted := timedSymbols(t)
	d := insts.NewDisassembler()
	d.IsCDNA4 = true
	count, symbols := 0, 0
	err := filepath.WalkDir("../../../amd/benchmarks", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.Name() != "kernels_gfx950.hsaco" {
			return err
		}
		object, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		names := wanted[fmt.Sprintf("%x", sha256.Sum256(object))]
		if len(names) == 0 {
			return nil
		}
		f, err := elf.NewFile(bytes.NewReader(object))
		if err != nil {
			return err
		}
		syms, err := f.Symbols()
		if err != nil {
			return err
		}
		for _, sym := range syms {
			if !names[sym.Name] {
				continue
			}
			delete(names, sym.Name)
			symbols++
			sec := f.Sections[sym.Section]
			offset := sec.Offset + sym.Value - sec.Addr
			code := object[offset : offset+sym.Size]
			for len(code) > 0 {
				i, err := d.Decode(code)
				if err != nil {
					return fmt.Errorf("%s %s +%x: %w", path, sym.Name, sym.Size-uint64(len(code)), err)
				}
				code = code[i.ByteSize:]
				count++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 143330 || symbols != 80 {
		t.Fatalf("decoded %d instructions in %d symbols", count, symbols)
	}
}
