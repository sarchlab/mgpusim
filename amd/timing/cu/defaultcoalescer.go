package cu

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

type defaultCoalescer struct {
	ids               interface{ NewID() uint64 }
	log2CacheLineSize uint64
}

func (c defaultCoalescer) generateMemTransactions(
	wf *Wavefront,
) ([]VectorMemAccessInfo, zeroWords) {
	op := wf.emulation()
	c.validateVectorMemoryInstruction(op.Inst())
	if c.isLoadInst(op.Inst()) {
		addresses, active, zeros := c.readLaneAddresses(op)
		reqs := c.generateReadReqs(op, &addresses, active, zeros)
		return c.generateReadTransactions(op, reqs, &addresses, active, zeros), zeros
	}
	reqs := c.generateWriteReqs(op)
	return c.generateWriteTransactions(op, reqs), zeroWords{}
}

func (c defaultCoalescer) validateVectorMemoryInstruction(inst *insts.Inst) {
	switch inst.FormatType {
	case insts.MUBUF:
		inst.BufferBytes() // rejects unsupported MUBUF opcodes
		return
	case insts.FLAT:
		if inst.Opcode >= 16 && inst.Opcode <= 31 {
			return
		}
	}
	panic("unsupported vector memory instruction")
}

func (c defaultCoalescer) generateReadReqs(
	wf *operationWave, addresses *[64]uint64, active uint64, zeros zeroWords,
) []messaging.Msg {
	inst := wf.Inst()
	reqs := []messaging.Msg{}
	regCount := c.instRegCount(inst)

	for i := uint(0); i < 64; i++ {
		if !laneMasked(active, i) {
			continue
		}

		addr := addresses[i]
		for j := 0; j < regCount; j++ {
			if laneMasked(zeros[j], i) {
				break
			}
			c.findOrCreateReadReq(&reqs, addr+uint64(4*j))
		}
	}

	return reqs
}

func (c defaultCoalescer) generateWriteReqs(
	wf *operationWave,
) []messaging.Msg {
	addresses, exec, zeros := c.readLaneAddresses(wf)
	inst := wf.Inst()
	reqs := []messaging.Msg{}

	for i := uint(0); i < 64; i++ {
		if !laneMasked(exec, i) {
			continue
		}

		addr := addresses[i]
		if inst.FormatType == insts.MUBUF && inst.BufferBytes() < 4 {
			c.findOrCreateWriteReq(&reqs, addr, wf.ReadOperandBytes(inst.Data, int(i), inst.BufferBytes()))
			continue
		}
		regCount := uint(c.instRegCount(inst))
		for j := uint(0); j < regCount; j++ {
			if laneMasked(zeros[j], i) {
				break
			}
			dataReg := insts.NewVRegOperand(
				inst.Data.Register.RegIndex()+int(j),
				inst.Data.Register.RegIndex()+int(j),
				1,
			)
			dataVal := uint32(wf.ReadOperand(dataReg, int(i)))
			c.findOrCreateWriteReq(&reqs, addr+uint64(j*4),
				insts.Uint32ToBytes(dataVal))
		}
	}

	return reqs
}

func (c defaultCoalescer) generateReadTransactions(
	wf *operationWave,
	reqs []messaging.Msg, addresses *[64]uint64, active uint64, zeros zeroWords,
) []VectorMemAccessInfo {
	transactions := []VectorMemAccessInfo{}
	for _, req := range reqs {
		transaction := VectorMemAccessInfo{
			Read:      req,
			Wavefront: wf.view,
			InstID:    wf.InstID(),
		}

		c.addLaneInfo(&transaction, wf, addresses, active, zeros)

		transactions = append(transactions, transaction)
	}
	return transactions
}

func (c defaultCoalescer) generateWriteTransactions(
	wf *operationWave,
	reqs []messaging.Msg,
) []VectorMemAccessInfo {
	transactions := []VectorMemAccessInfo{}
	for _, req := range reqs {
		transaction := VectorMemAccessInfo{
			Write:     req,
			Wavefront: wf.view,
			InstID:    wf.InstID(),
		}

		transactions = append(transactions, transaction)
	}
	return transactions
}

func (c defaultCoalescer) findOrCreateReadReq(
	reqs *[]messaging.Msg,
	addr uint64,
) messaging.Msg {
	for _, req := range *reqs {
		if c.isInSameCacheLine(addr, req.Payload.(memprotocol.ReadReq).Address) {
			return req
		}
	}

	req := messaging.Msg{ID: c.ids.NewID(), Payload: memprotocol.ReadReq{Address: c.cacheLineID(addr),
		AccessByteSize: 1 << c.log2CacheLineSize}}

	*reqs = append(*reqs, req)
	return req
}

func (c defaultCoalescer) findOrCreateWriteReq(
	reqs *[]messaging.Msg,
	addr uint64,
	data []byte,
) messaging.Msg {
	for _, req := range *reqs {
		if c.isInSameCacheLine(addr, req.Payload.(memprotocol.WriteReq).Address) {
			c.mergeDataWithReq(req, addr, data)
			return req
		}
	}

	req := messaging.Msg{ID: c.ids.NewID(), Payload: memprotocol.WriteReq{Address: c.cacheLineID(addr),
		Data:      make([]byte, 1<<c.log2CacheLineSize),
		DirtyMask: make([]bool, 1<<c.log2CacheLineSize)}}

	c.mergeDataWithReq(req, addr, data)
	*reqs = append(*reqs, req)
	return req
}

func (c defaultCoalescer) mergeDataWithReq(
	req messaging.Msg,
	addr uint64,
	data []byte,
) {
	c.addressRangeMustFallInReq(req, addr, data)

	offset := c.addrOffsetInCacheLine(addr)

	for i, b := range data {
		req.Payload.(memprotocol.WriteReq).Data[int(offset)+i] = b
		req.Payload.(memprotocol.WriteReq).DirtyMask[int(offset)+i] = true
	}
}

func (c defaultCoalescer) addressRangeMustFallInReq(
	req messaging.Msg,
	addr uint64,
	data []byte,
) {
	if addr < req.Payload.(memprotocol.WriteReq).Address {
		panic("addr < req.Address")
	}

	if addr+uint64(
		len(data),
	) > req.Payload.(memprotocol.WriteReq).Address+uint64(
		len(req.Payload.(memprotocol.WriteReq).Data),
	) {
		panic("req cannot hold data")
	}
}

func (c defaultCoalescer) addLaneInfo(
	transaction *VectorMemAccessInfo,
	wf *operationWave, addresses *[64]uint64, active uint64, zeros zeroWords,
) {
	inst := wf.Inst()
	req := transaction.Read
	regCount := c.instRegCount(inst)

	for i := uint(0); i < 64; i++ {
		if !laneMasked(active, i) {
			continue
		}

		for j := 0; j < regCount; j++ {
			if laneMasked(zeros[j], i) {
				break
			}
			addr := addresses[i] + uint64(j*4)
			var reg *insts.Reg
			if !inst.BufferLDS {
				reg = insts.VReg(inst.Dst.Register.RegIndex() + j)
			}
			if c.isInSameCacheLine(addr, req.Payload.(memprotocol.ReadReq).Address) {
				laneInfo := vectorMemAccessLaneInfo{
					laneID:                int(i),
					reg:                   reg,
					regCount:              1,
					addrOffsetInCacheLine: c.addrOffsetInCacheLine(addr),
				}
				transaction.laneInfo = append(
					transaction.laneInfo, laneInfo)
			}
		}
	}
}

func (c defaultCoalescer) readLaneAddresses(wf *operationWave) ([64]uint64, uint64, zeroWords) {
	var zeros zeroWords
	var addresses [64]uint64
	active := wf.EXEC()
	inst := wf.Inst()
	var descriptor insts.BufferDescriptor
	if inst.FormatType == insts.MUBUF {
		descriptor = insts.ReadBufferDescriptor(wf, inst.Base)
	}
	for lane := 0; lane < 64; lane++ {
		mask := uint64(1) << lane
		if active&mask == 0 {
			continue
		}
		if inst.FormatType == insts.MUBUF {
			addr, valid := descriptor.BufferAccess(wf, inst, lane)
			for j := (valid + 3) / 4; j < c.instRegCount(inst); j++ {
				zeros[j] |= mask
			}
			if valid == 0 {
				active &^= mask
			}
			addresses[lane] = addr
		} else {
			addresses[lane] = c.readFlatAddr(wf, inst, lane)
		}
	}
	return addresses, active, zeros
}

func (c defaultCoalescer) readFlatAddr(
	wf *operationWave,
	inst *insts.Inst,
	laneID int,
) uint64 {
	// Handle SAddr mode.
	// Use inst.Addr.RegCount to determine the addressing mode. The disassembler
	// already resolves the architecture-dependent SADDR/OFF rule at decode time
	// (see amd/insts/disassembler.go decodeFLAT, keyed on IsCDNA3), so:
	//   RegCount=1 -> SAddr mode (scalar base + 32-bit VGPR offset)
	//   RegCount=2 -> OFF mode   (64-bit VGPR pair as the full address)
	// This requires the timing CU to decode with the correct arch; the MI300X
	// timing config wires a CDNA3 disassembler via WithDecoderBuilder.
	hasSAddr := inst.Addr.RegCount == 1
	var scalarBase uint64
	if hasSAddr && inst.SAddr != nil {
		sAddrReg := int(inst.SAddr.IntValue)
		sAddrOperand := insts.NewSRegOperand(sAddrReg, sAddrReg, 2)
		scalarBase = wf.ReadOperand(sAddrOperand, 0)
	}

	var signedOffset int64
	if inst.Offset0 != 0 {
		signedOffset = int64(int32(inst.Offset0))
	}

	vgprAddr := wf.ReadOperand(inst.Addr, laneID)

	var finalAddr uint64
	if hasSAddr {
		finalAddr = scalarBase + (vgprAddr & 0xFFFFFFFF)
	} else {
		finalAddr = vgprAddr
	}

	finalAddr = uint64(int64(finalAddr) + signedOffset)

	return finalAddr
}

func (c defaultCoalescer) isInSameCacheLine(addr1, addr2 uint64) bool {
	return c.cacheLineID(addr1) == c.cacheLineID(addr2)
}

func (c defaultCoalescer) cacheLineID(addr uint64) uint64 {
	return addr >> c.log2CacheLineSize << c.log2CacheLineSize
}

func (c defaultCoalescer) addrOffsetInCacheLine(addr uint64) uint64 {
	return addr & ((1 << c.log2CacheLineSize) - 1)
}

func (c defaultCoalescer) isLoadInst(inst *insts.Inst) bool {
	if inst.FormatType == insts.MUBUF {
		return inst.Data == nil
	}
	return inst.Opcode >= 6 && inst.Opcode <= 23
}

func (c defaultCoalescer) instRegCount(inst *insts.Inst) int {
	if inst.FormatType == insts.MUBUF {
		return max(1, inst.BufferBytes()/4)
	}
	switch inst.Opcode {
	case 16, 17, 18, 19, 20:
		return 1
	case 24, 25, 26, 27, 28:
		return 1
	case 21, 29:
		return 2
	case 22, 30:
		return 3
	case 23, 31:
		return 4
	default:
		panic("not supported opcode")
	}
}

func laneMasked(exec uint64, laneID uint) bool {
	return exec&(1<<laneID) > 0
}
