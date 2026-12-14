package rocblas

import (
	"encoding/binary"
	"fmt"
	"math"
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
	if len(lines) != 73 || len(table) != 72 {
		t.Fatal(len(lines), len(table))
	}
	seen := map[Parameters]bool{}
	objects := os.Getenv("ROCBLAS_CATALOG")
	for _, line := range lines[1:] {
		var p Parameters
		if _, err := fmt.Sscan(line, &p.Size, &p.Operation, &p.Transpose, &p.BatchCount); err != nil {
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
	if (Parameters{64, "dgemm", "NN", 8}).Validate() == nil {
		t.Fatal("accepted batched DGEMM")
	}
}

func TestExactVerification(t *testing.T) {
	for _, p := range []Parameters{
		{32, "sgemv", "N", 8}, {32, "sgemv", "T", 1},
		{16, "dgemm", "NN", 1}, {16, "dgemm", "NT", 1},
	} {
		data := make([]byte, 0, p.resultBytes())
		cols := 1
		if p.Operation == "dgemm" {
			cols = p.Size
		}
		for b := range p.BatchCount {
			for c := range cols {
				for r := range p.Size {
					v := p.reference(b, r, c)
					if cols == 1 {
						data = binary.LittleEndian.AppendUint32(data, math.Float32bits(float32(v)))
					} else {
						data = binary.LittleEndian.AppendUint64(data, math.Float64bits(v))
					}
				}
			}
		}
		if err := p.verify(data); err != nil {
			t.Fatal(err)
		}
		data[len(data)-1] ^= 1
		if err := p.verify(data); err == nil || !strings.Contains(err.Error(), "mismatch") {
			t.Fatal("missed incorrect final output", p)
		}
	}
}

func checkBindings(t *testing.T, s *solution, objects string) {
	t.Helper()
	p := s.Parameters
	buf := map[string]rt.Ptr{"A": 0x10000, "B": 0x20000, "D": 0x30000}
	if s.FlagsBytes > 0 {
		buf["flags"] = 0x50000
	}
	if s.WorkspaceBytes > 0 {
		buf["workspace"] = 0x40000
	}
	needed := map[string]bool{"A": true, "B": true, "D": true}
	for _, l := range s.Launches {
		if _, err := l.Arguments(buf); err != nil {
			t.Fatal(p, err)
		}
		for _, ref := range l.Pointers {
			delete(needed, ref.Buffer)
		}
		if objects != "" {
			if _, err := l.Code(objects); err != nil {
				t.Fatal(p, err)
			}
		}
	}
	if len(needed) != 0 {
		t.Fatal("missing operand", p, needed)
	}
}
