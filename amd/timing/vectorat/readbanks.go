package vectorat

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// Reserve read-port service only after the cache supplies the data. Each
// L1V has one shared set of bank ports across all outstanding batches. The
// first available service slot can overlap the normal cache-return cycle.
func (m *pipeline) reserveReadBanks(s *slot) timing.VTimeInPicoSec {
	c := m.c
	now := c.CurrentTime()
	if c.Spec.ReadBanks == 0 {
		return now
	}
	free := c.State.ReadBankFreeAt
	if len(free) == 0 {
		free = make([]timing.VTimeInPicoSec, c.Spec.ReadBanks)
		c.State.ReadBankFreeAt = free
	}
	ready := now
	s.forEachReadWord(func(word uint64) {
		bank := word % uint64(len(free))
		at := max(now, free[bank])
		free[bank] = at + c.Spec.Freq.Period()
		ready = max(ready, at)
	})
	return ready
}

func (s *slot) forEachReadWord(serve func(uint64)) {
	size := s.Req.Payload.(memprotocol.ReadReq).AccessByteSize
	first := s.PhysicalAddress / 4
	if len(s.Words) == 0 {
		for i := uint64(0); i < (s.PhysicalAddress%4+size+3)/4; i++ {
			serve(first + i)
		}
	} else {
		for _, word := range s.Words {
			if word >= (size+3)/4 {
				panic("vector read word outside cache line")
			}
			serve(first + word)
		}
	}
}

// batchReadReplays measures additional serialization within a completed reply.
// Two dword positions per read bank distinguish return assembly from shared
// bank throughput. Other groups can still reserve the shared bank ports.
func batchReadReplays(spec Spec, g *group) int {
	type position struct{ tag, word uint64 }
	counts := make(map[position]int)
	replays := 0
	for _, s := range g.Slots {
		tag := (s.PhysicalAddress >> spec.Log2LineSize) % uint64(spec.NumBanks)
		s.forEachReadWord(func(word uint64) {
			key := position{tag, word % (2 * uint64(spec.ReadBanks))}
			replays = max(replays, counts[key])
			counts[key]++
		})
	}
	return replays
}
