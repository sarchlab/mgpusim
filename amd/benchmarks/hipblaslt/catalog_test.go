package hipblaslt

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestBindPointers(t *testing.T) {
	buf := map[string]rt.Ptr{"A": 0x100000000, "D": 0x200000000}
	l := librarykernel.Launch{Args: make([]byte, 20),
		Pointers: []librarykernel.Pointer{{Offset: 4, Buffer: "A"}, {Offset: 12, Buffer: "D"}}}
	l.Args[0] = 42
	args, err := l.Arguments(buf)
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint64(args[4:]) != 0x100000000 || binary.LittleEndian.Uint64(args[12:]) != 0x200000000 ||
		args[0] != 42 || !bytes.Equal(l.Args[4:], make([]byte, 16)) {
		t.Fatalf("bad relocation: %x / %x", args, l.Args)
	}
	for _, bad := range []librarykernel.Pointer{
		{Offset: -1, Buffer: "A"}, {Offset: 13, Buffer: "A"},
		{Offset: 4, Buffer: "B"}, {Offset: 0, Buffer: "A"},
	} {
		l.Pointers = []librarykernel.Pointer{bad}
		if _, err = l.Arguments(buf); err == nil {
			t.Fatalf("accepted invalid relocation %+v", bad)
		}
	}
}

// TestExtractedObjects exercises the real loader when ROCm artifacts are
// supplied. It validates the selected symbol and ABI, not ISA execution.
func TestExtractedObjects(t *testing.T) {
	dir := os.Getenv("HIPBLASLT_CATALOG")
	if dir == "" {
		t.Skip("set HIPBLASLT_CATALOG to extracted gfx942 ELFs")
	}
	table, err := catalog()
	if err != nil {
		t.Fatal(err)
	}
	type entry struct{ sha, name string }
	checked := map[entry]int{}
	for p, s := range table {
		key := entry{s.ObjectSHA256, s.Kernel}
		if n, ok := checked[key]; ok {
			if n != len(s.Args) {
				t.Errorf("changed kernarg size %+v", p)
			}
			continue
		}
		code, err := s.Code(dir)
		if err != nil {
			t.Errorf("%+v: %v", p, err)
			continue
		}
		if len(code.Data) == 0 || !code.EnableSgprKernargSegmentPtr || code.Symbol.Name != s.Kernel {
			t.Errorf("invalid entry point for %+v", p)
		}
		checked[key] = len(s.Args)
		if len(checked)%50 == 0 {
			t.Logf("validated %d entries", len(checked))
		}
	}
	t.Logf("validated %d unique kernel entries for %d configurations", len(checked), len(table))
}

func TestCatalogRelocations(t *testing.T) {
	table, err := catalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(table) != 980 {
		t.Fatalf("unexpected catalog size %d", len(table))
	}
	symbols, objects := map[string]bool{}, map[string]bool{}
	for p, s := range table {
		symbols[s.Kernel] = true
		objects[s.ObjectSHA256] = true
		buffers := map[string]rt.Ptr{"A": 0x100000, "B": 0x200000, "D": 0x300000}
		if s.WorkspaceBytes > 0 {
			buffers["workspace"] = 0x400000
		}
		if s.SynchronizerBytes > 0 {
			buffers["synchronizer"] = 0x500000
		}
		if s.StreamKFlagsBytes > 0 {
			buffers["stream_k_flags"] = 0x600000
		}
		required := map[string]bool{"A": true, "B": true, "D": true}
		if p.DType == "fp8" {
			for _, name := range []string{"scale_a", "scale_b"} {
				buffers[name] = 0x700000
				required[name] = true
			}
		}
		if p.Epilogue != "none" {
			buffers["bias"] = 0x800000
			required["bias"] = true
		}
		args, err := s.Arguments(buffers)
		if err != nil {
			t.Fatalf("%+v: %s", p, err)
		}
		for _, ref := range s.Pointers {
			if binary.LittleEndian.Uint64(args[ref.Offset:]) != uint64(buffers[ref.Buffer]) {
				t.Fatalf("invalid pointer at %+v in %+v", ref, p)
			}
			delete(required, ref.Buffer)
		}
		if len(required) > 0 {
			t.Fatalf("missing %v in %+v", required, p)
		}
	}
	if len(symbols) != 393 || len(objects) != 22 {
		t.Fatalf("got %d symbols and %d objects", len(symbols), len(objects))
	}
}

func TestRejectInvalidSolution(t *testing.T) {
	p := Parameters{64, "square", "fp16", "NN", "none", 1}
	s, err := p.lookup()
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*librarykernel.Launch){
		func(l *librarykernel.Launch) { l.Grid[2] = 0 },
		func(l *librarykernel.Launch) { l.Workgroup[1] = 0 },
		func(l *librarykernel.Launch) { l.Workgroup[0] = 2048; l.Grid[0] = 2048 },
		func(l *librarykernel.Launch) { l.Workgroup[0] = 64; l.Grid[0] = 63 },
		func(l *librarykernel.Launch) { l.Kernel = "" },
		func(l *librarykernel.Launch) { l.Pointers = nil },
		func(l *librarykernel.Launch) { l.ObjectSHA256 = "0011" },
	} {
		bad := s.Launch
		change(&bad)
		if bad.Validate() == nil {
			t.Errorf("accepted invalid launch %+v", bad)
		}
	}
	dir := t.TempDir()
	if _, err = s.Code(dir); err == nil {
		t.Fatal("accepted missing object")
	}
	file := filepath.Join(dir, s.ObjectSHA256+".co")
	if err = os.WriteFile(file, []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Code(dir); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("expected digest mismatch, got %v", err)
	}
	bad := s.Launch
	bad.ObjectSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("incomplete")))
	if err = os.Rename(file, filepath.Join(dir, bad.ObjectSHA256+".co")); err != nil {
		t.Fatal(err)
	}
	if _, err = bad.Code(dir); err == nil {
		t.Fatal("accepted invalid ELF")
	}
}

func TestSpeculativeKTile(t *testing.T) {
	// The gfx942 PV kernel accesses row 64 of B with a scalar offset
	// even at K=32. The largest scalar offset selects rows 112..127.
	p := Parameters{Size: 32, Shape: "pv", DType: "fp16", Transpose: "NN", Epilogue: "none", BatchCount: 1}
	s, err := p.lookup()
	if err != nil {
		t.Fatal(err)
	}
	if a, b := s.inputTailBytes(); a != 96*2 || b != 96*128*2 {
		t.Fatalf("unexpected trailing storage A=%d B=%d", a, b)
	}
	batch := *s
	batch.BatchCount = 8
	for trans, want := range map[string][2]int{
		"NN": {192, 24576}, "NT": {192, 192}, "TN": {6144, 24576}, "TT": {6144, 192},
	} {
		batch.Transpose = trans
		if a, b := batch.inputTailBytes(); [2]int{a, b} != want {
			t.Fatalf("%s tail %d %d", trans, a, b)
		}
	}
	batch.Size = 128
	if a, b := batch.inputTailBytes(); a != 0 || b != 0 {
		t.Fatalf("full tile allocated tail %d %d", a, b)
	}
}

func TestSpeculativeOutputEdgeTiles(t *testing.T) {
	// This FP8 FFN-down kernel issues reads into A's partially occupied
	// M tile, in addition to loading the full last K tile.
	p := Parameters{Size: 2, Shape: "ffn_down", DType: "fp8", Transpose: "NT", Epilogue: "none", BatchCount: 1}
	s, err := p.lookup()
	if err != nil {
		t.Fatal(err)
	}
	if a, b := s.inputTailBytes(); a != 14*11008+256 || b != 256 {
		t.Fatalf("FFN-down trailing storage A=%d B=%d", a, b)
	}

	// A real asymmetric Tensile tile supported by the catalog. Its 128
	// columns are the logical row-major N axis, not the FFN token axis.
	p = Parameters{Size: 1, Shape: "ffn_up", DType: "fp16", Transpose: "NN", Epilogue: "bias", BatchCount: 1}
	s, err = p.lookup()
	if err != nil {
		t.Fatal(err)
	}
	if a, b := s.inputTailBytes(); a != 15*4096*2 || b != 0 {
		t.Fatalf("FFN-up trailing storage A=%d B=%d", a, b)
	}

	// Exercise an edge in each axis for all four physical layouts.
	edge := solution{Parameters: Parameters{Size: 5, Shape: "square", DType: "fp16", BatchCount: 3},
		tileM: 4, tileN: 8, depthU: 16}
	for trans, want := range map[string][2]int{
		"NN": {52, 116}, "NT": {52, 52}, "TN": {116, 116}, "TT": {116, 52},
	} {
		edge.Transpose = trans
		if a, b := edge.inputTailBytes(); [2]int{a, b} != want {
			t.Errorf("%s trailing storage A=%d B=%d, want %v", trans, a, b, want)
		}
	}
}
