package cu

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/batchmemprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

type textureFixture struct {
	t     *testing.T
	u     *textureUnit
	p     *fakePort
	clock *fakeEngine
}

func newTextureFixture(t *testing.T, log2Line uint64) *textureFixture {
	t.Helper()
	spec := DefaultSpec()
	spec.Texture = TextureSpec{TALatency: 25, TDLatency: 25, BatchWidth: 4, WritebackWidth: 4}
	spec.Log2VectorCachelineSize = log2Line
	return configuredTextureFixture(t, spec, false)
}

func configuredTextureFixture(t *testing.T, spec Spec, tracking bool) *textureFixture {
	t.Helper()
	c, _ := checkpointCUAndSimulation(t, tracking, spec)
	f := &textureFixture{t: t, u: c.VectorMemUnit.(*textureUnit),
		p: newFakePort("CU.VectorBatch[0]"), clock: &fakeEngine{}}
	c.ToVectorMem = f.p
	f.u.state().TA.BindClock(f.clock)
	f.u.state().TD.BindClock(f.clock)
	return f
}

func (f *textureFixture) at(cycle int) {
	f.clock.now = timing.VTimeInPicoSec(cycle) * f.u.cu.comp.Spec.Freq.Period()
}

// Address is v[0:1], source v8 and destination v4.
func (f *textureFixture) wave(opcode byte, mask uint64, offset, stride int) *Wavefront {
	w := checkpointGroup(f.u.cu).waves()[0]
	w.setTestInst(lifecycleInstruction(f.t, f.u.cu, []byte{0, 0, opcode << 2, 0xdc, 0, 8, 0, 4}))
	w.execution().EXEC = mask
	w.execution().State = wavefront.WfRunning
	f.u.cu.beginInstruction(w, w.InstID())
	for lane := 0; lane < 64; lane++ {
		w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(offset+lane*stride))
	}
	return w
}

func (f *textureFixture) reply(req messaging.Msg) messaging.Msg {
	c := f.u.cu.comp
	if r, ok := req.Payload.(vectorbatch.ReadReq); ok {
		req.Payload = batchmemprotocol.BatchReadReq{Members: r.Members}
	}
	p := req.Payload.(batchmemprotocol.BatchReadReq)
	var members []messaging.Msg
	for _, r := range p.Members {
		data := make([]byte, r.Payload.AccessByteSize)
		for i := range data {
			data[i] = byte(r.Payload.Address + uint64(i))
		}
		members = append(members, messaging.Msg{ID: c.NewID(), RspTo: r.ID, Src: req.Dst, Dst: req.Src,
			Payload: memprotocol.DataReadyRsp{Data: data}})
	}
	return batchmemprotocol.NewDataReadyRsp(c.NewID(), req.ID, members)
}

func TestTextureAccessGroups(t *testing.T) {
	for _, tc := range []struct{ stride, groups, members64, members128 int }{
		{0, 4, 4, 4}, {4, 4, 4, 4}, {8, 16, 32, 16}, {28, 16, 64, 58}, {32, 16, 64, 64}, {128, 16, 64, 64}, {160, 16, 64, 64},
	} {
		for _, line := range []uint64{6, 7} {
			f := newTextureFixture(t, line)
			batches := f.u.plan(f.wave(20, ^uint64(0), 0, tc.stride))
			members, values := 0, 0
			for _, b := range batches {
				if len(b.Members) > 4 {
					t.Fatalf("oversize group at stride %d", tc.stride)
				}
				members += len(b.Members)
				for _, m := range b.Members {
					values += len(m.Destinations)
				}
			}
			want := tc.members64
			if line == 7 {
				want = tc.members128
			}
			if members != want || len(batches) != tc.groups || values != 64 {
				t.Fatalf("block %d stride %d: %d members in %d batches, %d values",
					1<<line, tc.stride, members, len(batches), values)
			}
		}
	}
}

func TestTexturePipelineTimingAndCheckpoint(t *testing.T) {
	f := newTextureFixture(t, 6)
	w := f.wave(20, ^uint64(0), 0, 0)
	f.u.AcceptWave(w)
	for cycle := 0; cycle <= 24; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.p.sent) != 0 || f.u.state().TA.Size() != 4 {
		t.Fatal("TA did not admit four successive batches at 0..3")
	}
	f.p.full = true
	for cycle := 25; cycle < 30; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.u.state().Outstanding) != 0 || f.u.state().InFlight != 0 {
		t.Fatal("blocked TA allocated a return slot")
	}
	f.p.full = false
	for cycle := 30; cycle < 34; cycle++ {
		f.at(cycle)
		f.u.Run()
		if len(f.p.sent) != cycle-29 {
			t.Fatalf("cycle %d: %d sends", cycle, len(f.p.sent))
		}
	}
	// All four replies are queued together. TD admits exactly one per cycle.
	for _, req := range f.p.sent {
		f.p.Deliver(f.reply(req))
	}
	for cycle := 34; cycle <= 59; cycle++ {
		f.at(cycle)
		f.u.Run()
		if cycle < 38 && f.u.state().TD.Size() != cycle-33 {
			t.Fatal("TD admission width")
		}
	}
	if f.u.state().Destination != 4 || w.execution().OutstandingVectorMemAccess != 1 {
		t.Fatal("first TD batch must write four of sixteen lanes at 34+25")
	}
	if got := w.emulation().ReadOperand(w.Inst().Dst, 3); got != 0x03020100 {
		t.Fatalf("lane 3: %x", got)
	}
	if got := w.emulation().ReadOperand(w.Inst().Dst, 4); got != 0 {
		t.Fatalf("early write to lane 4: %x", got)
	}
	verifyTextureRestore(t, f, w.handle)
}

func verifyTextureRestore(t *testing.T, f *textureFixture, h waveHandle) {
	t.Helper()
	var saved bytes.Buffer
	if err := f.u.cu.comp.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next := newTextureFixture(t, 6)
	if err := next.u.cu.comp.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next.at(59)
	next.u.state().TA.BindClock(next.clock)
	next.u.state().TD.BindClock(next.clock)
	w := next.u.cu.wave(h)
	for cycle := 60; cycle <= 74; cycle++ {
		next.at(cycle)
		next.u.Run()
		if cycle < 74 && w.execution().InFlightInsts != 1 {
			t.Fatalf("early instruction retirement at %d", cycle)
		}
	}
	for lane := 0; lane < 64; lane++ {
		if got := w.emulation().ReadOperand(w.Inst().Dst, lane); got != 0x03020100 {
			t.Fatalf("restored lane %d: %x", lane, got)
		}
	}
	if !next.u.IsIdle() || w.execution().InFlightInsts != 0 || w.execution().OutstandingVectorMemAccess != 0 {
		t.Fatal("final register write did not retire the instruction")
	}
}

func TestTextureUnalignedAndNarrowAccesses(t *testing.T) {
	for _, log2Line := range []uint64{6, 7} {
		t.Run(fmt.Sprintf("%dB", 1<<log2Line), func(t *testing.T) {
			unalignedAndNarrowAccesses(t, log2Line)
		})
	}
}

func unalignedAndNarrowAccesses(t *testing.T, log2Line uint64) {
	t.Helper()
	for _, tc := range []struct {
		op     byte
		offset int
		want   []uint32
	}{
		{16, 255, []uint32{0xff}}, {17, 255, []uint32{0xffffffff}}, {18, 191, []uint32{0xc0bf}},
		{19, 127, []uint32{0xffff807f}}, {21, 127, []uint32{0x8281807f, 0x86858483}},
	} {
		f := newTextureFixture(t, log2Line)
		w := f.wave(tc.op, 1, tc.offset, 0)
		f.u.AcceptWave(w)
		for cycle := 0; cycle <= 25; cycle++ {
			f.at(cycle)
			f.u.Run()
		}
		if len(f.p.sent) != 1 {
			t.Fatalf("%d: %d envelopes", tc.op, len(f.p.sent))
		}
		f.p.Deliver(f.reply(f.p.sent[0]))
		for cycle := 26; cycle <= 51; cycle++ {
			f.at(cycle)
			f.u.Run()
		}
		for i, want := range tc.want {
			got := w.emulation().ReadOperand(insts.NewVRegOperand(4+i, 4+i, 1), 0)
			if got != uint64(want) {
				t.Fatalf("op %d v%d: got %x want %x", tc.op, 4+i, got, want)
			}
		}
		if !f.u.IsIdle() || len(f.u.state().Partial) != 0 {
			t.Fatal("partial result did not drain")
		}
	}
}

func TestTextureCrossBlockHalfwordStore(t *testing.T) {
	for _, log2Line := range []uint64{6, 7} {
		t.Run(fmt.Sprintf("%dB", 1<<log2Line), func(t *testing.T) {
			crossBlockHalfwordStore(t, log2Line)
		})
	}
}

func crossBlockHalfwordStore(t *testing.T, log2Line uint64) {
	t.Helper()
	f := newTextureFixture(t, log2Line)
	endOfLine := (1 << log2Line) - 1
	w := f.wave(26, 1, endOfLine, 0)
	w.emulation().WriteOperand(w.Inst().Data, 0, 0xedba)
	f.u.AcceptWave(w)
	for cycle := 0; cycle <= 25; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	req := f.p.sent[0]
	ms := req.Payload.(vectorbatch.SectorWriteReq).Members
	if len(ms) != 2 {
		t.Fatal("unaligned store must touch two blocks")
	}
	var replies []messaging.Msg
	for i, m := range ms {
		offset := endOfLine * (1 - i)
		for j, dirty := range m.Payload.DirtyMask {
			if dirty != (j == offset) {
				t.Fatalf("store %d wrong dirty mask", i)
			}
		}
		if m.Payload.Address != uint64(i)<<log2Line || len(m.Payload.Data) != endOfLine+1 {
			t.Fatalf("store fragment %d does not cover its vector line", i)
		}
		var data [2]byte
		binary.LittleEndian.PutUint16(data[:], 0xedba)
		if m.Payload.Data[offset] != data[i] {
			t.Fatal("wrong store byte")
		}
		replies = append(replies, messaging.Msg{ID: f.u.cu.comp.NewID(), RspTo: m.ID, Src: req.Dst, Dst: req.Src,
			Payload: memprotocol.WriteDoneRsp{}})
	}
	f.p.Deliver(batchmemprotocol.NewWriteDoneRsp(f.u.cu.comp.NewID(), req.ID, replies))
	for cycle := 26; cycle <= 51; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	if !f.u.IsIdle() || w.execution().OutstandingScalarMemAccess != 0 {
		t.Fatal("store did not drain")
	}
}

// Four consecutive write replies can mature on consecutive cycles. The
// following read must enter TD in order and retain its normal latency.
func TestStoreAndLoadResponsesShareTD(t *testing.T) {
	spec := DefaultSpec()
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 16}
	f := configuredTextureFixture(t, spec, false)
	f.u.AcceptWave(f.wave(26, ^uint64(0), 0, 0))
	for cycle := 0; cycle < 4; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	f.u.AcceptWave(f.wave(20, 1, 0x1000, 0))
	for cycle := 4; cycle <= 5; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.p.sent) != 5 {
		t.Fatalf("issued %d batches, want 4 stores and 1 load", len(f.p.sent))
	}
	for i, req := range f.p.sent {
		if i == 4 {
			f.p.Deliver(f.reply(req))
			break
		}
		var replies []messaging.Msg
		for _, member := range req.Payload.(vectorbatch.SectorWriteReq).Members {
			replies = append(replies, messaging.Msg{ID: f.u.cu.comp.NewID(), RspTo: member.ID,
				Src: req.Dst, Dst: req.Src, Payload: memprotocol.WriteDoneRsp{}})
		}
		f.p.Deliver(batchmemprotocol.NewWriteDoneRsp(f.u.cu.comp.NewID(), req.ID, replies))
	}
	for cycle := 6; cycle <= 10; cycle++ {
		f.at(cycle)
		f.u.Run()
		if got := len(f.u.state().Outstanding); got != 10-cycle || f.u.state().TDCacheWaiting || f.u.state().TD.Size() != 1 {
			t.Fatalf("cycle %d: expected one response in TD and %d outstanding, got %d outstanding", cycle, 10-cycle, got)
		}
	}
	f.at(11)
	f.u.Run()
	if !f.u.IsIdle() {
		t.Fatal("read failed to retire immediately after the last store")
	}
}

func TestTextureKeepWavesAndResponsesInOrder(t *testing.T) {
	f := newTextureFixture(t, 6)
	w1 := f.wave(20, ^uint64(0), 0, 128)
	f.u.AcceptWave(w1)
	for i := 0; i < 16; i++ {
		f.at(i)
		f.u.Run()
		if got := f.u.CanAcceptWave(); got != (i == 15) {
			t.Fatalf("cycle %d: can accept next wave %t", i, got)
		}
	}
	w2 := f.wave(20, 1, 0x8000, 0)
	f.u.AcceptWave(w2)
	for i := 16; i <= 41; i++ {
		f.at(i)
		f.u.Run()
	}
	if len(f.p.sent) != 17 {
		t.Fatalf("%d envelopes", len(f.p.sent))
	}
	s := f.u.state()
	for i, b := range s.Outstanding {
		if (b.Wave == w1.handle) != (i < 16) {
			t.Fatalf("interleaved waves at batch %d", i)
		}
	}
	req := f.p.sent[0]
	rsp := f.reply(req)
	wrong := rsp
	wrong.RspTo = f.p.sent[1].ID
	requireTextureRejection(t, f, wrong)
	requireTextureRejection(t, f, messaging.Msg{RspTo: req.ID, Payload: memprotocol.WriteDoneRsp{}})
	members := rsp.Payload.(batchmemprotocol.BatchDataReadyRsp).Members
	first, second := members[0], members[1]
	members[0], members[1] = second, first
	requireTextureRejection(t, f, rsp)
}

func requireTextureRejection(t *testing.T, f *textureFixture, rsp messaging.Msg) {
	t.Helper()
	defer func() {
		f.p.incoming = nil
		if recover() == nil {
			t.Fatal("accepted a response outside of the grouped in-order contract")
		}
	}()
	f.p.Deliver(rsp)
	f.u.receive()
}

func TestTextureSingleROBConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ports    []messaging.RemotePort
		high     uint64
		fallback messaging.RemotePort
		valid    bool
	}{
		{"one", []messaging.RemotePort{"A"}, 0, "", true},
		{"striped", []messaging.RemotePort{"A", "B"}, 0, "", false},
		{"aliases", []messaging.RemotePort{"A", "A"}, 0, "", true},
		{"same-fallback", []messaging.RemotePort{"A"}, 4096, "A", true},
		{"different-fallback", []messaging.RemotePort{"A"}, 4096, "B", false},
		{"unused-fallback", []messaging.RemotePort{"A"}, 0, "B", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 4}
			spec.VectorMemModules = mem.AddressMapper{
				Destinations: tc.ports, InterleavingSize: 64, RangeHigh: tc.high, Fallback: tc.fallback,
			}
			defer func() {
				if (recover() == nil) != tc.valid {
					t.Errorf("unexpected initialization result; want valid=%v", tc.valid)
				}
			}()
			checkpointCUAndSimulation(t, false, spec)
		})
	}
}

func TestTextureDoesNotRedirectGCN3AddressesToCDNA3LDS(t *testing.T) {
	f := newTextureFixture(t, 6) // default GCN3 ALU/decoder
	w := f.wave(20, 1, int(insts.CDNA3SharedApertureBase), 0)
	f.u.AcceptWave(w)
	f.u.Run()
	if f.u.state().TA.Size() != 1 {
		t.Fatal("GCN3 address matching CDNA3 aperture must take the global path")
	}
}

func TestPackedSC1BufferLoadUsesTextureWindow(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar, spec.AtomicWindow = true, "Atomic.Top", 32
	spec.Log2VectorCachelineSize = 7
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 16,
		WideQuads: true, L1ReadBanks: 8, SC1ReadLimit: 4}
	f := configuredTextureFixture(t, spec, false)
	c := f.u.cu
	w := checkpointGroup(c).waves()[0]
	// buffer_load_dwordx2 v[46:47], v11, s[72:75], s31 offen sc0 sc1
	w.setTestInst(lifecycleInstruction(t, c, []byte{0x00, 0xd0, 0x54, 0xe0, 0x0b, 0x2e, 0x12, 0x1f}))
	w.execution().State = wavefront.WfRunning
	w.SetEXEC(^uint64(0))
	c.beginInstruction(w, w.InstID())
	var descriptor [16]byte
	binary.LittleEndian.PutUint32(descriptor[:], 0x1000)
	binary.LittleEndian.PutUint32(descriptor[8:], 512)
	w.emulation().WriteOperandBytes(w.Inst().Base, 0, descriptor[:])
	for lane := range 64 {
		w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(lane*8))
	}
	if w.Inst().FormatType != insts.MUBUF || !w.Inst().SC1 || c.orderedGlobal(w) {
		t.Fatal("aligned BUFFER pair must use TA even with the ordered global path enabled")
	}
	f.u.AcceptWave(w)
	for cycle := range 6 {
		f.at(cycle)
		f.u.Run()
	}
	head, ok := f.u.state().TA.Peek()
	if !ok || len(f.p.sent) != 4 || f.u.state().InFlight != 4 ||
		f.u.issueWait(head) != tasks.MilestoneKindHardwareResource {
		t.Fatal("the fifth packed SC1 quad must wait for return credit")
	}
	for _, msg := range f.p.sent {
		if !vectorbatch.IsQuad(msg) || vectorbatch.ScopeInst(msg) == 0 {
			t.Fatal("SC1 or quad lost before the return window")
		}
	}
}

func TestSC1PackedGlobalAdmission(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
	spec.Log2VectorCachelineSize = 7
	spec.InFlightVectorMemAccessLimit = 8
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4,
		WritebackWidth: 16, WideQuads: true, L1ReadBanks: 8, SC1ReadLimit: 4}
	for _, tc := range []struct {
		name string
		code []byte
		want int
	}{
		// global_load_dwordx4 v[4:7], v[0:1], off, with SC1 and optional SC0.
		{"global device", []byte{0, 0x80, 0x5c, 0xde, 0, 0, 0x7f, 4}, 8},
		{"global system", []byte{0, 0x80, 0x5d, 0xde, 0, 0, 0x7f, 4}, 4},
		// buffer_load_dwordx4 v[46:49], v11, s[72:75], s31 offen.
		{"buffer device", []byte{0, 0x90, 0x5c, 0xe0, 0x0b, 0x2e, 0x12, 0x1f}, 4},
		{"buffer system", []byte{0, 0xd0, 0x5c, 0xe0, 0x0b, 0x2e, 0x12, 0x1f}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := configuredTextureFixture(t, spec, false)
			c := f.u.cu
			w := checkpointGroup(c).waves()[0]
			w.setTestInst(lifecycleInstruction(t, c, tc.code))
			w.execution().State = wavefront.WfRunning
			w.SetEXEC(^uint64(0))
			id := w.InstID()
			c.beginInstruction(w, id)
			if w.Inst().FormatType == insts.MUBUF {
				var descriptor [16]byte
				binary.LittleEndian.PutUint32(descriptor[8:], 1024)
				w.emulation().WriteOperandBytes(w.Inst().Base, 0, descriptor[:])
			}
			for lane := range 64 {
				w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(lane*16))
			}
			f.u.AcceptWave(w)
			for cycle := range 10 {
				f.at(cycle)
				f.u.Run()
			}
			head, ok := f.u.state().TA.Peek()
			if !ok || len(f.p.sent) != tc.want || f.u.state().InFlight != tc.want ||
				f.u.issueWait(head) != tasks.MilestoneKindHardwareResource {
				t.Fatalf("want credit stall after %d quads, sent %d", tc.want, len(f.p.sent))
			}
			checkSC1ReturnRestore(t, f, spec, tc.want == spec.InFlightVectorMemAccessLimit)
			for _, msg := range f.p.sent {
				if !vectorbatch.IsQuad(msg) || vectorbatch.ScopeInst(msg) != id {
					t.Fatal("packed read lost its quad or SC1 instruction ID")
				}
			}
		})
	}
}

func checkSC1ReturnRestore(t *testing.T, f *textureFixture, spec Spec, ordinary bool) {
	t.Helper()
	var saved bytes.Buffer
	if err := f.u.cu.comp.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	restored := configuredTextureFixture(t, spec, false)
	if err := restored.u.cu.comp.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	restored.at(9)
	restored.u.state().TA.BindClock(restored.clock)
	restored.u.state().TD.BindClock(restored.clock)
	if head, ok := restored.u.state().TA.Peek(); !ok || head.DeviceRead64B != ordinary {
		t.Fatal("pending quad lost its return-credit class across restore")
	}
}

func TestSC1GlobalReadCoverage(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	spec.Log2VectorCachelineSize = 7
	spec.InFlightVectorMemAccessLimit = 8
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 1,
		WritebackWidth: 16, WideQuads: true, SC1ReadLimit: 4}
	for _, tc := range []struct {
		name           string
		op             byte
		mask           uint64
		offset, stride int
		ordinary       bool
	}{
		{"packed lower", 23, 15, 0, 16, true},
		{"packed upper", 23, 15, 64, 16, true},
		{"partial", 23, 7, 0, 16, false},
		{"misaligned", 23, 15, 16, 16, false},
		{"split word", 23, 15, 65, 16, false},
		{"broadcast", 23, 15, 0, 0, false},
		{"strided", 23, 15, 0, 32, false},
		{"pair", 21, 15, 0, 8, false},
		{"dword", 20, 0xffff, 0, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := configuredTextureFixture(t, spec, false)
			w := f.wave(tc.op, tc.mask, tc.offset, tc.stride)
			w.Inst().SC1, w.Inst().Segment = true, 2
			batches := f.u.plan(w)
			if len(batches) == 0 {
				t.Fatal("no TA batches")
			}
			f.u.state().InFlight = spec.Texture.SC1ReadLimit
			for _, b := range batches {
				if got := f.u.issueWait(b) == ""; got != tc.ordinary {
					t.Fatalf("expected ordinary credit = %v at SC1 limit, got %v", tc.ordinary, got)
				}
			}
		})
	}
}

func TestSC1AdmissionHonorsFullBatchAndOrder(t *testing.T) {
	spec := DefaultSpec()
	spec.InFlightVectorMemAccessLimit = 8
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 4, SC1ReadLimit: 4}
	f := configuredTextureFixture(t, spec, true)
	w := f.wave(20, ^uint64(0), 0, 128)
	w.Inst().SC1 = true
	f.u.AcceptWave(w)
	for cycle := range 3 {
		f.at(cycle)
		f.u.Run()
	}
	head, _ := f.u.state().TA.Peek()
	if len(f.p.sent) != 1 || f.u.state().InFlight != 4 ||
		f.u.issueWait(head) != tasks.MilestoneKindHardwareResource {
		t.Fatal("SC1 batch escaped admission control")
	}
	ordinary := head
	ordinary.SC1 = false
	if f.u.issueWait(ordinary) != "" {
		t.Fatal("ordinary read lost capacity")
	}
	f.p.Deliver(f.reply(f.p.sent[0]))
	for cycle := 3; cycle <= 4; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.p.sent) != 2 || f.u.state().InFlight != 4 ||
		f.u.state().Outstanding[0].ID != f.p.sent[1].ID {
		t.Fatal("SC1 head failed to resume after writeback")
	}
}

func TestSC1WindowMustFitAnEntireBatch(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a full batch could stall even with no slots occupied")
		}
	}()
	TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 4, SC1ReadLimit: 3}.validate(8)
}

func TestTextureAdmissionBackpressureTrace(t *testing.T) {
	spec := DefaultSpec()
	spec.InFlightVectorMemAccessLimit = 4
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 4}
	f := configuredTextureFixture(t, spec, true)
	rec := new(cuMilestoneRecorder)
	c := f.u.cu.comp
	c.TaskTracker().Subscribe(rec, c)
	w := f.wave(20, ^uint64(0), 0, 128)
	f.u.AcceptWave(w)
	f.u.Run() // group 1 enters TA
	f.at(1)
	f.u.Run() // group 1 issues, group 2 enters TA
	f.at(2)
	f.u.Run() // group 2 waits for four member slots
	head, _ := f.u.state().TA.Peek()
	if len(f.p.sent) != 1 || len(f.p.sent[0].Payload.(batchmemprotocol.BatchReadReq).Members) != 4 {
		t.Fatal("TA partially issued the second group")
	}
	f.p.Deliver(f.reply(f.p.sent[0]))
	f.p.full = true
	f.at(3)
	f.u.Run()
	f.at(4)
	f.u.Run() // group 1 retires, second group now waits for the port
	if f.u.state().InFlight != 0 || len(f.p.sent) != 1 {
		t.Fatal("port stall leaked a reservation")
	}
	f.at(5)
	f.u.Run() // repeated stall
	f.p.full = false
	f.at(6)
	f.u.Run()
	if len(f.p.sent) != 2 || f.u.state().InFlight != 4 {
		t.Fatal("did not issue exactly once after unblock")
	}
	var got []tasks.MilestoneKind
	for _, m := range rec.milestones {
		if m.TaskID == head.Task {
			got = append(got, m.Kind)
		}
	}
	if !slices.Equal(got, []tasks.MilestoneKind{tasks.MilestoneKindWork, tasks.MilestoneKindHardwareResource,
		tasks.MilestoneKindNetworkBusy}) {
		t.Fatalf("TA milestone sequence: %v", got)
	}
}

func TestTextureCheckpointBetweenRegisterFragments(t *testing.T) {
	for _, log2Line := range []uint64{6, 7} {
		t.Run(fmt.Sprintf("%dB", 1<<log2Line), func(t *testing.T) {
			checkpointBetweenRegisterFragments(t, log2Line)
		})
	}
}

func checkpointBetweenRegisterFragments(t *testing.T, log2Line uint64) {
	t.Helper()
	spec := DefaultSpec()
	spec.Log2VectorCachelineSize = log2Line
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 1, WritebackWidth: 4}
	f := configuredTextureFixture(t, spec, false)
	w := f.wave(20, 1, 127, 0) // one byte before the next line at both supported widths
	f.u.AcceptWave(w)
	for i := 0; i <= 2; i++ {
		f.at(i)
		f.u.Run()
	}
	for _, m := range f.p.sent {
		f.p.Deliver(f.reply(m))
	}
	f.at(3)
	f.u.Run()
	f.at(4)
	f.u.Run()
	if len(f.u.state().Partial) != 1 || f.u.state().Partial[0].Data[0] != 127 || w.execution().InFlightInsts != 1 {
		t.Fatal("first block must supply a partial value and hold retirement")
	}
	var saved bytes.Buffer
	if err := f.u.cu.comp.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next := configuredTextureFixture(t, spec, false)
	if err := next.u.cu.comp.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	next.u.state().TA.BindClock(next.clock)
	next.u.state().TD.BindClock(next.clock)
	next.at(5)
	next.u.Run()
	w = next.u.cu.wave(w.handle)
	if v := w.emulation().ReadOperand(w.Inst().Dst, 0); v != 0x8281807f {
		t.Fatalf("restored dword: %x", v)
	}
	if len(next.u.state().Partial) != 0 || !next.u.IsIdle() || w.execution().InFlightInsts != 0 {
		t.Fatal("restored partial value must retire exactly once")
	}
}

func TestTextureIndexedBufferBounds(t *testing.T) {
	for _, records := range []int{0, 2} {
		t.Run(fmt.Sprintf("%d-valid", records), func(t *testing.T) {
			checkTextureBufferBounds(t, records)
		})
	}
}

func checkTextureBufferBounds(t *testing.T, records int) {
	t.Helper()
	f, w := indexedTextureWave(t, records)
	inst := w.Inst()
	f.u.AcceptWave(w)
	members, replied, written := 0, 0, 0
	for cycle := 0; cycle < 20; cycle++ {
		f.at(cycle)
		f.u.Run()
		for _, req := range f.p.sent[replied:] {
			members += len(req.Payload.(batchmemprotocol.BatchReadReq).Members)
			f.p.Deliver(f.reply(req))
			replied++
		}
		n := 0
		for lane := 0; lane < 8; lane++ {
			if w.emulation().ReadOperand(inst.Dst, lane) != 0xdeadbeef {
				n++
			}
		}
		if n-written > f.u.cu.comp.Spec.Texture.WritebackWidth || w.execution().OutstandingScalarMemAccess != 0 {
			t.Fatalf("cycle %d: wrote %d VGPRs, LGKMCNT %d", cycle, n-written, w.execution().OutstandingScalarMemAccess)
		}
		written = n
	}
	if members != records || written != 8 || !f.u.IsIdle() || w.execution().OutstandingVectorMemAccess != 0 {
		t.Fatalf("%d requests, %d destination writes, VMCNT %d", members, written, w.execution().OutstandingVectorMemAccess)
	}
	checkTextureBufferValues(t, w, inst, records)
}

func indexedTextureWave(t *testing.T, records int) (*textureFixture, *Wavefront) {
	t.Helper()
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	spec.Log2VectorCachelineSize = 7
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 4}
	f := configuredTextureFixture(t, spec, false)
	cu := f.u.cu
	w := checkpointGroup(cu).waves()[0]
	w.setTestInst(lifecycleInstruction(t, cu, []byte{0, 0x20, 0x50, 0xe0, 1, 3, 3, 0x80}))
	w.execution().State = wavefront.WfRunning
	w.SetEXEC(0xff)
	cu.beginInstruction(w, w.InstID())
	inst := w.Inst()
	var descriptor [16]byte
	binary.LittleEndian.PutUint32(descriptor[:], 0x1000)
	binary.LittleEndian.PutUint32(descriptor[4:], 128<<16)
	binary.LittleEndian.PutUint32(descriptor[8:], uint32(records))
	w.emulation().WriteOperandBytes(inst.Base, 0, descriptor[:])
	const sentinel = 0xdeadbeef
	for lane := 0; lane < 9; lane++ {
		w.emulation().WriteOperand(inst.Addr, lane, uint64(lane))
		w.emulation().WriteOperand(inst.Dst, lane, sentinel)
	}
	return f, w
}

func checkTextureBufferValues(t *testing.T, w *Wavefront, inst *insts.Inst, records int) {
	t.Helper()
	for lane := 0; lane < 9; lane++ {
		var want uint64
		if lane < records {
			want = 0x03020100 + uint64(lane)*0x80808080
		}
		if lane == 8 {
			want = 0xdeadbeef // masked
		}
		if got := w.emulation().ReadOperand(inst.Dst, lane); got != want {
			t.Errorf("vdata[%d] = %#x, want %#x", lane, got, want)
		}
	}
}

// TD owns a batch while it waits for its reply as well as through writeback.
func TestTextureTDTraceCoversReturnWait(t *testing.T) {
	spec := DefaultSpec()
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 2, BatchWidth: 4, WritebackWidth: 1}
	f := configuredTextureFixture(t, spec, true)
	rec := new(textureTaskLog)
	c := f.u.cu.comp
	c.TaskTracker().Subscribe(rec, c)
	f.u.AcceptWave(f.wave(20, 3, 0, 0))
	f.u.Run()
	if rec.ta == 0 || rec.td != 0 {
		t.Fatal("expected TA alone at admission")
	}
	f.at(1)
	f.u.Run()
	if !rec.taEnded || rec.td == 0 || rec.tdEnded {
		t.Fatal("TD must start when the batch leaves TA")
	}
	f.at(10)
	f.p.Deliver(f.reply(f.p.sent[0]))
	f.u.Run()
	f.at(12)
	f.u.Run()
	if rec.tdEnded || f.u.state().InFlight == 0 {
		t.Fatal("TD ended before the last lane wrote back")
	}
	f.at(13)
	f.u.Run()
	if !rec.tdEnded || f.u.state().InFlight != 0 {
		t.Fatal("TD must end on the last writeback")
	}
}

type textureTaskLog struct {
	tasks.NopObserver
	ta, td           uint64
	taEnded, tdEnded bool
}

func (r *textureTaskLog) TaskStarted(t tasks.Task) {
	switch t.What {
	case "CU.TA":
		r.ta = t.ID
	case "CU.TD":
		r.td = t.ID
	}
}

func (r *textureTaskLog) TaskEnded(t tasks.Task) {
	if t.ID == r.ta {
		r.taEnded = true
	}
	if t.ID == r.td {
		r.tdEnded = true
	}
}

func TestTextureReadWords(t *testing.T) {
	// An unaligned word uses two L1 dwords. Other lanes can broadcast
	// either word, including a byte access to the same banked word.
	m := textureMember{Destinations: []textureDest{
		{LineOffset: 3, Bytes: 4}, {LineOffset: 4, Bytes: 4},
		{LineOffset: 3, Bytes: 1}, {LineOffset: 124, Bytes: 4},
	}}
	got := m.readWords()
	if len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 31 {
		t.Fatalf("read words = %v, want [0 1 31]", got)
	}
}

func TestTextureCopiesPolicyBeforeWaveAdvances(t *testing.T) {
	for _, op := range []byte{20, 28} {
		f := newTextureFixture(t, 7)
		w := f.wave(op, 1, 0, 0)
		w.Inst().NonTemporal = true
		w.Inst().SC1 = true
		id := w.InstID()
		f.u.AcceptWave(w)
		// TA retains this instruction's batches after the wave moves on.
		f.at(0)
		f.u.Run()
		w.Inst().NonTemporal = false
		w.Inst().SC1 = false
		for cycle := 1; cycle <= 27; cycle++ {
			f.at(cycle)
			f.u.Run()
		}
		if len(f.p.sent) != 1 || !vectorbatch.IsNonTemporal(f.p.sent[0]) {
			t.Fatalf("opcode %d lost NT at TA exit", op)
		}
		if id == 0 || vectorbatch.ScopeInst(f.p.sent[0]) != id {
			t.Fatalf("opcode %d lost SC1 at TA exit", op)
		}
	}
}

// A member addresses a 128-byte line. Lower writes use the envelope shared
// across members at sector granularity without changing the TA batch plan.
func TestTemporalStoreSectorMembership(t *testing.T) {
	for _, tc := range []struct{ stride, lines, sectors int }{
		{0, 4, 1}, {4, 4, 4}, {8, 16, 8}, {16, 32, 16}, {28, 58, 28}, {32, 64, 32}, {36, 64, 36}, {64, 64, 64}, {128, 64, 64},
	} {
		f := newTextureFixture(t, 7)
		w := f.wave(28, ^uint64(0), 0, tc.stride)
		batches := f.u.plan(w)
		type membership struct {
			address        uint64
			expected, seen int
		}
		sectors := map[uint64]membership{}
		n := 0
		for _, b := range batches {
			for _, m := range b.Members {
				n++
				p := m.Message.Payload.(memprotocol.WriteReq)
				for _, s := range m.Sectors {
					addr := p.Address + uint64(s.Offset)
					record, seen := sectors[s.ID]
					if seen && (record.address != addr || record.expected != s.Members) {
						t.Fatalf("stride %d inconsistent sector %+v", tc.stride, s)
					}
					sectors[s.ID] = membership{addr, s.Members, record.seen + 1}
				}
			}
		}
		if n != tc.lines || len(sectors) != tc.sectors {
			t.Fatalf("stride %d members %d sectors %d", tc.stride, n, len(sectors))
		}
		for _, s := range sectors {
			if s.expected != s.seen {
				t.Fatalf("stride %d found %+v", tc.stride, s)
			}
		}
	}
}

func TestCUStoreCreditPressureKeepsTAHead(t *testing.T) {
	f := newTextureFixture(t, 7)
	f.u.cu.InFlightVectorMemAccessLimit = 1
	f.u.AcceptWave(f.wave(28, ^uint64(0), 0, 0))
	for cycle := 0; cycle < 40; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.p.sent) != 2 {
		t.Fatalf("sent %d messages; want one write and one pressure notification", len(f.p.sent))
	}
	if _, ok := f.p.sent[1].Payload.(vectorbatch.FlushStoreMembers); !ok {
		t.Fatal(f.p.sent[1])
	}
	if len(f.u.state().Outstanding) != 1 || f.u.state().TA.Size() != 3 {
		t.Fatal("pressure notice consumed a real TA member")
	}
}

// A non-temporal store takes the same path as a temporal one: sectors, one
// reply through TD, and the hint on the envelope for the L1 to act on.
func TestNonTemporalStoreTakesTheStorePath(t *testing.T) {
	plan := func(nt bool) []textureBatch {
		f := newTextureFixture(t, 7)
		f.u.cu.comp.Spec.Texture.StoreReply = true
		w := f.wave(28, ^uint64(0), 0, 32)
		w.Inst().NonTemporal = nt
		return f.u.plan(w)
	}
	temporal, nonTemporal := plan(false), plan(true)
	if len(temporal) != len(nonTemporal) {
		t.Fatalf("%d NT batches, %d temporal", len(nonTemporal), len(temporal))
	}
	for i, b := range nonTemporal {
		if !b.NonTemporal || !b.StoreReply || len(b.Members) != len(temporal[i].Members) {
			t.Fatalf("NT batch %d: %+v", i, b)
		}
		for j, m := range b.Members {
			if len(m.Sectors) == 0 || len(m.Sectors) != len(temporal[i].Members[j].Sectors) {
				t.Fatalf("NT batch %d member %d has sectors %+v", i, j, m.Sectors)
			}
		}
	}

	f := newTextureFixture(t, 7)
	w := f.wave(28, 1, 0, 0)
	w.Inst().NonTemporal = true
	f.u.AcceptWave(w)
	for cycle := 0; cycle <= 27; cycle++ {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.p.sent) != 1 {
		t.Fatalf("sent %d envelopes", len(f.p.sent))
	}
	if p, ok := f.p.sent[0].Payload.(vectorbatch.SectorWriteReq); !ok || !p.NonTemporal || len(p.Sectors[0]) != 1 {
		t.Fatalf("NT store envelope %+v", f.p.sent[0].Payload)
	}
}

func TestCUCreditStallBehindUnrelatedStore(t *testing.T) {
	for _, op := range []byte{20, 28} {
		f := newTextureFixture(t, 7)
		f.u.cu.InFlightVectorMemAccessLimit = 1
		f.u.AcceptWave(f.wave(28, 1, 0, 0))
		for cycle := 0; cycle < 30; cycle++ {
			f.at(cycle)
			f.u.Run()
		}
		f.u.AcceptWave(f.wave(op, 1, 128, 0))
		for cycle := 30; cycle < 60; cycle++ {
			f.at(cycle)
			f.u.Run()
		}
		head, ok := f.u.state().TA.Peek()
		if !ok || head.Inst == f.u.state().Outstanding[0].Inst || len(f.p.sent) != 1 {
			t.Fatalf("opcode %d: unrelated head signaled a store flush or was not blocked", op)
		}
	}
}
