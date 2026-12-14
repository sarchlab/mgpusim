package rocsparse

import (
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"testing"

	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestManifest(t *testing.T) {
	tsv, err := os.ReadFile("cases.tsv")
	if err != nil {
		t.Fatal(err)
	}
	table, err := catalog()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(tsv)), "\n")
	if len(lines) != 89 || len(table) != 88 {
		t.Fatal(len(lines), len(table))
	}
	seen := map[Parameters]bool{}
	objects := os.Getenv("ROCSPARSE_CATALOG")
	for _, line := range lines[1:] {
		var p Parameters
		if _, err := fmt.Sscan(line, &p.Size, &p.Operation, &p.Pattern, &p.RHS); err != nil {
			t.Fatal(err)
		}
		if seen[p] {
			t.Fatal("duplicate", p)
		}
		seen[p] = true
		s, err := p.lookup()
		if err != nil {
			t.Fatal(err)
		}
		checkBindings(t, s, objects)
	}
	if (Parameters{32, "spmm", "banded", 1}).Validate() == nil {
		t.Fatal("accepted SpMM with RHS 1")
	}
}

func checkBindings(t *testing.T, s *solution, dir string) {
	t.Helper()
	names := []string{"a_row", "a_col", "a_val", "b_val", "c_val", "workspace"}
	if s.RHS == 0 {
		names = append(names, "b_row", "b_col", "c_row", "c_col")
	}
	buf := map[string]rt.Ptr{}
	for i, name := range names {
		buf[name] = rt.Ptr((i + 1) << 20)
	}
	for _, l := range s.Launches {
		args, err := l.Arguments(buf)
		if err != nil {
			t.Fatal(s.Parameters, err)
		}
		for _, ref := range l.Pointers {
			got := binary.LittleEndian.Uint64(args[ref.Offset:])
			if got != uint64(buf[ref.Buffer])+ref.Addend {
				t.Fatal("incorrect relocation", ref)
			}
		}
		if dir != "" {
			if _, err := l.Code(dir); err != nil {
				t.Fatal(s.Parameters, err)
			}
		}
	}
}
