package sample

import (
	"errors"
	"fmt"
	"os"

	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const waveClockOutput = "wave-clock.json"

func (c Config) enableWaveClock(r *gpuruntime.Runtime, path string) error {
	if !c.Timing || !c.Verify || len(c.GPUIDs) != 1 || *unifiedGPUFlag != "" ||
		(c.GPUType != gpuTypeMI300X && c.GPUType != gpuTypeMI355X) {
		return fmt.Errorf("-wave-clock requires -timing -verify on one MI300X or MI355X")
	}
	if _, err := os.Lstat(waveClockOutput); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("-wave-clock requires a working directory without %s", waveClockOutput)
	}
	arch := "gfx942"
	if c.GPUType == gpuTypeMI355X {
		arch = "gfx950"
	}
	return r.EnableWaveClock(path, arch)
}

func writeWaveClock(r *gpuruntime.Runtime) error {
	data, err := r.WaveClockReport()
	if err != nil {
		return err
	}
	file, err := os.OpenFile(waveClockOutput, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	return finishWaveClockFile(file, data)
}

// Only remove the file created by this invocation on a failed publication.
func finishWaveClockFile(file *os.File, data []byte) error {
	created, statErr := file.Stat()
	_, err := file.Write(append(data, '\n'))
	if err = errors.Join(err, file.Close()); err != nil && statErr == nil {
		if current, e := os.Lstat(file.Name()); e == nil && os.SameFile(created, current) {
			return errors.Join(err, os.Remove(file.Name()))
		}
	}
	return err
}
