package vectorcache

import (
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim/tasks"
)

// Remote completion and the set port run concurrently. When the optional
// bypass return pipeline is present, it follows the later of those events.
func TestNTReadReturnTiming(t *testing.T) {
	for _, turns := range []int{0, 2, 8} {
		for _, wait := range []int{0, 2, 20} {
			for _, latency := range []int{2, 13} {
				checkNTReadReturnTiming(t, turns, wait, latency)
			}
		}
	}
}

func checkNTReadReturnTiming(t *testing.T, turns, wait, latency int) {
	t.Helper()
	var answers [2][2]uint64
	var free [2]uint64
	for mode := 0; mode <= 1; mode++ {
		r := newRig(t)
		r.c.Spec.NTReadReturnPipeline = mode == 1
		r.c.Spec.SetPortReadCycles = turns
		r.c.Spec.BankLatency = latency
		b := r.c.Ports.Bottom
		x, y := r.read(true, 0), r.read(true, 4*128)
		rx, ry := r.take(b), r.take(b)
		r.step(wait)
		r.data(rx.ID, []byte{1, 2, 3, 4})
		r.data(ry.ID, []byte{5, 6, 7, 8})
		result := r.answered(2)
		answers[mode] = [2]uint64{result[x], result[y]}
		free[mode] = r.c.State.SetPortFreeAt[0]
		for _, n := range r.c.State.BankQueued {
			if n != 0 {
				t.Fatal("a bypass consumed a bank queue entry")
			}
		}
	}
	for i := 0; i < 2; i++ {
		if answers[1][i] != answers[0][i]+uint64(latency)+1 || free[0] != free[1] {
			t.Fatalf("port %d, wait %d, latency %d, answers %v, port free at %v", turns, wait, latency, answers, free)
		}
	}
}

type readTurnLog struct {
	tasks.NopObserver
	waits []tasks.Milestone
}

func (l *readTurnLog) MilestoneAdded(m tasks.Milestone) {
	if m.What == "L1.set_port" {
		l.waits = append(l.waits, m)
	}
}

func newReadTurnRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.c.Spec.NTReadReturnPipeline = true
	r.c.Spec.SetPortReadCycles = 12
	return r
}

// A bypass that already has its data waits until one tick before the set
// turns over. End that wait exactly once, before starting the bank pipeline.
func TestNTReadPortWaitAndCheckpoint(t *testing.T) {
	r := newReadTurnRig(t)
	id := r.read(true, 0)
	req := r.take(r.c.Ports.Bottom)
	due := r.c.State.SetPortFreeAt[0]
	r.data(req.ID, []byte{1, 2, 3, 4})
	r.step(2)
	path := filepath.Join(t.TempDir(), "nt-port")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	restored := newReadTurnRig(t)
	if err := restored.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	restored.cycle = r.cycle
	for _, v := range []*rig{r, restored} {
		checkReadTurnWait(t, v, id, due)
	}
}

func checkReadTurnWait(t *testing.T, r *rig, id, due uint64) {
	t.Helper()
	l := &readTurnLog{}
	r.s.TaskTracker().Subscribe(l, r.c)
	tx := &r.c.State.Active[0]
	taskID := tx.InTask
	if tx.Phase != bankQueue || tx.WaitWhat != ".set_port" || tx.PortDoneAt != due || !r.wakesAt(due-1) {
		t.Fatalf("missing wait or wake before cycle %d: %+v", due, tx)
	}
	r.step(int(due - 1 - r.cycle))
	if len(l.waits) != 0 {
		t.Fatal("reported set wait before its end")
	}
	r.step(1)
	if len(l.waits) != 1 || l.waits[0].TaskID != taskID || l.waits[0].Kind != tasks.MilestoneKindHardwareResource ||
		tx.Phase != bank || tx.WaitWhat != "" {
		t.Fatalf("bank entry: transaction %+v, waits %+v", tx, l.waits)
	}
	msg, at := r.leaves(r.c.Ports.Top)
	if msg.RspTo != id || at != due+uint64(r.c.Spec.BankLatency)+1 || len(l.waits) != 1 {
		t.Fatalf("answer to %d at %d, set waits %+v", msg.RspTo, at, l.waits)
	}
}

func TestNTReadWithoutSetPortWait(t *testing.T) {
	r := newReadTurnRig(t)
	l := &readTurnLog{}
	r.s.TaskTracker().Subscribe(l, r.c)
	id := r.read(true, 0)
	req := r.take(r.c.Ports.Bottom)
	due := r.c.State.SetPortFreeAt[0]
	r.step(int(due - 1 - r.cycle))
	r.data(req.ID, []byte{1, 2, 3, 4})
	r.dataIs(id, []byte{1, 2, 3, 4})
	if len(l.waits) != 0 {
		t.Fatalf("unexpected set port wait: %+v", l.waits)
	}
}
