package sample

import (
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
)

func TestHitRateCountsEveryTagOccurrence(t *testing.T) {
	g := gomega.NewWithT(t)
	tracer := newReportTagCounts()
	tag := tasks.Tag{TaskID: 1, What: "hit"}
	tracer.TagAdded(tag)
	tracer.TagAdded(tag)
	tracer.TagAdded(tasks.Tag{TaskID: 2, What: "miss"})
	g.Expect(tracer.TagCount("hit")).To(gomega.Equal(uint64(2)))
	g.Expect(tracer.TagCount("miss")).To(gomega.Equal(uint64(1)))
	g.Expect(tracer.TagCount("mshr-hit")).To(gomega.BeZero())
}

func TestDRAMReportUsesCompletedRequests(t *testing.T) {
	g := gomega.NewWithT(t)
	tracer := newDramTracer()
	read := tasks.Task{Kind: tasks.KindReqIn, StartTime: 10, EndTime: 30,
		Detail: messaging.Msg{Payload: memprotocol.ReadReq{AccessByteSize: 16}}}
	tracer.TaskEnded(read)
	tracer.TaskEnded(tasks.Task{Kind: tasks.KindReqIn, StartTime: 10, EndTime: 20,
		Detail: messaging.Msg{Payload: memprotocol.WriteReq{Data: []byte{1, 2}}}})
	read.Kind = tasks.KindReqOut
	tracer.TaskEnded(read)
	tracer.TaskEnded(tasks.Task{Kind: tasks.KindReqIn}) // No message detail after restore.
	g.Expect(tracer.readCount).To(gomega.Equal(1))
	g.Expect(tracer.writeCount).To(gomega.Equal(1))
	g.Expect(tracer.readSize).To(gomega.Equal(uint64(16)))
	g.Expect(tracer.writeSize).To(gomega.Equal(uint64(2)))
	g.Expect(tracer.readAvgLatency).To(gomega.BeNumerically("~", 20e-12, 1e-20))
	g.Expect(tracer.writeAvgLatency).To(gomega.BeNumerically("~", 10e-12, 1e-20))
}

func TestInstReportCountsOnlyObservedCompletions(t *testing.T) {
	g := gomega.NewWithT(t)
	tracer := newInstTracer()
	inst := tasks.Task{ID: 4, Kind: "inst", What: "VALU"}
	tracer.TaskEnded(inst) // In flight before the observer was installed.
	g.Expect(tracer.count).To(gomega.BeZero())
	tracer.TaskStarted(inst)
	tracer.TaskEnded(inst)
	tracer.TaskEnded(inst)
	g.Expect(tracer.count).To(gomega.Equal(uint64(1)))
	g.Expect(tracer.simdCount).To(gomega.Equal(uint64(1)))
}
