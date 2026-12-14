package cu

// zeroWords holds the active lane mask for each out-of-bounds component.
type zeroWords [4]uint64

func (z zeroWords) validWords(words, lane int) int {
	for words > 0 && laneMasked(z[words-1], uint(lane)) {
		words--
	}
	return words
}

// Coalescer can generate memory access instructions from instruction, register
// values.
type coalescer interface {
	// zeroLanes contains active, out-of-range load lanes that require zero writeback.
	generateMemTransactions(wf *Wavefront) (requests []VectorMemAccessInfo, zeroLanes zeroWords)
}
