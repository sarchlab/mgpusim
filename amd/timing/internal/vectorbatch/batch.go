// Package vectorbatch handles batch envelopes on the MI300X vector-memory path.
package vectorbatch

import (
	"github.com/sarchlab/akita/v5/mem/batchmemprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

func unpack[T interface {
	memprotocol.ReadReq | memprotocol.WriteReq | memprotocol.DataReadyRsp | memprotocol.WriteDoneRsp
}](env messaging.Msg, members []batchmemprotocol.Member[T]) []messaging.Msg {
	out := make([]messaging.Msg, len(members))
	for i, m := range members {
		out[i] = m.Message(env.Src, env.Dst)
	}
	return out
}

func Requests(env messaging.Msg) []messaging.Msg {
	switch p := env.Payload.(type) {
	case ReadReq:
		return unpack(env, p.Members)
	case batchmemprotocol.BatchReadReq:
		return unpack(env, p.Members)
	case SectorWriteReq:
		return unpack(env, p.Members)
	case NTWriteReq:
		return unpack(env, p.Members)
	case batchmemprotocol.BatchWriteReq:
		return unpack(env, p.Members)
	default:
		panic("expected vector memory request batch")
	}
}

func Replies(env messaging.Msg) []messaging.Msg {
	switch p := env.Payload.(type) {
	case batchmemprotocol.BatchDataReadyRsp:
		return unpack(env, p.Members)
	case batchmemprotocol.BatchWriteDoneRsp:
		return unpack(env, p.Members)
	default:
		panic("expected vector memory response batch")
	}
}

func Request(id uint64, msgs []messaging.Msg) messaging.Msg {
	if _, read := msgs[0].Payload.(memprotocol.ReadReq); read {
		return batchmemprotocol.NewReadReq(id, msgs)
	}
	return batchmemprotocol.NewWriteReq(id, msgs)
}

func Reply(id, to uint64, msgs []messaging.Msg) messaging.Msg {
	if _, read := msgs[0].Payload.(memprotocol.DataReadyRsp); read {
		return batchmemprotocol.NewDataReadyRsp(id, to, msgs)
	}
	return batchmemprotocol.NewWriteDoneRsp(id, to, msgs)
}
