// Package globalmemoryconcurrency measures aligned, temporally cached gfx942
// vector memory operations at several offered work-group counts.
package globalmemoryconcurrency

import (
	"fmt"
	"slices"
	"strings"
)

const (
	// Each group owns a full 128-byte status line, of which four words are wave results.
	statusWordsPerGroup = 32
	blockSize           = 256
	waveSize            = 64
	sentinel            = ^uint32(0)
)

type Parameters struct {
	PayloadBytes int
	Grid         string
	Operation    string
}

type geometry struct {
	groups, firstLimit, stepWords int
}

// Validate checks whether the native benchmark supports this configuration.
func (p Parameters) Validate() error {
	_, err := p.geometry()
	return err
}

func (p Parameters) geometry() (geometry, error) {
	if !slices.Contains([]string{"read", "write", "control_read", "control_write"}, p.Operation) {
		return geometry{}, fmt.Errorf("unsupported operation %q", p.Operation)
	}
	if strings.HasPrefix(p.Grid, "custom:") {
		return p.customGeometry()
	}
	if !supportsPayload(p.PayloadBytes) {
		return geometry{}, fmt.Errorf("unsupported payload size %d", p.PayloadBytes)
	}
	words := p.PayloadBytes / 4
	groups := 0
	switch p.Grid {
	case "fixed8":
		groups = 8
	case "fixed64":
		groups = 64
	case "fixed256":
		groups = 256
	case "cfd5":
		// Round each of the five fields to a wave boundary. The last
		// field may be short, and the kernel masks it at the payload end.
		pitch := (words + 5*waveSize - 1) / (5 * waveSize) * waveSize
		return geometry{(pitch + blockSize - 1) / blockSize, pitch, pitch}, nil
	default:
		return geometry{}, fmt.Errorf("unsupported grid %q", p.Grid)
	}
	return geometry{groups, words, groups * blockSize}, nil
}

// customGeometry parses "custom:GROUPS:FIRST:STEP": the number of work-groups
// and the kernel's first_limit and step_words arguments, in words. It serves
// launches outside the release sweep: other payload sizes, field counts and
// group counts. Every wave stays whole, as in the release grids. A write must
// still cover the payload for its verification to pass.
func (p Parameters) customGeometry() (geometry, error) {
	var g geometry
	if n, err := fmt.Sscanf(p.Grid, "custom:%d:%d:%d", &g.groups, &g.firstLimit, &g.stepWords); n != 3 || err != nil {
		return geometry{}, fmt.Errorf("unsupported grid %q", p.Grid)
	}
	if p.PayloadBytes <= 0 || p.PayloadBytes%(4*waveSize) != 0 || p.PayloadBytes > 1<<30 {
		return geometry{}, fmt.Errorf("unsupported payload size %d", p.PayloadBytes)
	}
	if g.groups <= 0 || g.stepWords <= 0 || g.stepWords%waveSize != 0 ||
		g.firstLimit < 0 || g.firstLimit%waveSize != 0 || g.firstLimit > p.PayloadBytes/4 {
		return geometry{}, fmt.Errorf("unsupported grid %q", p.Grid)
	}
	return g, nil
}

func payloadValue(i int) uint32 { return uint32(i) ^ 0x5a5a5a5a }

func supportsPayload(bytes int) bool {
	const mib = 1 << 20
	if bytes >= 24*mib && bytes <= 128*mib {
		return bytes%(8*mib) == 0
	}
	return slices.Contains([]int{65536, 131072, 262144, 524288, 1048576, 1500160,
		2097152, 3000320, 4194304, 8388608, 16777216}, bytes)
}
