package xcd

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

func twoDies() *Directory {
	d := NewDirectory(sim.MakeBuilder().Build(), "XCDs", 2, 128, 128)
	d.AddSlice(0, "X0.Bottom", "X0.Control")
	d.AddSlice(1, "X1.Bottom", "X1.Control")
	return d
}

func TestRestoreWriteSetAcrossPrivateAndExternalWrites(t *testing.T) {
	d := twoDies()
	d.RecordFill("X0.Bottom", 0)
	d.RecordFill("X1.Bottom", 256)
	d.Take() // a kernel ends: both dies hold their line when the next one starts
	d.Record("X0.Bottom", 8)
	d.Record("X0.Bottom", 145)
	d.Record("X1.Bottom", 147)
	d.Record("RDMA", 256)
	var b bytes.Buffer
	if err := d.SaveCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	d = twoDies()
	if err := d.LoadCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	if !d.HasExternalWrites() {
		t.Fatal("restore lost the pending external acquire")
	}
	// Every die invalidates every written line, its own writes included.
	// Die 0 wrote line 0, which it held before, and line 128. Die 1 wrote
	// line 128 and held line 256, which only the peer GPU wrote.
	release := d.Take()
	for _, port := range []messaging.RemotePort{"X0.Control", "X1.Control"} {
		if !slices.Equal(release.Stale[port], []uint64{0, 128, 256}) {
			t.Fatalf("restored stale lines: %v", release.Stale)
		}
	}
	if !slices.Equal(release.Held, []int{1, 0}) || !slices.Equal(release.New, []int{1, 1}) ||
		!slices.Equal(release.Peer, []int{0, 1}) || d.HasExternalWrites() {
		t.Fatalf("restored evictions: %+v", release)
	}
}

func TestEvictionsCountWrittenSectorsOfHeldLines(t *testing.T) {
	d := twoDies().WithPresence(64, 0)
	expect := func(when string, held, fresh, peer []int) {
		t.Helper()
		release := d.Take()
		if !slices.Equal(release.Held, held) || !slices.Equal(release.New, fresh) || !slices.Equal(release.Peer, peer) {
			t.Fatalf("%s: evictions %v of held lines, %v of new lines, %v of peers' lines",
				when, release.Held, release.New, release.Peer)
		}
	}

	// Die 0 writes three sectors of lines it did not hold. Die 1 held line 0,
	// of which one sector was written; its copy of the unwritten line 512
	// stays.
	d.RecordFill("X1.Bottom", 0)
	d.RecordFill("X1.Bottom", 64)
	d.RecordFill("X1.Bottom", 512)
	d.Record("X0.Bottom", 64)
	d.Record("X0.Bottom", 256)
	d.Record("X0.Bottom", 320)
	expect("first kernel", []int{0, 0}, []int{3, 0}, []int{0, 1})

	// The evicted copies are gone. Die 0 reads line 0 and writes line 512,
	// which die 1 still holds.
	d.RecordFill("X0.Bottom", 0)
	d.Record("X0.Bottom", 512)
	expect("second kernel", []int{0, 0}, []int{1, 0}, []int{0, 1})

	// Die 0 now writes both sectors of line 0, which it has held since the
	// second kernel. Both dies write line 1024 for the first time.
	d.Record("X0.Bottom", 0)
	d.Record("X0.Bottom", 64)
	d.Record("X0.Bottom", 1024)
	d.Record("X1.Bottom", 1088)
	expect("third kernel", []int{2, 0}, []int{2, 2}, []int{0, 0})
	if release := d.Take(); len(release.Stale) != 0 {
		t.Fatalf("an empty fence released %v", release)
	}

	d.RecordFill("X1.Bottom", 0)
	d.Take()
	d.Cleared()
	d.Record("X0.Bottom", 0)
	expect("after a full invalidation", []int{0, 0}, []int{1, 0}, []int{0, 0})
}

// The private L2s drop the lines that a range intersects: the line of its
// first byte, and not the line that starts at its end. No die holds them
// afterwards, a die that reads or writes one again holds it again, and the
// lines next to the range stay held. The lines written before stay written:
// the next fence invalidates them everywhere.
func TestInvalidatedRangeForgetsItsHoldersAndKeepsItsWrites(t *testing.T) {
	d := twoDies()
	for _, line := range []uint64{0, 128, 256, 384} {
		d.RecordFill("X1.Bottom", line)
	}
	d.Record("X0.Bottom", 128)
	d.Record("X0.Bottom", 384)
	d.Invalidated(130, 384)
	d.Record("X0.Bottom", 0)
	d.Record("X0.Bottom", 256)
	release := d.Take()
	for _, port := range []messaging.RemotePort{"X0.Control", "X1.Control"} {
		if !slices.Equal(release.Stale[port], []uint64{0, 128, 256, 384}) {
			t.Fatalf("stale lines: %v", release.Stale)
		}
	}
	// Die 0 holds the lines it wrote, except line 128. Die 1 still holds the
	// lines 0 and 384.
	if !slices.Equal(release.New, []int{3, 0}) || !slices.Equal(release.Peer, []int{0, 2}) ||
		!slices.Equal(release.Held, []int{0, 0}) {
		t.Fatalf("evictions: %+v", release)
	}
}

// A private L2 replaces clean lines without telling the memory side, so each
// die is assumed to hold only its most recent fills.
func TestPresenceKeepsTheNewestLinesOfOneL2(t *testing.T) {
	d := twoDies().WithPresence(128, 2)
	for _, line := range []uint64{0, 128, 256} {
		d.RecordFill("X1.Bottom", line)
		d.RecordFill("X1.Bottom", line) // a repeated fill is one line
	}
	for _, line := range []uint64{0, 128, 256} {
		d.Record("RDMA", line)
	}
	if release := d.Take(); !slices.Equal(release.Peer, []int{0, 2}) {
		t.Fatalf("peer evictions: %v", release.Peer)
	}

	// Many fills and evictions keep the bookkeeping bounded and in fill order.
	for line := range uint64(5000) {
		d.RecordFill("X1.Bottom", line*128)
		if line%2 == 0 {
			d.Record("RDMA", line*128)
			d.Take()
		}
	}
	if kept, _ := d.holders[1].lines(); !slices.Equal(kept, []uint64{4997 * 128, 4999 * 128}) ||
		len(d.holders[1].order) > 1100 {
		t.Fatalf("kept %v in %d entries", kept, len(d.holders[1].order))
	}
}

func TestCheckpointRejectsAnotherDieCount(t *testing.T) {
	var b bytes.Buffer
	if err := twoDies().SaveCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	d := NewDirectory(sim.MakeBuilder().Build(), "XCDs", 3, 128, 128)
	if err := d.LoadCheckpoint(&b); err == nil {
		t.Fatal("loaded two presence sets into three dies")
	}
}

func TestControlPortsMustMatchRegisteredSlicesExactlyOnce(t *testing.T) {
	d := NewDirectory(sim.MakeBuilder().Build(), "Directory", 2, 128, 128)
	d.AddSlice(0, "a.Bottom", "a.Control")
	d.AddSlice(1, "b.Bottom", "b.Control")
	if err := d.ValidateControlPorts([]messaging.RemotePort{"b.Control", "a.Control"}); err != nil {
		t.Fatal(err)
	}
	for _, ports := range [][]messaging.RemotePort{
		{"a.Control", "a.Control"}, {"a.Control", "b.Control", "extra.Control"},
	} {
		if err := d.ValidateControlPorts(ports); err == nil {
			t.Fatalf("accepted %v", ports)
		}
	}
	d.AddSlice(0, "another.Bottom", "a.Control")
	if err := d.ValidateControlPorts([]messaging.RemotePort{"a.Control", "b.Control"}); err == nil {
		t.Fatal("accepted duplicate control port in the directory")
	}
}

func coldDies() *Directory {
	d := NewDirectory(sim.MakeBuilder().Build(), "XCDs", 2, 128, 128).WithPresence(64, 0)
	d.AddSlice(0, "X0.Bottom", "X0.Control")
	d.AddSlice(1, "X1.Bottom", "X1.Control")
	return d
}

func TestHostWrittenSectorsAreColdUntilAnXCDTouchesThem(t *testing.T) {
	d := coldDies()
	if d.TakeCold(0) {
		t.Fatal("a sector is cold before any host copy")
	}
	// A copy of 200 bytes at 100 touches the sectors at 64, 128, 192 and 256.
	d.HostWrote(100, 200)
	d.HostWrote(1<<20, 0)
	if d.TakeCold(0) || d.TakeCold(320) || d.TakeCold(1<<20) {
		t.Fatal("a sector outside the copy is cold")
	}
	// The first access of an XCD warms the sector.
	if !d.TakeCold(127) || d.TakeCold(64) {
		t.Fatal("the first access takes the cold sector, the second finds it warm")
	}
	var b bytes.Buffer
	if err := d.SaveCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	d = coldDies()
	if err := d.LoadCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	// A writeback of an XCD warms the sector it writes; a peer GPU's write does not.
	d.Record("X1.Bottom", 130)
	d.Record("RDMA", 200)
	if d.TakeCold(128) || !d.TakeCold(192) || !d.TakeCold(256) || d.TakeCold(256) {
		t.Fatal("cold sectors after the restore: want 192 and 256 only")
	}
	// A full invalidation of the L2s does not bring the data into the cache.
	d.HostWrote(4096, 64)
	d.Cleared()
	if !d.TakeCold(4096) {
		t.Fatal("a full invalidation warmed a host-written sector")
	}
	// A second copy makes a warm sector cold again.
	d.HostWrote(4096, 1)
	if !d.TakeCold(4100) {
		t.Fatal("a second host copy left the sector warm")
	}
}

func TestStoringLastsUntilTheWriteback(t *testing.T) {
	d := twoDies()
	if d.Storing(130) {
		t.Fatal("a line is stored before any store")
	}
	d.Stores(0).StoreIssued(130)
	d.Stores(1).StoreIssued(200)
	if !d.Storing(128) || !d.Storing(255) || d.Storing(0) || d.Storing(256) {
		t.Fatal("the stored line is the 128-byte line of the address")
	}
	// A peer GPU's write and another line's writeback leave the store.
	d.Record("RDMA", 128)
	d.Record("X0.Bottom", 0)
	if !d.Storing(128) {
		t.Fatal("an unrelated write ended the store")
	}
	var b bytes.Buffer
	if err := d.SaveCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	d = twoDies()
	if err := d.LoadCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	// The line is stored until both XCDs have written it back.
	d.Record("X0.Bottom", 192)
	if !d.Storing(128) {
		t.Fatal("the store of XCD 1 was lost")
	}
	d.Record("X1.Bottom", 128)
	if d.Storing(128) {
		t.Fatal("a written-back line is still stored")
	}
	d.Stores(1).StoreIssued(512)
	d.Cleared()
	if d.Storing(512) {
		t.Fatal("a full invalidation left a store")
	}
}
