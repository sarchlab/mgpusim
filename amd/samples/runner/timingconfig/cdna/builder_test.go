package cdna

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
)

// Both devices use this cache geometry for the address mapping tests.
func testBuilder() Builder {
	return MakeBuilder(Device{ISA: arch.CDNA3, L2CacheSize: 4 * mem.MB})
}
