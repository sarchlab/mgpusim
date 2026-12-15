// Adapted from Akita mem/vm/tlb. Copyright (c) 2017 Yifan Sun. See LICENSE.

package vectortlb

import (
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

func TestLookupWidthLeavesInputWidthUnchanged(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  []uint64
	}{
		{0, []uint64{7, 7, 8, 8}}, {1, []uint64{7, 8, 9, 10}}, {2, []uint64{7, 7, 8, 8}},
	} {
		r := configuredSleepRig(t, 0, 8, func(s *Spec) { s.LookupWidth = tc.width })
		for i := range 4 {
			r.translate(5, 0x1000+uint64(i%2)*0x1000)
		}
		if err := r.engine.Run(); err != nil {
			t.Fatal(err)
		}
		if r.comp.State.BufferItems.Capacity() != 2 || !slices.Equal(r.sends, tc.want) {
			t.Fatalf("lookup width %d, queue capacity %d, responses %v", tc.width, r.comp.State.BufferItems.Capacity(), r.sends)
		}
	}
}

// The three requests for B in the first group share one resident lookup.
// A fourth B admitted a cycle later cannot use that result, even after a
// backlog brings all four together at the head of the queue.
func TestResidentLookupServesItsInputGroup(t *testing.T) {
	r := configuredSleepRig(t, 2, 8, func(s *Spec) {
		s.NumReqPerCycle = 4
		s.LookupWidth = 1
	})
	for _, page := range []uint64{0x1000, 0x2000, 0x2000, 0x2000} {
		r.translate(5, page)
	}
	r.translate(6, 0x2000)
	if err := r.engine.Run(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.sends, []uint64{9, 10, 10, 10, 11}) {
		t.Fatalf("unexpected resident response cycles %v", r.sends)
	}
}

func TestSameGroupMissStillRequiresReplay(t *testing.T) {
	r := configuredSleepRig(t, 0, 8, func(s *Spec) {
		s.LookupWidth = 1
		s.ReplayLatency = 3
	})
	r.translate(5, 0x3000)
	r.translate(5, 0x3000)
	r.at(15, func() {
		fetch, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
		if !ok {
			t.Fatal("missing page request")
		}
		deliverBottomRsp(r.comp, fetch.ID, 0x3000)
	})
	if err := r.engine.Run(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.sends, []uint64{17, 19}) {
		t.Fatalf("unexpected miss and replay cycles %v", r.sends)
	}
}

func TestResidentLookupCannotCrossProcesses(t *testing.T) {
	r := configuredSleepRig(t, 0, 8, func(s *Spec) { s.LookupWidth = 1 })
	r.translate(5, 0x1000)
	r.at(5, func() {
		r.top.Deliver(messaging.Msg{
			ID: r.sim.NewID(), Src: "Requester", Dst: r.top.AsRemote(),
			Payload: addrtransprotocol.Req{PID: 2, VAddr: 0x1000, DeviceID: 1},
		})
	})
	if err := r.engine.Run(); err != nil {
		t.Fatal(err)
	}
	fetch, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
	if !ok || fetch.Payload.(addrtransprotocol.Req).PID != 2 || len(r.sends) != 1 {
		t.Fatal("the second process must request its own translation")
	}
}

// A and B overlap. The second A holds the head while the two pipeline
// lanes back up. All later misses must retain their original issue order.
func TestPendingPageBlocksYoungerLookupsInOrder(t *testing.T) {
	r := configuredSleepRig(t, 2, 8, func(s *Spec) { s.NumMSHREntries = 8 })
	const a, b = 0x3000, 0x4000
	for _, page := range []uint64{a, b, a, 0x5000, 0x6000, 0x7000, 0x8000, 0x9000} {
		r.translate(5, page)
	}
	fetch := func(addr uint64) uint64 {
		t.Helper()
		req, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
		if !ok || req.Payload.(addrtransprotocol.Req).VAddr != addr {
			t.Fatalf("expected fetch for %#x, got %+v", addr, req)
		}
		return req.ID
	}
	r.at(25, func() {
		first, second := fetch(a), fetch(b)
		if _, ok := r.comp.Ports.Bottom.RetrieveOutgoing(); ok {
			t.Fatal("younger request passed stalled head")
		}
		deliverBottomRsp(r.comp, second, b)
		deliverBottomRsp(r.comp, first, a)
	})
	r.at(45, func() {
		for _, addr := range []uint64{0x5000, 0x6000, 0x7000, 0x8000, 0x9000} {
			deliverBottomRsp(r.comp, fetch(addr), addr)
		}
	})
	if err := r.engine.Run(); err != nil {
		t.Fatal(err)
	}
	if len(r.sends) != 8 {
		t.Fatalf("got %d replies, want all 8", len(r.sends))
	}
}

func TestAddressedInvalidation(t *testing.T) {
	pages := []vm.Page{
		{PID: 1, VAddr: 0x1000, Valid: true}, {PID: 1, VAddr: 0x2000, Valid: true},
		{PID: 2, VAddr: 0x2000, Valid: true}, {PID: 1, VAddr: 0x3000, Valid: true},
	}
	for _, tc := range []struct {
		name    string
		req     memcontrolprotocol.Req
		removed []int
		reject  bool
	}{
		{"unaligned range", memcontrolprotocol.Req{PID: 1, HasRange: true,
			Range: memcontrolprotocol.AddressRange{Start: 0x1fff, End: 0x3000}}, []int{0, 1}, false},
		{"address list", memcontrolprotocol.Req{Addresses: []uint64{0x2001, 0x2111}}, []int{1, 2}, false},
		{"one process", memcontrolprotocol.Req{PID: 2}, []int{2}, false},
		{"all", memcontrolprotocol.Req{}, []int{0, 1, 2, 3}, false},
		{"empty range", memcontrolprotocol.Req{HasRange: true}, nil, true},
		{"ambiguous", memcontrolprotocol.Req{HasRange: true, Addresses: []uint64{0x2000},
			Range: memcontrolprotocol.AddressRange{Start: 0, End: 0x3000}}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSleepRig(t, 1, 8)
			set := &r.comp.State.Sets[0]
			for i, p := range pages {
				setUpdate(set, i, p)
			}
			r.command(1, memcontrolprotocol.CmdPause)
			r.at(3, func() {
				req := tc.req
				req.Command = memcontrolprotocol.CmdInvalidate
				r.ctrl.Deliver(messaging.Msg{ID: r.sim.NewID(), Src: "Ctrl", Dst: r.ctrl.AsRemote(), Payload: req})
			})
			r.command(6, memcontrolprotocol.CmdEnable)
			if err := r.engine.Run(); err != nil {
				t.Fatal(err)
			}
			for _, cmd := range []memcontrolprotocol.Command{
				memcontrolprotocol.CmdPause, memcontrolprotocol.CmdInvalidate, memcontrolprotocol.CmdEnable} {
				m, ok := r.ctrl.RetrieveOutgoing()
				if !ok {
					t.Fatal("missing control reply")
				}
				rsp := m.Payload.(memcontrolprotocol.Rsp)
				if rsp.Command != cmd || rsp.Success == (cmd == memcontrolprotocol.CmdInvalidate && tc.reject) {
					t.Fatalf("%+v", rsp)
				}
			}
			for i, p := range pages {
				_, got, found := setLookup(set, p.PID, p.VAddr)
				if (found && got.Valid) == slices.Contains(tc.removed, i) {
					t.Fatalf("page %d has wrong validity", i)
				}
			}
		})
	}
}
