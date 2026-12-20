package dispatching

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"go.uber.org/mock/gomock"
)

// fakePortSource provides the mocked ports of the dispatcher by name.
type fakePortSource struct {
	ports map[string]messaging.Port
}

func (s *fakePortSource) GetPortByName(name string) messaging.Port {
	return s.ports[name]
}

var _ = Describe("Dispatcher", func() {
	var (
		ctrl *gomock.Controller

		cp              *testParent
		alg             *MockAlgorithm
		dispatchingPort *MockPort
		respondingPort  *MockPort

		dispatcher *DispatcherImpl
	)

	preload := kernels.KernargPreload{Dwords: 2}
	preload.Data[4] = 17
	makeLaunchReq := func() messaging.Msg {
		return messaging.Msg{ID: testNewID(),
			Src: "Driver",
			Dst: "CP.ToDriver", Payload: protocol.LaunchKernelReq{Preload: preload}}
	}

	checkPreload := func(req messaging.Msg) {
		Expect(req.Payload.(protocol.MapWGReq).WorkGroup.Packet.Preload).To(Equal(preload))
	}

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())

		cp = &testParent{}
		alg = NewMockAlgorithm(ctrl)
		dispatchingPort = NewMockPort(ctrl)
		respondingPort = NewMockPort(ctrl)

		dispatchingPort.EXPECT().AsRemote().
			Return(messaging.RemotePort("CP.ToCUs")).AnyTimes()
		respondingPort.EXPECT().AsRemote().
			Return(messaging.RemotePort("CP.ToDriver")).AnyTimes()

		portSource := &fakePortSource{ports: map[string]messaging.Port{
			"ToCUs":    dispatchingPort,
			"ToDriver": respondingPort,
		}}

		dispatcher = MakeBuilder().
			WithCP(cp).
			WithPortSource(portSource).
			WithDispatchingPortName("ToCUs").
			WithRespondingPortName("ToDriver").
			Build("dispatcher").(*DispatcherImpl)

		dispatcher.alg = alg
	})

	AfterEach(func() {
		ctrl.Finish()
	})

	It("should start dispatching a new kernel", func() {
		hsaco := &insts.KernelCodeObject{
			KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{},
		}
		packet := &kernels.HsaKernelDispatchPacket{}
		packetAddr := uint64(0x40)

		req := makeLaunchReq()
		req.Payload = protocol.LaunchKernelReq{
			CodeObject:    insts.CodeObjectMetadataSnapshot(hsaco),
			Packet:        *packet,
			PacketAddress: packetAddr,
		}

		alg.EXPECT().StartNewKernel(kernels.KernelLaunchInfo{
			CodeObject: hsaco,
			Packet:     packet,
			PacketAddr: packetAddr,
		})

		dispatcher.StartDispatching(req)

		Expect(dispatcher.state().IsDispatching).To(BeTrue())
		Expect(dispatcher.state().Dispatching.ID).To(Equal(req.ID))
	})

	It("should panic if the dispatcher is dispatching another kernel", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		Expect(func() { dispatcher.StartDispatching(req) }).To(Panic())
	})

	It("should dispatch work-groups", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		alg.EXPECT().HasNext().Return(true).AnyTimes()
		firstCall := alg.EXPECT().Next().Return(dispatchLocation{
			valid:     true,
			wg:        kernels.NewWorkGroup(testNewID()),
			cu:        "CU0",
			locations: make([]protocol.WfDispatchLocation, 1),
		})
		alg.EXPECT().Next().Return(dispatchLocation{
			valid: false,
		}).After(firstCall).AnyTimes()
		dispatchingPort.EXPECT().PeekIncoming().Return(messaging.Msg{}, false).AnyTimes()
		dispatchingPort.EXPECT().CanSend().Return(true)
		dispatchingPort.EXPECT().Send(gomock.Any()).Do(checkPreload)

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeTrue())
		Expect(dispatcher.state().Current.Valid).To(BeFalse())
		Expect(dispatcher.state().NumDispatchedWGs).To(Equal(1))
		Expect(dispatcher.state().Inflight).To(HaveLen(1))
	})

	It("issues on independent XCD links and shares each link's service time between kernels", func() {
		ports := []*MockPort{NewMockPort(ctrl), NewMockPort(ctrl)}
		busy := []int{0, 0}
		builder := MakeBuilder().WithAlg("per-die").WithCP(cp).WithNumDies(2).
			WithXCDDispatchPorts([]messaging.Port{ports[0], ports[1]}, func() []int { return busy }).
			WithPerDieDispatchRate(1, 1, 10)
		// XCD 0's output is full for both kernels. The first kernel uses
		// XCD 1's available issue slot, which the second kernel must respect.
		ports[0].EXPECT().CanSend().Return(false).Times(2)
		ports[1].EXPECT().CanSend().Return(true)
		ports[1].EXPECT().AsRemote().Return(messaging.RemotePort("CP.XCDDispatch[1]"))
		ports[1].EXPECT().Send(gomock.Any()).Do(checkPreload)
		for i := range 2 {
			d := builder.Build("dispatcher").(*DispatcherImpl)
			alg := NewMockdieAwareAlgorithm(ctrl)
			d.dieAware = alg
			d.state().Dispatching = makeLaunchReq()
			if i == 0 {
				alg.EXPECT().NextForDie(1).Return(dispatchLocation{
					valid: true, cu: "CU1.Top", wg: kernels.NewWorkGroup(testNewID()),
				})
			}
			Expect(d.tickPerDie()).To(Equal(i == 0))
		}
		Expect(busy).To(Equal([]int{0, 10}))
	})

	DescribeTable("should throttle each die by the work-group and wavefront rates",
		func(cycles, wavesPerPeriod, minimum, waves, interval int) {
			dispatcher = MakeBuilder().
				WithCP(cp).
				WithPortSource(&fakePortSource{ports: map[string]messaging.Port{
					"ToCUs": dispatchingPort,
				}}).
				WithDispatchingPortName("ToCUs").
				WithAlg("per-die").
				WithPerDieDispatchRate(cycles, wavesPerPeriod, minimum).
				Build("dispatcher").(*DispatcherImpl)
			die := NewMockdieAwareAlgorithm(ctrl)
			dispatcher.dieAware = die
			dispatcher.state().Dispatching = makeLaunchReq()
			location := dispatchLocation{
				valid:     true,
				wg:        kernels.NewWorkGroup(testNewID()),
				cu:        "CU0",
				locations: make([]protocol.WfDispatchLocation, waves),
			}
			dispatchingPort.EXPECT().CanSend().Return(true).Times(2)
			dispatchingPort.EXPECT().Send(gomock.Any()).Times(2)
			die.EXPECT().NextForDie(0).Return(location).Times(2)

			Expect(dispatcher.tickPerDie()).To(BeTrue())
			Expect(dispatcher.state().NumDispatchedWGs).To(Equal(1))
			for i := 1; i < interval; i++ {
				Expect(dispatcher.tickPerDie()).To(BeTrue())
				Expect(dispatcher.state().NumDispatchedWGs).To(Equal(1))
			}
			Expect(dispatcher.tickPerDie()).To(BeTrue())
			Expect(dispatcher.state().NumDispatchedWGs).To(Equal(2))
		},
		Entry("legacy cycles per wavefront", 2, 0, 0, 4, 8),
		Entry("small work-group limited by the work-group rate", 21, 16, 10, 4, 10),
		Entry("fractional wavefront cost rounded up", 21, 16, 10, 8, 11),
		Entry("large work-group limited by the wavefront rate", 21, 16, 10, 16, 21),
	)

	It("should wait until cycle left becomes 0", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true
		dispatcher.state().CycleLeft = 3

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeTrue())
		Expect(dispatcher.state().CycleLeft).To(Equal(2))
	})

	It("should pause if no work-group can be executed", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		dispatchingPort.EXPECT().PeekIncoming().Return(messaging.Msg{}, false)
		alg.EXPECT().HasNext().Return(true).AnyTimes()
		alg.EXPECT().Next().Return(dispatchLocation{
			valid: false,
			cu:    "CU0",
		})

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeFalse())
		Expect(dispatcher.state().Current.Valid).To(BeFalse())
		Expect(dispatcher.state().NumDispatchedWGs).To(Equal(0))
	})

	It("should pause if send to CU failed", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		dispatchingPort.EXPECT().PeekIncoming().Return(messaging.Msg{}, false)
		alg.EXPECT().HasNext().Return(true).AnyTimes()
		alg.EXPECT().Next().Return(dispatchLocation{
			valid: true,
			cu:    "CU0",
		})
		dispatchingPort.EXPECT().CanSend().Return(false)

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeFalse())
		Expect(dispatcher.state().Current.Valid).To(BeTrue())
		Expect(dispatcher.state().NumDispatchedWGs).To(Equal(0))
	})

	It("should do nothing if all work-groups dispatched", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		dispatcher.state().NumDispatchedWGs = 64
		dispatcher.state().NumCompletedWGs = 48

		dispatchingPort.EXPECT().PeekIncoming().Return(messaging.Msg{}, false)
		alg.EXPECT().HasNext().Return(false).AnyTimes()

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeFalse())
	})

	It("should receive work-group complete message", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		mapWGReq := messaging.Msg{ID: testNewID(), Payload: protocol.MapWGReq{}}

		location := dispatchLocation{}
		dispatcher.state().Inflight[mapWGReq.ID] = saveLocation(location)
		dispatcher.state().WgTaskIDs[mapWGReq.ID] = 0

		wgCompletionMsg := messaging.Msg{Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{mapWGReq.ID}}}

		dispatcher.state().NumDispatchedWGs = 64
		dispatcher.state().NumCompletedWGs = 48

		alg.EXPECT().HasNext().Return(false).AnyTimes()
		alg.EXPECT().NumWG().Return(64)
		alg.EXPECT().FreeResources(location)

		firstPeek := dispatchingPort.EXPECT().
			PeekIncoming().
			Return(wgCompletionMsg, true)
		dispatchingPort.EXPECT().
			PeekIncoming().
			Return(messaging.Msg{}, false).
			After(firstPeek).
			AnyTimes()
		dispatchingPort.EXPECT().
			RetrieveIncoming()

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeTrue())
		Expect(dispatcher.state().Inflight).NotTo(HaveKey(mapWGReq.ID))
	})

	It(`should add kernel overhead after completing the last
	Work-Group`, func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		mapWGReq := messaging.Msg{ID: testNewID(), Payload: protocol.MapWGReq{}}

		location := dispatchLocation{}
		dispatcher.state().Inflight[mapWGReq.ID] = saveLocation(location)
		dispatcher.state().WgTaskIDs[mapWGReq.ID] = 0

		wgCompletionMsg := messaging.Msg{Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{mapWGReq.ID}}}

		dispatcher.state().NumDispatchedWGs = 64
		dispatcher.state().NumCompletedWGs = 63

		alg.EXPECT().HasNext().Return(false).AnyTimes()
		alg.EXPECT().NumWG().Return(64)
		alg.EXPECT().FreeResources(location)

		firstPeek := dispatchingPort.EXPECT().
			PeekIncoming().
			Return(wgCompletionMsg, true)
		dispatchingPort.EXPECT().
			PeekIncoming().
			Return(messaging.Msg{}, false).
			After(firstPeek).
			AnyTimes()
		dispatchingPort.EXPECT().
			RetrieveIncoming()

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeTrue())
		Expect(dispatcher.state().Inflight).NotTo(HaveKey(mapWGReq.ID))
		Expect(dispatcher.state().CompletionLeft).
			To(Equal(dispatcher.constantKernelOverhead))
	})

	It(`should ignore response if the request is not sent by the
	dispatcher`, func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		mapWGReq := messaging.Msg{ID: testNewID(), Payload: protocol.MapWGReq{}}

		wgCompletionMsg := messaging.Msg{Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{mapWGReq.ID}}}

		dispatcher.state().NumDispatchedWGs = 64
		dispatcher.state().NumCompletedWGs = 48

		alg.EXPECT().HasNext().Return(false).AnyTimes()
		dispatchingPort.EXPECT().
			PeekIncoming().
			Return(wgCompletionMsg, true).
			AnyTimes()

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeFalse())
	})

	It("should send response when a kernel is completed", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		dispatcher.state().NumDispatchedWGs = 64
		dispatcher.state().NumCompletedWGs = 64

		alg.EXPECT().HasNext().Return(false).AnyTimes()
		dispatchingPort.EXPECT().PeekIncoming().Return(messaging.Msg{}, false)
		respondingPort.EXPECT().CanSend().Return(true)
		respondingPort.EXPECT().Send(gomock.Any()).
			Do(func(rsp messaging.Msg) {
				Expect(rsp.Payload).To(BeAssignableToTypeOf(protocol.LaunchKernelRsp{}))
				launchRsp := rsp
				Expect(launchRsp.RspTo).To(Equal(req.ID))
				Expect(launchRsp.Dst).To(Equal(req.Src))
			})

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeTrue())
		Expect(dispatcher.state().IsDispatching).To(BeFalse())
	})

	It("should wait if response is failed to send", func() {
		req := makeLaunchReq()
		dispatcher.state().Dispatching = req
		dispatcher.state().IsDispatching = true

		dispatcher.state().NumDispatchedWGs = 64
		dispatcher.state().NumCompletedWGs = 64

		alg.EXPECT().HasNext().Return(false).AnyTimes()
		dispatchingPort.EXPECT().PeekIncoming().Return(messaging.Msg{}, false)
		respondingPort.EXPECT().CanSend().Return(false)

		madeProgress := dispatcher.Tick()

		Expect(madeProgress).To(BeFalse())
		Expect(dispatcher.state().IsDispatching).To(BeTrue())
		Expect(dispatcher.state().Dispatching.ID).To(Equal(req.ID))
	})
})

type testParent struct{}

func (*testParent) Name() string                       { return "CP" }
func (*testParent) CurrentTime() timing.VTimeInPicoSec { return 0 }
func (*testParent) NewID() uint64                      { return testNewID() }
func (*testParent) TaskTracker() *tasks.Tracker        { return nil }
