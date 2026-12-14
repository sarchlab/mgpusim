package instcache

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// chase is the fetch layout of one instruction chase kernel in its device
// code object: the address of every line the wave fetches, in the image.
type chase struct {
	entry uint64   // kernel entry: loads the arguments and branches to the first node
	nodes []uint64 // the nodes of one pass, in traversal order
	gate  uint64   // pass loop and, after the last pass, the result store
}

const (
	chaseDir     = "../../benchmarks/microbench/instructionpointerchase"
	getPC        = 0xBE841C00 // s_getpc_b64 s[4:5]
	nodeCount    = 0x800B810B // s_add_u32 s11, s11, 1: the first instruction of every node
	nodeTarget   = 0x8006FF04 // s_add_u32 s6, s4, <literal>: the next node, relative to the anchor
	branchOpcode = 0xBF82     // s_branch
)

var chaseImages = map[string]*elf.File{}

func chaseImage(t *testing.T, name string) *elf.File {
	t.Helper()
	if f, ok := chaseImages[name]; ok {
		return f
	}
	data, err := os.ReadFile(filepath.Join(chaseDir, name))
	if err != nil {
		t.Fatal(err)
	}
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	chaseImages[name] = f

	return f
}

// loadChase decodes the fetch layout of a chase kernel from its instructions:
// the anchor after s_getpc, the branch to the first node, and the literal of
// every node that names its successor. The addresses are those of the image,
// which the hardware loader keeps relative to each other.
func loadChase(t *testing.T, image, kernel string) chase {
	t.Helper()
	f := chaseImage(t, image)
	text := f.Section(".text")
	symbols, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range symbols {
		if s.Name != kernel {
			continue
		}
		code := make([]byte, s.Size)
		if _, err := text.ReadAt(code, int64(s.Value-text.Addr)); err != nil {
			t.Fatal(err)
		}

		return decodeChase(t, s.Value, code)
	}
	t.Fatalf("kernel %s not found in %s", kernel, image)

	return chase{}
}

func decodeChase(t *testing.T, base uint64, code []byte) chase {
	t.Helper()
	word := func(off uint64) uint32 { return binary.LittleEndian.Uint32(code[off:]) }
	anchor := uint64(0)
	for off := uint64(0); off < 256; off += 4 {
		if word(off) == getPC {
			anchor = off + 4
			break
		}
	}
	branch := word(anchor)
	if anchor == 0 || branch>>16 != branchOpcode {
		t.Fatalf("no entry branch after s_getpc: %#x", branch)
	}

	successor := map[uint64]uint64{}
	for off := uint64(0); off+12 <= uint64(len(code)); off += 64 {
		if word(off) == nodeCount && word(off+4) == nodeTarget {
			successor[off] = anchor + uint64(word(off+8))
		}
	}

	c := chase{entry: base}
	// The branch offset counts instruction words from the next instruction.
	at := anchor + 4 + uint64(int64(int16(branch))*4)
	for seen := map[uint64]bool{}; !seen[at]; {
		next, isNode := successor[at]
		if !isNode {
			break
		}
		seen[at] = true
		c.nodes = append(c.nodes, base+at)
		at = next
	}
	c.gate = base + at
	if len(c.nodes) != len(successor) {
		t.Fatalf("chain visits %d of %d nodes", len(c.nodes), len(successor))
	}

	return c
}

// fetches returns the addresses the wave fetches in one dispatch of passes
// traversals: the entry, each pass's nodes and its loop gate, and the gate
// once more for the store that ends the kernel. SQC_ICACHE_REQ counts one
// request per taken branch: hops + passes + 3 on MI300X at every size.
func (c chase) fetches(passes int) []uint64 {
	seq := []uint64{c.entry}
	for range passes {
		seq = append(seq, c.nodes...)
		seq = append(seq, c.gate)
	}

	return append(seq, c.gate)
}

func chaseKernel(t *testing.T, kernel string) chase {
	t.Helper()
	var regions, spacing, blocks int
	var order string
	if n, _ := fmt.Sscanf(kernel, "instruction_page_chase_%d_%d", &regions, &spacing); n == 2 {
		return loadChase(t, "instruction_page_chase.hsaco", kernel)
	}
	if n, _ := fmt.Sscanf(kernel, "instruction_pointer_chase_%d_%s", &blocks, &order); n == 2 {
		return loadChase(t, "instruction_pointer_chase.hsaco", kernel)
	}
	t.Fatalf("unknown chase kernel %s", kernel)

	return chase{}
}
