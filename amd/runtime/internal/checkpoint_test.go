package internal

import (
	"bytes"
	"reflect"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/modeling"
)

func TestAllocatorCheckpointPreservesAllocationAndFreeOrder(t *testing.T) {
	for _, buddy := range []bool{false, true} {
		name := "regular"
		if buddy {
			name = "buddy"
		}
		t.Run(name, func(t *testing.T) {
			checkAllocatorContinuation(t, buddy)
		})
	}
}

func checkAllocatorContinuation(t *testing.T, buddy bool) {
	t.Helper()
	table, original, devices := checkpointAllocator(buddy)
	block := original.Allocate(1, 3*4096, 1)
	original.Allocate(1, 5*4096, 2)
	original.Allocate(1, 4096, 3)
	original.Free(1, block, 4096) // Preserve a partly freed buddy block's shared tracker.
	var data bytes.Buffer
	if err := modeling.WriteCheckpoint(&data, SnapshotAllocator(original, devices), nil); err != nil {
		t.Fatal(err)
	}
	var saved AllocatorState
	if err := modeling.ReadCheckpoint(&data, &saved, nil); err != nil {
		t.Fatal(err)
	}
	restoredTable := vm.NewPageTable(12)
	var tableData bytes.Buffer
	if err := table.SaveCheckpoint(&tableData); err != nil {
		t.Fatal(err)
	}
	if err := restoredTable.LoadCheckpoint(&tableData); err != nil {
		t.Fatal(err)
	}
	restored, restoredDevices, err := RestoreAllocator(saved, restoredTable)
	if err != nil {
		t.Fatal(err)
	}
	if restoredDevices[3].ActualGPUs[0] != restoredDevices[1] {
		t.Fatal("unified GPU lost shared device identity")
	}
	for _, allocator := range []MemoryAllocator{original, restored} {
		allocator.Free(1, block+4096, 4096)
		allocator.Free(1, block+8192, 4096)
	}
	for _, request := range []struct {
		size   uint64
		device int
	}{{7 * 4096, 1}, {4096, 3}, {2 * 4096, 2}, {4096, 3}} {
		want := original.Allocate(1, request.size, request.device)
		got := restored.Allocate(1, request.size, request.device)
		if got != want {
			t.Fatalf("virtual allocation changed: %x != %x", got, want)
		}
		for offset := uint64(0); offset < request.size; offset += 4096 {
			a, aok := table.Find(1, want+offset)
			b, bok := restoredTable.Find(1, got+offset)
			if !aok || !bok || a != b {
				t.Fatalf("physical placement changed: %+v != %+v", a, b)
			}
		}
	}
	if !reflect.DeepEqual(SnapshotAllocator(original, devices), SnapshotAllocator(restored, restoredDevices)) {
		t.Fatal("allocator metadata diverged after continuation")
	}
}

func checkpointAllocator(buddy bool) (*vm.PageTable, MemoryAllocator, []*Device) {
	table := vm.NewPageTable(12)
	original := NewMemoryAllocator(table, 12)
	var devices []*Device
	for id := 0; id < 3; id++ {
		var memory DeviceMemoryState = newDeviceRegularMemoryState(12)
		if buddy {
			memory = newDeviceBuddyMemoryState(12)
		}
		d := &Device{
			ID:         id,
			Type:       DeviceTypeGPU,
			MemState:   memory,
			Properties: DeviceProperties{DRAMSize: 1 << 20},
		}
		d.SetTotalMemSize(1 << 20)
		original.RegisterDevice(d)
		devices = append(devices, d)
	}
	unified := &Device{
		ID:            3,
		Type:          DeviceTypeUnifiedGPU,
		MemState:      newDeviceRegularMemoryState(12),
		UnifiedGPUIDs: []int{1, 2},
		ActualGPUs:    []*Device{devices[1], devices[2]},
	}
	original.RegisterDevice(unified)
	devices = append(devices, unified)
	return table, original, devices
}

func TestFreePageRunsPreserveFragmentedQueue(t *testing.T) {
	const step = uint64(4096)
	pages := []uint64{8 * step, 9 * step, 10 * step, 2 * step, 6 * step, 7 * step, step}
	runs := pageRuns(pages, 12)
	if len(runs) != 4 {
		t.Fatalf("got %d runs: %v", len(runs), runs)
	}
	restored, err := expandPageRuns(MemoryState{Log2PageSize: 12, StorageSize: 16 * step, AvailableRuns: runs})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(pages, restored) {
		t.Fatalf("queue changed: %v", restored)
	}
	// Saving does not alias a live queue that can subsequently be reused.
	pages[0] = 0
	if runs[0].Start != 8*step {
		t.Fatal("snapshot aliases queue")
	}
}

func TestFreePageRunsRejectInvalidRanges(t *testing.T) {
	for _, run := range []PageRun{{0, 0}, {1, 1}, {0, 17}, {16 * 4096, 1}, {15 * 4096, 2}, {^uint64(0) - 4095, 2}} {
		_, err := expandPageRuns(MemoryState{Log2PageSize: 12, StorageSize: 16 * 4096, AvailableRuns: []PageRun{run}})
		if err == nil {
			t.Fatalf("accepted invalid run: %v", run)
		}
	}
}

func TestFreePageRunsCompactIdleDevice(t *testing.T) {
	pages := make([]uint64, 1<<20)
	for i := range pages {
		pages[i] = uint64(i) * 4096
	}
	runs := pageRuns(pages, 12)
	if !reflect.DeepEqual(runs, []PageRun{{0, 1 << 20}}) {
		t.Fatalf("idle device did not compact: %d runs", len(runs))
	}
}

func TestFreePageRunsRejectOverlap(t *testing.T) {
	for _, runs := range [][]PageRun{{{0, 2}, {4096, 2}}, {{0, 1}, {0, 1}}} {
		if _, err := expandPageRuns(MemoryState{Log2PageSize: 12, StorageSize: 16 * 4096, AvailableRuns: runs}); err == nil {
			t.Fatal("overlapping runs accepted")
		}
	}
}

// A span of a page and a byte has one frame, at its start; the partial page
// after it is not a frame. A state saved by this executable restores the one
// frame. A state saved by an older executable, which listed the partial page
// as a free frame, restores without it: alone in a run the partial page
// drops out, at the end of a run it is cut off.
func TestFreePageRunsDropThePartialLastPage(t *testing.T) {
	memory := &deviceMemoryStateImpl{log2PageSize: 12, storageSize: 4097}
	memory.setInitialAddress(17)
	if memory.popNextAvailablePAddrs() != 17 || !memory.noAvailablePAddrs() {
		t.Fatal("a span of a page and a byte does not have exactly the frame at its start")
	}

	memory.setInitialAddress(17)
	restored, err := loadMemory(saveMemory(memory))
	if err != nil {
		t.Fatal(err)
	}
	if restored.popNextAvailablePAddrs() != 17 || !restored.noAvailablePAddrs() {
		t.Fatal("the saved frame did not restore alone")
	}

	older := MemoryState{Log2PageSize: 12, InitialAddress: 17, StorageSize: 4097}
	for _, tc := range []struct {
		name string
		runs []PageRun
		want []uint64
	}{
		{"the partial page after the frame", []PageRun{{17, 2}}, []uint64{17}},
		{"the partial page alone", []PageRun{{17 + 4096, 1}}, nil},
		{"the frame after the partial page", []PageRun{{17 + 4096, 1}, {17, 1}}, []uint64{17}},
	} {
		older.AvailableRuns = tc.runs
		pages, err := expandPageRuns(older)
		if err != nil || !slices.Equal(pages, tc.want) {
			t.Fatalf("%s restored %v, %v; want %v", tc.name, pages, err, tc.want)
		}
	}

	// Two frames in a span with room for one frame and a partial page are
	// not a partial page: the run is invalid.
	older.AvailableRuns = []PageRun{{17 + 4096, 2}}
	if _, err := expandPageRuns(older); err == nil {
		t.Fatal("a run past the partial page was accepted")
	}
}

// A page that an older executable mapped at the partial frame ending a span
// is restored as it was, outside the free frames. When it is freed, the frame
// is not listed again: it would reach into the next device. Frames within the
// span are listed again as always.
func TestAFreedPartialFrameIsNotListedAgain(t *testing.T) {
	restored, err := loadMemory(MemoryState{Log2PageSize: 12, InitialAddress: 0, StorageSize: 4097})
	if err != nil {
		t.Fatal(err)
	}
	restored.addSinglePAddr(4096)
	if !restored.noAvailablePAddrs() {
		t.Fatal("the freed partial frame was listed again")
	}
	restored.addSinglePAddr(0)
	if restored.noAvailablePAddrs() || restored.popNextAvailablePAddrs() != 0 {
		t.Fatal("a freed whole frame was not listed again")
	}

	memory := &deviceMemoryStateImpl{log2PageSize: 12, storageSize: 4097}
	memory.setInitialAddress(17)
	memory.popNextAvailablePAddrs()
	memory.addSinglePAddr(17 + 4096)
	memory.addSinglePAddr(17 + 8192)
	memory.addSinglePAddr(1)
	if !memory.noAvailablePAddrs() {
		t.Fatal("a frame outside the whole frames of the span was listed")
	}
}

// A buddy span smaller than a page has no block. The allocator of an older
// executable gave it a root block and saved it as free: the restore drops the
// block and keeps the size and the place of the span. A saved block in use
// on such a span maps the next device's memory and is refused.
func TestARestoredBuddySpanSmallerThanAPageHasNoBlock(t *testing.T) {
	state := newDeviceBuddyMemoryState(12)
	state.setStorageSize(256)
	state.setInitialAddress(1 << 20)

	saved := saveMemory(state)
	saved.FreeLists = [][]uint64{{1 << 20}}

	restored, err := loadMemory(saved)
	if err != nil {
		t.Fatal(err)
	}
	if !restored.noAvailablePAddrs() || restored.getInitialAddress() != 1<<20 || restored.getStorageSize() != 256 {
		t.Fatal("a historical root of a 256-byte buddy span restored as a block, or the span moved")
	}

	saved.FreeLists = nil
	saved.Trackers = map[uint64]BlockTrackerState{1 << 20: {NumPages: 1, InitialAddress: 1 << 20}}
	saved.PageToBlock = map[uint64]uint64{1 << 20: 1 << 20}
	if _, err := loadMemory(saved); err == nil {
		t.Fatal("a block in use on a 256-byte buddy span was restored")
	}
}

// A state restores exactly in the executable that saved it, however large
// its pages: with pages of 2^62 bytes and a span of three pages and a byte,
// which ends within a page of the top of the address space, the three frames
// come back.
func TestFreePageRunsRestoreFramesNearTheTopOfTheAddressSpace(t *testing.T) {
	const step = uint64(1) << 62

	memory := &deviceMemoryStateImpl{log2PageSize: 62, storageSize: 3*step + 1}
	memory.setInitialAddress(0)

	saved := saveMemory(memory)
	if !reflect.DeepEqual(saved.AvailableRuns, []PageRun{{0, 3}}) {
		t.Fatalf("saved runs %v, want the three frames in one run", saved.AvailableRuns)
	}

	restored, err := loadMemory(saved)
	if err != nil {
		t.Fatal(err)
	}

	for want := uint64(0); want < 3*step; want += step {
		if restored.noAvailablePAddrs() || restored.popNextAvailablePAddrs() != want {
			t.Fatalf("the frame at %#x did not restore in order", want)
		}
	}

	if !restored.noAvailablePAddrs() {
		t.Fatal("a frame beyond the three restored")
	}
}

// A span that is a multiple of the page size saves and restores every frame
// in order, with the same head: no frame appears or disappears.
func TestFreePageRunsRestoreAWholeSpanUnchanged(t *testing.T) {
	memory := &deviceMemoryStateImpl{log2PageSize: 12, storageSize: 1<<20 + 256}
	memory.setInitialAddress(0)
	memory.popNextAvailablePAddrs() // the null frame
	restored, err := loadMemory(saveMemory(memory))
	if err != nil {
		t.Fatal(err)
	}
	frames := 0
	for !memory.noAvailablePAddrs() {
		if got, want := restored.popNextAvailablePAddrs(), memory.popNextAvailablePAddrs(); got != want {
			t.Fatalf("page order: %d != %d", got, want)
		}
		frames++
	}
	if frames != 255 || !restored.noAvailablePAddrs() {
		t.Fatalf("%d frames restored and more left: %v; want the 255 whole frames after the null frame",
			frames, !restored.noAvailablePAddrs())
	}
}
