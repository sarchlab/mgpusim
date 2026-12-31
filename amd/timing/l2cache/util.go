package l2cache

import (
	"github.com/sarchlab/akita/v5/sim/messaging"
)

func getCacheLineID(
	addr uint64,
	blockSizeAsPowerOf2 uint64,
) (cacheLineID, offset uint64) {
	mask := uint64(0xffffffffffffffff << blockSizeAsPowerOf2)
	cacheLineID = addr & mask
	offset = addr & ^mask

	return
}

func bankID(setID, wayID, wayAssociativity, numBanks int) int {
	return (setID*wayAssociativity + wayID) % numBanks
}

func clearPort(p messaging.Port) {
	for {
		_, ok := p.RetrieveIncoming()
		if !ok {
			return
		}
	}
}
