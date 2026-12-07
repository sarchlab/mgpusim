package internal

import "testing"

// The buddy allocator halves the span of a device down to blocks of a page,
// which it can do for a span that is a power of two. For a span of 1 MiB and
// 256 bytes its lowest level has blocks of half a page, so the pages it hands
// out overlap: a limitation that predates the shared pages and that keeps the
// runtime from packing small allocations on such a device.
func TestBuddyBlocksAreWholePagesOnlyForAPowerOfTwoSpan(t *testing.T) {
	const log2PageSize = 12

	for _, tc := range []struct {
		name      string
		span      uint64
		wantBlock uint64
	}{
		{"a power of two", 1 << 20, 1 << log2PageSize},
		{"a page and 256 bytes more than a power of two", 1<<20 + 256, 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := newDeviceBuddyMemoryState(log2PageSize).(*deviceBuddyMemoryState)
			state.setStorageSize(tc.span)
			state.setInitialAddress(0)

			if got := state.sizeOfLevel(len(state.freeList) - 1); got != tc.wantBlock {
				t.Fatalf("the lowest level of a %d-byte span has blocks of %d bytes, want %d", tc.span, got, tc.wantBlock)
			}
		})
	}
}

// A buddy span smaller than a page has no block to hand out, whichever of
// its size and its address is set first, while a span of exactly one page
// has one block of that page. The small span keeps its address.
func TestABuddySpanSmallerThanAPageHasNoBlock(t *testing.T) {
	const log2PageSize = 12

	for _, sizeFirst := range []bool{true, false} {
		state := newDeviceBuddyMemoryState(log2PageSize).(*deviceBuddyMemoryState)
		if sizeFirst {
			state.setStorageSize(256)
			state.setInitialAddress(1 << 32)
		} else {
			state.setInitialAddress(1 << 32)
			state.setStorageSize(256)
		}

		if !state.noAvailablePAddrs() || state.getInitialAddress() != 1<<32 || state.getStorageSize() != 256 {
			t.Fatalf("a 256-byte buddy span (size first: %v) has a block, or lost its place", sizeFirst)
		}
	}

	state := newDeviceBuddyMemoryState(log2PageSize).(*deviceBuddyMemoryState)
	state.setStorageSize(1 << log2PageSize)
	state.setInitialAddress(1 << 32)

	if state.noAvailablePAddrs() || state.popNextAvailablePAddrs() != 1<<32 || !state.noAvailablePAddrs() {
		t.Fatal("a buddy span of one page does not have exactly one block, at its start")
	}
}
