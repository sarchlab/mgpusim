package sample

import (
	"debug/elf"
	"testing"

	"github.com/sarchlab/akita/v5/sim/datarecording"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

type placementRows struct {
	datarecording.DataRecorder
	rows     []workgroupPlacementRow
	waveRows []wavePlacementRow
}

func (r *placementRows) InsertData(table string, entry any) {
	if table == workgroupPlacementTable {
		if row, ok := entry.(wavePlacementRow); ok {
			r.waveRows = append(r.waveRows, row)
			return
		}
		r.rows = append(r.rows, entry.(workgroupPlacementRow))
	}
}

func TestPlacementRecordsCoordinatesAndDispatchAtReceivingCU(t *testing.T) {
	data := &placementRows{}
	trace := workgroupPlacementRecorder{recorder: data, cuName: "GPU.SA[19].CU[1]"}
	wg := kernels.WorkGroupValue{
		UID: 84, IDX: 3, IDY: 0, IDZ: 5,
		CodeObject: insts.CodeObjectMetadata{Symbol: elf.Symbol{Name: "hotspot"}},
		Wavefronts: []kernels.WavefrontValue{{PacketAddress: 4096}},
	}
	msg := messaging.Msg{Payload: protocol.MapWGReq{PID: 2, WorkGroup: wg}}
	trace.TaskStarted(tasks.Task{Kind: tasks.KindReqOut, Detail: msg})
	trace.TaskStarted(tasks.Task{Kind: tasks.KindReqIn, Detail: messaging.Msg{}})
	trace.TaskStarted(tasks.Task{Kind: tasks.KindReqIn, Detail: msg, StartTime: 55})
	want := workgroupPlacementRow{PID: 2, PacketAddress: 4096, WorkgroupID: 84,
		Kernel: "hotspot", CU: "GPU.SA[19].CU[1]", X: 3, Z: 5, StartPS: 55}
	if len(data.rows) != 1 || data.rows[0] != want {
		t.Fatalf("recorded %v, want [%v]", data.rows, want)
	}
	trace.withLaunchID = true
	for _, ordinal := range []int{1, 65} {
		msg.Payload = protocol.MapWGReq{PID: 2, WorkGroup: wg, LaunchID: ordinal}
		trace.TaskStarted(tasks.Task{Kind: tasks.KindReqIn, Detail: msg})
	}
	if len(data.waveRows) != 2 || data.waveRows[0].LaunchID != 1 || data.waveRows[1].LaunchID != 65 ||
		data.waveRows[1].CU != trace.cuName || data.waveRows[1].PacketAddress != 4096 || len(data.rows) != 1 {
		t.Fatalf("placement lost packet reuse identity: %v", data.waveRows)
	}
}
