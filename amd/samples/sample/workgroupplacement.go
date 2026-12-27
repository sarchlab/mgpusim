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

// Retain the placement schema for existing consumers unless both traces
// are requested. A packet address alone aliases after the ring wraps.
type wavePlacementRow struct {
	PID, PacketAddress, WorkgroupID uint64
	Kernel, CU                      string
	X, Y, Z                         int
	StartPS                         int64
	LaunchID                        int
}

type workgroupPlacementRecorder struct {
	tasks.NopObserver
	recorder     datarecording.DataRecorder
	cuName       string
	withLaunchID bool
}

func (r *reporter) injectWorkgroupPlacementRecorder(s *simulation.Simulation) {
	var row any = workgroupPlacementRow{}
	if reportPlacementLaunchID() {
		row = wavePlacementRow{}
	}
	r.dataRecorder.CreateTable(workgroupPlacementTable, row)
	for _, component := range s.Components() {
		if computeUnit, ok := component.(*cu.Comp); ok {
			observer := &workgroupPlacementRecorder{
				recorder: r.dataRecorder, cuName: computeUnit.Name(), withLaunchID: reportPlacementLaunchID(),
			}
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
	row := workgroupPlacementRow{
		PID: uint64(req.PID), PacketAddress: wg.Wavefronts[0].PacketAddress, WorkgroupID: wg.UID,
		Kernel: wg.CodeObject.Symbol.Name, CU: r.cuName,
		X: wg.IDX, Y: wg.IDY, Z: wg.IDZ, StartPS: int64(task.StartTime),
	}
	if r.withLaunchID {
		r.recorder.InsertData(workgroupPlacementTable, wavePlacementRow{
			PID: row.PID, PacketAddress: row.PacketAddress, WorkgroupID: row.WorkgroupID,
			Kernel: row.Kernel, CU: row.CU, X: row.X, Y: row.Y, Z: row.Z, StartPS: row.StartPS,
			LaunchID: req.LaunchID,
		})
		return
	}
	r.recorder.InsertData(workgroupPlacementTable, row)
}
