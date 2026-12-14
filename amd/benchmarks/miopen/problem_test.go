package miopen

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
	if len(lines) != 85 || len(table) != 84 {
		t.Fatal(len(lines), len(table))
	}
	seen := map[Parameters]bool{}
	objects := os.Getenv("MIOPEN_CATALOG")
	for _, line := range lines[1:] {
		var p Parameters
		if _, err := fmt.Sscan(line, &p.Size, &p.Operation, &p.KernelSize, &p.Solver); err != nil {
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
	if (Parameters{8, "batchnorm", 3, "native"}).Validate() == nil {
		t.Fatal("accepted batchnorm with filter")
	}
}

func TestVerification(t *testing.T) {
	for _, p := range []Parameters{
		{4, "conv2d", 1, "direct"}, {4, "conv2d", 3, "implicit_gemm"},
		{3, "conv3d", 3, "direct"}, {4, "batchnorm", 0, "native"},
	} {
		data := make([]byte, p.resultBytes())
		for i := range len(data) / 4 {
			binary.LittleEndian.PutUint32(data[4*i:], math.Float32bits(float32(p.reference(i))))
		}
		if err := p.verify(data); err != nil {
			t.Fatal(err)
		}
		binary.LittleEndian.PutUint32(data[len(data)-4:], math.Float32bits(float32(math.NaN())))
		if err := p.verify(data); err == nil || !strings.Contains(err.Error(), "mismatch") {
			t.Fatal("missed invalid final output", p)
		}
	}
}

func checkBindings(t *testing.T, s *solution, objects string) {
	t.Helper()
	p := s.Parameters
	names := []string{"x", "y"}
	if p.Operation == "batchnorm" {
		names = append(names, "scale", "bias", "mean", "variance")
	} else {
		names = append(names, "w")
	}
	buf := map[string]rt.Ptr{}
	needed := map[string]bool{}
	for i, name := range names {
		buf[name] = rt.Ptr((i + 1) << 20)
		needed[name] = true
	}
	if s.WorkspaceBytes > 0 {
		buf["workspace"] = 0x800000
	}
	for _, l := range s.Launches {
		args, err := l.Arguments(buf)
		if err != nil {
			t.Fatal(p, err)
		}
		for _, ref := range l.Pointers {
			got := binary.LittleEndian.Uint64(args[ref.Offset:])
			if want := uint64(buf[ref.Buffer]) + ref.Addend; got != want {
				t.Fatalf("bad pointer for %+v: got %#x want %#x", ref, got, want)
			}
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

// Golden values computed by enumerating input / output position pairs,
// independently of the padded filter traversal used by reference.
func TestSpatialReferences(t *testing.T) {
	for _, tc := range []struct {
		p                Parameters
		middle           int
		first, mid, last float64
	}{
		{Parameters{4, "conv2d", 1, "direct"}, 136, 0.3203125, 0.10546875, -0.34765625},
		{Parameters{4, "conv2d", 3, "implicit_gemm"}, 136, 0.26953125, -0.859375, -0.09765625},
		{Parameters{3, "conv3d", 3, "direct"}, 121, -0.62109375, 1.046875, 0},
		{Parameters{4, "batchnorm", 0, "native"}, 136, -0.11330269768946455, -0.12500031249765625, 1.5580642318887494},
	} {
		for index, want := range map[int]float64{0: tc.first, tc.middle: tc.mid, tc.p.resultBytes()/4 - 1: tc.last} {
			if got := tc.p.reference(index); !(math.Abs(got-want) < 1e-12) {
				t.Errorf("%+v y[%d] = %g want %g", tc.p, index, got, want)
			}
		}
	}
}
