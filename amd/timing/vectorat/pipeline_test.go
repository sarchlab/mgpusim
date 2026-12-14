package vectorat

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

func testAT(t *testing.T, spec Spec, depth int) (*sim.Simulation, *Comp) {
	t.Helper()
	g := gomega.NewWithT(t)
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() { g.Expect(s.Terminate()).To(gomega.Succeed()) })
	spec.Bottom.Destinations = []messaging.RemotePort{"Cache.Top"}
	spec.Translation.Destinations = []messaging.RemotePort{"TLB.Top"}
	c := modeling.MakeBuilder[*Comp](spec).WithSimulation(s).Build("AT")
	link := direct.NewConnection("Link", s, spec.Freq)
	names := []string{"Top", "Bottom", "Translation", "Control"}
	if spec.StorePairEntries > 0 {
		names = append(names, "StoreData[0]")
	}
	for _, name := range names {
		n := 8
		if name == "Bottom" {
			n = depth
		}
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 8, OutgoingCapacity: n}).Build()
		c.BindPort(name, p)
		link.BindPort(p)
	}
	g.Expect(s.Initialize()).To(gomega.Succeed())
	return s, c
}

func readGroup(c *Comp, addrs ...uint64) messaging.Msg {
	var reqs []messaging.Msg
	for _, addr := range addrs {
		reqs = append(reqs, messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom", Dst: c.Ports.Top.AsRemote(),
			TrafficBytes: 4, Payload: memprotocol.ReadReq{PID: 1, Address: addr, AccessByteSize: 4}})
	}
	return vectorbatch.Request(c.NewID(), reqs)
}

func outgoing(t *testing.T, p messaging.Port) messaging.Msg {
	t.Helper()
	msg, ok := p.RetrieveOutgoing()
	if !ok {
		t.Fatal("missing message on", p.Name())
	}
	return msg
}

func TestWaveIssuesRealLookupsPerRegionAndBankRound(t *testing.T) {
	for _, tc := range []struct{ stride, count int }{{32, 16}, {128, 64}, {160, 24}} {
		_, c := testAT(t, DefaultSpec(), 8)
		count := 0
		for base := 0; base < 64; base += 16 {
			for i := 0; i < 4; i++ {
				var addrs []uint64
				for lane := base + i; lane < base+16; lane += 4 {
					addrs = append(addrs, uint64(lane*tc.stride))
				}
				c.Ports.Top.Deliver(readGroup(c, addrs...))
				count += issueTagRounds(t, c, tc.stride)
			}
		}
		if count != tc.count {
			t.Fatalf("stride %d: got %d L1 TLB requests, want %d", tc.stride, count, tc.count)
		}
	}
}

func issueTagRounds(t *testing.T, c *Comp, stride int) int {
	t.Helper()
	count := 0
	for {
		modelingtest.Tick(c)
		sent := 0
		for {
			q, ok := c.Ports.Translation.RetrieveOutgoing()
			if !ok {
				break
			}
			if q.Payload.(addrtransprotocol.Req).VAddr != 0 {
				t.Fatal("sub-page combine changed system page address")
			}
			sent++
		}
		if sent == 0 || stride == 128 && sent != 1 {
			t.Fatalf("unexpected %d lookups per round at stride %d", sent, stride)
		}
		count += sent
		g := c.State.Groups[len(c.State.Groups)-1]
		if g.NextRound == g.Rounds {
			return count
		}
	}
}

func TestTranslationSharingRespectsPIDAndSmallSystemPages(t *testing.T) {
	s := DefaultSpec()
	s.Log2PageSize = 10
	reqs := []messaging.Msg{{Payload: memprotocol.ReadReq{PID: 1, Address: 0}},
		{Payload: memprotocol.ReadReq{PID: 1, Address: 1152}},
		{Payload: memprotocol.ReadReq{PID: 2, Address: 256}}}
	g := plan(s, messaging.Msg{}, reqs)
	if g.Rounds != 1 || len(g.Lookups) != 3 || g.Lookups[1].Page != 1024 {
		t.Fatalf("incorrect lookups %+v", g.Lookups)
	}
}

func control(c *Comp, cmd memcontrolprotocol.Command) messaging.Msg {
	msg := messaging.Msg{ID: c.NewID(), Src: "CP.Control", Dst: c.Ports.Control.AsRemote(),
		Payload: memcontrolprotocol.Req{Command: cmd, PID: 1, HasRange: true,
			Range: memcontrolprotocol.AddressRange{Start: 0, End: 4096}}}
	c.Ports.Control.Deliver(msg)
	return msg
}

func translatedReply(c *Comp, req messaging.Msg, pa uint64) {
	c.Ports.Translation.Deliver(messaging.Msg{ID: c.NewID(), RspTo: req.ID,
		Payload: addrtransprotocol.Rsp{Page: vm.Page{Valid: true, PAddr: pa}}})
}

func memoryReply(c *Comp, req messaging.Msg, v byte) {
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: req.ID,
		Payload: memprotocol.DataReadyRsp{Data: []byte{v, 0, 0, 0}}})
}

func TestHoldDuringPartialFanoutRestoresRemainingMembers(t *testing.T) {
	g := gomega.NewWithT(t)
	s, a := testAT(t, DefaultSpec(), 1)
	req := readGroup(a, 0, 128)
	a.Ports.Top.Deliver(req)
	modelingtest.Tick(a)
	q := outgoing(t, a.Ports.Translation)
	translatedReply(a, q, 0x200000)
	modelingtest.Tick(a)
	first := outgoing(t, a.Ports.Bottom)
	g.Expect(first.Payload.(memprotocol.ReadReq).Address).To(gomega.Equal(uint64(0x200000)))
	cmd := control(a, memcontrolprotocol.CmdHold)
	modelingtest.Tick(a)
	_, ack := a.Ports.Control.PeekOutgoing()
	g.Expect(ack).To(gomega.BeFalse())
	path := filepath.Join(t.TempDir(), "held.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
	rs, b := testAT(t, DefaultSpec(), 1)
	g.Expect(rs.LoadCheckpoint(path)).To(gomega.Succeed())
	memoryReply(b, first, 17)
	modelingtest.Tick(b)
	modelingtest.Tick(b)
	g.Expect(outgoing(t, b.Ports.Control).RspTo).To(gomega.Equal(cmd.ID))
	_, ok := b.Ports.Bottom.PeekOutgoing()
	g.Expect(ok).To(gomega.BeFalse())
	control(b, memcontrolprotocol.CmdRelease)
	modelingtest.Tick(b)
	retry := outgoing(t, b.Ports.Translation)
	translatedReply(b, retry, 0x400000)
	modelingtest.Tick(b)
	second := outgoing(t, b.Ports.Bottom)
	g.Expect(second.Payload.(memprotocol.ReadReq).Address).To(gomega.Equal(uint64(0x400080)))
	memoryReply(b, second, 23)
	modelingtest.Tick(b)
	resp := outgoing(t, b.Ports.Top)
	g.Expect(resp.RspTo).To(gomega.Equal(req.ID))
	ordered := vectorbatch.Replies(resp)
	g.Expect(ordered[0].Payload.(memprotocol.DataReadyRsp).Data[0]).To(gomega.Equal(byte(17)))
	g.Expect(ordered[1].Payload.(memprotocol.DataReadyRsp).Data[0]).To(gomega.Equal(byte(23)))
	g.Expect(b.State.Groups).To(gomega.BeEmpty())
}

func TestFaultAndHoldWhileTranslating(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, DefaultSpec(), 8)
	held := readGroup(c, 128, 256)
	c.Ports.Top.Deliver(held)
	modelingtest.Tick(c)
	q := outgoing(t, c.Ports.Translation)
	cmd := control(c, memcontrolprotocol.CmdHold)
	c.Ports.Top.Deliver(readGroup(c, (1<<21)+128))
	modelingtest.Tick(c)
	other := outgoing(t, c.Ports.Translation)
	g.Expect(other.Payload.(addrtransprotocol.Req).VAddr).To(gomega.Equal(uint64(1 << 21)))
	_, ack := c.Ports.Control.PeekOutgoing()
	g.Expect(ack).To(gomega.BeFalse())
	c.Ports.Translation.Deliver(messaging.Msg{ID: c.NewID(), RspTo: q.ID, Payload: addrtransprotocol.Rsp{Fault: true}})
	translatedReply(c, other, 1<<23)
	modelingtest.Tick(c)
	modelingtest.Tick(c)
	g.Expect(c.State.NumFaults).To(gomega.Equal(uint64(1)))
	g.Expect(outgoing(t, c.Ports.Control).RspTo).To(gomega.Equal(cmd.ID))
	g.Expect(outgoing(t, c.Ports.Bottom).Payload.(memprotocol.ReadReq).Address).To(gomega.Equal(uint64(1<<23) + 128))
	_, leaked := c.Ports.Translation.PeekOutgoing()
	g.Expect(leaked).To(gomega.BeFalse())
	control(c, memcontrolprotocol.CmdRelease)
	modelingtest.Tick(c)
	retry := outgoing(t, c.Ports.Translation)
	translatedReply(c, retry, 2<<21)
	modelingtest.Tick(c)
	for _, offset := range []uint64{128, 256} {
		p := outgoing(t, c.Ports.Bottom).Payload.(memprotocol.ReadReq)
		g.Expect(p.Address).To(gomega.Equal(uint64(2<<21) + offset))
	}
}

// An NT batch still goes through ordinary address translation. L1V consumes
// the policy on each physical member after translation.
func TestNonTemporalPolicyOnPhysicalRequest(t *testing.T) {
	const va = 0x200080
	const pa = 0x800080
	data := []byte{3, 2, 1, 0}
	mask := []bool{true, false, true, false}
	for _, tc := range []struct {
		name              string
		virtual, physical any
	}{
		{"read", memprotocol.ReadReq{PID: 7, Address: va, AccessByteSize: 4},
			vectorcacheprotocol.NTReadReq{Address: pa, AccessByteSize: 4}},
		{"write", memprotocol.WriteReq{PID: 7, Address: va, Data: data, DirtyMask: mask},
			vectorcacheprotocol.NTWriteReq{Address: pa, Data: data, DirtyMask: mask}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, c := testAT(t, DefaultSpec(), 1)
			member := messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom", Dst: c.Ports.Top.AsRemote(), Payload: tc.virtual}
			req := vectorbatch.WithNonTemporal(vectorbatch.Request(c.NewID(), []messaging.Msg{member}))
			c.Ports.Top.Deliver(req)
			modelingtest.Tick(c)
			lookup := outgoing(t, c.Ports.Translation)
			if r := lookup.Payload.(addrtransprotocol.Req); r.PID != 7 || r.VAddr != 0x200000 {
				t.Fatalf("translation %+v", r)
			}
			translatedReply(c, lookup, 0x800000)
			modelingtest.Tick(c)
			physical := outgoing(t, c.Ports.Bottom)
			if !reflect.DeepEqual(physical.Payload, tc.physical) {
				t.Fatalf("physical request %#v, want %#v", physical.Payload, tc.physical)
			}
		})
	}
}

// The sector selection reaches L1V with the physical write, and so does the
// non-temporal hint of a store: both kinds take the same store path.
func TestSectorSelectionSurvivesTranslation(t *testing.T) {
	for _, nt := range []bool{false, true} {
		_, c := testAT(t, DefaultSpec(), 1)
		v := memprotocol.WriteReq{PID: 7, Address: 0x200080, Data: make([]byte, 128), DirtyMask: make([]bool, 128)}
		v.DirtyMask[64] = true
		member := messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom", Dst: c.Ports.Top.AsRemote(), Payload: v}
		sectors := []vectorcacheprotocol.StoreSector{{ID: c.NewID(), Offset: 64, Members: 2}}
		env := vectorbatch.Request(c.NewID(), []messaging.Msg{member})
		env = vectorbatch.WithStoreSectors(env, [][]vectorcacheprotocol.StoreSector{sectors}, 0)
		if nt {
			env = vectorbatch.WithNonTemporal(env)
		}
		c.Ports.Top.Deliver(env)
		modelingtest.Tick(c)
		lookup := outgoing(t, c.Ports.Translation)
		translatedReply(c, lookup, 0x800000)
		modelingtest.Tick(c)
		req := outgoing(t, c.Ports.Bottom)
		v.Address, v.PID = 0x800080, 0
		want := vectorcacheprotocol.SectorWriteReq{Write: v, Sectors: sectors, NonTemporal: nt}
		if !reflect.DeepEqual(req.Payload, want) {
			t.Fatalf("physical write: %+v", req.Payload)
		}
	}
}

func TestSplitCacheRoutesUseOrdinaryWrites(t *testing.T) {
	_, c := testAT(t, DefaultSpec(), 1)
	c.Spec.Bottom.RangeHigh = 0x800000
	c.Spec.Bottom.Fallback = "Other.Top"
	v := memprotocol.WriteReq{PID: 7, Address: 0x200080, Data: make([]byte, 128), DirtyMask: make([]bool, 128)}
	v.DirtyMask[64] = true
	member := messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom", Dst: c.Ports.Top.AsRemote(), Payload: v}
	sectors := []vectorcacheprotocol.StoreSector{{ID: c.NewID(), Offset: 64, Members: 2}}
	env := vectorbatch.Request(c.NewID(), []messaging.Msg{member})
	env = vectorbatch.WithStoreSectors(env, [][]vectorcacheprotocol.StoreSector{sectors}, 0)
	c.Ports.Top.Deliver(env)
	modelingtest.Tick(c)
	lookup := outgoing(t, c.Ports.Translation)
	translatedReply(c, lookup, 0x800000)
	modelingtest.Tick(c)
	req := outgoing(t, c.Ports.Bottom)
	v.Address, v.PID = 0x800080, 0
	if req.Dst != "Other.Top" || !reflect.DeepEqual(req.Payload, v) {
		t.Fatalf("physical write: %+v", req.Payload)
	}
}

func TestHoldReleasesOnlyArrivedSectorMembersAndRetranslates(t *testing.T) {
	_, c := testAT(t, DefaultSpec(), 1)
	env := twoMemberStore(c)
	c.Ports.Top.Deliver(env)
	modelingtest.Tick(c)
	q := outgoing(t, c.Ports.Translation)
	translatedReply(c, q, 0)
	modelingtest.Tick(c)
	// One bottom slot prevents the second physical member from issuing.
	hold := control(c, memcontrolprotocol.CmdHold)
	modelingtest.Tick(c)
	r1 := outgoing(t, c.Ports.Bottom)
	if r1.Payload.(vectorcacheprotocol.SectorWriteReq).Flush {
		t.Fatal("pre-hold store already forced")
	}
	modelingtest.Tick(c)
	flush := outgoing(t, c.Ports.Bottom).Payload.(vectorcacheprotocol.FlushStoreMembers)
	if !reflect.DeepEqual(flush.IDs, []uint64{r1.ID}) {
		t.Fatal(flush)
	}
	if _, ok := c.Ports.Control.PeekOutgoing(); ok {
		t.Fatal("hold acknowledged before physical write completed")
	}
	for {
		extra, ok := c.Ports.Translation.RetrieveOutgoing()
		if !ok {
			break
		}
		translatedReply(c, extra, 0)
		modelingtest.Tick(c)
	}
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: r1.ID, Payload: memprotocol.WriteDoneRsp{}})
	for range 4 {
		modelingtest.Tick(c)
	}
	if outgoing(t, c.Ports.Control).RspTo != hold.ID {
		t.Fatal("hold did not drain")
	}
	control(c, memcontrolprotocol.CmdRelease)
	modelingtest.Tick(c)
	retry := outgoing(t, c.Ports.Translation)
	translatedReply(c, retry, 1<<21)
	modelingtest.Tick(c)
	r2 := outgoing(t, c.Ports.Bottom).Payload.(vectorcacheprotocol.SectorWriteReq)
	if r2.Write.Address != 1<<21|128 || !r2.Flush {
		t.Fatalf("post-release request %+v", r2)
	}
}

func twoMemberStore(c *Comp) messaging.Msg {
	var members []messaging.Msg
	var groups [][]vectorcacheprotocol.StoreSector
	sid := c.NewID()
	for range 2 {
		members = append(members, messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom", Dst: c.Ports.Top.AsRemote(),
			Payload: memprotocol.WriteReq{PID: 1, Address: 128, Data: []byte{3}, DirtyMask: []bool{true}}})
		groups = append(groups, []vectorcacheprotocol.StoreSector{{ID: sid, Members: 2}})
	}
	return vectorbatch.WithStoreSectors(vectorbatch.Request(c.NewID(), members), groups, 0)
}

func TestPartialSectorPressureNamesIssuedAndFlagsUnsentMembers(t *testing.T) {
	for _, cause := range []string{"credit", "drain"} {
		t.Run(cause, func(t *testing.T) {
			_, c := testAT(t, DefaultSpec(), 1)
			c.Ports.Top.Deliver(twoMemberStore(c))
			modelingtest.Tick(c)
			translatedReply(c, outgoing(t, c.Ports.Translation), 0)
			modelingtest.Tick(c)
			if cause == "drain" {
				control(c, memcontrolprotocol.CmdDrain)
			} else {
				c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom",
					Dst: c.Ports.Top.AsRemote(), Payload: vectorbatch.FlushStoreMembers{}})
			}
			// The first physical write still owns the only outgoing slot.
			modelingtest.Tick(c)
			first := outgoing(t, c.Ports.Bottom)
			if first.Payload.(vectorcacheprotocol.SectorWriteReq).Flush {
				t.Fatal("first member was issued before release")
			}
			modelingtest.Tick(c)
			flush := outgoing(t, c.Ports.Bottom).Payload.(vectorcacheprotocol.FlushStoreMembers)
			if !reflect.DeepEqual(flush.IDs, []uint64{first.ID}) {
				t.Fatalf("flush named %v, expected only %d", flush.IDs, first.ID)
			}
			// The second tag round can have a separate translation outstanding.
			if q, ok := c.Ports.Translation.RetrieveOutgoing(); ok {
				translatedReply(c, q, 0)
			}
			modelingtest.Tick(c)
			second := outgoing(t, c.Ports.Bottom)
			if second.ID == first.ID || !second.Payload.(vectorcacheprotocol.SectorWriteReq).Flush {
				t.Fatal("release did not follow the previously unsent member")
			}
		})
	}
}

func TestIssuedPrefixSurvivesRestoreAndOutOfOrderRetirement(t *testing.T) {
	g := gomega.NewWithT(t)
	s, c := testAT(t, DefaultSpec(), 8)
	issue := func(c *Comp, addr uint64) messaging.Msg {
		c.Ports.Top.Deliver(readGroup(c, addr))
		modelingtest.Tick(c)
		translatedReply(c, outgoing(t, c.Ports.Translation), 0x200000)
		modelingtest.Tick(c)
		return outgoing(t, c.Ports.Bottom)
	}
	first := issue(c, 0)
	second := issue(c, 128)
	g.Expect(c.State.IssuedPrefix).To(gomega.Equal(2))
	path := filepath.Join(t.TempDir(), "issued.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
	restored, b := testAT(t, DefaultSpec(), 8)
	g.Expect(restored.LoadCheckpoint(path)).To(gomega.Succeed())
	g.Expect(b.State.IssuedPrefix).To(gomega.Equal(2))
	memoryReply(b, second, 2)
	modelingtest.Tick(b)
	outgoing(t, b.Ports.Top)
	g.Expect(b.State.IssuedPrefix).To(gomega.Equal(1))
	third := issue(b, 256)
	for _, req := range []messaging.Msg{first, third} {
		memoryReply(b, req, 1)
		modelingtest.Tick(b)
		outgoing(t, b.Ports.Top)
	}
	g.Expect(b.State.IssuedPrefix).To(gomega.BeZero())
	g.Expect(b.State.Groups).To(gomega.BeEmpty())
}
