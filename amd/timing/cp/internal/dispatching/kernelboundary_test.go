package dispatching

import (
	"strconv"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/resource"
	"go.uber.org/mock/gomock"
)

// clockParent is a parent whose time the test sets.
type clockParent struct {
	testParent
	now timing.VTimeInPicoSec
}

func (p *clockParent) CurrentTime() timing.VTimeInPicoSec { return p.now }

var _ = Describe("Per-die cursor across kernels", func() {
	var (
		ctrl *gomock.Controller
		cus  []*MockCUResource
		pool *MockCUResourcePool
	)

	// One die of 6 CUs.
	firstCUs := func(stride, kernels_ int) []int {
		state := &AlgorithmState{}
		alg := &perDieAlgorithm{cuPool: pool, numDies: 1, cursorStride: stride, ids: sim.MakeBuilder().Build(),
			state: func() *AlgorithmState { return state }}
		var first []int
		for range kernels_ {
			alg.StartNewKernel(kernels.KernelLaunchInfo{Packet: &kernels.HsaKernelDispatchPacket{
				GridSizeX: 1, GridSizeY: 1, GridSizeZ: 1,
				WorkgroupSizeX: 1, WorkgroupSizeY: 1, WorkgroupSizeZ: 1}})
			loc := alg.NextForDie(0)
			Expect(loc.valid).To(BeTrue())
			first = append(first, loc.cuID)
		}
		return first
	}

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		cus = make([]*MockCUResource, 6)
		for i := range cus {
			cus[i] = NewMockCUResource(ctrl)
			cus[i].EXPECT().DispatchingPort().Return(messaging.RemotePort("CUPort" + strconv.Itoa(i))).AnyTimes()
			cus[i].EXPECT().ReserveResourceForWG(gomock.Any()).Return([]resource.WfLocation{}, true).AnyTimes()
		}
		pool = NewMockCUResourcePool(ctrl)
		pool.EXPECT().NumCU().Return(len(cus)).AnyTimes()
		pool.EXPECT().GetCU(gomock.Any()).DoAndReturn(func(i int) resource.CUResource { return cus[i] }).AnyTimes()
	})

	AfterEach(func() { ctrl.Finish() })

	It("starts every kernel on the die's first CU without a stride", func() {
		Expect(firstCUs(0, 3)).To(Equal([]int{0, 0, 0}))
	})

	It("starts each kernel on the group of CUs after the previous kernel's last work-group", func() {
		Expect(firstCUs(2, 4)).To(Equal([]int{0, 2, 4, 0}))
	})

	It("moves past the whole group that the last work-group ended in", func() {
		state := &AlgorithmState{}
		alg := &perDieAlgorithm{cuPool: pool, numDies: 1, cursorStride: 2, ids: sim.MakeBuilder().Build(),
			state: func() *AlgorithmState { return state }}
		launch := func(workGroups uint32) []int {
			alg.StartNewKernel(kernels.KernelLaunchInfo{Packet: &kernels.HsaKernelDispatchPacket{
				GridSizeX: workGroups, GridSizeY: 1, GridSizeZ: 1,
				WorkgroupSizeX: 1, WorkgroupSizeY: 1, WorkgroupSizeZ: 1}})
			var placed []int
			for range workGroups {
				placed = append(placed, alg.NextForDie(0).cuID)
			}
			return placed
		}

		Expect(launch(3)).To(Equal([]int{0, 1, 2})) // ends in the group of CUs 2 and 3
		Expect(launch(1)).To(Equal([]int{4}))
	})
})

var _ = Describe("Kernel launch delay and completion floor", func() {
	var (
		ctrl            *gomock.Controller
		parent          *clockParent
		alg             *MockAlgorithm
		dispatchingPort *MockPort
		respondingPort  *MockPort
	)

	const period = timing.VTimeInPicoSec(1000)

	build := func(floorCycles int) *DispatcherImpl {
		d := MakeBuilder().WithCP(parent).
			WithPortSource(&fakePortSource{ports: map[string]messaging.Port{
				"ToCUs": dispatchingPort, "ToDriver": respondingPort}}).
			WithDispatchingPortName("ToCUs").WithRespondingPortName("ToDriver").
			WithConstantKernelOverhead(10).WithConstantKernelLaunchOverhead(3).
			WithKernelFloor(floorCycles, period).
			Build("dispatcher").(*DispatcherImpl)
		d.alg = alg
		return d
	}

	// completeLastWG delivers the completion of the kernel's only work-group
	// at time now and returns the cycles the dispatcher then waits.
	completeLastWG := func(d *DispatcherImpl, now timing.VTimeInPicoSec) int {
		mapWGReq := messaging.Msg{ID: testNewID(), Payload: protocol.MapWGReq{}}
		d.state().Inflight[mapWGReq.ID] = saveLocation(dispatchLocation{})
		d.state().WgTaskIDs[mapWGReq.ID] = 0
		d.state().NumDispatchedWGs = 1
		d.state().CycleLeft = 0
		parent.now = now

		alg.EXPECT().HasNext().Return(false).AnyTimes()
		alg.EXPECT().NumWG().Return(1)
		alg.EXPECT().FreeResources(gomock.Any())
		first := dispatchingPort.EXPECT().PeekIncoming().Return(
			messaging.Msg{Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{mapWGReq.ID}}}, true)
		dispatchingPort.EXPECT().PeekIncoming().Return(messaging.Msg{}, false).After(first).AnyTimes()
		dispatchingPort.EXPECT().RetrieveIncoming()

		Expect(d.Tick()).To(BeTrue())
		return d.state().CompletionLeft
	}

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		parent = &clockParent{}
		alg = NewMockAlgorithm(ctrl)
		dispatchingPort = NewMockPort(ctrl)
		respondingPort = NewMockPort(ctrl)
		dispatchingPort.EXPECT().AsRemote().Return(messaging.RemotePort("CP.ToCUs")).AnyTimes()
		respondingPort.EXPECT().AsRemote().Return(messaging.RemotePort("CP.ToDriver")).AnyTimes()
		alg.EXPECT().StartNewKernel(gomock.Any()).AnyTimes()
	})

	AfterEach(func() { ctrl.Finish() })

	launch := func(d *DispatcherImpl, at timing.VTimeInPicoSec) {
		parent.now = at
		d.StartDispatching(messaging.Msg{ID: testNewID(), Payload: protocol.LaunchKernelReq{}})
	}

	It("adds the parent's launch delay to the launch overhead once", func() {
		d := build(0)
		d.state().LaunchDelay = 7
		launch(d, 0)

		Expect(d.state().CycleLeft).To(Equal(3 + 7))
		Expect(d.state().LaunchDelay).To(BeZero())
	})

	It("waits the completion overhead when the floor has passed", func() {
		d := build(50)
		launch(d, 5*period)

		Expect(completeLastWG(d, 80*period)).To(Equal(10))
	})

	It("waits until the floor after the kernel's start when the last work-group is early", func() {
		d := build(50)
		launch(d, 5*period)

		// The floor is at cycle 55; the last work-group completes at 20.
		Expect(completeLastWG(d, 20*period)).To(Equal(35))
	})

	It("has no floor by default", func() {
		d := build(0)
		launch(d, 5*period)

		Expect(completeLastWG(d, 6*period)).To(Equal(10))
	})

	It("notes when the first work-group goes out and when the last one completes", func() {
		d := build(0)
		launch(d, 5*period)
		parent.now = 8 * period
		d.countDispatchedWG()
		parent.now = 9 * period
		d.countDispatchedWG()
		d.state().NumDispatchedWGs = 0 // completeLastWG sets up its own work-group

		completeLastWG(d, 30*period)

		Expect(d.state().WavesFrom).To(Equal(8 * period))
		Expect(d.state().WavesDone).To(Equal(30 * period))
	})

	It("runs the release during the completion overhead and completes when both are over", func() {
		releases := 0
		d := build(0)
		d.release = func(messaging.Msg, uint64) bool { releases++; return releases == 4 }
		launch(d, 0)
		Expect(completeLastWG(d, period)).To(Equal(10))
		respondingPort.EXPECT().CanSend().Return(true).AnyTimes()

		for range 10 {
			Expect(d.Tick()).To(BeTrue())
		}
		Expect(releases).To(Equal(4)) // finished on the fourth cycle, and not asked again
		Expect(d.state().IsDispatching).To(BeTrue())

		respondingPort.EXPECT().Send(gomock.Any())
		Expect(d.Tick()).To(BeTrue())
		Expect(d.state().IsDispatching).To(BeFalse())
		Expect(d.state().Released).To(BeFalse())
	})

	It("waits for a release that outlasts the completion overhead", func() {
		ready := false
		d := build(0)
		d.release = func(messaging.Msg, uint64) bool { return ready }
		launch(d, 0)
		completeLastWG(d, period)
		respondingPort.EXPECT().CanSend().Return(true).AnyTimes()

		for range 10 {
			Expect(d.Tick()).To(BeTrue())
		}
		Expect(d.Tick()).To(BeFalse())
		Expect(d.state().IsDispatching).To(BeTrue())

		ready = true
		respondingPort.EXPECT().Send(gomock.Any())
		Expect(d.Tick()).To(BeTrue())
		Expect(d.state().IsDispatching).To(BeFalse())
	})
})
