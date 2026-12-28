package cu

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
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

func TestPackedStoreQuadsGatherInSlice(t *testing.T) {
	for _, width := range []int{4, 8} {
		f := newTextureFixture(t, 7)
		s := &f.u.cu.comp.Spec.Texture
		s.PackedStoreQuads, s.DescendingGroups, s.StoreReply = true, true, true
		w := f.wave(28, ^uint64(0), 0, 4)
		for lane := range 64 {
			addr := lane/width*448 + (lane%width)*4
			w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(addr))
			w.emulation().WriteOperand(w.Inst().Data, lane, uint64(lane+1))
		}
		plan := f.u.plan(w)
		if len(plan) != 4 {
			t.Fatalf("width %d: got %d batches, want one per SIMD16", width, len(plan))
		}
		for i, batch := range plan {
			if !batch.StoreReply || batch.Quad || len(batch.Members) != 16/width {
				t.Fatalf("width %d: unexpected batch %d: %+v", width, i, batch)
			}
			for j, m := range batch.Members {
				checkPackedStoreRow(t, m, i*16/width+j, width)
			}
		}
	}
}

func checkPackedStoreRow(t *testing.T, m textureMember, row, width int) {
	t.Helper()
	addr := row * 448
	off := addr % 128
	req := m.Message.Payload.(memprotocol.WriteReq)
	if req.Address != uint64(addr-off) || m.StoreLanes != width || len(m.Sectors) != 1 {
		t.Fatalf("width %d, row %d: unexpected line or lane count", width, row)
	}
	sector := m.Sectors[0]
	if sector.Offset != off || sector.Members != 1 || sector.Lanes != width || sector.StoreMembers != 64/width {
		t.Fatalf("width %d, row %d: unexpected sector %+v", width, row, sector)
	}
	if len(req.DirtyMask) != 128 {
		t.Fatalf("width %d, row %d: wrong mask length %d", width, row, len(req.DirtyMask))
	}
	for k, dirty := range req.DirtyMask {
		if dirty != (k >= off && k < off+4*width) {
			t.Fatalf("width %d, row %d: wrong dirty byte %d", width, row, k)
		}
	}
	for k := range width {
		got := binary.LittleEndian.Uint32(req.Data[off+4*k:])
		if got != uint32(row*width+k+1) {
			t.Fatalf("width %d, row %d: wrong value %d at column %d", width, row, got, k)
		}
	}
}

func TestPackedStoreQuadsPreserveOtherGrouping(t *testing.T) {
	for _, mode := range []string{
		"disabled", "masked", "pairs", "alias", "misaligned", "gap", "sparse", "sc1", "nt-load",
	} {
		t.Run(mode, func(t *testing.T) {
			f := newTextureFixture(t, 7)
			f.u.cu.comp.Spec.Texture.PackedStoreQuads = mode != "disabled"
			op := byte(28)
			if mode == "nt-load" {
				op = 20
			}
			w := f.wave(op, 0xffff, 0, 4)
			w.Inst().SC1 = mode == "sc1"
			w.Inst().NonTemporal = mode == "nt-load"
			if mode == "masked" {
				w.execution().EXEC &^= 1
			}
			for i := range 16 {
				addr := i/4*256 + i%4*4
				switch mode {
				case "pairs":
					addr = i/2*256 + i%2*4
				case "alias":
					addr = (i/4%2)*256 + i%4*4
				case "misaligned":
					addr += 4
				case "gap":
					addr = i/4*32 + i%4*4
				case "sparse":
					addr = i * 128
				}
				w.emulation().WriteOperand(w.Inst().Addr, i, uint64(addr))
			}
			if n := len(f.u.plan(w)); n != 4 {
				t.Fatalf("got %d batches, want all four lane groups", n)
			}
		})
	}
}

func TestPackedStoreQuadsPreserveOtherStoreWidths(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opcode  byte
		stride  int
		quad    bool
		members int
	}{
		// Use dword-spaced addresses so that only the access size rules
		// out gathering these byte and halfword stores.
		{"byte", 24, 4, false, 4},
		{"halfword", 26, 4, false, 4},
		{"dwordx2", 29, 8, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTextureFixture(t, 7)
			s := &f.u.cu.comp.Spec.Texture
			s.PackedStoreQuads, s.WideQuads = true, true
			w := f.wave(tc.opcode, 0xffff, 0, tc.stride)
			for lane := range 16 {
				addr := lane/4*256 + lane%4*tc.stride
				w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(addr))
			}
			plan := f.u.plan(w)
			if len(plan) != 4 {
				t.Fatalf("got %d batches, want four", len(plan))
			}
			for i, batch := range plan {
				if batch.Quad != tc.quad || len(batch.Members) != tc.members {
					t.Fatalf("batch %d: quad=%t, members=%d", i, batch.Quad, len(batch.Members))
				}
			}
		})
	}
}

// Two slices repeat the same addresses. Restore the gathered batches already
// in flight and check their NT flag, sector membership, data and slice order.
func TestPackedStoreQuadsRepeatedNTStores(t *testing.T) {
	f := newTextureFixture(t, 7)
	f.u.cu.comp.Spec.Texture.PackedStoreQuads = true
	w := f.wave(28, 0xffffffff, 0, 4)
	w.Inst().NonTemporal = true
	for lane := range 32 {
		addr := lane%16/4*256 + (lane%4)*4
		w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(addr))
		w.emulation().WriteOperand(w.Inst().Data, lane, uint64(lane+1))
	}
	f.u.AcceptWave(w)
	for cycle := range 3 {
		f.at(cycle)
		f.u.Run()
	}
	var saved bytes.Buffer
	if err := f.u.cu.comp.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next := newTextureFixture(t, 7)
	if err := next.u.cu.comp.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next.u.state().TA.BindClock(next.clock)
	next.u.state().TD.BindClock(next.clock)
	for cycle := 3; cycle < 30; cycle++ {
		next.at(cycle)
		next.u.Run()
	}
	if len(next.p.sent) != 2 {
		t.Fatalf("got %d envelopes, want two", len(next.p.sent))
	}
	first := next.p.sent[0].Payload.(vectorbatch.SectorWriteReq)
	for slice, msg := range next.p.sent {
		b := msg.Payload.(vectorbatch.SectorWriteReq)
		if !b.NonTemporal || len(b.Members) != 4 {
			t.Fatalf("slice %d: unexpected NT batch %+v", slice, b)
		}
		for j, req := range vectorbatch.Requests(msg) {
			sec := b.Sectors[j][0]
			if sec.ID != first.Sectors[j][0].ID || sec.Members != 2 || sec.Lanes != 8 || sec.StoreMembers != 8 {
				t.Fatalf("slice %d, line %d: wrong sector %+v", slice, j, sec)
			}
			data := req.Payload.(memprotocol.WriteReq).Data
			if binary.LittleEndian.Uint32(data) != uint32(16*slice+j*4+1) {
				t.Fatalf("slice %d, line %d: repeated store out of order", slice, j)
			}
		}
	}
}
