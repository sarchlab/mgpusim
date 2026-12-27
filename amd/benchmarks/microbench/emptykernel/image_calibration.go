//go:build calibration

package emptykernel

import "github.com/sarchlab/mgpusim/v5/amd/calibration"

func (b *Benchmark) replayHIPImage() bool {
	return calibration.NextWaveClockSource(b.rt, cdna3SequenceHSACOBytes)
}
