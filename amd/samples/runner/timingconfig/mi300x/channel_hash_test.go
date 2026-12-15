package mi300x

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

func TestChannelMapping(t *testing.T) {
	b := MakeBuilder()
	m := b.channelRouting()
	for i := range b.numMemoryBank {
		m.Destinations = append(m.Destinations, messaging.RemotePort(fmt.Sprintf("bank-%d", i)))
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, base := range []uint64{0, 1 << 26, 1 << 36} {
		for stride := uint64(128); stride <= 1<<17; stride *= 2 {
			seen := make(map[messaging.RemotePort]bool)
			for row := range uint64(128) {
				addr := base + row*stride
				dst := m.Find(addr)
				if dst != m.Find(addr+127) || seen[dst] {
					t.Fatalf("base %#x, stride %d, row %d: split stripe or repeated destination %v", base, stride, row, dst)
				}
				seen[dst] = true
				if got := mem.XORIndex(addr/128, b.l2SliceMasks()); got != mem.XORIndex(addr/128, m.XORMasks)>>1&15 {
					t.Errorf("address %#x: L2 slice %d, channel %v", addr, got, dst)
				}
			}
		}
	}
}

func TestChannelMappingFallback(t *testing.T) {
	b := MakeBuilder()
	for _, custom := range []Builder{
		b.WithChannelHash(false), b.WithNumMemoryBank(1), b.WithNumMemoryBank(64),
		b.WithNumMemoryBank(96), b.WithLog2MemoryBankInterleavingSize(8),
	} {
		if len(custom.channelRouting().XORMasks) != 0 {
			t.Error("expected modulo interleaving")
		}
	}
	plain := b.WithChannelHash(false)
	if !slices.Equal(b.l2SliceMasks(), plain.l2SliceMasks()) {
		t.Error("changing the memory channel mapping changed private L2 selection")
	}
	masks := b.channelRouting().XORMasks
	masks[0] = 0
	if b.channelRouting().XORMasks[0] == 0 {
		t.Error("builders share mutable channel masks")
	}
}
