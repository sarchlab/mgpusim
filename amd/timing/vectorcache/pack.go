package vectorcache

import (
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// packStoreLine joins only a full aligned overwrite already available in
// the store buffer. A partial store, a pressure flush, or an unrelated
// instruction must never wait to acquire the second half of a line.
func (m *pipeline) packStoreLine(i int) int {
	c := m.c
	s := &c.State
	if !c.Spec.PackStoreLines || i+1 >= len(s.SectorWrites) {
		return 1
	}

	const sector = vectorcacheprotocol.StoreSectorBytes
	a, b := &s.SectorWrites[i], &s.SectorWrites[i+1]
	if a.Store == 0 || a.Store != b.Store || a.WriteThrough != b.WriteThrough || a.DeviceScope != b.DeviceScope ||
		!b.Ready || b.OutID != 0 || a.Write.PID != b.Write.PID ||
		a.Write.Address%(2*sector) != 0 || a.Write.Address+sector != b.Write.Address ||
		!a.fullSector() || !b.fullSector() || m.hasOlderUnsentSector(i+1) {
		return 1
	}

	a.Write.Data = append(a.Write.Data, b.Write.Data...)
	a.Write.DirtyMask = nil
	a.Members = append(a.Members, b.Members...)
	s.SectorWrites = slices.Delete(s.SectorWrites, i+1, i+2)
	return 2
}

func (w *sectorWrite) fullSector() bool {
	return len(w.Write.Data) == vectorcacheprotocol.StoreSectorBytes && !slices.Contains(w.Write.DirtyMask, false)
}

// A member spanning the boundary is counted once for each half it wrote.
func (w *sectorWrite) memberSectors(id uint64) int {
	n := 0
	for _, member := range w.Members {
		if member == id {
			n++
		}
	}
	return n
}
