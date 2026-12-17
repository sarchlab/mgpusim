package trace

import "strings"

// SharedMemBanks is the number of shared-memory banks of an SM; each bank
// delivers one 4-byte word per cycle.
const SharedMemBanks = 32

// IsSharedMemOpcode reports whether a SASS opcode accesses shared memory.
func IsSharedMemOpcode(op string) bool {
	return strings.HasPrefix(op, "LDS") || strings.HasPrefix(op, "STS") ||
		strings.HasPrefix(op, "ATOMS")
}

// SharedWavefronts returns how many bank cycles a warp-wide shared-memory
// access needs: each thread touches width bytes from its address, and a bank
// serves one distinct 4-byte word per cycle (threads reading the same word
// share it). The result is at least 1.
func SharedWavefronts(addrs []uint64, width int) int {
	words := uint64(max((width+3)/4, 1))

	var perBank [SharedMemBanks][]uint64 // distinct words seen in each bank

	most := 1

	for _, a := range addrs {
		for w := range words {
			word := a/4 + w
			bank := word % SharedMemBanks

			if !containsWord(perBank[bank], word) {
				perBank[bank] = append(perBank[bank], word)
				most = max(most, len(perBank[bank]))
			}
		}
	}

	return most
}

func containsWord(words []uint64, w uint64) bool {
	for _, x := range words {
		if x == w {
			return true
		}
	}

	return false
}

// SharedAtomicWavefronts returns how many bank cycles a warp-wide shared
// atomic needs: atomics to one bank are applied one thread at a time, even
// when the threads hit the same word (unlike loads, which share it).
func SharedAtomicWavefronts(addrs []uint64) int {
	var perBank [SharedMemBanks]int

	most := 1

	for _, a := range addrs {
		bank := (a / 4) % SharedMemBanks
		perBank[bank]++
		most = max(most, perBank[bank])
	}

	return most
}
