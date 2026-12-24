package timingconfig

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache/writeback"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi300x"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectorcache"
)

type xcdReleaseRig struct {
	p                                      standaloneGPU
	routes                                 [8]mem.AddressMapper
	cache                                  [2]*writeback.Comp
	data, dispatch, peer, page, memorySide messaging.Port
	processor                              *cp.Comp
}

func newXCDReleaseRig(t *testing.T) xcdReleaseRig {
	t.Helper()
	r := xcdReleaseRig{p: buildStandaloneGPU(t, "mi300x", 21, false, nil)}
	for _, component := range r.p.sim.Components() {
		if v, ok := component.(*vectorcache.Comp); ok {
			var sa int
			if _, err := fmt.Sscanf(v.Name(), "GPU[1].SA[%d]", &sa); err != nil {
				t.Fatal(err)
			}
			r.routes[sa/mi300x.NumShaderArrayPerXCD] = v.Spec.Bottom
		}
		if a, ok := component.(*lineadapter.Comp); ok && r.memorySide == nil &&
			a.Resources.XCDDirectory != nil {
			r.memorySide = a.Ports.Top
		}
		if c, ok := component.(*cp.Comp); ok {
			r.processor = c
		}
		for die := range r.cache {
			if component.Name() == fmt.Sprintf("GPU[1].XCD[%d].L2Cache[0]", die) {
				r.cache[die] = component.(*writeback.Comp)
			}
		}
	}
	client := pageTestClient{r.p.sim}
	bind := func(name string, target messaging.Port) messaging.Port {
		port := twowaybuffered.MakeBuilder().WithSimulation(r.p.sim).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 16, OutgoingCapacity: 16}).Build()
		client.BindPort(name, port)
		target.Connection().BindPort(port)
		return port
	}
	r.data = bind("Data", r.cache[0].Ports.Top)
	r.dispatch = bind("Dispatch", r.p.gpu.CommandProcessorPort)
	r.peer = bind("Peer", r.memorySide)
	r.page = bind("Page", r.p.gpu.PageMigrationPort)
	if err := r.p.sim.Initialize(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r xcdReleaseRig) request(t *testing.T, src, dst messaging.Port, payload any) any {
	t.Helper()
	id := r.p.sim.NewID()
	dst.Deliver(messaging.Msg{ID: id, Src: src.AsRemote(), Dst: dst.AsRemote(), Payload: payload})
	if err := r.p.sim.Run(); err != nil {
		t.Fatal(err)
	}
	rsp, ok := src.RetrieveIncoming()
	if !ok || rsp.RspTo != id {
		t.Fatalf("missing response to %T %d", payload, id)
	}
	return rsp.Payload
}

func (r xcdReleaseRig) read(t *testing.T, die int, addr uint64) []byte {
	t.Helper()
	r.requireSliceZero(t, die, addr)
	rsp := r.request(t, r.data, r.cache[die].Ports.Top, memprotocol.ReadReq{Address: addr, AccessByteSize: 2})
	return rsp.(memprotocol.DataReadyRsp).Data
}

func (r xcdReleaseRig) write(t *testing.T, die int, addr uint64, v byte) {
	t.Helper()
	r.requireSliceZero(t, die, addr)
	r.request(t, r.data, r.cache[die].Ports.Top, memprotocol.WriteReq{Address: addr, Data: []byte{v}})
}

func (r xcdReleaseRig) fence(t *testing.T) {
	t.Helper()
	// An empty WG selection isolates the real CP acquire/release path.
	r.request(t, r.dispatch, r.p.gpu.CommandProcessorPort, protocol.LaunchKernelReq{
		Packet: kernels.HsaKernelDispatchPacket{GridSizeX: 1, GridSizeY: 1, GridSizeZ: 1,
			WorkgroupSizeX: 1, WorkgroupSizeY: 1, WorkgroupSizeZ: 1},
		Selection: kernels.WGSelection{Partitioned: true},
	})
}

func (r xcdReleaseRig) resident(die int, addr uint64) bool {
	c := r.cache[die]
	_, _, hit := c.Spec.SetSelector().Lookup(&c.State.DirectoryState, c.Spec.NumSets, 1<<c.Spec.Log2BlockSize, 0, addr)
	return hit
}

func TestKernelReleaseEvictsWrittenLinesKeepsHotLinesAndMergesIndependentXCDWrites(t *testing.T) {
	r := newXCDReleaseRig(t)
	const addr, hot = sliceZeroFrame, sliceZeroFrame + 128
	for die := range r.cache {
		r.read(t, die, addr)
		r.read(t, die, hot)
	}
	r.write(t, 0, addr, 0xa1)
	r.fence(t)
	if r.resident(0, addr) || r.resident(1, addr) {
		t.Fatal("release kept a private copy of the written line")
	}
	if !r.resident(0, hot) || !r.resident(1, hot) {
		t.Fatal("release did not retain unrelated hot lines")
	}
	for die := range r.cache {
		if got := r.read(t, die, addr); !bytes.Equal(got, []byte{0xa1, 0}) {
			t.Fatalf("XCD %d read %x after the release", die, got)
		}
	}
	r.write(t, 0, addr, 0xb2)
	r.write(t, 1, addr+1, 0xc3)
	var atCompletion []byte
	r.processor.Ports.ToDriver.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		_, complete := h.Item.(messaging.Msg).Payload.(protocol.LaunchKernelRsp)
		if h.Pos == messaging.HookPosPortMsgSend && complete {
			atCompletion = bytes.Clone(r.p.driver.Resources.GlobalStorage.Read(addr, 2))
		}
	}})
	r.fence(t)
	if r.resident(0, addr) || r.resident(1, addr) {
		t.Fatal("both partial writers retained stale bytes")
	}
	if !bytes.Equal(atCompletion, []byte{0xb2, 0xc3}) {
		t.Fatalf("memory at the kernel completion signal: %x", atCompletion)
	}
	if got := r.read(t, 0, addr); !bytes.Equal(got, []byte{0xb2, 0xc3}) {
		t.Fatalf("post-release read %x", got)
	}
}

// Both XCDs read 64 lines in one kernel, and XCD 0 writes one sector of each
// in the next. At that release XCD 0 evicts lines it already held (0.43 ns
// each) and XCD 1 evicts its copies (0.665 ns each), so the L2s are enabled
// no earlier than 64 x 0.665 ns after the release began. (The writeback of 64
// lines of one L2 slice takes longer here.) Lines that XCD 0 writes without
// having held them take 0.105 ns each.
func TestKernelReleaseLastsUntilTheSlowestXCDHasEvictedItsCopies(t *testing.T) {
	r := newXCDReleaseRig(t)
	p := r.processor
	line := sliceZeroLine
	var enabled timing.VTimeInPicoSec
	p.Ports.ToCaches.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		req, ok := h.Item.(messaging.Msg).Payload.(memcontrolprotocol.Req)
		if h.Pos == messaging.HookPosPortMsgSend && ok && req.Command == memcontrolprotocol.CmdEnable &&
			p.State.CtrlSeq == "kernelRelease" {
			enabled = p.CurrentTime()
		}
	}})
	for i := range 64 {
		r.read(t, 0, line(i))
		r.read(t, 1, line(i))
	}
	r.fence(t)
	for i := range 64 {
		r.write(t, 0, line(i), 1)
	}
	r.fence(t)
	end := p.State.EvictionEnd
	if wait := end - p.State.FenceStart; wait != 64*665 || enabled < end {
		t.Fatalf("eviction took %d ps; L2s enabled %d ps after it ended", wait, int64(enabled)-int64(end))
	}

	for i := range 64 {
		r.write(t, 0, line(64+i), 1)
	}
	r.fence(t)
	if wait := p.State.EvictionEnd - p.State.FenceStart; wait != 64*105 {
		t.Fatalf("eviction of lines first held in the kernel took %d ps", wait)
	}
}

// An L2 replaces a line when one of its sets overflows: seventeen lines of one
// set of one slice, with the XCD far below its 4 MiB. The memory side sees
// neither the replacement of a clean line nor the difference between the
// writeback of a dirty victim and a release writeback. The data stay right,
// because every XCD invalidates every written line. The eviction time still
// counts the replaced copy, for each written sector of the line: 0.105 ns or
// 0.43 ns on its writer, 0.665 ns on a peer.
func TestKernelReleaseIncludesEarlierDirtyReplacement(t *testing.T) {
	r := newXCDReleaseRig(t)
	p, c := r.processor, r.cache[0]
	line := func(set int) uint64 { return sliceZeroConflict(t, c, set, 0) }
	replace := func(die int, addr uint64) {
		t.Helper()
		for way := 1; way <= c.Spec.NumWays; way++ {
			r.read(t, die, sliceZeroConflict(t, c, privateSet(addr), way))
		}
		if r.resident(die, addr) {
			t.Fatalf("XCD %d kept %#x in a full set", die, addr)
		}
	}
	release := func(what string, want timing.VTimeInPicoSec) {
		t.Helper()
		r.fence(t)
		if got := p.State.EvictionEnd - p.State.FenceStart; got != want {
			t.Fatalf("%s: eviction took %d ps, want %d", what, got, want)
		}
	}

	// XCD 0 writes a line and replaces it; XCD 1 keeps a stale copy. XCD 1
	// evicts one sector. XCD 0 is charged 0.105 ns for the line it no longer
	// holds, which the 0.665 ns of XCD 1 covers.
	r.read(t, 1, line(0))
	r.write(t, 0, line(0), 0xa1)
	replace(0, line(0))
	if !r.resident(1, line(0)) {
		t.Fatal("did not create a dirty victim with a stale peer")
	}
	release("dirty victim with a peer copy", 665)
	if got := r.read(t, 1, line(0)); got[0] != 0xa1 {
		t.Fatalf("victim remained stale: %x", got)
	}

	// Without a peer copy no L2 holds the written line at the release, and
	// the 0.105 ns of the writer show: a line first held in this kernel.
	r.write(t, 0, line(1), 0xb2)
	replace(0, line(1))
	release("dirty victim, line new to its writer", 105)

	// The same for a line the writer held when the kernel started: 0.43 ns.
	r.read(t, 0, line(2))
	release("no write", 0)
	r.write(t, 0, line(2), 0xc3)
	replace(0, line(2))
	release("dirty victim, line held by its writer", 430)

	// XCD 1 reads a line and replaces it; XCD 0 then writes the line. Only
	// XCD 0 holds it (0.105 ns), but XCD 1 is still charged 0.665 ns.
	r.read(t, 1, line(3))
	replace(1, line(3))
	r.write(t, 0, line(3), 0xd4)
	release("clean copy replaced on a peer", 665)
	for die := range r.cache {
		if got := r.read(t, die, line(3)); got[0] != 0xd4 {
			t.Fatalf("XCD %d read %x after the release", die, got)
		}
	}
}

// A page leaves the GPU in the middle of a kernel: the CP writes the dirty
// lines of its frame back and drops the frame from every private L2. XCD 0
// held a dirty line of the frame, and XCD 1 a clean line of it and a line of
// another page. No XCD holds a line of the frame afterwards, so the release
// of the kernel evicts nothing, although it still invalidates the written
// line everywhere. When XCD 0 then writes the line that XCD 1 held, only
// XCD 0 evicts it (0.105 ns). XCD 1 still evicts its copy of the line of the
// other page when XCD 0 writes that (0.665 ns).
func TestPageInvalidationForgetsThePrivateCopiesOfTheFrame(t *testing.T) {
	r := newXCDReleaseRig(t)
	p := r.processor
	const frame, dirty, kept = sliceZeroFrame, sliceZeroFrame + 128, sliceZeroFrame + 4096
	release := func(what string, want timing.VTimeInPicoSec) {
		t.Helper()
		r.fence(t)
		if got := p.State.EvictionEnd - p.State.FenceStart; got != want {
			t.Fatalf("%s: eviction took %d ps, want %d", what, got, want)
		}
	}
	invalidated := false
	r.cache[1].Ports.Control.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		req, ok := h.Item.(messaging.Msg).Payload.(memcontrolprotocol.Req)
		if h.Pos == messaging.HookPosPortMsgRecvd && ok && req.Command == memcontrolprotocol.CmdInvalidate &&
			p.State.CtrlSeq == "kernelRelease" {
			invalidated = invalidated || slices.Contains(req.Addresses, dirty)
		}
	}})

	r.read(t, 1, frame)
	r.read(t, 1, kept)
	r.write(t, 0, dirty, 0xa1)
	r.request(t, r.page, r.p.gpu.PageMigrationPort, protocol.PageFlushReq{PAddr: frame, PageSize: 4096})
	if r.resident(0, dirty) || r.resident(1, frame) || !r.resident(1, kept) {
		t.Fatal("the L2s did not drop exactly the frame")
	}
	if got := r.p.driver.Resources.GlobalStorage.Read(dirty, 1); got[0] != 0xa1 {
		t.Fatalf("the dirty line of the frame was not written back: %x", got)
	}
	release("the kernel in which the page left", 0)
	if !invalidated {
		t.Fatal("the release did not invalidate the line written before the page left")
	}

	r.write(t, 0, frame, 0xb2)
	release("write of a line of the frame", 105)
	r.write(t, 0, kept, 0xc3)
	release("write of a line of another page", 665)
}

type fenceProbe struct{ visit func(hooking.HookCtx) }

func (p *fenceProbe) Func(h hooking.HookCtx) { p.visit(h) }

func TestRemoteWriteAcquiredBeforeKernelExecution(t *testing.T) {
	r := newXCDReleaseRig(t)
	const addr = sliceZeroFrame
	r.read(t, 0, addr)
	r.request(t, r.peer, r.memorySide, memprotocol.WriteReq{Address: addr, Data: []byte{0x78}})
	acquired := false
	r.cache[0].Ports.Control.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		command, ok := h.Item.(messaging.Msg).Payload.(memcontrolprotocol.Req)
		if h.Pos == messaging.HookPosPortMsgRecvd && ok && command.Command == memcontrolprotocol.CmdInvalidate {
			acquired = r.processor.State.KernelStartReqID != 0
		}
	}})
	r.fence(t)
	if !acquired || r.resident(0, addr) || r.read(t, 0, addr)[0] != 0x78 {
		t.Fatal("peer write was not published at kernel acquire")
	}
}

// Inject the two legs of an SC1 write below L1. The real through port
// identifies the publisher at the memory-side adapter. The later L2
// writeback at release must leave only the writer's eviction time.
func TestPublishedSC1SectorReachesPeerBeforeRelease(t *testing.T) {
	r := newXCDReleaseRig(t)
	const addr = sliceZeroFrame
	var source messaging.Port
	var target messaging.RemotePort
	for _, component := range r.p.sim.Components() {
		v, ok := component.(*vectorcache.Comp)
		if ok && v.Spec.Bottom.Find(addr) == r.cache[0].Ports.Top.AsRemote() {
			source = v.Ports.Through[0]
			target = v.Spec.ThroughMemory.Find(addr)
			break
		}
	}
	if source == nil {
		t.Fatal("missing through port on XCD 0")
	}
	r.write(t, 0, addr, 0x53)
	source.Send(messaging.Msg{ID: r.p.sim.NewID(), Src: source.AsRemote(), Dst: target,
		Payload: memprotocol.WriteReq{Address: addr, Data: []byte{0x53}}})
	if err := r.p.sim.Run(); err != nil {
		t.Fatal(err)
	}
	if r.processor.Resources.XCDDirectory.HasExternalWrites() || r.read(t, 1, addr)[0] != 0x53 {
		t.Fatal("peer missed local SC1 publication")
	}
	r.fence(t)
	p := r.processor
	if got := p.State.EvictionEnd - p.State.FenceStart; got != 105 || r.resident(1, addr) {
		t.Fatalf("peer eviction after SC1 publication took %d ps, resident=%v", got, r.resident(1, addr))
	}
}

func TestCleanKernelReleaseKeepsResidentLinesWithoutWritingToMemory(t *testing.T) {
	r := newXCDReleaseRig(t)
	const addr = sliceZeroFrame
	r.read(t, 0, addr)
	r.read(t, 1, addr)
	writes := 0
	probe := &fenceProbe{func(h hooking.HookCtx) {
		_, write := h.Item.(messaging.Msg).Payload.(memprotocol.WriteReq)
		if h.Pos == messaging.HookPosPortMsgSend && write {
			writes++
		}
	}}
	for _, c := range r.p.sim.Components() {
		if l2, ok := c.(*writeback.Comp); ok {
			l2.Ports.Bottom.AcceptHook(probe)
		}
	}
	r.fence(t)
	if writes != 0 || !r.resident(0, addr) || !r.resident(1, addr) {
		t.Fatalf("clean release issued %d writes; resident copies %v, %v", writes, r.resident(0, addr), r.resident(1, addr))
	}
}

func TestKernelReleaseFansOutAndCollectsAllReadyAcknowledgements(t *testing.T) {
	r := newXCDReleaseRig(t)
	type key struct {
		cmd    memcontrolprotocol.Command
		pos    *hooking.HookPos
		atomic bool
	}
	times := map[key][]int64{}
	p := r.processor
	p.Ports.ToCaches.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		if p.State.CtrlSeq != "kernelRelease" {
			return
		}
		var cmd memcontrolprotocol.Command
		msg := h.Item.(messaging.Msg)
		var peer messaging.RemotePort
		switch v := msg.Payload.(type) {
		case memcontrolprotocol.Req:
			cmd, peer = v.Command, msg.Dst
		case memcontrolprotocol.Rsp:
			cmd, peer = v.Command, msg.Src
		default:
			return
		}
		atomic := peer == p.Spec.AtomicControl
		if !atomic && !slices.Contains(p.Spec.L2Caches, peer) {
			t.Fatalf("unexpected release endpoint %q", peer)
		}
		k := key{cmd, h.Pos, atomic}
		times[k] = append(times[k], int64(p.CurrentTime()))
	}})
	r.fence(t)
	phases := []memcontrolprotocol.Command{
		memcontrolprotocol.CmdDrain, memcontrolprotocol.CmdFlush, memcontrolprotocol.CmdEnable,
	}
	for _, phase := range phases {
		for _, pos := range []*hooking.HookPos{messaging.HookPosPortMsgSend, messaging.HookPosPortMsgRecvd,
			messaging.HookPosPortMsgRetrieveIncoming} {
			if at := times[key{phase, pos, true}]; len(at) != 1 {
				t.Fatalf("command %d, %s: want one atomic service, got %v", phase, pos.Name, at)
			}
			at := times[key{phase, pos, false}]
			if len(at) != 128 || at[0] != at[len(at)-1] {
				t.Fatalf("command %d, %s: want all 128 slices on the same cycle, got %v", phase, pos.Name, at)
			}
		}
	}
}
