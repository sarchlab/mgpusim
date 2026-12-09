package lineadapter

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

const cache, host = messaging.RemotePort("MALL.Bottom"), messaging.RemotePort("DMA.ToMem")

// newUpperRig is an adapter on a 1 GHz clock between a cache of four lines
// and its memory. A fill takes a turn every nanosecond, three nanoseconds
// later when it replaces an unwritten line. The test plays the cache, a host
// that copies around it, and the memory.
func newUpperRig(t *testing.T, unwrittenEvery int) paceRig {
	t.Helper()
	spec := DefaultSpec()
	spec.Destination, spec.ReadIntervalPicoseconds = "HBM.Top", 1000
	spec.Upper, spec.UpperLines, spec.WriteBackPicoseconds = cache, 4, 3000
	spec.UpperUnwrittenEvery = unwrittenEvery
	var d *xcd.Directory
	s, c := newAdapterWithSpec(t, false, spec, func(s *sim.Simulation) Resources {
		d = xcd.NewDirectory(s, "XCDs", 2, 128, 128).WithPresence(64, 0)
		d.AddSlice(0, "X0.Bottom", "X0.Control")
		d.AddSlice(1, "X1.Bottom", "X1.Control")
		return Resources{Stores: d}
	})
	return paceRig{t, s, c, d}
}

// read and write deliver an access of src to the 64-byte line at address.
func (a paceRig) read(src messaging.RemotePort, address uint64) {
	a.c.Ports.Top.Deliver(messaging.Msg{ID: a.c.NewID(), Src: src,
		Payload: memprotocol.ReadReq{Address: address, AccessByteSize: 64}})
}

func (a paceRig) write(src messaging.RemotePort, address uint64) {
	a.c.Ports.Top.Deliver(messaging.Msg{ID: a.c.NewID(), Src: src,
		Payload: memprotocol.WriteReq{Address: address, Data: make([]byte, 64)}})
}

// fillTheCache gives the cache four lines: it writes lines 0 and 64 and reads
// lines 128 and 192.
func (a paceRig) fillTheCache() {
	a.t.Helper()
	a.write(cache, 0)
	a.write(cache, 64)
	a.read(cache, 128)
	a.read(cache, 192)
	a.expect(0, "wwr", 0, 64, 128)
	a.expect(1, "r", 192)
}

func TestAFillThatReplacesAnUnwrittenLineWaitsForItsWrite(t *testing.T) {
	a := newUpperRig(t, 0)
	a.fillTheCache()
	// Three more lines replace the oldest: the two unwritten lines, then
	// line 128. The fill of 256 waits 3 ns for its turn, the fill of 320 has
	// its turn 1 ns later and waits 3 ns, and the fill of 384 follows 1 ns
	// after that.
	a.read(cache, 256)
	a.read(cache, 320)
	a.read(cache, 384)
	a.expect(10, "")
	a.expect(12, "")
	a.expect(13, "r", 256)
	a.expect(16, "")
	a.expect(17, "r", 320)
	a.expect(18, "r", 384)
	if s := a.c.State; s.UpperCount != 4 || len(s.Unwritten) != 0 {
		t.Fatalf("the cache has %d lines, unwritten %v; want 4 and none", s.UpperCount, s.Unwritten)
	}
}

func TestCheckpointKeepsTheTurnsAndTheRecordOfTheCache(t *testing.T) {
	a := newUpperRig(t, 0)
	a.fillTheCache()
	a.read(cache, 256)
	a.read(cache, 320)
	a.expect(10, "")
	path := filepath.Join(t.TempDir(), "paced.zip")
	if err := a.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	b := newUpperRig(t, 0)
	if err := b.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b.c.State, a.c.State) {
		t.Fatalf("restored %+v, saved %+v", b.c.State, a.c.State)
	}
	// The restored adapter sends the two fills at their turns and knows that
	// the cache holds no unwritten line any more.
	b.expect(13, "r", 256)
	b.expect(17, "r", 320)
	b.read(cache, 384)
	b.expect(18, "r", 384)
}

func TestACopyAroundTheCacheTakesItsLineOutOfTheCache(t *testing.T) {
	a := newUpperRig(t, 0)
	a.fillTheCache()
	// The host writes line 0 and reads line 192. Neither takes a turn.
	a.write(host, 0)
	a.read(host, 192)
	a.expect(10, "wr", 0, 192)
	if s := a.c.State; s.UpperCount != 3 || s.Unwritten[0] || !s.Unwritten[64] {
		t.Fatalf("the cache has %d lines, unwritten %v; want 3 and line 64", s.UpperCount, s.Unwritten)
	}
	// The next fill takes the place of line 0. The one after it replaces
	// line 64 and waits.
	a.read(cache, 256)
	a.read(cache, 320)
	a.expect(20, "r", 256)
	a.expect(23, "")
	a.expect(24, "r", 320)
}

func TestAFetchForAStoreAddsNoLineToTheCache(t *testing.T) {
	a := newUpperRig(t, 0)
	// XCD 0 stores to the L2 line at 0, whose second half is the line at 64.
	a.d.Stores(0).StoreIssued(70)
	a.read(cache, 64)
	a.read(cache, 256)
	a.expect(0, "rr", 64, 256)
	if n := a.c.State.UpperCount; n != 1 {
		t.Fatalf("the cache has %d lines after a fetch for a store and a fill, want 1", n)
	}
	// The write of the stored line adds it, once.
	a.write(cache, 64)
	a.write(cache, 64)
	a.expect(1, "ww", 64, 64)
	if s := a.c.State; s.UpperCount != 2 || !s.Unwritten[64] {
		t.Fatalf("the cache has %d lines, unwritten %v; want 2 and line 64", s.UpperCount, s.Unwritten)
	}
}

func TestTheRecordCanStartWithAFullCache(t *testing.T) {
	a := newUpperRig(t, 2)
	// Every second of the four lines that the cache starts with is unwritten:
	// the second and the fourth fill wait.
	for line := uint64(0); line < 4; line++ {
		a.read(cache, line*64)
	}
	a.expect(0, "r", 0)
	a.expect(3, "")
	a.expect(4, "r", 64)
	a.expect(5, "r", 128)
	a.expect(8, "")
	a.expect(9, "r", 192)
	// The cache now holds the four lines that it read.
	a.read(cache, 256)
	a.expect(20, "r", 256)
}

func TestInvalidUpperCacheIsRejected(t *testing.T) {
	for _, change := range []func(*Spec){
		func(s *Spec) { s.UpperLines = -1 },
		func(s *Spec) { s.UpperUnwrittenEvery = -1 },
		func(s *Spec) { s.WriteBackPicoseconds = -1 },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("an invalid record of the cache above was accepted")
				}
			}()
			spec := DefaultSpec()
			spec.Destination = "HBM.Top"
			change(&spec)
			newAdapterWithSpec(t, false, spec, nil)
		}()
	}
}
