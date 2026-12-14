package cu

import (
	"encoding/binary"
	"math/bits"
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

type partialTextureValue struct {
	Inst           uint64
	Lane, Register int
	Data           [4]byte
	Received       int
}

// Keep the head resident at the TD exit until all its destination VGPRs
// have been written. A later batch can enter TD during a multi-cycle writeback.
func (u *textureUnit) writeback() bool {
	s := u.state()
	b, ok := s.TD.Peek()
	if !ok {
		return false
	}
	if b.Task != 0 && s.Member == 0 && s.Destination == 0 {
		u.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: b.Task, Kind: tasks.MilestoneKindWork, What: u.cu.comp.Name() + ".TD",
		})
	}
	budget := u.cu.comp.Spec.Texture.WritebackWidth
	if b.ZeroLanes != 0 && !u.writeBoundsZeros(b, budget) {
		return true
	}
	for s.Member < len(b.Members) {
		m := &b.Members[s.Member]
		for s.Destination < len(m.Destinations) {
			if budget == 0 {
				return true
			}
			d := m.Destinations[s.Destination]
			data := m.Message.Payload.(memprotocol.DataReadyRsp).Data[d.LineOffset : d.LineOffset+d.Bytes]
			if u.writeValue(&b, d, data) {
				budget--
			}
			s.Destination++
		}
		s.Destination = 0
		s.Member++
	}
	s.Member = 0
	s.TD.Pop()
	s.InFlight -= b.slots()
	if b.Task != 0 {
		suffix := ".VGPR-writeback"
		if u.cu.instruction(b.Inst).BufferLDS {
			suffix = ".LDS-writeback"
		}
		u.cu.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: b.Task, Kind: tasks.MilestoneKindHardwareResource, What: u.cu.comp.Name() + suffix,
		})
		u.cu.comp.TaskTracker().EndTask(b.Task)
	}
	if b.FirstRead {
		s.FirstReadWrittenAt = u.cu.CurrentTime()
	}
	if b.ReadDepth > 0 {
		u.publishReadCompletion(b)
	}
	if b.Last {
		u.completeTextureInstruction(b)
	}
	return true
}

func (u *textureUnit) completeTextureInstruction(b textureBatch) {
	w := u.cu.wave(b.Wave)
	if b.StoreReply {
		// The count drops here; a zero-count wait sees it after the notice.
		notice := timing.VTimeInPicoSec(u.cu.comp.Spec.Texture.StoreNoticeLatency) * u.cu.comp.Spec.Freq.Period()
		w.state().VectorReadVisibleAt = max(w.state().VectorReadVisibleAt, u.cu.CurrentTime()+notice)
	}
	if u.cu.instruction(b.Inst).FormatType == insts.FLAT {
		w.execution().OutstandingScalarMemAccess--
	}
	w.execution().OutstandingVectorMemAccess--
	u.cu.markInstDataReturned(b.Inst, "TD")
	u.cu.completeInstruction(w, b.Inst)
}

// Destination counts VGPR writes in the zero batch, including all
// words of each out-of-range BUFFER_LOAD_DWORDX4 lane.
func (u *textureUnit) writeBoundsZeros(b textureBatch, budget int) bool {
	s := u.state()
	w := u.cu.wave(b.Wave).execution()
	inst := u.cu.instruction(b.Inst)
	dst := inst.Dst
	_, words := textureAccessShape(inst)
	var zero [4]byte
	for s.Destination < 64*words {
		mask := b.ZeroLanes & (^uint64(0) << (s.Destination / words))
		if mask == 0 {
			break
		}
		if budget == 0 {
			return false
		}
		lane := bits.TrailingZeros64(mask)
		word := s.Destination % words
		s.Destination = lane*words + word + 1
		if !laneMasked(b.ZeroWords[word], uint(lane)) {
			continue
		}
		if inst.BufferLDS {
			insts.WriteBufferLDS(u.cu.wave(b.Wave).group().state().LDS, b.LDSBase, lane, zero[:])
		} else {
			u.cu.VRegFile[w.SIMDID].Write(RegisterAccess{
				Reg: insts.VReg(dst.Register.RegIndex() + word), RegCount: 1, WaveOffset: w.VRegOffset, LaneID: lane, Data: zero[:],
			})
		}
		budget--
	}
	s.Destination = 0
	return true
}

func (u *textureUnit) writeValue(b *textureBatch, d textureDest, data []byte) bool {
	inst := u.cu.instruction(b.Inst)
	size, _ := textureAccessShape(inst)
	var value [4]byte
	if d.Bytes != size {
		var ready bool
		value, ready = u.collect(b.Inst, d, data, size)
		if !ready {
			return false
		}
	} else {
		copy(value[:], data)
	}
	switch {
	case inst.FormatType == insts.MUBUF && inst.BufferBytes() <= 2:
		binary.LittleEndian.PutUint32(value[:], uint32(inst.BufferHalfword(value[:])))
	case inst.FormatType == insts.FLAT && inst.Opcode == 17:
		binary.LittleEndian.PutUint32(value[:], uint32(int32(int8(value[0]))))
	case inst.FormatType == insts.FLAT && inst.Opcode == 19:
		binary.LittleEndian.PutUint32(value[:], uint32(int32(int16(binary.LittleEndian.Uint16(value[:])))))
	}
	if inst.BufferLDS {
		insts.WriteBufferLDS(u.cu.wave(b.Wave).group().state().LDS, b.LDSBase, d.Lane, value[:])
		return true
	}
	w := u.cu.wave(b.Wave).execution()
	u.cu.VRegFile[w.SIMDID].Write(RegisterAccess{Reg: insts.VReg(d.Register), RegCount: 1,
		WaveOffset: u.cu.wave(b.Wave).emulation().operandOffset(inst.Dst), LaneID: d.Lane, Data: value[:]})
	return true
}

// A value straddling a block may be returned by different batches. Assemble
// only these values; the common aligned path needs no collection or lookup.
func (u *textureUnit) collect(inst uint64, d textureDest, data []byte, size int) ([4]byte, bool) {
	s := u.state()
	i := slices.IndexFunc(s.Partial, func(p partialTextureValue) bool {
		return p.Inst == inst && p.Register == d.Register && p.Lane == d.Lane
	})
	if i < 0 {
		i = len(s.Partial)
		s.Partial = append(s.Partial, partialTextureValue{Inst: inst, Register: d.Register, Lane: d.Lane})
	}
	p := &s.Partial[i]
	copy(p.Data[d.ValueOffset:], data)
	p.Received += d.Bytes
	if p.Received != size {
		return [4]byte{}, false
	}
	value := p.Data
	s.Partial = slices.Delete(s.Partial, i, i+1)
	return value, true
}
