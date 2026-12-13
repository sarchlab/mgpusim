package vectorbatch

import (
	"github.com/sarchlab/akita/v5/mem/batchmemprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// ReadReq adds the demanded dword indices within each cache line to an
// ordinary batch. The cache still returns the same functional line data.
type ReadReq struct {
	Members     []batchmemprotocol.Member[memprotocol.ReadReq]
	Words       [][]uint64
	NonTemporal bool
	ScopeInst   uint64 // dynamic instruction sharing an SC1 line request, or zero
	// Quad marks the lines of four consecutive lanes of a multi-dword load.
	Quad bool
}

// WithQuad marks a batch that already names its words.
func WithQuad(batch messaging.Msg) messaging.Msg {
	p := batch.Payload.(ReadReq)
	p.Quad = true
	batch.Payload = p
	return batch
}

// IsQuad reports whether the batch is a quad of a multi-dword load.
func IsQuad(batch messaging.Msg) bool {
	p, ok := batch.Payload.(ReadReq)
	return ok && p.Quad
}

// SectorWriteReq carries one sector selection per original write member.
type SectorWriteReq struct {
	PayloadID   uint64 // Matches a separately transported store payload when nonzero.
	Members     []batchmemprotocol.Member[memprotocol.WriteReq]
	Sectors     [][]vectorcacheprotocol.StoreSector
	ScopeInst   uint64
	NonTemporal bool
}

// WithStoreSectors adds the sector membership of each write. A nonzero payloadID
// identifies the bytes traveling on the separate store-data link.
func WithStoreSectors(
	batch messaging.Msg, sectors [][]vectorcacheprotocol.StoreSector, payloadID uint64,
) messaging.Msg {
	p := SectorWriteReq{Sectors: sectors, PayloadID: payloadID}
	switch writes := batch.Payload.(type) {
	case batchmemprotocol.BatchWriteReq:
		p.Members = writes.Members
	case NTWriteReq:
		p.Members, p.NonTemporal = writes.Members, true
	default:
		panic("not a vector store")
	}
	if len(sectors) != len(p.Members) {
		panic("vector store sector selections do not match its members")
	}
	batch.Payload = p
	return batch
}

type NTWriteReq batchmemprotocol.BatchWriteReq

// FlushStoreMembers signals that an upstream stall needs already-arrived writes released.
type FlushStoreMembers struct{}

// Protocol is the MI300X vector-memory link. An ordinary batch read requests
// all its bytes; a ReadReq specifies the words needed on the L1 return path.
var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{Name: "requester", Sends: []any{
		ReadReq{}, NTWriteReq{}, SectorWriteReq{}, FlushStoreMembers{},
		batchmemprotocol.BatchReadReq{}, batchmemprotocol.BatchWriteReq{},
	}},
	messaging.RoleDef{Name: "responder", Sends: []any{
		batchmemprotocol.BatchDataReadyRsp{}, batchmemprotocol.BatchWriteDoneRsp{},
	}},
)

// WithReadWords annotates a newly constructed batch without altering its
// routing, member IDs, reply types, or modeled request traffic.
func WithReadWords(batch messaging.Msg, words [][]uint64) messaging.Msg {
	reads := batch.Payload.(batchmemprotocol.BatchReadReq)
	if len(words) != len(reads.Members) {
		panic("vector read requires one word selection per cache line")
	}
	batch.Payload = ReadReq{Members: reads.Members, Words: words}
	return batch
}

// WithNonTemporal marks an entire wave instruction's batch. An unmasked NT
// read may omit Words, just like an ordinary BatchReadReq.
func WithNonTemporal(batch messaging.Msg) messaging.Msg {
	switch p := batch.Payload.(type) {
	case ReadReq:
		p.NonTemporal = true
		batch.Payload = p
	case batchmemprotocol.BatchReadReq:
		batch.Payload = ReadReq{Members: p.Members, NonTemporal: true}
	case SectorWriteReq:
		p.NonTemporal = true
		batch.Payload = p
	case batchmemprotocol.BatchWriteReq:
		batch.Payload = NTWriteReq(p)
	default:
		panic("not a vector memory request")
	}
	return batch
}

func IsNonTemporal(batch messaging.Msg) bool {
	switch p := batch.Payload.(type) {
	case ReadReq:
		return p.NonTemporal
	case SectorWriteReq:
		return p.NonTemporal
	case NTWriteReq:
		return true
	default:
		return false
	}
}

// WithScope preserves the dynamic instruction ID through ROB renumbering.
func WithScope(batch messaging.Msg, inst uint64) messaging.Msg {
	switch p := batch.Payload.(type) {
	case batchmemprotocol.BatchReadReq:
		batch.Payload = ReadReq{Members: p.Members, ScopeInst: inst}
	case ReadReq:
		p.ScopeInst = inst
		batch.Payload = p
	case SectorWriteReq:
		p.ScopeInst = inst
		batch.Payload = p
	default:
		panic("expected vector read or sectored store")
	}
	return batch
}

func ScopeInst(batch messaging.Msg) uint64 {
	switch p := batch.Payload.(type) {
	case ReadReq:
		return p.ScopeInst
	case SectorWriteReq:
		return p.ScopeInst
	default:
		return 0
	}
}
