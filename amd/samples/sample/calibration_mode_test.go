package sample

import (
	"database/sql"
	"flag"
	"strings"
	"testing"
)

// Copy the real runner flags into an unparsed set so that flag.Visit only
// sees options explicitly set by this case, including negative overrides.
func calibrationConfig(t *testing.T, args string) Config {
	t.Helper()
	old := flag.CommandLine
	flags := flag.NewFlagSet("sample", flag.ContinueOnError)
	for _, name := range []string{
		"timing", "arch", "gpu", "disable-rtm", "metric-file-name",
		"calibration-mode", "mi300x-xcd-skew", "instruction-translation-probe",
	} {
		f := old.Lookup(name)
		reset := func() {
			if err := f.Value.Set(f.DefValue); err != nil {
				t.Errorf("restoring -%s: %v", name, err)
			}
		}
		reset()
		t.Cleanup(reset)
		flags.Var(f.Value, name, f.Usage)
	}
	flag.CommandLine = flags
	t.Cleanup(func() { flag.CommandLine = old })
	if err := flags.Parse(strings.Fields(args)); err != nil {
		t.Fatal(err)
	}
	return ParseConfig()
}

func TestCalibrationModeOverrides(t *testing.T) {
	for _, tc := range []struct {
		args        string
		skew, probe bool
	}{
		{"-gpu=mi300x", false, false},
		{"-gpu=mi355x", false, false},
		{"-mi300x-xcd-skew", true, false},
		{"-instruction-translation-probe", false, true},
		{"-calibration-mode", true, true},
		{"-arch=cdna4 -calibration-mode", false, true},
		{"-calibration-mode -mi300x-xcd-skew=false", false, true},
		{"-instruction-translation-probe=false -calibration-mode", true, false},
		{"-gpu=mi355x -calibration-mode -instruction-translation-probe=false", false, false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			c := calibrationConfig(t, "-timing "+tc.args)
			if c.MI300XXCDSkew != tc.skew || c.InstructionTranslationProbe != tc.probe || c.MI300XProfilerPass {
				t.Fatalf("unexpected timing settings %+v", c)
			}
		})
	}
}

func TestCalibrationModeRejectsUnsupportedTargets(t *testing.T) {
	for _, args := range []string{
		"-calibration-mode", "-timing -gpu=r9nano -calibration-mode",
		"-timing -gpu=waferscale -instruction-translation-probe",
		"-timing -gpu=mi355x -calibration-mode -mi300x-xcd-skew",
	} {
		t.Run(args, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("accepted unsupported calibration flags")
				}
			}()
			calibrationConfig(t, args)
		})
	}
}

func TestCalibrationModeRecording(t *testing.T) {
	for _, tc := range []struct {
		gpu               string
		cus, first, reuse int
	}{
		{"mi300x", 304, 2360, 560},
		{"mi355x", 256, 0, 0},
	} {
		t.Run(tc.gpu, func(t *testing.T) {
			t.Chdir(t.TempDir())
			c := calibrationConfig(t, "-timing -gpu="+tc.gpu+" -calibration-mode -disable-rtm -metric-file-name=run")
			_, _, finish := c.Build()
			if err := finish(); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", "file:run.sqlite3?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var cus, first, reuse int
			err = db.QueryRowContext(t.Context(), `
				SELECT count(*) FROM akita$component_spec WHERE Type='cu.Spec'
				 AND json_extract(Spec,'$.instruction_translation.page_bits')=21
				 AND json_extract(Spec,'$.instruction_translation.region_cycles')=100
				 AND json_extract(Spec,'$.instruction_translation.window_cycles')=635
				 AND json_extract(Spec,'$.instruction_translation.only_partial_windows')=1`).Scan(&cus)
			if err != nil || cus != tc.cus {
				t.Fatalf("CU timing recorded on %d/%d CUs, err=%v", cus, tc.cus, err)
			}
			err = db.QueryRowContext(t.Context(), `
				SELECT max(json_extract(Spec,'$.first_delay_ns')), max(json_extract(Spec,'$.reuse_delay_ns'))
				FROM akita$component_spec WHERE Type='hws.Spec'`).Scan(&first, &reuse)
			if err != nil || first != tc.first || reuse != tc.reuse {
				t.Fatalf("XCD maximum delays %d/%d ns, err=%v", first, reuse, err)
			}
		})
	}
}
