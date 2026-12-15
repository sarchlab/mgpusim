package cu

import (
	"encoding/binary"
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// Within a 16-lane slice, uniform and contiguous addresses coalesce together.
// Other patterns merge matching blocks among lanes i, i+4, i+8 and i+12.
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
		for i := 0; i < groups; i++ {
			first, last := textureGroupBounds(base, i, groups, quads, u.cu.comp.Spec.Texture.DescendingGroups)
			var members []textureMember
			for lane := first; lane < last; lane += step {
				if laneMasked(mask, uint(lane)) {
					valid := zeros.validWords(words, lane)
					members = u.planLane(members, op, lane, addrs[lane], size, valid)
				}
			}
			for len(members) > 0 {
				n := min(len(members), u.cu.comp.Spec.Texture.BatchWidth)
				batches = append(batches, textureBatch{Inst: w.InstID(), Wave: w.handle, Quad: quads,
					Members: members[:n:n], NonTemporal: op.Inst().NonTemporal, SC1: op.Inst().SC1})
				members = members[n:]
			}
		}
	}
	if !u.addresses.isLoadInst(op.Inst()) {
		u.planStoreSectors(batches)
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
	members []textureMember, op *operationWave, lane int, addr uint64, size, words int,
) []textureMember {
	inst := op.Inst()
	read := u.addresses.isLoadInst(inst)
	reg := inst.Data
	if read {
		reg = inst.Dst
	}
	for word := 0; word < words; word++ {
		idx := 0
		if !inst.BufferLDS {
			idx = reg.Register.RegIndex() + word
		}
		var value [4]byte
		if !read {
			src := insts.NewVRegOperand(idx, idx, 1)
			binary.LittleEndian.PutUint32(value[:], uint32(op.ReadOperand(src, lane)))
		}
		for offset := 0; offset < size; {
			at := addr + uint64(4*word+offset)
			line := u.addresses.cacheLineID(at)
			inLine := int(at - line)
			n := min(size-offset, (1<<u.addresses.log2CacheLineSize)-inLine)
			var m *textureMember
			members, m = u.lineMember(members, op, line, read)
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
	members []textureMember, w *operationWave, line uint64, read bool,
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
func (u *textureUnit) planStoreSectors(batches []textureBatch) {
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
				member.Sectors = append(member.Sectors, vectorcacheprotocol.StoreSector{ID: plan.id, Offset: off})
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
