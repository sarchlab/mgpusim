// Adapted from Akita mem/vm/tlb. Copyright (c) 2017 Yifan Sun. See LICENSE.

package vectortlb

import (
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
)

func TestMissTimingSpec(t *testing.T) {
	g := gomega.NewWithT(t)
	for _, set := range []func(*Spec){
		func(s *Spec) { s.LookupWidth = -1 },
		func(s *Spec) { s.LookupWidth = s.NumReqPerCycle + 1 },
		func(s *Spec) { s.MissIssueInterval = -1 },
		func(s *Spec) { s.ReplayLatency = -1 },
		func(s *Spec) { s.NumMSHREntries = 0 },
		func(s *Spec) { s.NumSets = 0 },
		func(s *Spec) { s.NumWays = 0 },
		func(s *Spec) { s.Log2PageSize = 64 },
	} {
		s := DefaultSpec()
		s.Bottom.Destinations = append(s.Bottom.Destinations, "Walker")
		g.Expect(validateSpec(s)).To(gomega.Succeed())
		set(&s)
		g.Expect(validateSpec(s)).To(gomega.HaveOccurred())
	}
}

func TestPendingReplayCheckpoint(t *testing.T) {
	g := gomega.NewWithT(t)
	rig := func() *sleepRig {
		return configuredSleepRig(t, 0, 8, func(s *Spec) {
			s.MissIssueInterval = 5
			s.ReplayLatency = 8
			s.LookupWidth = 1
		})
	}
	r := rig()
	const a, b, hit = 0x3000, 0x4000, 0x1000
	for _, v := range []uint64{a, b, a, hit} {
		r.translate(5, v)
	}
	// First admission at cycle 6. Two misses can issue at 7 and 12.
	var first, second uint64
	for _, cy := range []uint64{7, 11, 12} {
		r.at(cy, func() {
			m, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
			if cy == 11 {
				g.Expect(ok).To(gomega.BeFalse())
				return
			}
			g.Expect(ok).To(gomega.BeTrue())
			if cy == 7 {
				first = m.ID
				g.Expect(m.Payload.(addrtransprotocol.Req).VAddr).To(gomega.Equal(uint64(a)))
			} else {
				second = m.ID
				g.Expect(m.Payload.(addrtransprotocol.Req).VAddr).To(gomega.Equal(uint64(b)))
			}
		})
	}
	r.at(20, func() { deliverBottomRsp(r.comp, first, a) })
	r.at(22, func() { deliverBottomRsp(r.comp, second, b) })
	stop := timing.VTimeInPicoSec(26) * r.comp.Spec.Freq.Period()
	g.Expect(r.engine.RunUntil(stop)).To(gomega.Succeed())
	g.Expect(r.sends).To(gomega.Equal([]uint64{22, 24}))
	g.Expect(r.comp.State.ReplayAt).To(gomega.Equal(timing.VTimeInPicoSec(29) * r.comp.Spec.Freq.Period()))
	path := filepath.Join(t.TempDir(), "replay.tar.gz")
	g.Expect(r.sim.SaveCheckpoint(path)).To(gomega.Succeed())
	resumed := rig()
	g.Expect(resumed.sim.LoadCheckpoint(path)).To(gomega.Succeed())
	r.sends = nil
	g.Expect(r.engine.Run()).To(gomega.Succeed())
	g.Expect(resumed.engine.Run()).To(gomega.Succeed())
	g.Expect(r.sends).To(gomega.Equal([]uint64{29, 30}))
	g.Expect(resumed.sends).To(gomega.Equal(r.sends))
}

func TestMissReservationSurvivesReorderedFills(t *testing.T) {
	g := gomega.NewWithT(t)
	r := configuredSleepRig(t, 1, 8, func(s *Spec) { s.NumWays = 2 })
	// The initially resident pages are 1 and 2. Page 3 evicts 1 on issue,
	// so the following access to 1 must miss despite both fills being pending.
	const a, b, c = 0x3000, 0x1000, 0x4000
	r.translate(5, a)
	r.translate(5, b)
	r.at(12, func() {
		first, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		second, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		deliverBottomRsp(r.comp, second.ID, b)
		deliverBottomRsp(r.comp, first.ID, a)
	})
	r.translate(20, c)
	g.Expect(r.engine.Run()).To(gomega.Succeed())
	// B was allocated last, even though A returned last.
	_, _, found := setLookup(&r.comp.State.Sets[0], 1, a)
	g.Expect(found).To(gomega.BeFalse())
	_, p, found := setLookup(&r.comp.State.Sets[0], 1, b)
	g.Expect(found && p.Valid).To(gomega.BeTrue())
	_, p, found = setLookup(&r.comp.State.Sets[0], 1, c)
	g.Expect(found && !p.Valid).To(gomega.BeTrue())
}

func TestDisplacedReservationRepliesWithoutOverwritingNewerMapping(t *testing.T) {
	g := gomega.NewWithT(t)
	r := configuredSleepRig(t, 1, 8, func(s *Spec) { s.NumWays = 2 })
	for _, v := range []uint64{0x3000, 0x4000, 0x5000} {
		r.translate(5, v)
	}
	r.at(12, func() {
		ids := make([]uint64, 0, 3)
		for range 3 {
			m, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
			g.Expect(ok).To(gomega.BeTrue())
			ids = append(ids, m.ID)
		}
		deliverBottomRsp(r.comp, ids[2], 0x5000)
		deliverBottomRsp(r.comp, ids[1], 0x4000)
		deliverBottomRsp(r.comp, ids[0], 0x3000)
	})
	g.Expect(r.engine.Run()).To(gomega.Succeed())
	g.Expect(r.sends).To(gomega.HaveLen(3))
	_, _, found := setLookup(&r.comp.State.Sets[0], 1, 0x3000)
	g.Expect(found).To(gomega.BeFalse())
	_, p, found := setLookup(&r.comp.State.Sets[0], 1, 0x5000)
	g.Expect(found && p.Valid).To(gomega.BeTrue())
}

func TestResetForgetsIssueAndReplayTimers(t *testing.T) {
	g := gomega.NewWithT(t)
	r := configuredSleepRig(t, 0, 8, func(s *Spec) {
		s.MissIssueInterval = 60
		s.ReplayLatency = 8
	})
	r.translate(5, 0x3000)
	r.translate(5, 0x3000)
	r.command(10, memcontrolprotocol.CmdReset)
	g.Expect(r.engine.Run()).To(gomega.Succeed())
	g.Expect(r.comp.State.NextMiss).To(gomega.BeZero())
	g.Expect(r.comp.State.ReplayAt).To(gomega.BeZero())
	g.Expect(r.comp.State.WaitingForFill).To(gomega.BeFalse())
	g.Expect(r.comp.State.MSHREntries).To(gomega.BeEmpty())
}

func TestFaultedReservationRetriesAsMiss(t *testing.T) {
	g := gomega.NewWithT(t)
	r := configuredSleepRig(t, 1, 8, func(s *Spec) {
		s.ReplayLatency = 2
	})
	const addr = 0x3000
	r.translate(5, addr)
	r.translate(5, addr)
	r.at(15, func() {
		fetch, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		r.comp.Ports.Bottom.Deliver(messaging.Msg{
			ID: r.comp.NewID(), Src: fetch.Dst, Dst: fetch.Src, RspTo: fetch.ID,
			Payload: addrtransprotocol.Rsp{Page: vm.Page{PID: 1, VAddr: addr}, Fault: true},
		})
	})
	r.at(25, func() {
		_, page, found := setLookup(&r.comp.State.Sets[0], 1, addr)
		g.Expect(found).To(gomega.BeTrue())
		g.Expect(page.Valid).To(gomega.BeFalse())
		retry, ok := r.comp.Ports.Bottom.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		deliverBottomRsp(r.comp, retry.ID, addr)
	})
	g.Expect(r.engine.Run()).To(gomega.Succeed())
	g.Expect(r.sends).To(gomega.HaveLen(2))
	for _, fault := range []bool{true, false} {
		reply, ok := r.top.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
		g.Expect(reply.Payload.(addrtransprotocol.Rsp).Fault).To(gomega.Equal(fault))
	}
	_, page, found := setLookup(&r.comp.State.Sets[0], 1, addr)
	g.Expect(found && page.Valid).To(gomega.BeTrue())
}
