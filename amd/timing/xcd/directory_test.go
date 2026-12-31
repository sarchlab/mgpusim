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

func TestLocalInstructionReadRequiresSameDieSliceAndReader(t *testing.T) {
	d := twoDies()
	d.AddInstructionSource(1, "Inst")
	d.AddWriter(1, "L1.Through")
	for _, tc := range []struct {
		slice, source messaging.RemotePort
		want          bool
	}{
		{"X1.Bottom", "Inst", true},
		{"X0.Bottom", "Inst", false},
		{"X1.Bottom", "Unknown", false},
		{"Unknown", "Inst", false},
		{"L1.Through", "Inst", false},
	} {
		if got := d.LocalInstructionRead(tc.slice, tc.source); got != tc.want {
			t.Errorf("LocalInstructionRead(%q, %q) = %t, want %t", tc.slice, tc.source, got, tc.want)
		}
	}
}

func TestInstructionSourceRejectsInvalidRegistration(t *testing.T) {
	for _, tc := range []struct {
		die  int
		port messaging.RemotePort
	}{
		{-1, "Inst"}, {2, "Inst"}, {0, ""}, {1, "Taken"},
	} {
		d := twoDies()
		d.AddInstructionSource(0, "Taken")
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("accepted instruction source %q on XCD %d", tc.port, tc.die)
				}
			}()
			d.AddInstructionSource(tc.die, tc.port)
		}()
	}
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

func TestThroughWriterSharesSliceOwnership(t *testing.T) {
	d := twoDies().WithPresence(64, 0)
	d.AddWriter(1, "L1.Through")
	d.RecordFill("X0.Bottom", 0)
	d.Record("L1.Through", 64)
	d.Record("X1.Bottom", 64)
	if d.HasExternalWrites() {
		t.Fatal("local SC1 publication must not trigger an RDMA acquire")
	}
	if err := d.ValidateControlPorts([]messaging.RemotePort{"X0.Control", "X1.Control"}); err != nil {
		t.Fatal(err)
	}
	r := d.Take()
	if !slices.Equal(r.New, []int{0, 1}) || !slices.Equal(r.Peer, []int{1, 0}) {
		t.Fatalf("duplicate publication changed the sector counts: %+v", r)
	}
}

func TestPeerFillAfterPublicationStillInvalidates(t *testing.T) {
	d := twoDies().WithPresence(64, 0)
	d.AddWriter(0, "X0.Through")
	d.RecordFill("X1.Bottom", 0)
	d.Take()
	d.RecordFill("X1.Bottom", 128)
	for _, line := range []uint64{0, 128, 256} {
		d.Record("X0.Through", line)
		d.RecordFill("X1.Bottom", line)
		d.Record("X0.Bottom", line) // writeback of the published data
	}

	// Only the first two lines could have an old copy on die 1. Both
	// dies must still invalidate every line, including the last one.
	r := d.Take()
	if !slices.Equal(r.Peer, []int{0, 2}) || !slices.Equal(r.New, []int{3, 0}) {
		t.Fatalf("evictions: %+v", r)
	}
	for _, port := range []messaging.RemotePort{"X0.Control", "X1.Control"} {
		if !slices.Equal(r.Stale[port], []uint64{0, 128, 256}) {
			t.Fatalf("stale lines: %v", r.Stale)
		}
	}
}

func TestPartialPublicationAcrossCheckpoint(t *testing.T) {
	makeDirectory := func() *Directory {
		d := twoDies().WithPresence(64, 0)
		d.AddWriter(0, "X0.Through")
		return d
	}
	d := makeDirectory()
	for line := uint64(0); line < 6*128; line += 128 {
		d.Record("X0.Through", line)
		d.RecordFill("X1.Bottom", line)
	}
	var b bytes.Buffer
	if err := d.SaveCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	d = makeDirectory()
	if err := d.LoadCheckpoint(&b); err != nil {
		t.Fatal(err)
	}
	// The first sector's matching L2 writeback preserves the publication.
	// A later write of the other sector, a new publication and an external
	// write each leave one stale sector. A reader that writes is a writer.
	d.Record("X0.Bottom", 0)
	d.Record("X0.Bottom", 128+64)
	d.Record("X0.Through", 256)
	d.Record("RDMA", 384)
	d.Record("X1.Bottom", 512)
	d.Record("X0.Bottom", 640)
	d.Record("X0.Bottom", 640)
	r := d.Take()
	if !slices.Equal(r.Peer, []int{0, 4}) || !slices.Equal(r.New, []int{7, 1}) {
		t.Fatalf("restored evictions: %+v", r)
	}
	d.RecordFill("X1.Bottom", 0)
	d.Record("X0.Bottom", 0)
	if got := d.Take().Peer[1]; got != 1 {
		t.Fatalf("publication leaked past fence: %d", got)
	}
}

func TestPublishedFillReplacesOldestLine(t *testing.T) {
	d := twoDies().WithPresence(64, 1)
	d.AddWriter(0, "X0.Through")
	d.RecordFill("X1.Bottom", 0)
	d.Record("X0.Through", 128)
	d.RecordFill("X1.Bottom", 128)
	d.Record("X0.Bottom", 0)
	if got := d.Take().Peer[1]; got != 0 {
		t.Fatalf("reader still held the older line: %d", got)
	}
}

func TestWritebackBeforeThroughAcknowledgment(t *testing.T) {
	d := twoDies().WithPresence(64, 0)
	d.AddWriter(0, "X0.Through")
	d.Record("X0.Bottom", 0)
	d.RecordFill("X1.Bottom", 0)
	d.Record("X0.Through", 0)
	// Only a fill after the SC1 acknowledgment counts as fresh.
	d.Record("X0.Bottom", 128)
	d.Record("X0.Through", 128)
	d.RecordFill("X1.Bottom", 128)
	r := d.Take()
	if !slices.Equal(r.Peer, []int{0, 1}) || !slices.Equal(r.New, []int{2, 0}) ||
		!slices.Equal(r.Stale["X1.Control"], []uint64{0, 128}) {
		t.Fatalf("reversed acknowledgments: %+v", r)
	}
}
