package vectorcache

import "github.com/sarchlab/akita/v5/sim/tasks"

// Directory and storage work span distinct intervals of a received request.
// Retain child task IDs in checkpoint state, just like the lower request ID.
func (m *pipeline) startWork(t *transaction, name string) {
	t.WorkTask = m.c.TaskTracker().StartTask(m.c, tasks.StartInfo{ParentID: t.InTask,
		Kind: tasks.KindPipeline, What: m.c.Name() + name})
}
func (m *pipeline) finishWork(t *transaction, name string) {
	m.c.TaskTracker().EndTask(t.WorkTask)
	t.WorkTask = 0
	m.milestone(t, tasks.MilestoneKindWork, name)
}
func (m *pipeline) milestone(t *transaction, kind tasks.MilestoneKind, name string) {
	m.c.TaskTracker().AddMilestone(tasks.Milestone{TaskID: t.InTask, Kind: kind, What: m.c.Name() + name})
}
func (m *pipeline) blocked(t *transaction, kind tasks.MilestoneKind, name string) bool {
	if t.WaitKind != kind || t.WaitWhat != name {
		m.endWait(t)
		t.WaitKind, t.WaitWhat = kind, name
	}
	return false
}
func (m *pipeline) endWait(t *transaction) {
	if t.WaitKind != "" {
		m.milestone(t, t.WaitKind, t.WaitWhat)
		t.WaitKind, t.WaitWhat = "", ""
	}
}
