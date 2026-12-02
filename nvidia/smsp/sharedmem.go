package smsp

import (
	"io"
	"sync"

	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// SharedMemBanks is the shared memory of one SM: 32 banks that the SM's
// SMSPs share. An access occupies the banks for max(wavefronts,
// SharedMemMinOccupancy) cycles, where wavefronts is its bank-conflict
// degree; accesses from all SMSPs are served one after another.
type SharedMemBanks struct {
	mu    sync.Mutex
	name  string
	state sharedMemBanksState
}

type sharedMemBanksState struct {
	FreeAt timing.VTimeInPicoSec
}

// NewSharedMemBanks creates and registers the shared memory of one SM.
func NewSharedMemBanks(reg modeling.Simulation, name string) *SharedMemBanks {
	b := &SharedMemBanks{name: name}
	if reg != nil {
		reg.RegisterResource(b)
	}

	return b
}

// Name returns the name of the shared memory.
func (b *SharedMemBanks) Name() string { return b.name }

// SaveCheckpoint writes the time the banks become free.
func (b *SharedMemBanks) SaveCheckpoint(w io.Writer) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	return modeling.WriteCheckpoint(w, b.state, nil)
}

// LoadCheckpoint restores the time the banks become free.
func (b *SharedMemBanks) LoadCheckpoint(r io.Reader) error {
	var state sharedMemBanksState
	if err := modeling.ReadCheckpoint(r, &state, nil); err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = state

	return nil
}

// Reserve books the banks for occupancy, starting no earlier than now, and
// returns when the access starts.
func (b *SharedMemBanks) Reserve(now, occupancy timing.VTimeInPicoSec) timing.VTimeInPicoSec {
	b.mu.Lock()
	defer b.mu.Unlock()

	start := max(now, b.state.FreeAt)
	b.state.FreeAt = start + occupancy

	return start
}
