package lineadapter

import (
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/akita/v5/sim/tasks"
)

type requestTrace struct {
	tasks.NopObserver
	ended []tasks.Task
}

func (r *requestTrace) TaskEnded(task tasks.Task) {
	if task.Kind == tasks.KindReqOut || task.Kind == tasks.KindReqIn {
		r.ended = append(r.ended, task)
	}
}

func TestSplitRequestTraceAcrossRestore(t *testing.T) {
	g := gomega.NewWithT(t)
	s, a := newAdapter(t, true)
	req := messaging.Msg{ID: a.NewID(), Src: "L2.Bottom", Payload: memprotocol.ReadReq{AccessByteSize: 128}}
	upstream := a.TaskTracker().StartReqOut(a, req, 0)
	a.Ports.Top.Deliver(req)
	g.Expect(modelingtest.Tick(a)).To(gomega.BeTrue())
	path := filepath.Join(t.TempDir(), "in-flight.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())

	replay, b := newAdapter(t, true)
	g.Expect(replay.LoadCheckpoint(path)).To(gomega.Succeed())
	trace := &requestTrace{}
	tracker := b.TaskTracker()
	tracker.Subscribe(trace)
	g.Expect(modelingtest.Tick(b)).To(gomega.BeTrue())
	first, ok := b.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())
	last, ok := b.Ports.Bottom.RetrieveOutgoing()
	g.Expect(ok).To(gomega.BeTrue())

	// Model the two lower-cache replies in reverse order.
	for _, part := range []messaging.Msg{last, first} {
		downstream := tracker.StartReqIn(b, part)
		b.Ports.Bottom.Deliver(messaging.Msg{
			ID: b.NewID(), RspTo: part.ID, Payload: memprotocol.DataReadyRsp{Data: make([]byte, 64)},
		})
		tracker.EndReqIn(downstream)
		g.Expect(modelingtest.Tick(b)).To(gomega.BeTrue())
	}
	tracker.EndReqOut(upstream)
	g.Expect(trace.ended).To(gomega.HaveLen(6))
	// Each MALL receive ends before its adapter send; both sends end before
	// the adapter receive and the original L2 send.
	for i, part := range []messaging.Msg{last, first} {
		recv, send := trace.ended[2*i], trace.ended[2*i+1]
		g.Expect(recv.Kind).To(gomega.Equal(tasks.KindReqIn))
		g.Expect(send.Kind).To(gomega.Equal(tasks.KindReqOut))
		g.Expect(recv.MsgID).To(gomega.Equal(part.ID))
		g.Expect(send.MsgID).To(gomega.Equal(part.ID))
		g.Expect(recv.ParentID).To(gomega.Equal(send.ID))
		g.Expect(send.ParentID).To(gomega.Equal(trace.ended[4].ID))
	}
	g.Expect(trace.ended[4].Kind).To(gomega.Equal(tasks.KindReqIn))
	g.Expect(trace.ended[4].MsgID).To(gomega.Equal(req.ID))
	g.Expect(trace.ended[4].ParentID).To(gomega.Equal(upstream))
	g.Expect(trace.ended[5].ID).To(gomega.Equal(upstream))
}
