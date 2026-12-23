// Package xcd models the memory-side metadata used at an MI300X dispatch fence:
// which lines were written since the last fence, and which private L2s may
// hold a copy of them. It does not snoop loads or forward writes between
// running work-groups.
package xcd

import (
	"encoding/json"
	"fmt"
	"io"
	"math/bits"
	"slices"
	"sync"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// Directory records the writers of a physical L2 line since the last fence
// and the XCDs that filled or wrote the line. Ports and geometry are wiring;
// the write set and the presence sets are checkpointed.
type Directory struct {
	mu          sync.Mutex
	name        string
	lineBytes   uint64
	sectorBytes uint64
	writers     map[messaging.RemotePort]writerPort
	publishers  []publisher
	control     []mem.AddressMapper
	modified    map[uint64]uint64
	sectors     map[uint64]uint64
	published   map[uint64]publication
	stores      storeHistory
	holders     []presence
	external    bool
}

const externalWriter = uint64(1) << 63

type writerPort struct {
	die     int
	source  uint64 // one-based index in publishers, zero for a private L2
	control messaging.RemotePort
}

type publisher struct {
	Port messaging.RemotePort `json:"port"`
	Die  int                  `json:"die"`
}

// Only write-through stores publish a sector independently of its L2
// writeback. Writer identifies the exact Through port until the matching
// XCD writes back. Readers marks dies that first acquired the line afterwards.
type publication struct {
	Writer  uint64 `json:"publisher,omitempty"`
	Readers uint64 `json:"readers"`
}

// Release is the outcome of one fence.
type Release struct {
	// Stale lists, for each private L2 control port, the lines to invalidate.
	Stale map[messaging.RemotePort][]uint64
	// Held, New and Peer count, for each XCD, the written sectors it has to
	// evict: of lines it wrote and already held when the kernel started, of
	// lines it wrote and first held in this kernel, and of lines it held
	// before another die published them.
	Held, New, Peer []int
}

func NewDirectory(s *sim.Simulation, name string, dies int, lineBytes, stripe uint64) *Directory {
	if dies < 1 || dies > 63 || lineBytes == 0 || stripe < lineBytes {
		panic("invalid XCD write-set geometry")
	}
	d := &Directory{name: name, lineBytes: lineBytes, sectorBytes: lineBytes,
		writers: make(map[messaging.RemotePort]writerPort), control: make([]mem.AddressMapper, dies),
		modified: make(map[uint64]uint64), sectors: make(map[uint64]uint64),
		holders: make([]presence, dies), published: make(map[uint64]publication)}
	for die := range d.control {
		d.control[die].InterleavingSize = stripe
	}
	s.RegisterResource(d)
	return d
}

// SetSliceXORMasks applies the data-side stripe selector to
// invalidations. Configure this before registering the control ports.
func (d *Directory) SetSliceXORMasks(masks []uint64) {
	for die := range d.control {
		d.control[die].XORMasks = slices.Clone(masks)
	}
}

// WithPresence sets the size of a written sector (the lower memory's line)
// and the number of lines one XCD's private L2 can hold. Fills and writebacks
// are observed at the memory side; replacements of clean lines are not, so
// each XCD's presence set keeps at most that many lines, oldest fill first.
// Zero lines leaves the sets unbounded.
func (d *Directory) WithPresence(sectorBytes uint64, linesPerDie int) *Directory {
	if sectorBytes == 0 || d.lineBytes%sectorBytes != 0 || d.lineBytes/sectorBytes > 64 || linesPerDie < 0 {
		panic("invalid XCD presence geometry")
	}
	d.sectorBytes = sectorBytes
	for die := range d.holders {
		d.holders[die].capacity = linesPerDie
	}
	return d
}

func (d *Directory) Name() string { return d.name }

// AddSlice registers private L2 slices in address-interleave order within each XCD.
func (d *Directory) AddSlice(die int, writePort, control messaging.RemotePort) {
	d.addWriter(die, writePort, false, control)
	d.control[die].Destinations = append(d.control[die].Destinations, control)
}

// AddWriter registers an SC1 write-through port. Its XCD's private L2
// receives the same update and can write the sector back a second time.
func (d *Directory) AddWriter(die int, port messaging.RemotePort) {
	d.addWriter(die, port, true, "")
}

func (d *Directory) addWriter(die int, port messaging.RemotePort, through bool, control messaging.RemotePort) {
	if die < 0 || die >= len(d.control) || port == "" {
		panic("invalid XCD writer")
	}
	w := writerPort{die: die, control: control}
	if through {
		d.publishers = append(d.publishers, publisher{port, die})
		w.source = uint64(len(d.publishers))
	}
	d.writers[port] = w
}

func (d *Directory) writerMask(source uint64) uint64 {
	if source == 0 || source > uint64(len(d.publishers)) {
		return 0
	}
	return uint64(1) << d.publishers[source-1].Die
}

// ValidateControlPorts checks that the CP can release every registered slice
// exactly once. The CP and the directory may enumerate the ports differently.
func (d *Directory) ValidateControlPorts(ports []messaging.RemotePort) error {
	unmatched := make(map[messaging.RemotePort]bool, len(ports))
	for _, port := range ports {
		if port == "" || unmatched[port] {
			return fmt.Errorf("empty or repeated CP L2 control port %q", port)
		}
		unmatched[port] = true
	}
	for die, controls := range d.control {
		if err := controls.Validate(); err != nil {
			return fmt.Errorf("XCD %d L2 control ports: %w", die, err)
		}
		for _, port := range controls.Destinations {
			if !unmatched[port] {
				return fmt.Errorf("XCD %d L2 control port %q has no distinct matching CP port", die, port)
			}
			delete(unmatched, port)
		}
	}
	if len(unmatched) != 0 {
		return fmt.Errorf("%d CP L2 control ports have no registered XCD slice", len(unmatched))
	}
	return nil
}

func (d *Directory) line(address uint64) uint64 { return address / d.lineBytes * d.lineBytes }

// Record runs after the memory-side ACK of one written sector. Writes
// entering from the device's RDMA port have no private-L2 owner.
//
// An L2 sends the same request when it replaces a dirty line during a kernel
// as when it writes the line back at a fence, so the writer is recorded as a
// holder in both cases. After a replacement, this overstates the writer's
// evictions at the next fence by the written sectors of that line. The lines
// to invalidate do not depend on it.
func (d *Directory) Record(src messaging.RemotePort, address uint64) {
	d.RecordReply(src, address, 0)
}

// RecordReply associates a sector ACK with its original request at the
// shared interface, even when several writes shared one lower transfer.
func (d *Directory) RecordReply(src messaging.RemotePort, address, parent uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// An actual writeback (including one that raced a publication), a
	// peer, or an unregistered writer rules out a local acknowledgement.
	if d.stores.limit > 0 && !d.stores.ackSector(address, d.writers[src].source, parent) {
		d.stores.set(address, blocked)
	}
	d.recordSector(src, address)
}

func (d *Directory) recordSector(src messaging.RemotePort, address uint64) {
	line := d.line(address)
	writer := externalWriter
	port, local := d.writers[src]
	if local {
		writer = uint64(1) << port.die
		d.holders[port.die].add(line)
	} else {
		d.external = true
	}
	d.modified[line] |= writer
	d.sectors[line] |= uint64(1) << ((address - line) / d.sectorBytes)
	sector := address / d.sectorBytes
	if port.source != 0 {
		d.published[sector] = publication{Writer: port.source}
	} else if p, ok := d.published[sector]; ok {
		// SC1 also dirties the local L2. Its matching writeback is the
		// second ACK of the same publication. Any other write supersedes it.
		if d.writerMask(p.Writer) == writer {
			p.Writer = 0
			d.published[sector] = p
		} else {
			delete(d.published, sector)
		}
	}
}

// RecordFill runs when a private L2 has read a line from the memory side.
// A reader that first fills after a local publication has no older copy
// of those sectors to retire. In same-dispatch producer/consumer measurements
// these fills incur no measurable peer cost at release. Keep their FIFO
// position, and remember just the sectors already published at first fill.
// After a replacement or invalidation the next fill takes a new snapshot.
func (d *Directory) RecordFill(src messaging.RemotePort, address uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if port, ok := d.writers[src]; ok {
		line := d.line(address)
		holder := &d.holders[port.die]
		if len(d.published) != 0 && holder.member[line] == 0 {
			for sectors := d.sectors[line]; sectors != 0; sectors &= sectors - 1 {
				key := line/d.sectorBytes + uint64(bits.TrailingZeros64(sectors))
				if p, ok := d.published[key]; ok {
					p.Readers |= 1 << port.die
					d.published[key] = p
				}
			}
		}
		holder.add(line)
	}
}

// HasWrites includes local writebacks published by host-copy maintenance.
// A kernel may otherwise consume a stale copy in a different XCD.
func (d *Directory) HasWrites() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.modified) != 0
}

func (d *Directory) HasExternalWrites() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.external
}

// Take ends a fence. It is called after all private L2s drain and write back
// their dirty data. Every private copy of a written line is evicted, the
// writer's included. A reader only pays for sectors it could have seen
// before publication. Sorting preserves event order across checkpoints.
//
// A line is classified once for each XCD: an XCD that wrote any sector of a
// line counts all written sectors of the line as its own, including sectors
// that another XCD or a peer GPU wrote. No measurement separates this from
// counting those sectors as a peer's.
func (d *Directory) Take() Release {
	d.mu.Lock()
	defer d.mu.Unlock()
	release := Release{Stale: make(map[messaging.RemotePort][]uint64), Held: make([]int, len(d.control)),
		New: make([]int, len(d.control)), Peer: make([]int, len(d.control))}
	for address, writers := range d.modified {
		sectors := bits.OnesCount64(d.sectors[address])
		for die, router := range d.control {
			port := router.Find(address)
			release.Stale[port] = append(release.Stale[port], address)
			earlier, held := d.holders[die].remove(address)
			switch {
			case !held:
			case writers&(uint64(1)<<die) == 0:
				release.Peer[die] += d.peerSectors(address, die)
			case earlier:
				release.Held[die] += sectors
			default:
				release.New[die] += sectors
			}
		}
	}
	for die := range d.holders {
		d.holders[die].fence = d.holders[die].next
	}
	for _, addresses := range release.Stale {
		slices.Sort(addresses)
	}
	clear(d.modified)
	clear(d.sectors)
	clear(d.published)
	d.stores.reset()
	d.external = false
	return release
}

func (d *Directory) peerSectors(line uint64, die int) int {
	count := 0
	for sectors := d.sectors[line]; sectors != 0; sectors &= sectors - 1 {
		key := line/d.sectorBytes + uint64(bits.TrailingZeros64(sectors))
		if d.published[key].Readers&(1<<die) == 0 {
			count++
		}
	}
	return count
}

// Invalidated is called once every private L2 has acknowledged the
// invalidation of the lines that intersect [start, end), the frame of a
// migrating page: no XCD holds them anymore. The writes recorded since the
// last fence stay, so that fence still invalidates the lines everywhere.
func (d *Directory) Invalidated(start, end uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for line := d.line(start); line < end; line += d.lineBytes {
		if d.stores.state(line) != untouched {
			d.stores.set(line, blocked)
		}
		for die := range d.holders {
			d.holders[die].remove(line)
		}
	}
}

// Cleared is called once every private L2 has acknowledged a full invalidation.
func (d *Directory) Cleared() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.modified)
	clear(d.sectors)
	clear(d.published)
	d.stores.reset()
	for die := range d.holders {
		d.holders[die].reset()
	}
	d.external = false
}

// Holders lists each XCD's lines in fill order; the first Earlier of them
// were held before the kernel in progress started.
type checkpoint struct {
	Modified   map[uint64]uint64       `json:"modified"`
	Sectors    map[uint64]uint64       `json:"sectors"`
	Published  map[uint64]publication  `json:"published,omitempty"`
	Publishers []publisher             `json:"publishers,omitempty"`
	Pending    map[uint64]pendingStore `json:"pending_stores,omitempty"`
	StorePages map[uint64]uint64       `json:"store_pages,omitempty"`
	StoreEpoch uint64                  `json:"store_epoch,omitempty"`
	Holders    [][]uint64              `json:"holders"`
	Earlier    []int                   `json:"earlier"`
}

func (d *Directory) SaveCheckpoint(w io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	state := checkpoint{Modified: d.modified, Sectors: d.sectors, Published: d.published}
	state.Publishers, state.Pending = d.publishers, d.stores.waiting
	state.StorePages, state.StoreEpoch = d.stores.pages, d.stores.epoch
	for die := range d.holders {
		lines, earlier := d.holders[die].lines()
		state.Holders = append(state.Holders, lines)
		state.Earlier = append(state.Earlier, earlier)
	}
	return json.NewEncoder(w).Encode(state)
}

func (d *Directory) LoadCheckpoint(r io.Reader) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var state checkpoint
	if err := json.NewDecoder(r).Decode(&state); err != nil {
		return err
	}
	if len(state.Holders) != len(d.holders) || len(state.Earlier) != len(d.holders) {
		return fmt.Errorf("checkpoint has %d XCD presence sets, expected %d", len(state.Holders), len(d.holders))
	}
	if !slices.Equal(d.publishers, state.Publishers) {
		return fmt.Errorf("checkpoint has different XCD publishers")
	}
	if err := d.restoreStores(&state); err != nil {
		return err
	}
	d.modified, d.sectors = state.Modified, state.Sectors
	d.published = state.Published
	if d.published == nil {
		d.published = make(map[uint64]publication)
	}
	if d.modified == nil {
		d.modified = make(map[uint64]uint64)
	}
	if d.sectors == nil {
		d.sectors = make(map[uint64]uint64)
	}
	d.external = false
	for _, writers := range d.modified {
		d.external = d.external || writers&externalWriter != 0
	}
	for die, lines := range state.Holders {
		d.holders[die].reset()
		for i, line := range lines {
			if i == state.Earlier[die] {
				d.holders[die].fence = d.holders[die].next
			}
			d.holders[die].add(line)
		}
		if state.Earlier[die] >= len(lines) {
			d.holders[die].fence = d.holders[die].next
		}
	}
	return nil
}

// presence is the set of lines one XCD may hold, in fill order. Lines with a
// sequence up to fence were held before the kernel in progress started.
type presence struct {
	capacity    int
	next, fence uint64
	member      map[uint64]uint64
	order       []entry
}

type entry struct{ line, sequence uint64 }

func (p *presence) add(line uint64) {
	if _, ok := p.member[line]; ok {
		return
	}
	if p.member == nil {
		p.member = make(map[uint64]uint64)
	}
	p.next++
	p.member[line] = p.next
	p.order = append(p.order, entry{line, p.next})
	for p.capacity > 0 && len(p.member) > p.capacity {
		p.forgetOldest()
	}
	// Removed lines leave their entries behind; drop them once they dominate.
	if len(p.order) > 2*len(p.member)+1024 {
		p.order = slices.DeleteFunc(p.order, func(e entry) bool { return p.member[e.line] != e.sequence })
	}
}

func (p *presence) forgetOldest() {
	for len(p.order) > 0 {
		oldest := p.order[0]
		p.order = p.order[1:]
		if p.member[oldest.line] == oldest.sequence {
			delete(p.member, oldest.line)
			return
		}
	}
}

// remove reports whether the line was held, and whether it was held before
// the kernel in progress started.
func (p *presence) remove(line uint64) (earlier, held bool) {
	sequence, held := p.member[line]
	if held {
		delete(p.member, line)
	}
	return held && sequence <= p.fence, held
}

func (p *presence) reset() {
	p.member, p.order, p.next, p.fence = nil, nil, 0, 0
}

// lines returns the members in fill order, and how many of them were held
// before the kernel in progress started.
func (p *presence) lines() (lines []uint64, earlier int) {
	lines = make([]uint64, 0, len(p.member))
	for _, e := range p.order {
		if p.member[e.line] != e.sequence {
			continue
		}
		lines = append(lines, e.line)
		if e.sequence <= p.fence {
			earlier++
		}
	}
	return lines, earlier
}
