package xcd

import (
	"fmt"
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// The MALL interface cannot distinguish a private copy of a published
// store from a later modification by the same XCD. Track that distinction
// from issue through both replies. A conflict disables the line until
// the next full fence. No cache data or tag contents are inspected.
type storeHistory struct {
	epoch   uint64
	limit   int
	pages   map[uint64]uint64 // two bits per physical 128 B line, 32 lines per entry
	waiting map[uint64]pendingStore
}

// Keep request identities only while awaiting the two replies. A
// confirmed line already has its source in the publication directory.
type pendingStore struct {
	Source    uint64 `json:"source"`
	LocalID   uint64 `json:"local_id"`
	ThroughID uint64 `json:"through_id"`
	Sectors   uint8  `json:"sectors"`
}

func (p pendingStore) valid() bool {
	return p.Source != 0 && p.LocalID != 0 && p.ThroughID != 0 && p.LocalID != p.ThroughID && p.Sectors <= 3
}

const (
	untouched uint64 = iota
	pending
	confirmed
	blocked
)

// TrackPublishedStores requires every private data writer to participate
// in BeginStore or BlockStore. Bound both the pending lines and the pages
// of history by the number of L2 lines. Never replace a conflict marker.
func (d *Directory) TrackPublishedStores() {
	if d.lineBytes != 128 || d.sectorBytes != 64 || d.holders[0].capacity == 0 {
		panic("published stores require bounded 128 B L2s with 64 B sectors")
	}
	d.stores = storeHistory{limit: len(d.holders) * d.holders[0].capacity, epoch: 1,
		pages: make(map[uint64]uint64), waiting: make(map[uint64]pendingStore)}
}

func (d *Directory) restoreStores(state *checkpoint) error {
	s := storeHistory{limit: d.stores.limit, epoch: state.StoreEpoch, pages: state.StorePages, waiting: state.Pending}
	if len(s.pages) > s.limit || len(s.waiting) > s.limit {
		return fmt.Errorf("checkpoint exceeds the store history capacity")
	}
	if s.limit == 0 {
		return nil
	}
	for addr, p := range s.waiting {
		if addr%128 != 0 || s.state(addr) != pending || !p.valid() || d.writerMask(p.Source) == 0 {
			return fmt.Errorf("invalid pending publication at %#x", addr)
		}
	}
	if s.pages == nil {
		s.pages = make(map[uint64]uint64)
	}
	if s.waiting == nil {
		s.waiting = make(map[uint64]pendingStore)
	}
	d.stores = s
	return nil
}

func (s *storeHistory) reset() {
	if s.limit > 0 {
		s.epoch++
		clear(s.pages)
		clear(s.waiting)
	}
}

func (s *storeHistory) state(addr uint64) uint64 {
	return s.pages[addr/4096] >> (2 * (addr / 128 % 32)) & 3
}

func (s *storeHistory) set(addr, state uint64) bool {
	page, shift := addr/4096, 2*(addr/128%32)
	value, ok := s.pages[page]
	if !ok && len(s.pages) >= s.limit {
		return false
	}
	s.pages[page] = value&^(3<<shift) | state<<shift
	if state != pending && value>>shift&3 == pending {
		delete(s.waiting, addr/128*128)
	}
	return true
}

// BlockStore disqualifies a line at issue of an ordinary store or at
// admission of a real L2 eviction, before its first lower reply.
func (d *Directory) BlockStore(address uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stores.set(address, blocked)
}

// BeginStore observes a device-scope publication before either copy leaves
// the vector L1. Only a full overwrite from the same Through port can replace
// a confirmed publication. Neither version is eligible while replies are due.
func (d *Directory) BeginStore(w memprotocol.WriteReq, src messaging.RemotePort, localID, throughID uint64) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.stores
	p := pendingStore{Source: d.writers[src].source, LocalID: localID, ThroughID: throughID}
	prior := s.state(w.Address)
	eligible := prior == untouched || prior == confirmed && d.singlePublisher(w.Address) == p.Source
	if !p.valid() || w.PID != 0 || w.Address%128 != 0 || len(w.Data) != 128 || w.DirtyMask != nil ||
		len(s.waiting) >= s.limit || !eligible {
		s.set(w.Address, blocked)
		return 0
	}
	if !s.set(w.Address, pending) {
		return 0
	}
	s.waiting[w.Address] = p
	return s.epoch
}

func (s *storeHistory) ackSector(address, source, parent uint64) bool {
	line := address / 128 * 128
	p, ok := s.waiting[line]
	bit := uint8(1) << ((address - line) / 64)
	if !ok || address%64 != 0 || p.Source != source || p.ThroughID != parent || p.Sectors&bit != 0 {
		return false
	}
	p.Sectors |= bit
	s.waiting[line] = p
	return true
}

func (d *Directory) singlePublisher(address uint64) uint64 {
	sector := address / 64
	source := d.published[sector].Writer
	writer := d.writerMask(source)
	if writer == 0 || source != d.published[sector+1].Writer || d.modified[address] != writer {
		return 0
	}
	return source
}

// ConfirmStore runs only after both the local and shared acknowledgements
// of the packet that began the publication. A late reply cannot certify a
// new use of the same physical address.
func (d *Directory) ConfirmStore(address, epoch, localID uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.stores
	if epoch == 0 || epoch != s.epoch || s.state(address) != pending {
		return
	}
	p, ok := s.waiting[address]
	if !ok || p.LocalID != localID || p.Sectors != 3 || d.singlePublisher(address) != p.Source {
		s.set(address, blocked)
		return
	}
	s.set(address, confirmed)
}

// TracksSlice reports whether src is a private L2 writeback port on a
// device that observes stores. The port registration is fixed at build time.
func (d *Directory) TracksSlice(src messaging.RemotePort) bool {
	port, ok := d.writers[src]
	return d.stores.limit > 0 && ok && port.source == 0
}

// RetirePublished consumes a full, unchanged writeback from the sole
// publishing XCD. Preserve both directory acknowledgements under the same
// lock as the ownership check.
func (d *Directory) RetirePublished(src messaging.RemotePort, w memprotocol.WriteReq) bool {
	if d.stores.limit == 0 || w.PID != 0 || w.Address%128 != 0 || len(w.Data) != 128 ||
		w.DirtyMask != nil && (len(w.DirtyMask) != 128 || slices.Contains(w.DirtyMask, false)) {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	port, ok := d.writers[src]
	if !ok || port.source != 0 || d.stores.state(w.Address) != confirmed ||
		d.control[port.die].Find(w.Address) != port.control ||
		d.writerMask(d.singlePublisher(w.Address)) != uint64(1)<<port.die {
		return false
	}
	d.recordSector(src, w.Address)
	d.recordSector(src, w.Address+64)
	d.stores.set(w.Address, untouched)
	return true
}
