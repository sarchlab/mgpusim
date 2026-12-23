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

func TestPublishedStoresRequireExplicitMI300XGeometry(t *testing.T) {
	b := testBuilder()
	if b.trackPublishedStores() {
		t.Fatal("custom device must opt in")
	}
	b.device.TrackPublishedStores = true
	if !b.trackPublishedStores() {
		t.Fatal("standard MI300X geometry must support publication tracking")
	}
	b.device.ISA = arch.CDNA4
	if b.trackPublishedStores() {
		t.Fatal("unvalidated CDNA4 configuration")
	}
	b.device.ISA, b.log2MemoryBankInterleavingSize = arch.CDNA3, 6
	if b.trackPublishedStores() {
		t.Fatal("both sectors must share one MALL interface")
	}
}
