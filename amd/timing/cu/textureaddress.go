package cu

import (
	"encoding/binary"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// Within a 16-lane slice, uniform and contiguous addresses coalesce together.
// Other patterns merge matching blocks among lanes i, i+4, i+8 and i+12.
// Each member covers a real configured cache block, even for unaligned accesses.
func (u *textureUnit) plan(w *Wavefront) []textureBatch {
	op := w.emulation()
	u.addresses.validateVectorMemoryInstruction(op.Inst())
	size, words := textureAccessShape(op.Inst())
	addrs, mask := u.addresses.readLaneAddresses(op)
	var batches []textureBatch
	for base := 0; base < 64; base += 16 {
		interleave := 4
		if regularSlice(&addrs, mask, base, size*words) {
			interleave = 1
		}
		for i := 0; i < interleave; i++ {
			var members []textureMember
			for lane := base + i; lane < base+16; lane += interleave {
				if laneMasked(mask, uint(lane)) {
					members = u.planLane(members, w, lane, addrs[lane], size, words)
				}
			}
			for len(members) > 0 {
				n := min(len(members), u.cu.comp.Spec.Texture.BatchWidth)
				batches = append(batches, textureBatch{Inst: w.InstID(), Wave: w.handle,
					Members: members[:n:n], NonTemporal: op.Inst().NonTemporal})
				members = members[n:]
			}
		}
	}
	// Only real read batches participate in the completion notification.
	if len(batches) > 0 && u.cu.comp.Spec.Texture.modelsReadCompletion() && u.addresses.isLoadInst(op.Inst()) {
		batches[0].FirstRead = true
		batches[len(batches)-1].ReadDepth = readPositionDepth(&addrs, mask, size*words)
	}
	// Indexed BUFFER lanes outside the descriptor bounds write zero without a
	// memory request. They share the CU's ordered return and register ports.
	if zeros := op.EXEC() &^ mask; zeros != 0 {
		batches = append(batches, textureBatch{Inst: w.InstID(), Wave: w.handle, ZeroLanes: zeros})
	}
	return batches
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
		idx := reg.Register.RegIndex() + word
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
