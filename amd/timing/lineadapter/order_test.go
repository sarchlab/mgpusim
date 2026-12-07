package lineadapter

import (
	"bytes"
	"fmt"
	"math/rand"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
)

const (
	trafficBase       = 256
	trafficWritebacks = 200
)

// upperRequest is a request that an L2 sent and the adapter has not answered:
// a writeback, or a fill with the bytes of its line that had arrived in
// writebacks before it.
type upperRequest struct {
	write memprotocol.WriteReq
	fill  []byte
}

// lineTraffic sends an adapter random writebacks and fills of the two L2
// lines at 256 and 384, and plays a lower memory that serves the requests to
// a lower line in the order they arrive, each after a random time. Writeback
// n writes the value n, so a byte of the lower memory only grows.
type lineTraffic struct {
	t   *testing.T
	c   *Comp
	rng *rand.Rand

	// The lower memory, and the writebacks applied in the order in which
	// they reached the adapter.
	memory, arrived []byte

	upper   map[uint64]upperRequest
	pending []messaging.Msg
	next    byte
}

// issue lets an L2 send a writeback or a fill when the upper port is free.
func (x *lineTraffic) issue() {
	if _, queued := x.c.Ports.Top.PeekIncoming(); queued || x.next > trafficWritebacks {
		return
	}
	id := x.c.NewID()
	line := uint64(trafficBase + 128*x.rng.Intn(2))
	src := messaging.RemotePort(fmt.Sprintf("L%d.Bottom", x.rng.Intn(3)))
	at := int(line - trafficBase)
	if x.rng.Intn(4) == 0 {
		x.upper[id] = upperRequest{fill: bytes.Clone(x.arrived[at : at+128])}
		x.c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: src,
			Payload: memprotocol.ReadReq{Address: line, AccessByteSize: 128}})
		return
	}
	write := memprotocol.WriteReq{Address: line, Data: bytes.Repeat([]byte{x.next}, 128)}
	if x.rng.Intn(8) != 0 {
		first := x.rng.Intn(128)
		last := min(128, first+1+x.rng.Intn(64))
		write.DirtyMask = make([]bool, 128)
		for i := first; i < last; i++ {
			write.DirtyMask[i] = true
		}
	}
	for i := range write.Data {
		if write.DirtyMask == nil || write.DirtyMask[i] {
			x.arrived[at+i] = x.next
		}
	}
	x.upper[id] = upperRequest{write: write}
	x.c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: src, Payload: write})
	x.next++
}

// collect moves what the adapter sent to the lower memory. A combining
// adapter has one write in flight to a lower line.
func (x *lineTraffic) collect() {
	for {
		msg, ok := x.c.Ports.Bottom.RetrieveOutgoing()
		if !ok {
			return
		}
		if write, isWrite := msg.Payload.(memprotocol.WriteReq); isWrite && x.c.Spec.CombineWrites {
			for _, earlier := range x.pending {
				other, isWrite := earlier.Payload.(memprotocol.WriteReq)
				if isWrite && other.Address/64 == write.Address/64 {
					x.t.Fatalf("two writes in flight to the lower line at %d", write.Address/64*64)
				}
			}
		}
		x.pending = append(x.pending, msg)
	}
}

// serve answers one request, the oldest to its lower line.
func (x *lineTraffic) serve() {
	if _, queued := x.c.Ports.Bottom.PeekIncoming(); queued || len(x.pending) == 0 || x.rng.Intn(2) == 0 {
		return
	}
	i := x.rng.Intn(len(x.pending))
	line := addressOf(x.pending[i].Payload) / 64
	for j := range i {
		if addressOf(x.pending[j].Payload)/64 == line {
			i = j
			break
		}
	}
	msg := x.pending[i]
	x.pending = slices.Delete(x.pending, i, i+1)
	var rsp any = memprotocol.WriteDoneRsp{}
	switch r := msg.Payload.(type) {
	case memprotocol.WriteReq:
		at := int(r.Address - trafficBase)
		for k, b := range r.Data {
			if r.DirtyMask == nil || r.DirtyMask[k] {
				x.memory[at+k] = b
			}
		}
	case memprotocol.ReadReq:
		at := int(r.Address - trafficBase)
		rsp = memprotocol.DataReadyRsp{Data: bytes.Clone(x.memory[at : at+int(r.AccessByteSize)])}
	}
	x.c.Ports.Bottom.Deliver(messaging.Msg{ID: x.c.NewID(), RspTo: msg.ID, Payload: rsp})
}

// receive lets an L2 take an answer. The bytes of an answered writeback are
// in the lower memory, unless a later writeback has replaced them there, and
// a fill has the bytes of every writeback of its line that arrived before it.
func (x *lineTraffic) receive() {
	if x.rng.Intn(4) == 0 {
		return
	}
	rsp, ok := x.c.Ports.Top.RetrieveOutgoing()
	if !ok {
		return
	}
	req, sent := x.upper[rsp.RspTo]
	if !sent {
		x.t.Fatalf("answer to the unknown request %d", rsp.RspTo)
	}
	delete(x.upper, rsp.RspTo)
	if req.fill != nil {
		for i, b := range rsp.Payload.(memprotocol.DataReadyRsp).Data {
			if b < req.fill[i] {
				x.t.Fatalf("a fill read %d in byte %d, which writeback %d had written before it", b, i, req.fill[i])
			}
		}
		return
	}
	at := int(req.write.Address - trafficBase)
	for i, b := range req.write.Data {
		dirty := req.write.DirtyMask == nil || req.write.DirtyMask[i]
		if dirty && x.memory[at+i] < b {
			x.t.Fatalf("writeback %d was answered with %d in byte %d of the lower memory", b, x.memory[at+i], i)
		}
	}
}

// Three L2s send 200 writebacks of two lines, with random dirty bytes, and
// fills of those lines, while the lower memory answers after random times and
// the L2s take their answers at random. With and without CombineWrites every
// request is answered, a writeback is answered only when its bytes are in the
// lower memory, a fill returns every writeback of its line that arrived before
// it, and in the end the lower memory holds the writebacks as if they had been
// written one after another: no clean byte was written and no later byte was
// lost. At most three requests are outstanding, so writebacks also wait for
// admission while others are combined.
func TestRandomWritebacksAndFillsKeepTheOrderOfEachLine(t *testing.T) {
	for _, combine := range []bool{false, true} {
		for seed := range int64(16) {
			t.Run(fmt.Sprintf("combine=%t/seed=%d", combine, seed), func(t *testing.T) {
				spec := DefaultSpec()
				spec.Destination, spec.CombineWrites, spec.MaxOutstanding = "MALL.Top", combine, 3
				_, c := newAdapterWithSpec(t, false, spec, nil)
				x := &lineTraffic{t: t, c: c, rng: rand.New(rand.NewSource(seed)), next: 1,
					memory: make([]byte, 256), arrived: make([]byte, 256), upper: map[uint64]upperRequest{}}
				for step := 0; x.next <= trafficWritebacks || len(x.upper) > 0; step++ {
					if step == 100_000 {
						t.Fatalf("%d requests were never answered", len(x.upper))
					}
					x.issue()
					modelingtest.Tick(c)
					x.collect()
					x.serve()
					x.receive()
				}
				if !bytes.Equal(x.memory, x.arrived) {
					t.Fatalf("lower memory\n%v\nwritebacks in order\n%v", x.memory, x.arrived)
				}
				combining{t, nil, c}.mustBeIdle()
			})
		}
	}
}
