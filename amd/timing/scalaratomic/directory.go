package scalaratomic

import (
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
)

// Directory tells CUs which virtual lines are held by the atomic unit.
// Only the unit changes the index. CUs must send Publish and wait for its
// acknowledgement before a conflicting ordinary request may pass.
type Directory struct {
	mu        sync.RWMutex
	name      string
	lineBytes uint64
	active    atomic.Bool
	index     map[vm.PID]map[uint64]int
}

func NewDirectory(s *sim.Simulation, name string, bytes uint64) *Directory {
	d := &Directory{name: name, lineBytes: bytes, index: make(map[vm.PID]map[uint64]int)}
	s.RegisterResource(d)
	return d
}

func (d *Directory) Name() string { return d.name }

func (d *Directory) SaveCheckpoint(w io.Writer) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return json.NewEncoder(w).Encode(d.index)
}

func (d *Directory) LoadCheckpoint(r io.Reader) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var index map[vm.PID]map[uint64]int
	if err := json.NewDecoder(r).Decode(&index); err != nil {
		return err
	}
	d.index = index
	d.active.Store(len(index) != 0)
	return nil
}

func (d *Directory) clear() {
	d.mu.Lock()
	clear(d.index)
	d.active.Store(false)
	d.mu.Unlock()
}

// Overlaps returns true if the range can read or overwrite buffered bytes.
func (d *Directory) Overlaps(pid vm.PID, addr, size uint64) bool {
	if d == nil || !d.active.Load() || size == 0 {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	for size > 0 {
		base := addr &^ (d.lineBytes - 1)
		if _, ok := d.index[pid][base]; ok {
			return true
		}
		n := min(size, d.lineBytes-(addr-base))
		size -= n
		addr += n
	}
	return false
}
