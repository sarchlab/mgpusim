//go:build !calibration

package emptykernel

func (b *Benchmark) replayHIPImage() bool { return false }
