// Adapted from Akita mem/vm/tlb. Copyright (c) 2017 Yifan Sun. See LICENSE.

package vectortlb

import (
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	akitasim "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
)

type sleepEvent struct {
	timing.EventBase
	action func()
}

type sleepHandler struct{}

func (sleepHandler) Handle(e timing.Event) { e.(sleepEvent).action() }

// sleepRig runs the TLB on the serial engine and records the cycle of every tick
// and every Top response.
type sleepRig struct {
	sim    *akitasim.Simulation
	engine *timing.SerialEngine
	comp   *Comp
	top    messaging.Port
	ctrl   messaging.Port
	ticks  []uint64
	sends  []uint64
}

func (r *sleepRig) Func(ctx hooking.HookCtx) {
	cycle := r.comp.Spec.Freq.Cycle(r.engine.CurrentTime())
	switch ctx.Pos {
	case timing.HookPosBeforeEvent:
		if e, ok := ctx.Item.(ticking.Event); ok && e.HandlerID() == r.comp.Name() {
			r.ticks = append(r.ticks, cycle)
		}
	case messaging.HookPosPortMsgSend:
		r.sends = append(r.sends, cycle)
	}
}

func newSleepRig(t *testing.T, latency, topOutgoing int) *sleepRig {
	t.Helper()
	return configuredSleepRig(t, latency, topOutgoing, func(*Spec) {})
}

func configuredSleepRig(t *testing.T, latency, topOutgoing int, configure func(*Spec)) *sleepRig {
	t.Helper()
	g := gomega.NewWithT(t)

	sim := akitasim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() { _ = sim.Terminate() })
	spec := DefaultSpec()
	spec.Latency = latency
	spec.NumReqPerCycle = 2
	configure(&spec)
	spec.Bottom.Destinations = []messaging.RemotePort{"Walker"}
	comp := modeling.MakeBuilder[*Comp](spec).WithSimulation(sim).Build("TLB")
	port := func(in, out int) messaging.Port {
		return twowaybuffered.MakeBuilder().WithSimulation(sim).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: in, OutgoingCapacity: out}).Build()
	}
	comp.BindPort("Top", port(8, topOutgoing))
	comp.BindPort("Bottom", port(8, 8))
	comp.BindPort("Control", port(8, 8))
	plugNoopConn(comp)
	sim.Engine().RegisterHandler("Driver", sleepHandler{})
	g.Expect(sim.Initialize()).To(gomega.Succeed())

	for i, vAddr := range []uint64{0x1000, 0x2000} {
		setUpdate(&comp.State.Sets[0], i, vm.Page{PID: 1, VAddr: vAddr, PAddr: vAddr << 8, Valid: true})
		setVisit(&comp.State.Sets[0], i)
	}

	r := &sleepRig{
		sim: sim, engine: sim.Engine().(*timing.SerialEngine),
		comp: comp, top: comp.Ports.Top, ctrl: comp.Ports.Control,
	}
	r.engine.AcceptHook(r)
	r.top.AcceptHook(r)

	return r
}

// at runs action after the components of the given cycle, as a connection does.
func (r *sleepRig) at(cycle uint64, action func()) {
	base := timing.MakeEventBase(r.sim.NewID(),
		timing.VTimeInPicoSec(cycle)*r.comp.Spec.Freq.Period(), "Driver")
	base.Secondary = true
	r.engine.Schedule(sleepEvent{EventBase: base, action: action})
}

func (r *sleepRig) translate(cycle, vAddr uint64) {
	r.at(cycle, func() {
		r.top.Deliver(messaging.Msg{
			ID: r.sim.NewID(), Src: "Requester", Dst: r.top.AsRemote(),
			Payload: addrtransprotocol.Req{PID: 1, VAddr: vAddr, DeviceID: 1},
		})
	})
}

func (r *sleepRig) command(cycle uint64, cmd memcontrolprotocol.Command) {
	r.at(cycle, func() {
		r.ctrl.Deliver(messaging.Msg{
			ID: r.sim.NewID(), Src: "Ctrl", Dst: r.ctrl.AsRemote(),
			Payload: memcontrolprotocol.Req{Command: cmd},
		})
	})
}

func TestTLBResumesBlockedLookupOnce(t *testing.T) {
	g := gomega.NewWithT(t)
	r := newSleepRig(t, 10, 1)
	r.translate(5, 0x1000)
	r.translate(6, 0x2000)
	r.at(200, func() {
		g.Expect(r.sends).To(gomega.HaveLen(1), "the second response must wait for the full port")
		_, ok := r.top.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
	})
	r.at(220, func() {
		_, ok := r.top.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue())
	})

	g.Expect(r.engine.Run()).To(gomega.Succeed())

	g.Expect(r.sends).To(gomega.HaveLen(2), "each request responds exactly once")
	g.Expect(r.sends[1]).To(gomega.Equal(uint64(201)))
	g.Expect(r.comp.State.Pipeline.Size()).To(gomega.BeZero())
	g.Expect(r.comp.State.BufferItems.Size()).To(gomega.BeZero())
}

func TestPausedTLBStopsPipelineTime(t *testing.T) {
	g := gomega.NewWithT(t)
	baseline := newSleepRig(t, 100, 8)
	baseline.translate(5, 0x1000)
	g.Expect(baseline.engine.Run()).To(gomega.Succeed())
	g.Expect(baseline.sends).To(gomega.HaveLen(1))

	const pausedCycles = 300
	r := newSleepRig(t, 100, 8)
	r.translate(5, 0x1000)
	r.command(40, memcontrolprotocol.CmdPause)
	r.command(40+pausedCycles, memcontrolprotocol.CmdEnable)
	g.Expect(r.engine.Run()).To(gomega.Succeed())

	g.Expect(r.sends).To(gomega.Equal([]uint64{baseline.sends[0] + pausedCycles}))
}

func TestDrainWithTravelingRequestAcknowledgesAndResumes(t *testing.T) {
	g := gomega.NewWithT(t)
	r := newSleepRig(t, 100, 8)
	r.translate(5, 0x1000)
	r.command(30, memcontrolprotocol.CmdDrain)
	acked := false
	r.at(60, func() {
		msg, ok := r.ctrl.RetrieveOutgoing()
		g.Expect(ok).To(gomega.BeTrue(), "Drain must be acknowledged")
		g.Expect(msg.Payload.(memcontrolprotocol.Rsp).Command).To(gomega.Equal(memcontrolprotocol.CmdDrain))
		acked = true
	})
	r.command(70, memcontrolprotocol.CmdEnable)

	g.Expect(r.engine.Run()).To(gomega.Succeed())

	g.Expect(acked).To(gomega.BeTrue())
	g.Expect(r.sends).To(gomega.HaveLen(1), "the frozen request must finish after Enable")
}

func TestZeroLatencyLookupCompletes(t *testing.T) {
	g := gomega.NewWithT(t)
	r := newSleepRig(t, 0, 8)
	r.translate(5, 0x2000)
	g.Expect(r.engine.Run()).To(gomega.Succeed())

	g.Expect(r.sends).To(gomega.HaveLen(1))
	rsp, ok := r.top.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	g.Expect(rsp.Payload.(addrtransprotocol.Rsp).Page.PAddr).To(gomega.Equal(uint64(0x2000) << 8))
}

func TestCheckpointWhilePausedKeepsFrozenPipelineTime(t *testing.T) {
	g := gomega.NewWithT(t)
	path := filepath.Join(t.TempDir(), "ck.tar.gz")

	ref := newSleepRig(t, 100, 8)
	ref.translate(5, 0x1000)
	ref.command(40, memcontrolprotocol.CmdPause)
	stop := timing.VTimeInPicoSec(80) * ref.comp.Spec.Freq.Period()
	g.Expect(ref.engine.RunUntil(stop)).To(gomega.Succeed())
	g.Expect(ref.comp.State.Pipeline.Size()).To(gomega.Equal(1))
	g.Expect(ref.sim.SaveCheckpoint(path)).To(gomega.Succeed())

	resumed := newSleepRig(t, 100, 8)
	g.Expect(resumed.sim.LoadCheckpoint(path)).To(gomega.Succeed())
	g.Expect(resumed.comp.State.Pipeline.Stages()[0].Stage).To(gomega.Equal(ref.comp.State.Pipeline.Stages()[0].Stage))

	ref.ticks = nil
	for _, r := range []*sleepRig{ref, resumed} {
		r.command(340, memcontrolprotocol.CmdEnable)
		g.Expect(r.engine.Run()).To(gomega.Succeed())
	}

	g.Expect(ref.sends).To(gomega.HaveLen(1))
	g.Expect(resumed.sends).To(gomega.Equal(ref.sends))
	g.Expect(resumed.ticks).To(gomega.Equal(ref.ticks))
}

type noopConn struct {
	hooking.HookableBase
}

func (c *noopConn) Name() string                     { return "NoopConn" }
func (c *noopConn) BindPort(port messaging.Port)     { port.BindConnection(c) }
func (c *noopConn) Unplug(_ messaging.Port)          {}
func (c *noopConn) NotifyAvailable(_ messaging.Port) {}
func (c *noopConn) NotifySend(_ messaging.Port)      {}

// plugNoopConn plugs a fresh noopConn into every port of the component so the
// component's owned ports can be driven directly in tests.
func plugNoopConn(comp *Comp) {
	conn := &noopConn{}
	conn.BindPort(comp.Ports.Top)
	conn.BindPort(comp.Ports.Bottom)
	conn.BindPort(comp.Ports.Control)
}

func deliverBottomRsp(comp *Comp, rspTo, vAddr uint64) {
	comp.Ports.Bottom.Deliver(messaging.Msg{
		ID: comp.NewID(), Src: "Walker", Dst: comp.Ports.Bottom.AsRemote(), RspTo: rspTo,
		Payload: addrtransprotocol.Rsp{Page: vm.Page{PID: 1, VAddr: vAddr, Valid: true}},
	})
}
