// Package emu provides functional GCN3 and CDNA3 execution.
//
// A functional GPU uses one emulation CU. Each runnable wave executes at
// most 65,536 instructions per pass, including instructions across barrier
// rounds. Long-running groups yield with their register files and shared
// LDS preserved in checkpointable state. Other groups can then run, for
// example to publish a reduction flag observed by a polling wave.
//
// The CU admits whole groups in FIFO order and retains at most 256 waves.
// Waiting for a producer beyond the resident window can still deadlock.
// These limits govern functional scheduling only. Timing mode uses the
// separate timing/cu implementation.
package emu
