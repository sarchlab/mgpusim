// Package cuissue runs the gfx942 CU loop, workgroup and grouped-VMEM
// microbenchmarks with the same dispatch shapes as their native hosts.
package cuissue

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Parameters describe one measured dispatch. Each sample exposes only the
// flags its native benchmark supports.
type Parameters struct {
	Family, Program, Operation, Pattern, Shape string
	Rounds, WavesPerGroup, Workgroups          int
}

const (
	Loop      = "cu_loop"
	Grid      = "cu_grid"
	VMem      = "cu_vmem"
	ringWords = 512 * 1024 / 4
)

var loopPrograms = []string{
	"loop_only", "index_serial_k1", "index_serial_k4", "index_independent_k4",
	"index_serial_k16", "index_independent_k16", "compare_branch",
	"address_serial_k4", "address_independent_k4", "address_serial_k16", "address_independent_k16",
}

type geometry struct {
	symbol                                 string
	groups, block, rounds, k, intra, inter int
}

func (p Parameters) geometry() (geometry, error) {
	g := geometry{groups: 1, rounds: p.Rounds}
	if p.Family != Grid && !slices.Contains([]int{8, 16, 32, 64}, p.Rounds) {
		return g, fmt.Errorf("unsupported rounds %d", p.Rounds)
	}
	switch p.Family {
	case Loop:
		if !slices.Contains(loopPrograms, p.Program) || !slices.Contains([]int{1, 4, 16}, p.WavesPerGroup) {
			return g, fmt.Errorf("unsupported loop program %q or waves per group %d", p.Program, p.WavesPerGroup)
		}
		g.symbol = Loop + "_" + p.Program
		g.block = p.WavesPerGroup * 64
	case Grid:
		if !slices.Contains([]string{"empty", "control_read", "control_write"}, p.Program) ||
			!slices.Contains([]int{1, 8, 32, 64, 128, 256, 512, 1024, 4096, 8192}, p.Workgroups) {
			return g, fmt.Errorf("unsupported grid program %q or workgroups %d", p.Program, p.Workgroups)
		}
		g.symbol = Grid + "_" + p.Program
		g.groups, g.block, g.rounds = p.Workgroups, 256, 16
	case VMem:
		k, s, ok := strings.Cut(p.Shape, "_g")
		g.k, _ = strconv.Atoi(strings.TrimPrefix(k, "k"))
		g.groups, _ = strconv.Atoi(s)
		if !ok || p.Shape != fmt.Sprintf("k%d_g%d", g.k, g.groups) || !validShape(g.k, g.groups) {
			return g, fmt.Errorf("unsupported grouped memory shape %q", p.Shape)
		}
		if !slices.Contains([]string{"read", "write", "control_read", "control_write"}, p.Operation) {
			return g, fmt.Errorf("unsupported operation %q", p.Operation)
		}
		switch p.Pattern {
		case "rotate":
			g.intra, g.inter = 128, 8192
		case "reuse":
		default:
			return g, fmt.Errorf("unsupported pattern %q", p.Pattern)
		}
		g.symbol = fmt.Sprintf("cu_vmem_%s_k%d", p.Operation, g.k)
		g.block = 64
	default:
		return g, fmt.Errorf("unknown benchmark family %q", p.Family)
	}
	return g, nil
}

func validShape(k, groups int) bool {
	switch groups {
	case 1:
		return k >= 1 && k <= 16 || k == 32 || k == 64
	case 8, 64:
		return k == 1 || k == 4 || k == 16
	default:
		return false
	}
}

// Validate rejects options outside the native measurement matrix.
func (p Parameters) Validate() error {
	_, err := p.geometry()
	return err
}
