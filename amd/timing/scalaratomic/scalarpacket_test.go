package scalaratomic

import (
	"encoding/binary"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
)

func TestScalarPollAndVectorUpdateShareOneSectorAcrossCheckpoint(t *testing.T) {
	s, c := waveFixture(t)
	send := func(wave uint64, op Operation, value uint32, returns bool) uint64 {
		t.Helper()
		req := WaveRequest{PID: 2, Wave: wave, Mask: 1, Op: op, Returns: returns,
			Lanes: []Operand{{Address: 36, Value: value}}}
		id := c.NewID()
		c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: "CU", Payload: req})
		return id
	}
	// The zero counter wraps to the limit. A vector add, then a poll, see
	// both updated values even though no writeback has reached memory.
	store := send(1, Store, 0, false)
	dec := send(2, Decrement, 3, true)
	add := send(3, Add, 5, true)
	load := send(4, Load, 0, true)
	modelingtest.Tick(c)
	fill, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok || fill.Payload != (memprotocol.ReadReq{PID: 2, Address: 0, AccessByteSize: 64}) {
		t.Fatal("no sector fill", fill)
	}
	if _, ok := c.Ports.Bottom.RetrieveOutgoing(); ok {
		t.Fatal("repeated sector fill")
	}

	file := filepath.Join(t.TempDir(), "mixed.zip")
	if err := s.SaveCheckpoint(file); err != nil {
		t.Fatal(err)
	}
	s, c = waveFixture(t)
	if err := s.LoadCheckpoint(file); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 64)
	data[36] = 17
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: fill.ID, Payload: memprotocol.DataReadyRsp{Data: data}})
	// A pair overlapping the high word must wait for the buffered update.
	pair := messaging.Msg{ID: c.NewID(), Src: "CU", Payload: Request{PID: 2, Address: 32, Op: LoadPair}}
	c.Ports.Top.Deliver(pair)
	modelingtest.Tick(c)
	checkMixedReplies(t, c, map[uint64][]uint32{store: nil, dec: {0}, add: {3}, load: {8}})
	checkHighWordPublication(t, c, data)
}

func checkMixedReplies(t *testing.T, c *Comp, want map[uint64][]uint32) {
	t.Helper()
	q := c.State.Waves.Completed
	if len(q) != 4 || !c.State.Waves.Draining {
		t.Fatal("missing completions or pair drain")
	}
	for i := range q {
		old, ok := want[q[i].ID]
		if !ok || !slices.Equal(q[i].Reply.Old, old) {
			t.Fatal("wrong old value", q[i])
		}
		delete(want, q[i].ID)
		q[i].At = c.CurrentTime()
	}
}

func checkHighWordPublication(t *testing.T, c *Comp, data []byte) {
	t.Helper()
	modelingtest.Tick(c)
	write, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok {
		t.Fatal("missing publication")
	}
	wr := write.Payload.(memprotocol.WriteReq)
	if binary.LittleEndian.Uint32(wr.Data[36:]) != 8 || data[36] != 17 {
		t.Fatal("incorrect publication or aliased memory")
	}
	for i, dirty := range wr.DirtyMask {
		if dirty != (i >= 36 && i < 40) {
			t.Fatalf("wrong mask at %d", i)
		}
	}
	if _, ok := c.Ports.Bottom.RetrieveOutgoing(); ok {
		t.Fatal("pair overtook publication")
	}
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: write.ID, Payload: memprotocol.WriteDoneRsp{}})
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	read, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok || read.Payload != (memprotocol.ReadReq{PID: 2, Address: 32, AccessByteSize: 8}) {
		t.Fatal("missing pair after acknowledgment", read)
	}
}

func TestScalarPollWithoutWriterDoesNotPublishCleanData(t *testing.T) {
	_, c := waveFixture(t)
	read := WaveRequest{PID: 2, Wave: 10, Op: Load, Mask: 1, Returns: true, Lanes: []Operand{{Address: 4}}}
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: read})
	modelingtest.Tick(c)
	fill, _ := c.Ports.Bottom.RetrieveOutgoing()
	data := make([]byte, 64)
	data[4] = 19
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: fill.ID, Payload: memprotocol.DataReadyRsp{Data: data}})
	modelingtest.Tick(c)
	c.State.Waves.Completed[0].At = c.CurrentTime()
	c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "CU", Payload: Publish{}})
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	rsp, ok := c.Ports.Top.RetrieveOutgoing()
	if !ok || !slices.Equal(rsp.Payload.(WaveResponse).Old, []uint32{19}) {
		t.Fatal("poll did not return counter")
	}
	if _, ok := c.Ports.Bottom.RetrieveOutgoing(); ok || c.Resources.Directory.Overlaps(2, 4, 4) {
		t.Fatal("clean read wrote memory or blocked publication")
	}
}
