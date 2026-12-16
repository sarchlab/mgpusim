package timingconfig

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/driver"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
)

func TestMI300XAtomicMode(t *testing.T) {
	for _, tc := range []struct {
		name             string
		devices          int
		migrate, packets bool
	}{
		{"single", 1, true, true},
		{"migrating", 2, true, false},
		{"fixed", 2, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := buildMigrationPlatform(t, "mi300x", func(b Builder) Builder {
				m := driver.DefaultPageMigrationSpec()
				if !tc.migrate {
					m.Policy = driver.PageMigrationNone
				}
				return b.WithNumGPUs(tc.devices).WithPageMigration(m)
			})
			verifyMI300XAtomicWiring(t, p, tc.devices, tc.packets)
		})
	}
}

func verifyMI300XAtomicWiring(t *testing.T, p migrationPlatform, devices int, packets bool) {
	t.Helper()
	var units, cus, controls int
	for _, c := range p.sim.Components() {
		switch c := c.(type) {
		case *scalaratomic.Comp:
			units++
			if (c.Spec.Wave.Width != 0) != packets || (len(c.Ports.Control) == 1) != packets ||
				(c.Resources.Directory != nil) != packets {
				t.Fatal("inconsistent service, directory and control port")
			}
		case *cu.Comp:
			cus++
			if (c.Spec.AtomicWindow > 0) != packets || (c.Resources.AtomicDirectory != nil) != packets ||
				c.Spec.CoherentScalar == "" {
				t.Fatal("CU packet mode does not match the service")
			}
		case *cp.Comp:
			controls++
			if (c.Spec.AtomicControl != "") != packets {
				t.Fatal("CP packet mode does not match the service")
			}
		}
	}
	if units != devices || controls != devices || cus == 0 {
		t.Fatalf("service/CP/CU counts %d/%d/%d", units, controls, cus)
	}
}
