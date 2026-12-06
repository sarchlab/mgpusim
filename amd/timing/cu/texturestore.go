package cu

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/timing"
)

func (s TextureSpec) validateStoreData() {
	if s.AddressTagBanks < 0 {
		panic("cu: negative address tag bank count")
	}
	if s.StoreDataLatency == 0 && s.StoreIssueQuarters == 0 && s.StoreReplayQuarters == 0 {
		return
	}
	if s.AddressTagBanks < 1 || s.StoreIssueQuarters < 1 || s.StoreDataLatency < 0 || s.StoreReplayQuarters < 0 {
		panic("cu: invalid vector store data service")
	}
}

// Only batches already admitted to TA can reserve this issuer. Latency
// overlaps the next reservation; the original TA slot holds both halves of a
// store until the payload is ready and the address link accepts the batch.
func (u *textureUnit) reserveStoreData(b *textureBatch) {
	c := u.cu.comp
	spec := c.Spec.Texture
	if spec.StoreIssueQuarters == 0 || b.NonTemporal || len(b.Members) == 0 || len(b.Members[0].Sectors) == 0 {
		return
	}
	rounds := storeDataRounds(b.Members, spec.AddressTagBanks, c.Spec.Log2VectorCachelineSize)
	service := spec.StoreIssueQuarters + (rounds-1)*spec.StoreReplayQuarters
	state := u.state()
	start := max(4*c.Spec.Freq.Cycle(c.CurrentTime()), state.StoreDataFreeQuarter)
	state.StoreDataFreeQuarter = start + uint64(service)
	readyCycle := (state.StoreDataFreeQuarter+3)/4 + uint64(spec.StoreDataLatency)
	b.StoreDataReadyAt = timing.VTimeInPicoSec(readyCycle) * c.Spec.Freq.Period()
}

// Each member represents a distinct cache line. One line per tag bank can
// contribute in each round. Different line-relative dword positions are
// independent; two lines using the same position need separate data beats.
func storeDataRounds(members []textureMember, banks int, lineBits uint64) int {
	if len(members) == 1 {
		return 1
	}
	bankRounds := make([]int, banks)
	type position struct{ round, word int }
	used := make(map[position]int)
	depth := make([]int, len(members))
	for _, member := range members {
		w := member.Message.Payload.(memprotocol.WriteReq)
		bank := (w.Address >> lineBits) % uint64(banks)
		round := bankRounds[bank]
		bankRounds[bank]++
		for offset := 0; offset < len(w.DirtyMask); offset += 4 {
			if slices.Contains(w.DirtyMask[offset:min(offset+4, len(w.DirtyMask))], true) {
				key := position{round, offset / 4}
				used[key]++
				depth[round] = max(depth[round], used[key])
			}
		}
	}
	rounds := 0
	for _, n := range depth {
		rounds += n
	}
	return max(rounds, 1)
}
