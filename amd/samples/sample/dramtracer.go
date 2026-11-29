package sample

import (
	"sync"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
)

// dramTracer can trace DRAM activities.
type dramTracer struct {
	sync.Mutex
	tasks.NopObserver

	readCount       int
	writeCount      int
	readAvgLatency  float64 // in seconds
	writeAvgLatency float64 // in seconds
	readSize        uint64
	writeSize       uint64
}

func newDramTracer() *dramTracer {
	return &dramTracer{}
}

// TaskEnded records DRAM bytes and latency from the completed request.
func (t *dramTracer) TaskEnded(task tasks.Task) {
	if task.Kind != tasks.KindReqIn {
		return
	}
	msg, ok := task.Detail.(messaging.Msg)
	if !ok {
		return
	}

	taskTime := float64(task.EndTime-task.StartTime) * 1e-12
	t.Lock()
	defer t.Unlock()
	switch req := msg.Payload.(type) {
	case memprotocol.ReadReq:
		t.readAvgLatency = (t.readAvgLatency*float64(t.readCount) +
			taskTime) / float64(t.readCount+1)
		t.readCount++
		t.readSize += req.AccessByteSize
	case memprotocol.WriteReq:
		t.writeAvgLatency = (t.writeAvgLatency*float64(t.writeCount) +
			taskTime) / float64(t.writeCount+1)
		t.writeCount++
		t.writeSize += uint64(len(req.Data))
	}
}
