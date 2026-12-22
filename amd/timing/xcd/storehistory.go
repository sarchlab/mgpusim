package xcd

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// The MALL interface cannot distinguish a private copy of a published
// store from a later modification by the same XCD. Track that distinction
// from issue through both replies. A conflict disables the line until
// the next full fence. No cache data or tag contents are inspected.
type storeHistory struct {
	epoch uint64
	limit int
	pages map[uint64]uint64 // two bits per physical 128 B line, 32 lines per entry
}

const (
	untouched uint64 = iota
	pending
	confirmed
	blocked
)

// TrackPublishedStores requires every private data writer to participate
// in BeginStore. Keep the history bounded by the number of L2 lines. Once
// full, reject new pages until a fence, never replacing a conflict marker.
func (d *Directory) TrackPublishedStores() {
	if d.lineBytes != 128 || d.sectorBytes != 64 || d.holders[0].capacity == 0 {
		panic("published stores require bounded 128 B L2s with 64 B sectors")
	}
	d.stores = storeHistory{limit: len(d.holders) * d.holders[0].capacity, pages: make(map[uint64]uint64), epoch: 1}
}

func (s *storeHistory) reset() {
	if s.limit > 0 {
		s.epoch++
		clear(s.pages)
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
	return true
}

// BeginStore observes one vector L1 write, including ordinary and partial
// stores. Each fits in one physical L2 line. Only two packed full sectors
// have no dirty mask and can start a device-scope publication.
func (d *Directory) BeginStore(w memprotocol.WriteReq, deviceThrough bool) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.stores
	if !deviceThrough || w.PID != 0 || w.Address%128 != 0 || len(w.Data) != 128 || w.DirtyMask != nil ||
		s.state(w.Address) != untouched {
		s.set(w.Address, blocked)
		return 0
	}
	if !s.set(w.Address, pending) {
		return 0
	}
	return s.epoch
}

// ConfirmStore runs only after both the local and shared acknowledgements
// of the packet that began the publication. A late reply cannot certify a
// new use of the same physical address.
func (d *Directory) ConfirmStore(address, epoch uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if epoch != 0 && d.stores.epoch == epoch && d.stores.state(address) == pending {
		d.stores.set(address, confirmed)
	}
}

// TracksSlice reports whether src is a private L2 writeback port on a
// device that observes stores. The port registration is fixed at build time.
func (d *Directory) TracksSlice(src messaging.RemotePort) bool {
	port, ok := d.writers[src]
	return d.stores.limit > 0 && ok && !port.through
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
	if !ok || port.through || d.stores.state(w.Address) != confirmed ||
		d.control[port.die].Find(w.Address) != port.control {
		return false
	}
	writer := uint64(1) << port.die
	sector := w.Address / 64
	if d.modified[w.Address] != writer || d.published[sector].Writer != writer ||
		d.published[sector+1].Writer != writer {
		return false
	}
	d.recordSector(src, w.Address)
	d.recordSector(src, w.Address+64)
	d.stores.set(w.Address, untouched)
	return true
}
