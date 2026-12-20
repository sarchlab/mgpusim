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

// A vector write that passed the CU interlock before the first poll may
// finish afterwards. Its new value must be visible without an explicit
// publication, including when a neighboring dword has a buffered writer.
func TestCleanPollRefreshesWithoutDroppingBufferedUpdates(t *testing.T) {
	for _, dirty := range []bool{false, true} {
		s, c := waveFixture(t)
		send := func(op Operation, addr uint64) uint64 {
			t.Helper()
			id := c.NewID()
			packet := WaveRequest{PID: 2, Wave: id, Mask: 1, Op: op, Returns: op == Load,
				Lanes: []Operand{{Address: addr, Value: 9}}}
			c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: "CU", Payload: packet})
			return id
		}
		if dirty {
			send(Store, 8)
		}
		first := send(Load, 4)
		modelingtest.Tick(c)
		fillPoll(t, c, 0)
		checkPoll(t, c, first, 0)

		second := send(Load, 4)
		modelingtest.Tick(c)
		file := filepath.Join(t.TempDir(), "poll.zip")
		if err := s.SaveCheckpoint(file); err != nil {
			t.Fatal(err)
		}
		s, c = waveFixture(t)
		if err := s.LoadCheckpoint(file); err != nil {
			t.Fatal(err)
		}
		fillPoll(t, c, 7)
		checkPoll(t, c, second, 7)
		if dirty {
			neighbor := send(Load, 8)
			modelingtest.Tick(c)
			checkPoll(t, c, neighbor, 9)
			if _, ok := c.Ports.Bottom.RetrieveOutgoing(); ok {
				t.Fatal("dirty dword required a memory read")
			}
		}
	}
}

func TestNewPollCannotDelayAnEarlierBatch(t *testing.T) {
	_, c := waveFixture(t)
	send := func(wave uint64) uint64 {
		t.Helper()
		id := c.NewID()
		packet := WaveRequest{PID: 2, Wave: wave, Mask: 1, Op: Load, Returns: true,
			Lanes: []Operand{{Address: 4}}}
		c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: "CU", Payload: packet})
		return id
	}
	first, second := send(1), send(2)
	modelingtest.Tick(c)
	// A new reader arrives in the cycle in which the first fill returns.
	third := send(3)
	fillPoll(t, c, 7)
	checkPoll(t, c, first, 7)
	checkPoll(t, c, second, 7)
	fillPoll(t, c, 11)
	checkPoll(t, c, third, 11)
	if _, ok := c.Ports.Bottom.RetrieveOutgoing(); ok {
		t.Fatal("polls in one batch did not share a fill")
	}
}

func fillPoll(t *testing.T, c *Comp, value byte) {
	t.Helper()
	read, ok := c.Ports.Bottom.RetrieveOutgoing()
	if !ok || read.Payload != (memprotocol.ReadReq{PID: 2, Address: 0, AccessByteSize: 64}) {
		t.Fatal("clean dword requires a fresh read", read)
	}
	data := make([]byte, 64)
	data[4] = value
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: read.ID, Payload: memprotocol.DataReadyRsp{Data: data}})
	modelingtest.Tick(c)
}

func checkPoll(t *testing.T, c *Comp, id uint64, value uint32) {
	t.Helper()
	for i := range c.State.Waves.Completed {
		c.State.Waves.Completed[i].At = c.CurrentTime()
	}
	modelingtest.Tick(c)
	for {
		rsp, ok := c.Ports.Top.RetrieveOutgoing()
		if !ok {
			t.Fatal("missing poll response")
		}
		if rsp.RspTo == id {
			if !slices.Equal(rsp.Payload.(WaveResponse).Old, []uint32{value}) {
				t.Fatalf("poll returned %v, want %d", rsp.Payload, value)
			}
			return
		}
	}
}
