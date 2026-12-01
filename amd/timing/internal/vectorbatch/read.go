package vectorbatch

import (
	"github.com/sarchlab/akita/v5/mem/batchmemprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// ReadReq adds the demanded dword indices within each cache line to an
// ordinary batch. The cache still returns the same functional line data.
type ReadReq struct {
	Members []batchmemprotocol.Member[memprotocol.ReadReq]
	Words   [][]uint64
}

// Protocol is the MI300X vector-memory link. An ordinary batch read requests
// all its bytes; a ReadReq specifies the words needed on the L1 return path.
var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{Name: "requester", Sends: []any{
		ReadReq{}, batchmemprotocol.BatchReadReq{}, batchmemprotocol.BatchWriteReq{},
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
