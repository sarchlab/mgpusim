package cdna

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
)

func TestIndependentScalarSectorsOnlyOnMI300X(t *testing.T) {
	mi300x := MakeBuilder(Device{ISA: arch.CDNA3})
	mi355x := MakeBuilder(Device{ISA: arch.CDNA4})
	if !mi300x.atomicWaveSpec().IndependentScalarSectors || mi355x.atomicWaveSpec().IndependentScalarSectors {
		t.Fatal("unexpected scalar refresh policy")
	}
}

// Both devices use this cache geometry for the address mapping tests.
func testBuilder() Builder {
	return MakeBuilder(Device{ISA: arch.CDNA3, L2CacheSize: 4 * mem.MB})
}
