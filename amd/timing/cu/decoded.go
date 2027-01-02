package cu

import "github.com/sarchlab/mgpusim/v5/amd/insts"

// maxInstBytes is the size of the longest instruction encoding.
const maxInstBytes = 12

// A built-in disassembler owns constructor-fixed ISA tables; the ISA mode is its
// mutable decoding configuration. Custom decoders can depend on other
// context and deliberately bypass this cache.
type decodeKey struct {
	decoder      *insts.Disassembler
	cdna3, cdna4 bool
	encoding     string
	pc           uint64
}

// decodeDescription returns a read-only decoded description. Cache entries
// refer to immutable descriptions keyed by encoding, decoder, ISA mode and PC.
// Dynamic IDs never enter the cache. Operands and formats also remain read-only.
//
// The descriptions belong to the disassembler, which the compute units of a GPU
// share. Each compute unit keeps its own references to them, so that finding a
// known instruction needs no lock.
func (cu *ComputeUnit) decodeDescription(raw []byte, pc uint64) (*insts.Inst, error) {
	decoder, ok := cu.Decoder.(*insts.Disassembler)
	if !ok {
		value, err := cu.Decoder.Decode(raw)
		if err == nil {
			value.PC = pc
		}
		return value, err
	}
	if value, ok := cu.decoded[decodeKey{
		decoder: decoder, cdna3: decoder.IsCDNA3, cdna4: decoder.IsCDNA4, encoding: string(raw), pc: pc,
	}]; ok {
		return value, nil
	}
	value, err := decoder.DecodeShared(raw, pc)
	if err != nil {
		return nil, err
	}
	if cu.decoded == nil {
		cu.decoded = make(map[decodeKey]*insts.Inst)
	}
	cu.decoded[decodeKey{
		decoder: decoder, cdna3: decoder.IsCDNA3, cdna4: decoder.IsCDNA4, encoding: string(raw), pc: pc,
	}] = value
	return value, nil
}

// decodeNext returns the read-only description of the instruction at the start
// of the buffer, which may hold more bytes than the instruction or only a part
// of it. Like Decoder.Decode, it leaves the PC of the description at zero.
func (cu *ComputeUnit) decodeNext(buf []byte) (*insts.Inst, error) {
	decoder, ok := cu.Decoder.(*insts.Disassembler)
	if !ok {
		return cu.Decoder.Decode(buf)
	}
	// The leading bytes of an instruction determine its size, so a shorter
	// encoding in the cache is never the beginning of a longer instruction.
	for size := 4; size <= min(len(buf), maxInstBytes); size += 4 {
		if value, ok := cu.decoded[decodeKey{
			decoder: decoder, cdna3: decoder.IsCDNA3, cdna4: decoder.IsCDNA4, encoding: string(buf[:size]),
		}]; ok {
			return value, nil
		}
	}
	value, err := decoder.Decode(buf)
	if err != nil {
		return nil, err
	}
	return cu.decodeDescription(buf[:value.ByteSize], 0)
}
