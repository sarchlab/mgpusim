package rocprim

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
	if len(lines) != 65 || len(table) != 64 {
		t.Fatal(len(lines), len(table))
	}
	seen := map[Parameters]bool{}
	objects := os.Getenv("ROCPRIM_CATALOG")
	for _, line := range lines[1:] {
		var p Parameters
		if _, err := fmt.Sscan(line, &p.Size, &p.Operation); err != nil {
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
	if (Parameters{31, "reduce"}).Validate() == nil {
		t.Fatal("accepted unmeasured size")
	}
}

func checkBindings(t *testing.T, s *solution, dir string) {
	t.Helper()
	names := []string{"input", "output", "workspace"}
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
