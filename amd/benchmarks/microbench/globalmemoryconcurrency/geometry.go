// Package globalmemoryconcurrency measures aligned, temporally cached gfx942
// vector memory operations at several offered work-group counts.
package globalmemoryconcurrency

import (
	"fmt"
	"slices"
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
	if !supportsPayload(p.PayloadBytes) {
		return geometry{}, fmt.Errorf("unsupported payload size %d", p.PayloadBytes)
	}
	if !slices.Contains([]string{"read", "write", "control_read", "control_write"}, p.Operation) {
		return geometry{}, fmt.Errorf("unsupported operation %q", p.Operation)
	}
	return streamGeometry(p.PayloadBytes, p.Grid)
}

func streamGeometry(bytes int, grid string) (geometry, error) {
	words := bytes / 4
	groups := 0
	switch grid {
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
		return geometry{}, fmt.Errorf("unsupported grid %q", grid)
	}
	return geometry{groups, words, groups * blockSize}, nil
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
