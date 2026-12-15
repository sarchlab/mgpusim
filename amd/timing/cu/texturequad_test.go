package cu

import (
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// loadLanes lists the lanes that a load batch writes, in order.
func loadLanes(b textureBatch) []int {
	var lanes []int
	for _, m := range b.Members {
		for _, d := range m.Destinations {
			if !slices.Contains(lanes, d.Lane) {
				lanes = append(lanes, d.Lane)
			}
		}
	}
	slices.Sort(lanes)
	return lanes
}

// A load or store of two to four dwords per lane issues its lanes four at a
// time, also when they are contiguous: MI300X reports no coalescable wave for
// global_load_dwordx2 and dwordx4, keeps TA busy for sixteen batches and makes
// sixteen cache accesses for a packed wave (TD_COALESCABLE_WAVEFRONT,
// TA_TA_BUSY, TCP_TOTAL_CACHE_ACCESSES). A one-dword access keeps its slices
// and its lane groups i, i+4, i+8, i+12.
func TestWideAccessIssuesQuadsOfConsecutiveLanes(t *testing.T) {
	const loadDword, loadX2, loadX4, storeDword, storeX4 = 20, 21, 23, 28, 31
	for _, tc := range []struct {
		name             string
		opcode           byte
		stride           int
		quads            bool
		batches, members int
	}{
		{"dword, contiguous", loadDword, 4, true, 4, 4},
		{"dword, 8 B", loadDword, 8, true, 16, 16},
		{"dwordx2, packed", loadX2, 8, true, 16, 16},
		{"dwordx4, packed", loadX4, 16, true, 16, 16},
		{"dwordx4, packed, no quads", loadX4, 16, false, 4, 8},
		{"dwordx4, four lanes per line", loadX4, 32, true, 16, 16},
		{"dwordx4, a line per lane", loadX4, 128, true, 16, 64},
		{"store dword, contiguous", storeDword, 4, true, 4, 4},
		{"store dwordx4, packed", storeX4, 16, true, 16, 16},
		{"store dwordx4, packed, no quads", storeX4, 16, false, 4, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.Texture = TextureSpec{TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 16,
				WideQuads: tc.quads}
			spec.Log2VectorCachelineSize = 7
			f := configuredTextureFixture(t, spec, false)
			w := f.wave(tc.opcode, ^uint64(0), 0, tc.stride)
			batches := f.u.plan(w)
			wide := tc.quads && tc.opcode != loadDword && tc.opcode != storeDword
			members := 0
			for i, b := range batches {
				members += len(b.Members)
				if b.Quad != wide {
					t.Fatalf("batch %d: quad=%t", i, b.Quad)
				}
				if !wide || tc.opcode >= storeDword {
					continue
				}
				if lanes := loadLanes(b); !slices.Equal(lanes, []int{4 * i, 4*i + 1, 4*i + 2, 4*i + 3}) {
					t.Fatalf("batch %d holds lanes %v", i, lanes)
				}
			}
			if len(batches) != tc.batches || members != tc.members {
				t.Fatalf("%d batches with %d lines, want %d with %d", len(batches), members, tc.batches, tc.members)
			}
		})
	}
}

// Each sector of a store names the lanes that begin in it and the line
// members that write it.
func TestStoreSectorsCountLanesAndMembers(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		opcode                          byte
		stride, sectors, lanes, members int
	}{
		{"dword at 8 B", 28, 8, 8, 8, 4},
		{"dword at 16 B", 28, 16, 16, 4, 4},
		{"dwordx2, packed", 29, 8, 8, 8, 2},
		{"dwordx4, packed", 31, 16, 16, 4, 1},
		{"dwordx4 at 32 B", 31, 32, 32, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.Texture = TextureSpec{TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 16,
				WideQuads: true}
			spec.Log2VectorCachelineSize = 7
			f := configuredTextureFixture(t, spec, false)
			sectors := map[uint64]vectorcacheprotocol.StoreSector{}
			for _, b := range f.u.plan(f.wave(tc.opcode, ^uint64(0), 0, tc.stride)) {
				for _, m := range b.Members {
					for _, s := range m.Sectors {
						sectors[s.ID] = s
					}
				}
			}
			if len(sectors) != tc.sectors {
				t.Fatalf("%d sectors, want %d", len(sectors), tc.sectors)
			}
			for _, s := range sectors {
				if s.Lanes != tc.lanes || s.Members != tc.members {
					t.Fatalf("a sector with %d lanes in %d members, want %d in %d", s.Lanes, s.Members, tc.lanes, tc.members)
				}
			}
		})
	}
}

func TestDescendingGroupsOnlyReordersInterleavedBatches(t *testing.T) {
	for _, desc := range []bool{false, true} {
		spec := DefaultSpec()
		spec.Texture = TextureSpec{TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 16,
			WideQuads: true, DescendingGroups: desc}
		spec.Log2VectorCachelineSize = 7
		f := configuredTextureFixture(t, spec, false)
		for _, tc := range []struct {
			op     byte
			stride int
		}{{20, 128}, {20, 4}, {21, 8}} {
			batches := f.u.plan(f.wave(tc.op, ^uint64(0), 0, tc.stride))
			n := 16
			if tc.stride == 4 {
				n = 4
			}
			if len(batches) != n {
				t.Fatalf("got %d batches, want %d", len(batches), n)
			}
			for i, b := range batches {
				var want []int
				switch tc.stride {
				case 4:
					for lane := 0; lane < 16; lane++ {
						want = append(want, i*16+lane)
					}
				case 8:
					want = []int{i * 4, i*4 + 1, i*4 + 2, i*4 + 3}
				default:
					group := i % 4
					if desc {
						group = 3 - group
					}
					first := i/4*16 + group
					want = []int{first, first + 4, first + 8, first + 12}
				}
				if lanes := loadLanes(b); !slices.Equal(lanes, want) {
					t.Fatalf("descending %t, stride %d, batch %d: %v vs %v", desc, tc.stride, i, lanes, want)
				}
			}
		}
	}
}
