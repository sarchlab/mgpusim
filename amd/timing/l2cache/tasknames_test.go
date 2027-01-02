package l2cache

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/tasks"
)

type placeRecorder struct {
	tasks.NopObserver
	places map[string]bool
}

func (r *placeRecorder) record(what string) {
	if strings.HasPrefix(what, "L2.") {
		r.places[what] = true
	}
}
func (r *placeRecorder) TaskStarted(t tasks.Task)         { r.record(t.What) }
func (r *placeRecorder) MilestoneAdded(m tasks.Milestone) { r.record(m.What) }

// Reading a line, changing it and replacing it visits the stages of the cache.
// Each must appear in the trace under the name of this cache.
func TestTasksNameThePlacesOfTheirCache(t *testing.T) {
	r := newFillRig(t) // one line of 64 bytes
	recorder := &placeRecorder{places: make(map[string]bool)}
	r.s.TaskTracker().Subscribe(recorder, r.c)

	r.read(r.data, 0x100)
	r.answer()
	r.run()
	r.send(r.data, r.c.Ports.Top, memprotocol.WriteReq{PID: 1, Address: 0x100, Data: []byte{1, 2, 3, 4}}, 0)
	r.run()
	r.read(r.data, 0x200)
	r.run()
	for msg, ok := r.memory.RetrieveIncoming(); ok; msg, ok = r.memory.RetrieveIncoming() {
		switch msg.Payload.(type) {
		case memprotocol.WriteReq:
			r.send(r.memory, r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, msg.ID)
		case memprotocol.ReadReq:
			r.send(r.memory, r.c.Ports.Bottom, memprotocol.DataReadyRsp{Data: make([]byte, 64)}, msg.ID)
		}
		r.run()
	}

	want := []string{"L2.Bottom", "L2.bank", "L2.dir_pipeline", "L2.dir_stage_buf", "L2.evict", "L2.fill"}
	if got := slices.Sorted(maps.Keys(recorder.places)); !slices.Equal(got, want) {
		t.Fatalf("places in the trace: %q, want %q", got, want)
	}
}
