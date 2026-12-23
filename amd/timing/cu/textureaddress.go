package cu

import (
	"encoding/binary"
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// globalBase follows readFlatAddr's decoded addressing mode. OFF and plain
// FLAT use a VGPR pair. Ordered operations never reach the TA input.
func globalBase(i *insts.Inst) insts.RegType {
	if i.FormatType != insts.FLAT || i.Segment != 2 || (!isFLATLoad(i) && !isFLATStore(i)) ||
		i.Addr == nil || i.Addr.RegCount != 1 || i.SAddr == nil {
		return insts.InvalidRegType
	}
	n := i.SAddr.IntValue
	if n < 0 || n >= insts.S101-insts.S0 {
		return insts.InvalidRegType
	}
	return insts.S0 + insts.RegType(n)
}

// Within a 16-lane slice, uniform and contiguous addresses coalesce together.
// Other patterns group lanes i, i+4, i+8 and i+12. A temporal dword
// load can still coalesce runs within individual lines of the slice.
// With WideQuads an access of two to four dwords per lane does neither: it
// issues the four consecutive lanes 4i to 4i+3 together, a quad.
// Each member covers a real configured cache block, even for unaligned accesses.
func (u *textureUnit) plan(w *Wavefront) []textureBatch {
	op := w.emulation()
	u.addresses.validateVectorMemoryInstruction(op.Inst())
	size, words := textureAccessShape(op.Inst())
	addrs, mask, zeros := u.addresses.readLaneAddresses(op)
	quads := words > 1 && u.cu.comp.Spec.Texture.WideQuads
	var batches []textureBatch
	for base := 0; base < 64; base += 16 {
		groups, step := 4, 4
		if quads {
			step = 1
		} else if regularSlice(&addrs, mask, base, size*words) {
			groups, step = 1, 1
		}
		start := len(batches)
		for i := 0; i < groups; i++ {
			first, last := textureGroupBounds(base, i, groups, quads, u.cu.comp.Spec.Texture.DescendingGroups)
			var members []textureMember
			for lane := first; lane < last; lane += step {
				if laneMasked(mask, uint(lane)) {
					valid := zeros.validWords(words, lane)
					members = u.planLane(members, w, lane, addrs[lane], size, valid)
				}
			}
			packed := fullDeviceReadQuad(op.Inst(), quads, members)
			for len(members) > 0 {
				n := min(len(members), u.cu.comp.Spec.Texture.BatchWidth)
				batches = append(batches, textureBatch{Inst: w.InstID(), Wave: w.handle, Quad: quads,
					Members: members[:n:n], NonTemporal: op.Inst().NonTemporal, SC1: op.Inst().SC1,
					DeviceRead64B: packed})
				members = members[n:]
			}
		}
		if groups > 1 && words == 1 && size == 4 && u.addresses.isLoadInst(op.Inst()) &&
			!op.Inst().NonTemporal && !op.Inst().SC1 {
			n := mergeReadRuns(batches[start:])
			batches = batches[:start+n]
		}
	}
	if !u.addresses.isLoadInst(op.Inst()) {
		u.planStoreSectors(batches, deviceScope(op.Inst()))
		for i := range batches {
			batches[i].StoreReply = u.cu.comp.Spec.Texture.StoreReply
		}
	}
	// Only real read batches participate in the completion notification.
	if len(batches) > 0 && u.cu.comp.Spec.Texture.modelsReadCompletion() && u.addresses.isLoadInst(op.Inst()) {
		batches[0].FirstRead = true
		batches[len(batches)-1].ReadDepth = readPositionDepth(&addrs, mask, size*words)
	}
	// BUFFER load lanes outside the descriptor bounds write zero without a
	// memory request. They share the CU's ordered return and register ports.
	if zeros != (zeroWords{}) && u.addresses.isLoadInst(op.Inst()) {
		batches = append(batches, textureBatch{Inst: w.InstID(), Wave: w.handle, ZeroLanes: zeros[words-1], ZeroWords: zeros})
	}
	if op.Inst().BufferLDS {
		for i := range batches {
			batches[i].LDSBase = w.execution().M0
		}
	}
	return batches
}

// A complete quad returns four consecutive dwords to each of four lanes.
// Check the actual footprint before splitting the group into TA batches.
// A repeated address or a missing BUFFER component leaves a hole.
func fullDeviceReadQuad(inst *insts.Inst, quads bool, members []textureMember) bool {
	if !quads || !deviceScope(inst) || len(members) != 1 {
		return false
	}
	dests := members[0].Destinations
	if len(dests) != 16 || dests[0].LineOffset%64 != 0 {
		return false
	}
	for i, d := range dests {
		if d.Bytes != 4 || d.LineOffset != dests[0].LineOffset+4*i {
			return false
		}
	}
	return true
}

// For gfx942 loads and stores SC1 is the high scope bit. The decoder
// stores SC0 in GlobalLevelCoherent. Only 10 (device) has evidence for
// a wider read window and single publication. Keep 11 (system) unchanged.
func deviceScope(inst *insts.Inst) bool { return inst.SC1 && !inst.GlobalLevelCoherent }

// mergeReadRuns collects consecutive dwords of a line in one SIMD16 slice.
// The last contributing group sends the request. Other lines retain
// their original groups. Return the number of nonempty TA batches.
func mergeReadRuns(batches []textureBatch) int {
	type run struct {
		last      *textureMember
		offset    int
		irregular bool
	}
	lines := make(map[uint64]run)
	for i := range batches {
		for j := range batches[i].Members {
			m := &batches[i].Members[j]
			line := m.Message.Payload.(memprotocol.ReadReq).Address
			r := lines[line]
			if r.last == nil {
				d := m.Destinations[0]
				// As in regularSlice, masked lanes can leave holes.
				r.offset = d.LineOffset - d.Lane*4
			}
			r.last = m
			for _, d := range m.Destinations {
				if d.Bytes != 4 || d.LineOffset-d.Lane*4 != r.offset {
					r.irregular = true
				}
			}
			lines[line] = r
		}
	}
	for i := range batches {
		b := &batches[i]
		kept := b.Members[:0]
		for j := range b.Members {
			m := &b.Members[j]
			r := lines[m.Message.Payload.(memprotocol.ReadReq).Address]
			if !r.irregular && r.last != m {
				r.last.Destinations = append(r.last.Destinations, m.Destinations...)
			} else {
				kept = append(kept, *m)
			}
		}
		b.Members = kept
	}
	return len(slices.DeleteFunc(batches, func(b textureBatch) bool {
		return len(b.Members) == 0
	}))
}

// textureGroupBounds returns the first lane and exclusive end of one group.
// Quads always issue in lane order. A regular slice has just one group.
func textureGroupBounds(base, group, groups int, quads, descending bool) (int, int) {
	if quads {
		first := base + 4*group
		return first, first + 4
	}
	if descending {
		group = groups - 1 - group
	}
	return base + group, base + 16
}

func regularSlice(addrs *[64]uint64, mask uint64, base, size int) bool {
	first := -1
	uniform, contiguous := true, true
	for lane := base; lane < base+16; lane++ {
		if !laneMasked(mask, uint(lane)) {
			continue
		}
		if first < 0 {
			first = lane
			continue
		}
		uniform = uniform && addrs[lane] == addrs[first]
		contiguous = contiguous && addrs[lane] == addrs[first]+uint64(size*(lane-first))
	}
	return uniform || contiguous
}

// size is the bytes transferred per VGPR. Each destination, including a
// signed byte or halfword, ultimately consumes one full VGPR write port slot.
func textureAccessShape(inst *insts.Inst) (size, words int) {
	if inst.FormatType == insts.MUBUF {
		n := inst.BufferBytes()
		return min(n, 4), max(n/4, 1)
	}
	switch inst.Opcode {
	case 16, 17, 24:
		return 1, 1
	case 18, 19, 26:
		return 2, 1
	case 20, 21, 22, 23:
		return 4, int(inst.Opcode) - 19
	case 28, 29, 30, 31:
		return 4, int(inst.Opcode) - 27
	default:
		panic("cu: unsupported texture access width")
	}
}

func (u *textureUnit) planLane(
	members []textureMember, w *Wavefront, lane int, addr uint64, size, words int,
) []textureMember {
	read := u.addresses.isLoadInst(w.Inst())
	for word := 0; word < words; word++ {
		reg := w.Inst().Data
		if read {
			reg = w.Inst().Dst
		}
		idx := 0
		if !w.Inst().BufferLDS {
			idx = reg.Register.RegIndex() + word
		}
		var value [4]byte
		if !read {
			op := insts.NewVRegOperand(idx, idx, 1)
			binary.LittleEndian.PutUint32(value[:], uint32(w.emulation().ReadOperand(op, lane)))
		}
		for offset := 0; offset < size; {
			at := addr + uint64(4*word+offset)
			line := u.addresses.cacheLineID(at)
			inLine := int(at - line)
			n := min(size-offset, (1<<u.addresses.log2CacheLineSize)-inLine)
			var m *textureMember
			members, m = u.lineMember(members, w, line, read)
			if read {
				m.Destinations = append(m.Destinations, textureDest{
					Lane: lane, Register: idx, LineOffset: inLine, ValueOffset: offset, Bytes: n,
				})
			} else {
				p := m.Message.Payload.(memprotocol.WriteReq)
				if word == 0 && offset == 0 {
					m.StoreLanes++
					m.LaneStarts = append(m.LaneStarts, inLine)
				}
				copy(p.Data[inLine:inLine+n], value[offset:offset+n])
				for j := range n {
					p.DirtyMask[inLine+j] = true
				}
			}
			offset += n
		}
	}
	return members
}

func (u *textureUnit) lineMember(
	members []textureMember, w *Wavefront, line uint64, read bool,
) ([]textureMember, *textureMember) {
	for i, m := range members {
		switch p := m.Message.Payload.(type) {
		case memprotocol.ReadReq:
			if p.Address == line {
				return members, &members[i]
			}
		case memprotocol.WriteReq:
			if p.Address == line {
				return members, &members[i]
			}
		}
	}
	n := 1 << u.addresses.log2CacheLineSize
	msg := messaging.Msg{ID: u.cu.comp.NewID(), Src: u.port().AsRemote(),
		Dst: u.cu.comp.Spec.VectorMemModules.Destinations[0], TrafficBytes: 4}
	if read {
		msg.Payload = memprotocol.ReadReq{PID: w.PID(), Address: line, AccessByteSize: uint64(n)}
	} else {
		msg.Payload = memprotocol.WriteReq{PID: w.PID(), Address: line, Data: make([]byte, n), DirtyMask: make([]bool, n)}
		msg.TrafficBytes += n
	}
	members = append(members, textureMember{Message: msg})
	return members, &members[len(members)-1]
}

// lanesStartingIn counts the lanes of a store member whose first byte is at
// line offsets off to end.
func (m *textureMember) lanesStartingIn(off, end int) int {
	n := 0
	for _, start := range m.LaneStarts {
		if start >= off && start < end {
			n++
		}
	}
	return n
}

// Keep all the original TA batches and cache-line members. Sectors describe
// which of their bytes contribute to each lower write.
func (u *textureUnit) planStoreSectors(batches []textureBatch, device bool) {
	type sectorPlan struct {
		id             uint64
		members, lanes int
	}
	byAddress := make(map[uint64]*sectorPlan)
	for _, batch := range batches {
		for i := range batch.Members {
			member := &batch.Members[i]
			write := member.Message.Payload.(memprotocol.WriteReq)
			for off := 0; off < len(write.Data); off += vectorcacheprotocol.StoreSectorBytes {
				end := min(off+vectorcacheprotocol.StoreSectorBytes, len(write.Data))
				if !slices.Contains(write.DirtyMask[off:end], true) {
					continue
				}
				addr := write.Address + uint64(off)
				plan := byAddress[addr]
				if plan == nil {
					plan = &sectorPlan{id: u.cu.comp.NewID()}
					byAddress[addr] = plan
				}
				plan.members++
				plan.lanes += member.lanesStartingIn(off, end)
				member.Sectors = append(member.Sectors,
					vectorcacheprotocol.StoreSector{ID: plan.id, Offset: off, DeviceScope: device})
			}
		}
	}
	store, members := u.cu.comp.NewID(), 0
	for _, batch := range batches {
		members += len(batch.Members)
	}
	for _, batch := range batches {
		for _, member := range batch.Members {
			addr := member.Message.Payload.(memprotocol.WriteReq).Address
			for i, s := range member.Sectors {
				plan := byAddress[addr+uint64(s.Offset)]
				member.Sectors[i].Members, member.Sectors[i].Lanes = plan.members, plan.lanes
				member.Sectors[i].Store, member.Sectors[i].StoreMembers = store, members
			}
		}
	}
}
