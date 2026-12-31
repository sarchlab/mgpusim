//go:build !calibration

package sample

import (
	"flag"
	"testing"
)

func TestDefaultBuildHasNoCalibrationFlags(t *testing.T) {
	if flag.Lookup("wave-clock") != nil || flag.Lookup("report-wave-clock") != nil {
		t.Fatal("ordinary samples should not expose the calibration interface")
	}
}
