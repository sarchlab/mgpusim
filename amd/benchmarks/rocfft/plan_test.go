package rocfft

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
	if len(lines) != 30 || len(table) != 29 {
		t.Fatal(len(lines), len(table))
	}
	seen := map[Parameters]bool{}
	objects := os.Getenv("ROCFFT_CATALOG")
	for _, line := range lines[1:] {
		var p Parameters
		if _, err := fmt.Sscan(line, &p.Size, &p.Rank, &p.BatchCount); err != nil {
			t.Fatal(err)
		}
		if seen[p] {
			t.Fatal("duplicate case", p)
		}
		seen[p] = true
		s, err := p.lookup()
		if err != nil {
			t.Fatal(err)
		}
		checkBindings(t, s, objects)
	}
	if (Parameters{32, 2, 8}).Validate() == nil {
		t.Fatal("accepted rank-2 batch 8")
	}
}

func checkBindings(t *testing.T, s *solution, dir string) {
	t.Helper()
	sizes := map[string]int{"input": s.resultBytes(), "output": s.resultBytes()}
	if s.WorkspaceBytes > 0 {
		sizes["workspace"] = int(s.WorkspaceBytes)
	}
	for i, plan := range s.Plans {
		sizes[fmt.Sprintf("plan%d", i)] = len(plan.encode())
	}
	for i, radices := range s.Radices {
		sizes[fmt.Sprintf("twiddle%d", i)] = len(twiddles(radices))
	}
	buf := map[string]rt.Ptr{}
	for name := range sizes {
		buf[name] = rt.Ptr((len(buf) + 1) << 20)
	}
	for _, l := range s.Launches {
		args, err := l.Arguments(buf)
		if err != nil {
			t.Fatal(s.Parameters, err)
		}
		for _, ref := range l.Pointers {
			if ref.Addend >= uint64(sizes[ref.Buffer]) {
				t.Fatal(s.Parameters, ref)
			}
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

func TestPlanLayout(t *testing.T) {
	for _, width := range []int{4, 8} {
		p := planBuffer{width, []uint64{8, 8}, []uint64{1, 8, 64}, []uint64{8, 1, 64}}
		data := p.encode()
		if len(data) != 48*width || data[0] != 8 || data[2*width] != 0 || data[16*width] != 1 || data[18*width] != 64 ||
			data[32*width] != 8 || data[33*width] != 1 || data[34*width] != 64 {
			t.Fatalf("unexpected layout for %d-byte indices", width)
		}
	}
}
