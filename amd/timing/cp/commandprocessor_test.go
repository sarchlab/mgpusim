package cp

import (
	"fmt"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/datamoverprotocol"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/dispatching"
	"github.com/sarchlab/mgpusim/v5/amd/timing/rdma"
	"go.uber.org/mock/gomock"
)

// noopConn is a minimal messaging.Connection used to drive the Command
// Processor's real ports in isolation. Tests feed requests with Deliver and
// read responses with RetrieveOutgoing; the port still needs a connection so
// its send/retrieve notifications have somewhere to go.
type noopConn struct {
	hooking.HookableBase
}

func (c *noopConn) Name() string                     { return "NoopConn" }
func (c *noopConn) BindPort(port messaging.Port)     { port.BindConnection(c) }
func (c *noopConn) Unplug(_ messaging.Port)          {}
func (c *noopConn) NotifyAvailable(_ messaging.Port) {}
func (c *noopConn) NotifySend(messaging.Port)        {}

var _ = Describe("CommandProcessor", func() {
	var (
		spec       Spec
		mockCtrl   *gomock.Controller
		reg        *sim.Simulation
		cp         *Comp
		dispatcher *MockDispatcher

		toDriver    messaging.Port
		toHostMover messaging.Port
		toCaches    messaging.Port
		toRDMA      messaging.Port

		toTranslation messaging.Port
		toDataMover   messaging.Port
		pmPort        messaging.Port

		toKernelObjectTLB messaging.Port // only with Spec.KernelObjectTLB
	)

	const driverPort = messaging.RemotePort("Driver.ToGPU")
	const moverPort = messaging.RemotePort("HostMover.Top")
	const rdmaPort = messaging.RemotePort("RDMA.Ctrl")

	remoteList := func(prefix string, n int) []messaging.RemotePort {
		ports := make([]messaging.RemotePort, n)
		for i := range ports {
			ports[i] = messaging.RemotePort(fmt.Sprintf("%s%d", prefix, i))
		}
		return ports
	}

	tickUntilQuiet := func() {
		for tickCP(cp) {
		}
	}

	collectCtrlReqs := func(port messaging.Port) []messaging.Msg {
		var reqs []messaging.Msg
		for {
			msg, ok := port.RetrieveOutgoing()
			if !ok {
				break
			}
			reqs = append(reqs, msg)
		}
		return reqs
	}

	ackCtrlReqs := func(
		port messaging.Port,
		reqs []messaging.Msg,
	) {
		for _, req := range reqs {
			rsp := messaging.Msg{Payload: memcontrolprotocol.Rsp{Command: req.Payload.(memcontrolprotocol.Req).Command,
				Success: true}}

			rsp.ID = cp.NewID()
			rsp.Src = req.Dst
			rsp.Dst = req.Src
			rsp.RspTo = req.ID
			port.Deliver(rsp)
		}
		tickUntilQuiet()
	}

	// expectCtrlStep drains the port's outgoing buffer, asserts that it holds
	// one request per destination with the given command, and acknowledges
	// all of them.
	expectCtrlStep := func(
		port messaging.Port,
		cmd memcontrolprotocol.Command,
		dsts []messaging.RemotePort,
	) {
		reqs := collectCtrlReqs(port)

		Expect(reqs).To(HaveLen(len(dsts)))
		seen := map[messaging.RemotePort]memcontrolprotocol.Command{}
		for _, req := range reqs {
			seen[req.Dst] = req.Payload.(memcontrolprotocol.Req).Command
		}
		for _, dst := range dsts {
			Expect(seen).To(HaveKeyWithValue(dst, cmd))
		}

		ackCtrlReqs(port, reqs)
	}

	BeforeEach(func() {
		spec = DefaultSpec()
		spec.Driver = driverPort
		spec.HostMover = moverPort
		spec.RDMA = rdmaPort
		spec.L1ICaches = remoteList("L1I", 2)
		spec.L1SCaches = remoteList("L1S", 2)
		spec.L1VCaches = remoteList("L1V", 2)
		spec.L2Caches = remoteList("L2", 2)
		spec.AddressTranslators = remoteList("AT", 3)
		spec.TLBs = remoteList("TLB", 2)
		spec.DataMover = "DataMover.Top"
	})

	JustBeforeEach(func() {
		mockCtrl = gomock.NewController(GinkgoT())
		reg = sim.MakeBuilder().WithTaskTracking().Build()
		DeferCleanup(func() { Expect(reg.Terminate()).To(Succeed()) })

		cp = MakeBuilder().
			WithSimulation(reg).
			WithSpec(spec).
			Build("CP")

		assign := func(name string) messaging.Port {
			p := twowaybuffered.MakeBuilder().
				WithSimulation(reg).
				WithSpec(twowaybuffered.Spec{IncomingCapacity: 64, OutgoingCapacity: 64}).
				Build()
			cp.BindPort(name, p)
			(&noopConn{}).BindPort(p)
			return p
		}

		toDriver = assign("ToDriver")
		toHostMover = assign("ToHostMover")
		assign("ToCUs")
		toCaches = assign("ToCaches")
		toRDMA = assign("ToRDMA")
		toTranslation = assign("ToTranslation")
		toDataMover = assign("ToDataMover")
		pmPort = assign("PageMigration")
		if spec.KernelObjectTLB != "" {
			toKernelObjectTLB = assign("ToKernelObjectTLB[0]")
		}

		Expect(reg.Initialize()).To(Succeed())

		dispatcher = NewMockDispatcher(mockCtrl)
	})

	AfterEach(func() {
		mockCtrl.Finish()
	})

	useMockDispatcher := func() {
		cp.Middlewares.Data.dispatchers = []dispatching.Dispatcher{dispatcher}
		dispatcher.EXPECT().Tick().Return(false).AnyTimes()
	}

	l1Dsts := func() []messaging.RemotePort {
		var dsts []messaging.RemotePort
		dsts = append(dsts, cp.Spec.L1ICaches...)
		dsts = append(dsts, cp.Spec.L1SCaches...)
		dsts = append(dsts, cp.Spec.L1VCaches...)
		return dsts
	}

	allCacheDsts := func() []messaging.RemotePort {
		return append(l1Dsts(), cp.Spec.L2Caches...)
	}

	When("the instruction stream restarts across dispatches", func() {
		BeforeEach(func() { spec.RestartInstructionStream = true })
		DescribeTable("preserves resident instruction lines and restarts only after an idle boundary",
			func(done uint64, internal, overlap, restart bool) {
				useMockDispatcher()
				dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()
				if overlap {
					peer := NewMockDispatcher(mockCtrl)
					peer.EXPECT().Tick().Return(false).AnyTimes()
					peer.EXPECT().IsDispatching().Return(true).AnyTimes()
					cp.Middlewares.Data.dispatchers = append(cp.Middlewares.Data.dispatchers, peer)
				}
				cp.State.KernelsDone = done
				toDriver.Deliver(messaging.Msg{ID: cp.NewID(), Src: driverPort, Dst: toDriver.AsRemote(),
					Payload: protocol.LaunchKernelReq{InternalCopy: internal}})
				tickUntilQuiet()
				data := append(append([]messaging.RemotePort{}, cp.Spec.L1SCaches...), cp.Spec.L1VCaches...)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, data)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, data)
				dispatcher.EXPECT().StartDispatching(gomock.Any())
				if restart {
					data = l1Dsts()
				}
				expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, data)
				Expect(cp.State.RestartL1I).To(BeFalse())
			},
			Entry("first workload", uint64(0), false, false, false),
			Entry("another kernel after completion", uint64(1), false, false, true),
			Entry("driver copy", uint64(1), true, false, false),
			Entry("another dispatcher still active", uint64(1), false, true, false))
	})

	It("should forward kernel launching request to a Dispatcher", func() {
		useMockDispatcher()

		req := messaging.Msg{ID: cp.NewID(),
			Src: driverPort,
			Dst: toDriver.AsRemote(), Payload: protocol.LaunchKernelReq{}}

		toDriver.Deliver(req)

		dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()

		tickUntilQuiet()

		// The L1 data caches are invalidated before the kernel starts, and
		// the request waits in the buffer meanwhile.
		l1DataDsts := append(append([]messaging.RemotePort{},
			cp.Spec.L1SCaches...), cp.Spec.L1VCaches...)
		expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1DataDsts)
		expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1DataDsts)
		Expect(toDriver.IncomingBuf().Size()).To(BeNumerically(">", 0))

		dispatcher.EXPECT().StartDispatching(gomock.Any()).
			Do(func(launched messaging.Msg) {
				Expect(launched.ID).To(Equal(req.ID))
			})

		expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1DataDsts)

		Expect(toDriver.IncomingBuf().Size()).To(BeZero())
		Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
		Expect(cp.State.KernelStartReqID).To(BeZero())
	})

	When("the kernel-start acquire covers the instruction caches", func() {
		BeforeEach(func() {
			spec.InvalidateL1IOnKernelStart = true
		})

		It("should invalidate every L1 cache before the kernel starts", func() {
			useMockDispatcher()

			req := messaging.Msg{ID: cp.NewID(),
				Src: driverPort,
				Dst: toDriver.AsRemote(), Payload: protocol.LaunchKernelReq{}}

			toDriver.Deliver(req)

			dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()

			tickUntilQuiet()

			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1Dsts())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1Dsts())
			Expect(toDriver.IncomingBuf().Size()).To(BeNumerically(">", 0))

			dispatcher.EXPECT().StartDispatching(gomock.Any())

			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1Dsts())

			Expect(toDriver.IncomingBuf().Size()).To(BeZero())
			Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
		})
	})

	When("the kernel-start acquire drops the kernel's code from the L2 caches", func() {
		BeforeEach(func() {
			spec.InvalidateL1IOnKernelStart = true
			spec.InvalidateL2CodeOnKernelStart = true
		})

		launch := func(code []memcontrolprotocol.AddressRange) {
			useMockDispatcher()
			toDriver.Deliver(messaging.Msg{ID: cp.NewID(), Src: driverPort, Dst: toDriver.AsRemote(),
				Payload: protocol.LaunchKernelReq{CodeRanges: code}})
			dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()
			tickUntilQuiet()

			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1Dsts())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1Dsts())
		}

		It("should invalidate each code range in every L2 cache, and nothing else, before the kernel starts",
			func() {
				code := []memcontrolprotocol.AddressRange{{Start: 0x1000, End: 0x3000}, {Start: 0x8000, End: 0x9000}}
				launch(code)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1Dsts())

				reqs := collectCtrlReqs(toCaches)
				Expect(reqs).To(HaveLen(len(code) * len(cp.Spec.L2Caches)))
				type sent struct {
					dst messaging.RemotePort
					rng memcontrolprotocol.AddressRange
				}
				var got []sent
				for _, req := range reqs {
					cmd := req.Payload.(memcontrolprotocol.Req)
					Expect(cmd.Command).To(Equal(memcontrolprotocol.CmdInvalidate))
					Expect(cmd.HasRange).To(BeTrue())
					Expect(cmd.Addresses).To(BeEmpty())
					got = append(got, sent{req.Dst, cmd.Range})
				}
				for _, r := range code {
					for _, l2 := range cp.Spec.L2Caches {
						Expect(got).To(ContainElement(sent{l2, r}))
					}
				}
				Expect(toDriver.IncomingBuf().Size()).To(BeNumerically(">", 0))

				dispatcher.EXPECT().StartDispatching(gomock.Any())
				ackCtrlReqs(toCaches, reqs)

				Expect(toDriver.IncomingBuf().Size()).To(BeZero())
				Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
				Expect(cp.State.KernelStartCode).To(BeNil())
			})

		It("should start a kernel without code ranges after the L1 caches", func() {
			launch(nil)
			dispatcher.EXPECT().StartDispatching(gomock.Any())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1Dsts())

			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())
			Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
		})
	})

	When("the kernel's code object is translated before the kernel is admitted", func() {
		BeforeEach(func() {
			spec.KernelObjectTLB = "L2TLB.Top"
			spec.DeviceID = 3
		})

		launch := func(payload protocol.LaunchKernelReq) {
			useMockDispatcher()
			dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()
			toDriver.Deliver(messaging.Msg{ID: cp.NewID(), Src: driverPort, Dst: toDriver.AsRemote(), Payload: payload})
			tickUntilQuiet()
		}

		It("should start the kernel-start sequence only after the translation returns", func() {
			launch(protocol.LaunchKernelReq{PID: 7,
				Packet: kernels.HsaKernelDispatchPacket{KernelObject: 0x4020_0040}})

			req, ok := toKernelObjectTLB.RetrieveOutgoing()
			Expect(ok).To(BeTrue())
			Expect(req.Dst).To(Equal(messaging.RemotePort("L2TLB.Top")))
			Expect(req.Payload).To(Equal(addrtransprotocol.Req{VAddr: 0x4020_0040, PID: 7, DeviceID: 3}))
			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())
			Expect(toDriver.IncomingBuf().Size()).To(BeNumerically(">", 0))

			toKernelObjectTLB.Deliver(messaging.Msg{ID: cp.NewID(), Src: req.Dst, Dst: req.Src, RspTo: req.ID,
				Payload: addrtransprotocol.Rsp{}})
			tickUntilQuiet()

			l1DataDsts := append(append([]messaging.RemotePort{}, cp.Spec.L1SCaches...), cp.Spec.L1VCaches...)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1DataDsts)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1DataDsts)
			dispatcher.EXPECT().StartDispatching(gomock.Any())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1DataDsts)
			Expect(toDriver.IncomingBuf().Size()).To(BeZero())
		})

		It("should ask for the page of a code object that does not start its page", func() {
			cp.Spec.KernelObjectLog2PageSize = 21
			launch(protocol.LaunchKernelReq{PID: 7,
				Packet: kernels.HsaKernelDispatchPacket{KernelObject: 0x4020_0040}})

			req, ok := toKernelObjectTLB.RetrieveOutgoing()
			Expect(ok).To(BeTrue())
			Expect(req.Payload).To(Equal(addrtransprotocol.Req{VAddr: 0x4020_0000, PID: 7, DeviceID: 3}))
		})

		It("should not translate for a copy kernel of the driver or a kernel without a code object", func() {
			launch(protocol.LaunchKernelReq{InternalCopy: true,
				Packet: kernels.HsaKernelDispatchPacket{KernelObject: 0x4020_0040}})

			_, sent := toKernelObjectTLB.RetrieveOutgoing()
			Expect(sent).To(BeFalse())
			Expect(collectCtrlReqs(toCaches)).NotTo(BeEmpty())
		})
	})

	When("a kernel pays for arriving at an idle Command Processor", func() {
		BeforeEach(func() {
			spec.IdleExitCycles = 7
			spec.IdleHoldRatio = 2
		})

		start := func() {
			useMockDispatcher()
			dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()
			toDriver.Deliver(messaging.Msg{ID: cp.NewID(), Src: driverPort, Dst: toDriver.AsRemote(),
				Payload: protocol.LaunchKernelReq{}})
			tickUntilQuiet()

			l1DataDsts := append(append([]messaging.RemotePort{}, cp.Spec.L1SCaches...), cp.Spec.L1VCaches...)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1DataDsts)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1DataDsts)
			dispatcher.EXPECT().StartDispatching(gomock.Any())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1DataDsts)
		}

		It("should not delay the first kernel of a run", func() {
			start()

			Expect(cp.State.Dispatchers[0].LaunchDelay).To(BeZero())
		})

		It("should add the idle exit to the launch of a kernel that follows a completed one", func() {
			cp.State.KernelsDone = 1
			start()

			Expect(cp.State.Dispatchers[0].LaunchDelay).To(Equal(7))
		})

		It("should not delay a kernel that arrives soon after one whose work-groups ran long", func() {
			cp.State.KernelsDone = 1
			cp.State.LastKernelWaves = 1000
			start()

			Expect(cp.State.Dispatchers[0].LaunchDelay).To(BeZero())
		})

		It("should note when the work-groups of a completed kernel ended and how long they ran", func() {
			busy := true
			cp.State.Dispatchers[0].WavesFrom = 40
			cp.State.Dispatchers[0].WavesDone = 100
			cp.Middlewares.Data.dispatchers = []dispatching.Dispatcher{dispatcher}
			dispatcher.EXPECT().IsDispatching().DoAndReturn(func() bool { return busy }).AnyTimes()
			dispatcher.EXPECT().Tick().DoAndReturn(func() bool { busy = false; return true })
			dispatcher.EXPECT().Tick().Return(false).AnyTimes()

			tickUntilQuiet()

			Expect(cp.State.LastWavesDone).To(Equal(timing.VTimeInPicoSec(100)))
			Expect(cp.State.LastKernelWaves).To(Equal(timing.VTimeInPicoSec(60)))
		})

		It("should count a kernel as completed when its dispatcher stops dispatching", func() {
			busy := true
			cp.Middlewares.Data.dispatchers = []dispatching.Dispatcher{dispatcher}
			dispatcher.EXPECT().IsDispatching().DoAndReturn(func() bool { return busy }).AnyTimes()
			dispatcher.EXPECT().Tick().DoAndReturn(func() bool { busy = false; return true })
			dispatcher.EXPECT().Tick().Return(false).AnyTimes()

			tickUntilQuiet()

			Expect(cp.State.KernelsDone).To(Equal(uint64(1)))
		})
	})

	When("translation state is cold across the driver-copy boundary", func() {
		BeforeEach(func() { spec.FlushTLBsAfterCopy = true })
		It("flushes once on the transition into application kernels", func() {
			useMockDispatcher()
			dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()
			for i, copyKernel := range []bool{false, true, true, false, false} {
				toDriver.Deliver(messaging.Msg{ID: cp.NewID(), Src: driverPort, Dst: toDriver.AsRemote(),
					Payload: protocol.LaunchKernelReq{InternalCopy: copyKernel}})
				tickUntilQuiet()
				if i == 3 {
					for _, cmd := range []memcontrolprotocol.Command{
						memcontrolprotocol.CmdPause, memcontrolprotocol.CmdInvalidate, memcontrolprotocol.CmdEnable} {
						expectCtrlStep(toTranslation, cmd, cp.Spec.TLBs)
					}
				}
				Expect(collectCtrlReqs(toTranslation)).To(BeEmpty())
				data := append(append([]messaging.RemotePort{}, cp.Spec.L1SCaches...), cp.Spec.L1VCaches...)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, data)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, data)
				dispatcher.EXPECT().StartDispatching(gomock.Any())
				expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, data)
				Expect(cp.State.LastDispatchWasCopy).To(Equal(copyKernel))
			}
		})
	})

	When("every kernel starts as between two dispatches of a profiler pass", func() {
		BeforeEach(func() {
			spec.InvalidateL1IOnKernelStart = true
			spec.FlushTLBsOnKernelStart = true
			spec.InstructionResumeCycles = 5
			spec.SubsequentKernelLaunchOverhead = 2
		})

		deliver := func() {
			useMockDispatcher()
			dispatcher.EXPECT().IsDispatching().Return(false).AnyTimes()
			toDriver.Deliver(messaging.Msg{ID: cp.NewID(), Src: driverPort, Dst: toDriver.AsRemote(),
				Payload: protocol.LaunchKernelReq{}})
			tickUntilQuiet()
		}

		It("should leave the TLBs and the instruction caches of the first kernel alone", func() {
			deliver()

			Expect(collectCtrlReqs(toTranslation)).To(BeEmpty())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1Dsts())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1Dsts())
			dispatcher.EXPECT().StartDispatching(gomock.Any())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1Dsts())
			Expect(cp.State.L1IResume.Pending).To(BeFalse())
		})

		It("should empty the TLBs first and restart the instruction caches after the first work-group", func() {
			cp.State.KernelsDone = 1
			deliver()

			// The TLBs are paused, emptied and enabled before any cache hears of the kernel.
			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())
			for _, cmd := range []memcontrolprotocol.Command{
				memcontrolprotocol.CmdPause, memcontrolprotocol.CmdInvalidate, memcontrolprotocol.CmdEnable} {
				reqs := collectCtrlReqs(toTranslation)
				Expect(reqs).To(HaveLen(len(cp.Spec.TLBs)))
				for _, req := range reqs {
					Expect(req.Payload.(memcontrolprotocol.Req)).To(Equal(memcontrolprotocol.Req{Command: cmd}))
				}
				ackCtrlReqs(toTranslation, reqs)
			}

			l1DataDsts := append(append([]messaging.RemotePort{}, cp.Spec.L1SCaches...), cp.Spec.L1VCaches...)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1Dsts())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1Dsts())
			dispatcher.EXPECT().StartDispatching(gomock.Any())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, l1DataDsts)

			// 2 cycles of launch overhead and 5 more, at 1 GHz.
			Expect(cp.State.L1IResume).To(Equal(l1iResumeState{Pending: true, At: 7000}))
			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())

			cp.State.L1IResume.At = 0 // the time has come
			tickUntilQuiet()
			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, cp.Spec.L1ICaches)
			Expect(cp.State.L1IResume.Pending).To(BeFalse())
			Expect(cp.State.CtrlWaits).To(BeEmpty())
		})
	})

	It("should wait if there is no dispatcher available", func() {
		useMockDispatcher()

		req := messaging.Msg{ID: cp.NewID(),
			Src: driverPort,
			Dst: toDriver.AsRemote(), Payload: protocol.LaunchKernelReq{}}

		toDriver.Deliver(req)

		dispatcher.EXPECT().IsDispatching().Return(true).AnyTimes()

		madeProgress := tickCP(cp)

		Expect(madeProgress).To(BeFalse())
		Expect(toDriver.IncomingBuf().Size()).To(BeNumerically(">", 0))
	})

	It("should forward memory copies to the host copy mover and respond "+
		"to the driver", func() {
		req := messaging.Msg{ID: cp.NewID(),
			Src: driverPort,
			Dst: toDriver.AsRemote(), Payload: protocol.HostCopyReq{Direction: protocol.HostToDevice, ByteSize: 128,
				DeviceAddress: 0x1000}}

		toDriver.Deliver(req)

		tickUntilQuiet()

		cloned, ok := toHostMover.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(cloned.Dst).To(Equal(moverPort))
		Expect(
			cloned.Payload.(datamoverprotocol.Req).DstAddress,
		).To(Equal(req.Payload.(protocol.HostCopyReq).DeviceAddress))
		Expect(cloned.ID).NotTo(Equal(req.ID))
		Expect(cp.State.HostCopies).To(HaveKey(cloned.ID))

		dmaRsp := messaging.Msg{ID: cp.NewID(),
			Src:   moverPort,
			Dst:   toHostMover.AsRemote(),
			RspTo: cloned.ID, Payload: datamoverprotocol.Rsp{}}

		toHostMover.Deliver(dmaRsp)

		tickUntilQuiet()

		rsp, ok := toDriver.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(rsp.RspTo).To(Equal(req.ID))
		Expect(rsp.Dst).To(Equal(driverPort))
		Expect(rsp.TrafficBytes).To(Equal(4))
		Expect(cp.State.HostCopies).To(BeEmpty())
	})

	It("should return a fixed size acknowledgement for device-to-host copies", func() {
		req := messaging.Msg{ID: cp.NewID(),
			Src: driverPort,
			Dst: toDriver.AsRemote(), Payload: protocol.HostCopyReq{
				Direction: protocol.DeviceToHost, DeviceAddress: 0x1000, ByteSize: 128}}

		toDriver.Deliver(req)

		tickUntilQuiet()

		cloned, ok := toHostMover.RetrieveOutgoing()
		Expect(ok).To(BeTrue())

		toHostMover.Deliver(messaging.Msg{ID: cp.NewID(),
			Src:   moverPort,
			Dst:   toHostMover.AsRemote(),
			RspTo: cloned.ID, Payload: datamoverprotocol.Rsp{}})

		tickUntilQuiet()

		rsp, ok := toDriver.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(rsp.RspTo).To(Equal(req.ID))
		Expect(rsp.TrafficBytes).To(Equal(4))
	})

	It("should handle a driver flush request", func() {
		req := messaging.Msg{ID: cp.NewID(),
			Src: driverPort,
			Dst: toDriver.AsRemote(), Payload: protocol.FlushReq{}}

		toDriver.Deliver(req)

		tickUntilQuiet()

		// Drain -> Flush -> Invalidate the L1 caches, then the L2 caches, then
		// re-enable. The Invalidate matches v4's flush, which unconditionally
		// reset the cache directory (dropping all lines) on every flush.
		expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1Dsts())
		expectCtrlStep(toCaches, memcontrolprotocol.CmdFlush, l1Dsts())
		expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1Dsts())
		expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain,
			cp.Spec.L2Caches)
		expectCtrlStep(toCaches, memcontrolprotocol.CmdFlush,
			cp.Spec.L2Caches)
		expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate,
			cp.Spec.L2Caches)
		expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, allCacheDsts())

		rsp, ok := toDriver.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(rsp.RspTo).To(Equal(req.ID))
		Expect(rsp.Dst).To(Equal(driverPort))
		Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
	})

	It("should answer back-to-back flush requests in order", func() {
		var reqs []messaging.Msg
		for i := 0; i < 2; i++ {
			req := messaging.Msg{ID: cp.NewID(),
				Src: driverPort,
				Dst: toDriver.AsRemote(), Payload: protocol.FlushReq{}}

			toDriver.Deliver(req)
			reqs = append(reqs, req)
		}

		tickUntilQuiet()

		// The first flush finishes when the last Enable ack arrives, which
		// queues its response. The second flush is taken from the buffer on
		// a later tick and must not overwrite the first request before that
		// response has been sent.
		for _, req := range reqs {
			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1Dsts())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdFlush, l1Dsts())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate,
				l1Dsts())
			expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain,
				cp.Spec.L2Caches)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdFlush,
				cp.Spec.L2Caches)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches)
			expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable,
				allCacheDsts())

			rsp, ok := toDriver.RetrieveOutgoing()
			Expect(ok).To(BeTrue())
			Expect(rsp.RspTo).To(Equal(req.ID))
			Expect(rsp.Dst).To(Equal(driverPort))
		}
		Expect(toDriver.OutgoingBuf().Size()).To(BeZero())
	})

	It("should handle a RDMA drain command from the driver", func() {
		cmd := messaging.Msg{ID: cp.NewID(),
			Src: driverPort,
			Dst: toDriver.AsRemote(), Payload: protocol.RDMADrainCmdFromDriver{}}

		toDriver.Deliver(cmd)

		tickUntilQuiet()

		drainReq, ok := toRDMA.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(drainReq.Payload).To(BeAssignableToTypeOf(rdma.DrainReq{}))
		Expect(drainReq.Dst).To(Equal(rdmaPort))
	})

	It("should handle a RDMA drain response", func() {
		rsp := messaging.Msg{ID: cp.NewID(),
			Src: rdmaPort,
			Dst: toRDMA.AsRemote(), Payload: rdma.DrainRsp{}}

		toRDMA.Deliver(rsp)

		tickUntilQuiet()

		driverRsp, ok := toDriver.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(driverRsp.Payload).To(BeAssignableToTypeOf(protocol.RDMADrainRspToDriver{}))
		Expect(driverRsp.Dst).To(Equal(driverPort))
	})

	It("should handle a RDMA restart command and response", func() {
		cmd := messaging.Msg{ID: cp.NewID(),
			Src: driverPort,
			Dst: toDriver.AsRemote(), Payload: protocol.RDMARestartCmdFromDriver{}}

		toDriver.Deliver(cmd)

		tickUntilQuiet()

		restartReq, ok := toRDMA.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(restartReq.Payload).To(BeAssignableToTypeOf(rdma.RestartReq{}))
		Expect(restartReq.Dst).To(Equal(rdmaPort))

		rsp := messaging.Msg{ID: cp.NewID(),
			Src: rdmaPort,
			Dst: toRDMA.AsRemote(), Payload: rdma.RestartRsp{}}

		toRDMA.Deliver(rsp)

		tickUntilQuiet()

		driverRsp, ok := toDriver.RetrieveOutgoing()
		Expect(ok).To(BeTrue())
		Expect(driverRsp.Payload).To(BeAssignableToTypeOf(protocol.RDMARestartRspToDriver{}))
		Expect(driverRsp.Dst).To(Equal(driverPort))
	})
	Context("without caches", func() {
		BeforeEach(func() {
			spec.L1ICaches = nil
			spec.L1SCaches = nil
			spec.L1VCaches = nil
			spec.L2Caches = nil
		})
		It("should dispatch a kernel immediately when there is no cache", func() {
			useMockDispatcher()

			req := messaging.Msg{ID: cp.NewID(),
				Src: driverPort,
				Dst: toDriver.AsRemote(), Payload: protocol.LaunchKernelReq{}}

			toDriver.Deliver(req)

			dispatcher.EXPECT().IsDispatching().Return(false)
			dispatcher.EXPECT().StartDispatching(gomock.Any())

			madeProgress := tickCP(cp)

			Expect(madeProgress).To(BeTrue())
			Expect(toDriver.IncomingBuf().Size()).To(BeZero())
		})

		It("should respond to a flush request immediately when there is no "+
			"cache", func() {

			req := messaging.Msg{ID: cp.NewID(),
				Src: driverPort,
				Dst: toDriver.AsRemote(), Payload: protocol.FlushReq{}}

			toDriver.Deliver(req)

			tickUntilQuiet()

			rsp, ok := toDriver.RetrieveOutgoing()
			Expect(ok).To(BeTrue())
			Expect(rsp.RspTo).To(Equal(req.ID))
		})
	})

	Context("page migration", func() {
		migrationReq := func(payload any) messaging.Msg {
			req := messaging.Msg{
				ID:      cp.NewID(),
				Src:     "Driver.PageMigration",
				Dst:     pmPort.AsRemote(),
				Payload: payload,
			}
			pmPort.Deliver(req)
			tickUntilQuiet()

			return req
		}

		expectDone := func(req messaging.Msg) {
			rsp, ok := pmPort.RetrieveOutgoing()
			Expect(ok).To(BeTrue())
			Expect(rsp.Payload).To(BeAssignableToTypeOf(protocol.GeneralRsp{}))
			Expect(rsp.RspTo).To(Equal(req.ID))
			Expect(rsp.Dst).To(Equal(messaging.RemotePort("Driver.PageMigration")))
		}

		expectNotDone := func() {
			_, ok := pmPort.PeekOutgoing()
			Expect(ok).To(BeFalse())
		}

		pageOf := func(addr uint64) memcontrolprotocol.AddressRange {
			return memcontrolprotocol.AddressRange{Start: addr, End: addr + 4096}
		}

		// expectPageCtrl asserts that reqs are one request per destination for
		// the page at addr of process pid, addressed by range only.
		expectPageCtrl := func(
			reqs []messaging.Msg,
			cmd memcontrolprotocol.Command,
			dsts []messaging.RemotePort,
			pid int,
			addr uint64,
		) {
			Expect(reqs).To(HaveLen(len(dsts)))
			for i, r := range reqs {
				Expect(r.Dst).To(Equal(dsts[i]))
				Expect(r.Payload).To(Equal(memcontrolprotocol.Req{
					Command:  cmd,
					PID:      vm.PID(pid),
					HasRange: true,
					Range:    pageOf(addr),
				}))
			}
		}

		It("holds the page in every address translator", func() {
			useMockDispatcher()
			req := migrationReq(protocol.PageHoldReq{PID: 1, VAddr: 0x1000, PageSize: 4096})

			reqs := collectCtrlReqs(toTranslation)
			expectPageCtrl(reqs, memcontrolprotocol.CmdHold,
				cp.Spec.AddressTranslators, 1, 0x1000)

			// The answer waits for the last translator.
			ackCtrlReqs(toTranslation, reqs[:2])
			expectNotDone()

			ackCtrlReqs(toTranslation, reqs[2:])
			expectDone(req)
			Expect(cp.State.PageJobs).To(BeEmpty())
			Expect(cp.State.CtrlWaits).To(BeEmpty())
		})

		It("releases the page in every address translator", func() {
			useMockDispatcher()
			req := migrationReq(protocol.PageReleaseReq{PID: 1, VAddr: 0x1000, PageSize: 4096})

			reqs := collectCtrlReqs(toTranslation)
			expectPageCtrl(reqs, memcontrolprotocol.CmdRelease,
				cp.Spec.AddressTranslators, 1, 0x1000)

			ackCtrlReqs(toTranslation, reqs)
			expectDone(req)
		})

		It("works on the pages of several commands at the same time", func() {
			useMockDispatcher()
			first := migrationReq(protocol.PageHoldReq{PID: 1, VAddr: 0x1000, PageSize: 4096})
			second := migrationReq(protocol.PageHoldReq{PID: 1, VAddr: 0x2000, PageSize: 4096})

			// Both holds are out before either is acknowledged.
			reqs := collectCtrlReqs(toTranslation)
			expectPageCtrl(reqs[:3], memcontrolprotocol.CmdHold,
				cp.Spec.AddressTranslators, 1, 0x1000)
			expectPageCtrl(reqs[3:], memcontrolprotocol.CmdHold,
				cp.Spec.AddressTranslators, 1, 0x2000)

			// Each page is answered with its own last acknowledgement: the
			// second page does not wait for the first.
			ackCtrlReqs(toTranslation, reqs[3:])
			expectDone(second)

			ackCtrlReqs(toTranslation, reqs[:3])
			expectDone(first)
		})

		It("does not wait for a control sequence", func() {
			useMockDispatcher()
			cp.State.CtrlSeq = ctrlSeqKernelStart
			cp.State.PendingAcks = 1

			migrationReq(protocol.PageHoldReq{PID: 1, VAddr: 0x1000, PageSize: 4096})

			Expect(collectCtrlReqs(toTranslation)).To(HaveLen(3))
		})

		It("flushes and then invalidates the frame on every L2 bank", func() {
			useMockDispatcher()
			req := migrationReq(protocol.PageFlushReq{PAddr: 0x8000, PageSize: 4096})

			flushes := collectCtrlReqs(toCaches)
			expectPageCtrl(flushes, memcontrolprotocol.CmdFlush, cp.Spec.L2Caches, 0, 0x8000)

			// A bank invalidates only after its own Flush is acknowledged.
			ackCtrlReqs(toCaches, flushes[:1])
			invalidates := collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[:1], 0, 0x8000)

			ackCtrlReqs(toCaches, invalidates)
			expectNotDone()

			ackCtrlReqs(toCaches, flushes[1:])
			invalidates = collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[1:], 0, 0x8000)

			ackCtrlReqs(toCaches, invalidates)
			expectDone(req)
		})

		It("invalidates the frame on every L2 bank without a flush", func() {
			useMockDispatcher()
			req := migrationReq(protocol.PageInvalidateReq{PAddr: 0x8000, PageSize: 4096})

			reqs := collectCtrlReqs(toCaches)
			expectPageCtrl(reqs, memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0x8000)

			ackCtrlReqs(toCaches, reqs)
			expectDone(req)
		})

		It("maintains frames that have no byte in common at the same time", func() {
			useMockDispatcher()
			first := migrationReq(protocol.PageFlushReq{PAddr: 0x8000, PageSize: 4096})
			second := migrationReq(protocol.PageFlushReq{PAddr: 0x9000, PageSize: 4096})
			third := migrationReq(protocol.PageInvalidateReq{PAddr: 0xa000, PageSize: 4096})

			// The requests of all three frames are with both banks before any
			// is acknowledged.
			reqs := collectCtrlReqs(toCaches)
			expectPageCtrl(reqs[:2], memcontrolprotocol.CmdFlush, cp.Spec.L2Caches, 0, 0x8000)
			expectPageCtrl(reqs[2:4], memcontrolprotocol.CmdFlush, cp.Spec.L2Caches, 0, 0x9000)
			expectPageCtrl(reqs[4:], memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0xa000)

			// The acknowledgements arrive staggered. Bank 1 acknowledges the
			// Flush of the second frame: it alone gets the Invalidate of that
			// frame, while no bank has acknowledged the Flush of the first.
			ackCtrlReqs(toCaches, reqs[3:4])
			invalidates := collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[1:], 0, 0x9000)

			// A job is answered with its own last acknowledgement.
			ackCtrlReqs(toCaches, reqs[4:])
			expectDone(third)

			ackCtrlReqs(toCaches, invalidates)
			expectNotDone()

			ackCtrlReqs(toCaches, reqs[2:3])
			invalidates = collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[:1], 0, 0x9000)
			ackCtrlReqs(toCaches, invalidates)
			expectDone(second)

			// The first frame, whose Flush took the longest, ends last.
			ackCtrlReqs(toCaches, reqs[1:2])
			ackCtrlReqs(toCaches, reqs[:1])
			invalidates = collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates[:1], memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[1:], 0, 0x8000)
			expectPageCtrl(invalidates[1:], memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[:1], 0, 0x8000)
			ackCtrlReqs(toCaches, invalidates)
			expectDone(first)

			expectNotDone()
			Expect(cp.State.L2Ops).To(BeEmpty())
			Expect(cp.State.CtrlWaits).To(BeEmpty())
			Expect(cp.State.PageJobs).To(BeEmpty())
		})

		It("maintains frames that have a byte in common in the order they arrived", func() {
			useMockDispatcher()
			first := migrationReq(protocol.PageFlushReq{PAddr: 0x8000, PageSize: 4096})

			// The second frame has bytes of the first. The third has bytes of
			// the second only, and the fourth has none of any of them.
			second := migrationReq(protocol.PageInvalidateReq{PAddr: 0x8800, PageSize: 4096})
			third := migrationReq(protocol.PageFlushReq{PAddr: 0x9000, PageSize: 4096})
			apart := migrationReq(protocol.PageInvalidateReq{PAddr: 0x20000, PageSize: 4096})

			// The first and the fourth start. The third waits for the second,
			// although the second has not started itself.
			reqs := collectCtrlReqs(toCaches)
			expectPageCtrl(reqs[:2], memcontrolprotocol.CmdFlush, cp.Spec.L2Caches, 0, 0x8000)
			expectPageCtrl(reqs[2:], memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0x20000)

			ackCtrlReqs(toCaches, reqs[2:])
			expectDone(apart)
			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())

			// The second starts when the last bank has invalidated the first.
			ackCtrlReqs(toCaches, reqs[:2])
			invalidates := collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches, 0, 0x8000)
			ackCtrlReqs(toCaches, invalidates[:1])
			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())
			ackCtrlReqs(toCaches, invalidates[1:])
			expectDone(first)

			reqs = collectCtrlReqs(toCaches)
			expectPageCtrl(reqs, memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0x8800)
			ackCtrlReqs(toCaches, reqs)
			expectDone(second)

			// Then the third.
			reqs = collectCtrlReqs(toCaches)
			expectPageCtrl(reqs, memcontrolprotocol.CmdFlush, cp.Spec.L2Caches, 0, 0x9000)
			ackCtrlReqs(toCaches, reqs)
			reqs = collectCtrlReqs(toCaches)
			expectPageCtrl(reqs, memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0x9000)
			ackCtrlReqs(toCaches, reqs)
			expectDone(third)

			expectNotDone()
			Expect(cp.State.L2Ops).To(BeEmpty())
		})

		// flushScenario is a flush of the driver that arrives while the L2
		// maintenance of one frame is in progress, that of a second frame
		// waits for the first, and that of a third arrives after the flush.
		type flushScenario struct {
			active, blocked, later, flush messaging.Msg
			flushes                       []messaging.Msg
		}

		startFlushScenario := func() flushScenario {
			var s flushScenario

			s.active = migrationReq(protocol.PageFlushReq{PAddr: 0x8000, PageSize: 4096})
			s.blocked = migrationReq(protocol.PageInvalidateReq{PAddr: 0x8000, PageSize: 4096})
			s.flushes = collectCtrlReqs(toCaches)
			expectPageCtrl(s.flushes, memcontrolprotocol.CmdFlush, cp.Spec.L2Caches, 0, 0x8000)

			s.flush = messaging.Msg{ID: cp.NewID(), Src: driverPort,
				Dst: toDriver.AsRemote(), Payload: protocol.FlushReq{}}
			toDriver.Deliver(s.flush)
			s.later = migrationReq(protocol.PageInvalidateReq{PAddr: 0x9000, PageSize: 4096})

			// The flush waits for the frame in progress. The frame that
			// arrived after the flush does not start, although it has no
			// byte in common with any other.
			Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
			Expect(toDriver.IncomingBuf().Size()).To(Equal(1))
			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())

			return s
		}

		// finishFlushScenario runs the scenario to its end and returns what
		// the Command Processor sent, in order.
		finishFlushScenario := func(s flushScenario) []string {
			var sent []string

			step := func(reqs []messaging.Msg) {
				for _, req := range reqs {
					payload := req.Payload.(memcontrolprotocol.Req)
					sent = append(sent, fmt.Sprintf("%v>%s[%#x,%#x)",
						payload.Command, req.Dst, payload.Range.Start, payload.Range.End))
				}

				ackCtrlReqs(toCaches, reqs)
			}

			answers := func() {
				for {
					rsp, ok := pmPort.RetrieveOutgoing()
					if !ok {
						return
					}

					sent = append(sent, fmt.Sprintf("answer to %d", rsp.RspTo))
				}
			}

			// The frame in progress runs to its end: each bank still gets
			// the Invalidate that follows its Flush, and the flush of the
			// driver waits for the last of them.
			ackCtrlReqs(toCaches, s.flushes[1:])
			invalidates := collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[1:], 0, 0x8000)
			step(invalidates)

			ackCtrlReqs(toCaches, s.flushes[:1])
			invalidates = collectCtrlReqs(toCaches)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate,
				cp.Spec.L2Caches[:1], 0, 0x8000)
			Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
			step(invalidates)
			answers()

			// The flush runs before the frames that wait.
			Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqFlush))
			Expect(toDriver.IncomingBuf().Size()).To(BeZero())

			for _, dsts := range [][]messaging.RemotePort{
				l1Dsts(), l1Dsts(), l1Dsts(),
				cp.Spec.L2Caches, cp.Spec.L2Caches, cp.Spec.L2Caches, allCacheDsts(),
			} {
				reqs := collectCtrlReqs(toCaches)
				Expect(reqs).To(HaveLen(len(dsts)))
				step(reqs)
			}

			rsp, ok := toDriver.RetrieveOutgoing()
			Expect(ok).To(BeTrue())
			Expect(rsp.RspTo).To(Equal(s.flush.ID))
			answers()

			// The flush is over: the frames that waited are maintained.
			reqs := collectCtrlReqs(toCaches)
			expectPageCtrl(reqs[:2], memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0x8000)
			expectPageCtrl(reqs[2:], memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0x9000)
			step(reqs)
			answers()

			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())
			Expect(cp.State.L2Ops).To(BeEmpty())
			Expect(cp.State.CtrlWaits).To(BeEmpty())
			Expect(cp.State.PageJobs).To(BeEmpty())

			return sent
		}

		It("lets the flush of the driver go before the L2 maintenance that has not started", func() {
			useMockDispatcher()
			s := startFlushScenario()
			sent := finishFlushScenario(s)

			// Every command is answered once: the frame that was in progress
			// before the flush, the other two after it.
			var answers []string
			for _, what := range sent {
				if strings.HasPrefix(what, "answer") {
					answers = append(answers, what)
				}
			}

			Expect(answers).To(Equal([]string{
				fmt.Sprintf("answer to %d", s.active.ID),
				fmt.Sprintf("answer to %d", s.blocked.ID),
				fmt.Sprintf("answer to %d", s.later.ID),
			}))
			Expect(sent[2]).To(Equal(answers[0]))
		})

		It("lets flushes of the driver that follow each other all go before the frames that wait", func() {
			useMockDispatcher()

			var flushes []messaging.Msg
			for range 2 {
				flush := messaging.Msg{ID: cp.NewID(), Src: driverPort,
					Dst: toDriver.AsRemote(), Payload: protocol.FlushReq{}}
				toDriver.Deliver(flush)
				flushes = append(flushes, flush)
			}

			// runFlush acknowledges the steps of the flush that runs. Each
			// step has the requests of the flush only: no frame is
			// maintained between them.
			runFlush := func() {
				Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqFlush))
				expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, l1Dsts())
				expectCtrlStep(toCaches, memcontrolprotocol.CmdFlush, l1Dsts())
				expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, l1Dsts())
				expectCtrlStep(toCaches, memcontrolprotocol.CmdDrain, cp.Spec.L2Caches)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdFlush, cp.Spec.L2Caches)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches)
				expectCtrlStep(toCaches, memcontrolprotocol.CmdEnable, allCacheDsts())
			}

			expectAnswered := func(flush messaging.Msg) {
				rsp, ok := toDriver.RetrieveOutgoing()
				Expect(ok).To(BeTrue())
				Expect(rsp.RspTo).To(Equal(flush.ID))
			}

			// A frame arrives while the first flush runs, with the second
			// flush behind the first at the driver port.
			tickUntilQuiet()
			page := migrationReq(protocol.PageInvalidateReq{PAddr: 0x8000, PageSize: 4096})

			// The port to the driver is full, so the answer to the first
			// flush cannot leave when the flush is over, and the second
			// flush cannot start yet. The frame still does not start: a
			// flush is next.
			held := 0
			for toDriver.CanSend() {
				toDriver.Send(messaging.Msg{ID: cp.NewID(), Src: toDriver.AsRemote(),
					Dst: driverPort, Payload: protocol.GeneralRsp{}})
				held++
			}

			runFlush()
			Expect(cp.State.CtrlSeq).To(Equal(ctrlSeqNone))
			Expect(cp.State.CurrFlushReq.ID).To(Equal(flushes[0].ID))
			Expect(collectCtrlReqs(toCaches)).To(BeEmpty())

			// The port is free again. The answer leaves, and the second
			// flush runs before the frame.
			for range held {
				toDriver.RetrieveOutgoing()
			}

			tickUntilQuiet()
			expectAnswered(flushes[0])
			runFlush()
			expectAnswered(flushes[1])
			expectNotDone()

			// Only now is the frame maintained.
			reqs := collectCtrlReqs(toCaches)
			expectPageCtrl(reqs, memcontrolprotocol.CmdInvalidate, cp.Spec.L2Caches, 0, 0x8000)
			ackCtrlReqs(toCaches, reqs)
			expectDone(page)
		})

		It("continues a waiting flush and the L2 maintenance around it from a checkpoint", func() {
			useMockDispatcher()
			s := startFlushScenario()

			engine := reg.Engine().(*timing.SerialEngine)
			path := filepath.Join(GinkgoT().TempDir(), "flush-waiting.tar.gz")
			Expect(engine.Run()).To(Succeed())
			Expect(reg.SaveCheckpoint(path)).To(Succeed())

			uninterrupted := finishFlushScenario(s)

			Expect(engine.Run()).To(Succeed())
			Expect(reg.LoadCheckpoint(path)).To(Succeed())
			Expect(toDriver.IncomingBuf().Size()).To(Equal(1))
			Expect(cp.State.L2Ops).To(HaveLen(3))

			Expect(finishFlushScenario(s)).To(Equal(uninterrupted))
		})

		It("shoots the pages that wait down in one round of the TLBs", func() {
			useMockDispatcher()
			history := &cp.State.Dispatchers[0].FetchHistory
			*history = dispatching.FetchHistory{PID: 1, Object: 0x1040, Offset: 0x40, End: 0x9000,
				Warm: protocol.InstructionWindows{0}, Touched: protocol.InstructionWindows{32768}}
			first := migrationReq(protocol.PageShootdownReq{PID: 1, VAddr: 0x1000, PageSize: 4096})
			Expect(history.Invalidated).To(BeTrue())
			Expect(history.Warm).To(Equal(protocol.InstructionWindows{0}))
			Expect(history.Touched).To(BeEmpty())

			pauses := collectCtrlReqs(toTranslation)
			Expect(pauses).To(HaveLen(2))
			Expect(pauses[0].Payload).To(Equal(
				memcontrolprotocol.Req{Command: memcontrolprotocol.CmdPause}))

			// Two more pages arrive during the round: they form the next one.
			second := migrationReq(protocol.PageShootdownReq{PID: 1, VAddr: 0x2000, PageSize: 4096})
			third := migrationReq(protocol.PageShootdownReq{PID: 2, VAddr: 0x3000, PageSize: 4096})
			Expect(collectCtrlReqs(toTranslation)).To(BeEmpty())

			ackCtrlReqs(toTranslation, pauses)
			invalidates := collectCtrlReqs(toTranslation)
			expectPageCtrl(invalidates, memcontrolprotocol.CmdInvalidate, cp.Spec.TLBs, 1, 0x1000)

			ackCtrlReqs(toTranslation, invalidates)
			expectCtrlStep(toTranslation, memcontrolprotocol.CmdEnable, cp.Spec.TLBs)
			expectDone(first)

			expectCtrlStep(toTranslation, memcontrolprotocol.CmdPause, cp.Spec.TLBs)
			invalidates = collectCtrlReqs(toTranslation)
			expectPageCtrl(invalidates[:2], memcontrolprotocol.CmdInvalidate,
				cp.Spec.TLBs, 1, 0x2000)
			expectPageCtrl(invalidates[2:], memcontrolprotocol.CmdInvalidate,
				cp.Spec.TLBs, 2, 0x3000)

			ackCtrlReqs(toTranslation, invalidates)
			expectCtrlStep(toTranslation, memcontrolprotocol.CmdEnable, cp.Spec.TLBs)
			expectDone(second)
			expectDone(third)
			Expect(cp.State.Shootdown.Step).To(Equal(shootdownIdle))
		})

		It("pulls a page with the data mover", func() {
			useMockDispatcher()
			req := migrationReq(protocol.PageCopyReq{
				SrcAddress: 0x1000, DstAddress: 0x9000, PageSize: 4096})

			move, ok := toDataMover.RetrieveOutgoing()
			Expect(ok).To(BeTrue())
			Expect(move.Dst).To(Equal(messaging.RemotePort("DataMover.Top")))
			Expect(move.Payload).To(Equal(datamoverprotocol.Req{
				SrcAddress: 0x1000,
				DstAddress: 0x9000,
				ByteSize:   4096,
				SrcSide:    datamoverprotocol.SideOutside,
				DstSide:    datamoverprotocol.SideInside,
			}))

			toDataMover.Deliver(messaging.Msg{
				ID: cp.NewID(), RspTo: move.ID, Payload: datamoverprotocol.Rsp{}})
			tickUntilQuiet()

			expectDone(req)
			Expect(cp.State.MoveJobs).To(BeEmpty())
		})

		It("refuses to copy a page without a data mover", func() {
			useMockDispatcher()
			cp.Spec.DataMover = ""

			pmPort.Deliver(messaging.Msg{ID: cp.NewID(), Src: "Driver.PageMigration",
				Dst: pmPort.AsRemote(), Payload: protocol.PageCopyReq{PageSize: 4096}})

			Expect(func() { tickCP(cp) }).To(PanicWith("cp: CP has no data mover to copy a page with"))
		})

		It("submits the copies in arrival order and answers each on its own", func() {
			useMockDispatcher()
			var reqs []messaging.Msg
			for i := range uint64(3) {
				reqs = append(reqs, migrationReq(protocol.PageCopyReq{
					SrcAddress: 0x1000 * (i + 1), DstAddress: 0x9000, PageSize: 4096}))
			}

			// All three are with the data mover before any completes.
			moves := collectCtrlReqs(toDataMover)
			Expect(moves).To(HaveLen(3))
			for i, move := range moves {
				Expect(move.Payload.(datamoverprotocol.Req).SrcAddress).
					To(Equal(0x1000 * uint64(i+1)))
			}

			toDataMover.Deliver(messaging.Msg{
				ID: cp.NewID(), RspTo: moves[1].ID, Payload: datamoverprotocol.Rsp{}})
			tickUntilQuiet()

			expectDone(reqs[1])
			expectNotDone()
		})
	})
})

func tickCP(c *Comp) bool {
	a := c.Middlewares.Data.Tick()
	b := c.Middlewares.Control.Tick()
	return a || b
}
