package sample

import (
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/datarecording"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
)

const workgroupPlacementTable = "mgpusim_workgroup_placement"

type workgroupPlacementRow struct {
	PID, PacketAddress, WorkgroupID uint64
	Kernel, CU                      string
	X, Y, Z                         int
	StartPS                         int64
}

type workgroupPlacementRecorder struct {
	tasks.NopObserver
	recorder datarecording.DataRecorder
	cuName   string
}

func (r *reporter) injectWorkgroupPlacementRecorder(s *simulation.Simulation) {
	r.dataRecorder.CreateTable(workgroupPlacementTable, workgroupPlacementRow{})
	for _, component := range s.Components() {
		if computeUnit, ok := component.(*cu.Comp); ok {
			observer := &workgroupPlacementRecorder{recorder: r.dataRecorder, cuName: computeUnit.Name()}
			s.TaskTracker().Subscribe(observer, computeUnit)
		}
	}
}

func (r *workgroupPlacementRecorder) TaskStarted(task tasks.Task) {
	if task.Kind != tasks.KindReqIn {
		return
	}
	msg, ok := task.Detail.(messaging.Msg)
	if !ok {
		return
	}
	req, ok := msg.Payload.(protocol.MapWGReq)
	if !ok {
		return
	}
	wg := req.WorkGroup
	r.recorder.InsertData(workgroupPlacementTable, workgroupPlacementRow{
		PID: uint64(req.PID), PacketAddress: wg.Wavefronts[0].PacketAddress, WorkgroupID: wg.UID,
		Kernel: wg.CodeObject.Symbol.Name, CU: r.cuName,
		X: wg.IDX, Y: wg.IDY, Z: wg.IDZ, StartPS: int64(task.StartTime),
	})
}
