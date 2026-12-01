package cu

// Coalescer can generate memory access instructions from instruction, register
// values.
type coalescer interface {
	// zeroLanes contains active, out-of-range load lanes that require zero writeback.
	generateMemTransactions(wf *Wavefront) (requests []VectorMemAccessInfo, zeroLanes uint64)
}
