package dispatching

import (
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"go.uber.org/mock/gomock"
)

func TestRotatedPartitionLinks(t *testing.T) {
	for _, n := range []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 16, 296, 304, 305, 312, 320, 512, 608, 1024} {
		t.Run(fmt.Sprint(n), func(t *testing.T) { checkPartitionLinks(t, n) })
	}
}

func checkPartitionLinks(t *testing.T, groups int) {
	t.Helper()
	ctrl := gomock.NewController(t)
	pool := NewMockCUResourcePool(ctrl)
	pool.EXPECT().NumCU().Return(304)
	links := make([]messaging.Port, 8)
	peers := make([]messaging.RemotePort, 8)
	sent := make([]messaging.Msg, 8)
	// With one younger queue, stripe zero starts on XCD 5. Expect
	// requests only on those physical links that the grid reaches.
	for die := range links {
		p := NewMockPort(ctrl)
		links[die] = p
		peers[die] = messaging.RemotePort(fmt.Sprintf("HWS%d", die))
		if (die+3)%8 < groups {
			p.EXPECT().CanSend().Return(true)
			p.EXPECT().AsRemote().Return(messaging.RemotePort(fmt.Sprintf("CP%d", die)))
			p.EXPECT().Send(gomock.Any()).Do(func(msg messaging.Msg) { sent[die] = msg })
		}
	}
	d := MakeBuilder().WithCP(&testParent{}).WithAlg("per-die").WithNumDies(8).
		WithHWS(peers, 6).WithXCDDispatchPorts(links, nil).WithCUResourcePool(pool).
		WithConstantKernelOverhead(3).Build("dispatcher").(*DispatcherImpl)
	d.StartDispatching(messaging.Msg{ID: testNewID(), Payload: protocol.LaunchKernelReq{
		QueueID: 2, YoungerQueues: 1, ClockOrdinal: 65,
		Packet: kernels.HsaKernelDispatchPacket{GridSizeX: uint32(groups * 64), GridSizeY: 1, GridSizeZ: 1,
			WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1},
	}})
	if !d.submitPartitions() || d.state().NumDispatchedWGs != groups {
		t.Fatal("not all groups submitted")
	}
	done := 0
	for stripe := min(8, groups) - 1; stripe >= 0; stripe-- {
		die := (stripe + 5) % 8
		msg := sent[die]
		req, ok := msg.Payload.(protocol.XCDLaunch)
		if !ok || req.QueueID != 2 || req.FirstXCD != 5 || req.ClockOrdinal != 65 ||
			msg.Dst != peers[die] || string(msg.Src) != fmt.Sprintf("CP%d", die) || req.Grid.NumWG != groups {
			t.Fatalf("wrong partition metadata on XCD %d", die)
		}
		rsp := messaging.Msg{RspTo: msg.ID, Payload: protocol.XCDDone{}}
		done += 1 + (groups-1-stripe)/8
		if !d.finishPartition(rsp) || d.state().NumCompletedWGs != done || d.finishPartition(rsp) {
			t.Fatalf("stripe %d: expected %d completed groups", stripe, done)
		}
		if (d.state().CompletionLeft == 3) != (done == groups) {
			t.Fatal("completion must wait for all partitions")
		}
	}
}
