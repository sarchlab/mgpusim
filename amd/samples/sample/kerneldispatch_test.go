package sample

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim/datarecording"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func TestDispatchCommitBeforeRecorderClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timing.sqlite3")
	rec := datarecording.NewDataRecorder(path)
	defer rec.Close()
	rec.CreateTable(kernelDispatchTable, kernelDispatchRow{})
	observer := kernelDispatchRecorder{recorder: rec, flush: true}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i, internal := range []bool{true, false, false} {
		req := protocol.LaunchKernelReq{InternalCopy: internal}
		observer.TaskEnded(tasks.Task{
			Kind: tasks.KindReqIn, What: launchKernelRequest, Detail: messaging.Msg{Payload: req},
			StartTime: 5, EndTime: 25,
		})
		var n int
		err := db.QueryRowContext(t.Context(),
			"SELECT COUNT(*) FROM mgpusim_kernel_dispatches WHERE EndPS - StartPS = 20").Scan(&n)
		if err != nil || n != i {
			t.Fatalf("before close, got %d application dispatches, want %d, error %v", n, i, err)
		}
	}
}
