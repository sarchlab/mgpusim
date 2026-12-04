// Package xcd models the write-set metadata used at an MI300X dispatch fence.
// It does not snoop loads or forward writes between running work-groups.
package xcd

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// Directory records the writers of a physical L2 line since the last fence.
// Ports and geometry are wiring; only the write set is checkpointed.
type Directory struct {
	mu                sync.Mutex
	name              string
	lineBytes, stripe uint64
	writers           map[messaging.RemotePort]int
	control           [][]messaging.RemotePort
	modified          map[uint64]uint64
	external          bool
}

const externalWriter = uint64(1) << 63

func NewDirectory(s *sim.Simulation, name string, dies int, lineBytes, stripe uint64) *Directory {
	if dies < 1 || dies > 63 || lineBytes == 0 || stripe < lineBytes {
		panic("invalid XCD write-set geometry")
	}
	d := &Directory{name: name, lineBytes: lineBytes, stripe: stripe,
		writers: make(map[messaging.RemotePort]int), control: make([][]messaging.RemotePort, dies),
		modified: make(map[uint64]uint64)}
	s.RegisterResource(d)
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

// Record runs after the memory-side ACK, including ordinary dirty replacements.
// Writes entering from the device's RDMA port have no private-L2 owner.
func (d *Directory) Record(src messaging.RemotePort, address uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	writer := externalWriter
	if die, ok := d.writers[src]; ok {
		writer = uint64(1) << die
	} else {
		d.external = true
	}
	d.modified[address/d.lineBytes*d.lineBytes] |= writer
}

func (d *Directory) HasExternalWrites() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.external
}

// Take returns the stale lines grouped by destination L2 control port. It is
// called after all private L2s drain and write back their dirty data. A sole
// writer keeps its clean line; separate writers of different bytes invalidate
// their own copies too. Sorting preserves event order across checkpoints.
func (d *Directory) Take() map[messaging.RemotePort][]uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	result := make(map[messaging.RemotePort][]uint64)
	for address, writers := range d.modified {
		for die, slices := range d.control {
			if writers == uint64(1)<<die {
				continue
			}
			port := slices[address/d.stripe%uint64(len(slices))]
			result[port] = append(result[port], address)
		}
	}
	for _, addresses := range result {
		slices.Sort(addresses)
	}
	clear(d.modified)
	d.external = false
	return result
}

// Cleared is called once every private L2 has acknowledged a full invalidation.
func (d *Directory) Cleared() {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.modified)
	d.external = false
}

func (d *Directory) SaveCheckpoint(w io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return json.NewEncoder(w).Encode(d.modified)
}

func (d *Directory) LoadCheckpoint(r io.Reader) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var modified map[uint64]uint64
	if err := json.NewDecoder(r).Decode(&modified); err != nil {
		return err
	}
	d.modified = modified
	d.external = false
	for _, writers := range modified {
		d.external = d.external || writers&externalWriter != 0
	}
	return nil
}
