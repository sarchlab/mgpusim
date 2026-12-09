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

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// Directory records the writers of a physical L2 line since the last fence
// and the XCDs that filled or wrote the line. Ports and geometry are wiring;
// the write set and the presence sets are checkpointed.
type Directory struct {
	mu                sync.Mutex
	name              string
	lineBytes, stripe uint64
	sectorBytes       uint64
	writers           map[messaging.RemotePort]int
	control           [][]messaging.RemotePort
	modified          map[uint64]uint64
	sectors           map[uint64]uint64
	holders           []presence
	external          bool
	// storing maps a line to the XCDs that sent a store of it to their L2 and
	// have not written it back yet.
	storing map[uint64]uint64
	// cold holds the sectors that the host wrote and no XCD has read or
	// stored since: a bit for each of the 64 sectors of a block.
	cold map[uint64]uint64
}

// sectorsPerBlock is the number of sectors that one entry of cold covers.
const sectorsPerBlock = 64

const externalWriter = uint64(1) << 63

// Release is the outcome of one fence.
type Release struct {
	// Stale lists, for each private L2 control port, the lines to invalidate.
	Stale map[messaging.RemotePort][]uint64
	// Held, New and Peer count, for each XCD, the written sectors it has to
	// evict: of lines it wrote and already held when the kernel started, of
	// lines it wrote and first held in this kernel, and of lines it held that
	// only others wrote.
	Held, New, Peer []int
}

func NewDirectory(s *sim.Simulation, name string, dies int, lineBytes, stripe uint64) *Directory {
	if dies < 1 || dies > 63 || lineBytes == 0 || stripe < lineBytes {
		panic("invalid XCD write-set geometry")
	}
	d := &Directory{name: name, lineBytes: lineBytes, stripe: stripe, sectorBytes: lineBytes,
		writers: make(map[messaging.RemotePort]int), control: make([][]messaging.RemotePort, dies),
		modified: make(map[uint64]uint64), sectors: make(map[uint64]uint64),
		holders: make([]presence, dies)}
	s.RegisterResource(d)
	return d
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
	d.writers[writePort] = die
	d.control[die] = append(d.control[die], control)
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
		if len(controls) == 0 {
			return fmt.Errorf("XCD %d has no registered L2 control ports", die)
		}
		for _, port := range controls {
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
	d.mu.Lock()
	defer d.mu.Unlock()
	line := d.line(address)
	writer := externalWriter
	if die, ok := d.writers[src]; ok {
		writer = uint64(1) << die
		d.holders[die].add(line)
	} else {
		d.external = true
	}
	d.modified[line] |= writer
	d.sectors[line] |= uint64(1) << ((address - line) / d.sectorBytes)
	if storing, ok := d.storing[line]; ok && writer != externalWriter {
		if storing &^= writer; storing == 0 {
			delete(d.storing, line)
		} else {
			d.storing[line] = storing
		}
	}
	if writer != externalWriter {
		// The sector now holds what an XCD wrote.
		d.warm(address)
	}
}

// warm removes the sector at address from the cold sectors and reports
// whether it was one of them.
func (d *Directory) warm(address uint64) bool {
	sector := address / d.sectorBytes
	block, bit := sector/sectorsPerBlock, uint64(1)<<(sector%sectorsPerBlock)
	sectors, ok := d.cold[block]
	if !ok || sectors&bit == 0 {
		return false
	}
	if sectors &^= bit; sectors == 0 {
		delete(d.cold, block)
	} else {
		d.cold[block] = sectors
	}
	return true
}

// StoreIssued is called when a vector L1 of the XCD sends a store of the line
// at address to its L2. The L2 holds the stored bytes from then until it
// writes the line back, which Record observes.
func (d *Directory) StoreIssued(die int, address uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.storing == nil {
		d.storing = make(map[uint64]uint64)
	}
	d.storing[d.line(address)] |= uint64(1) << die
}

// HostWrote is called when the host copies length bytes to address. The data
// of a host copy are in memory and not in the memory-side cache of the
// modeled device, whatever the simulated cache holds: every sector the copy
// touches is cold until an XCD reads it or stores to it.
func (d *Directory) HostWrote(address, length uint64) {
	if length == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cold == nil {
		d.cold = make(map[uint64]uint64)
	}
	for sector := address / d.sectorBytes; sector <= (address+length-1)/d.sectorBytes; sector++ {
		d.cold[sector/sectorsPerBlock] |= uint64(1) << (sector % sectorsPerBlock)
	}
}

// TakeCold reports whether the sector at address is cold, and warms it: the
// caller is the first access of an XCD to the sector since the host wrote it.
func (d *Directory) TakeCold(address uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.warm(address)
}

// DieStores reports the stores of one XCD to its directory.
type DieStores struct {
	directory *Directory
	die       int
}

// Stores returns the observer of the stores that the vector L1s of an XCD
// send to their L2.
func (d *Directory) Stores(die int) DieStores { return DieStores{d, die} }

// StoreIssued records a store of the XCD.
func (s DieStores) StoreIssued(address uint64) { s.directory.StoreIssued(s.die, address) }

// Storing reports whether an XCD has sent a store of the line at address to
// its L2 and has not written the line back. A fetch of such a line is the
// L2's own read of a line it is about to overwrite: the L2 of the modeled
// device allocates that line without reading memory.
func (d *Directory) Storing(address uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.storing[d.line(address)] != 0
}

// RecordFill runs when a private L2 has read a line from the memory side.
func (d *Directory) RecordFill(src messaging.RemotePort, address uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if die, ok := d.writers[src]; ok {
		d.holders[die].add(d.line(address))
	}
}

func (d *Directory) HasExternalWrites() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.external
}

// Take ends a fence. It is called after all private L2s drain and write back
// their dirty data. Every private copy of a written line is evicted, the
// writer's included, so every XCD invalidates the line; an XCD that held it
// also counts each written sector. Sorting preserves event order across
// checkpoints.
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
		for die, slices := range d.control {
			port := slices[address/d.stripe%uint64(len(slices))]
			release.Stale[port] = append(release.Stale[port], address)
			earlier, held := d.holders[die].remove(address)
			switch {
			case !held:
			case writers&(uint64(1)<<die) == 0:
				release.Peer[die] += sectors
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
	d.external = false
	return release
}

// Invalidated is called once every private L2 has acknowledged the
// invalidation of the lines that intersect [start, end), the frame of a
// migrating page: no XCD holds them anymore. The writes recorded since the
// last fence stay, so that fence still invalidates the lines everywhere.
func (d *Directory) Invalidated(start, end uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for line := d.line(start); line < end; line += d.lineBytes {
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
	clear(d.storing)
	for die := range d.holders {
		d.holders[die].reset()
	}
	d.external = false
}

// Holders lists each XCD's lines in fill order; the first Earlier of them
// were held before the kernel in progress started.
type checkpoint struct {
	Modified map[uint64]uint64 `json:"modified"`
	Sectors  map[uint64]uint64 `json:"sectors"`
	Holders  [][]uint64        `json:"holders"`
	Earlier  []int             `json:"earlier"`
	Storing  map[uint64]uint64 `json:"storing,omitempty"`
	Cold     map[uint64]uint64 `json:"cold,omitempty"`
}

func (d *Directory) SaveCheckpoint(w io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	state := checkpoint{Modified: d.modified, Sectors: d.sectors, Storing: d.storing, Cold: d.cold}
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
	d.modified, d.sectors, d.storing, d.cold = state.Modified, state.Sectors, state.Storing, state.Cold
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
