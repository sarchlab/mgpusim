package vectorat

import (
	"path/filepath"
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/storedata"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorbatch"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

func splitSpec() Spec {
	s := DefaultSpec()
	s.StorePairEntries, s.StoreAddressEntries, s.StoreDataEntries = 1, 2, 2
	return s
}

func splitRequest(c *Comp, va uint64) (header, data messaging.Msg) {
	id := c.NewID()
	member := messaging.Msg{ID: c.NewID(), Src: "ROB.Bottom", Dst: c.Ports.Top.AsRemote(),
		Payload: memprotocol.WriteReq{PID: 1, Address: va}}
	sectors := [][]vectorcacheprotocol.StoreSector{{{ID: c.NewID(), Members: 1}}}
	header = vectorbatch.WithStoreSectors(vectorbatch.Request(c.NewID(), []messaging.Msg{member}), sectors, id)
	line := storedata.Line{Data: make([]byte, 128), DirtyMask: make([]bool, 128)}
	line.Data[3], line.DirtyMask[3] = 77, true
	data = messaging.Msg{ID: id, Src: "CU.StoreData", Dst: c.Ports.StoreData[0].AsRemote(),
		Payload: storedata.Batch{Lines: []storedata.Line{line}}}
	return header, data
}

func tickStoreAT(c *Comp, n int) {
	for range n {
		modelingtest.Tick(c)
	}
}

func TestStoreWaitsForPayloadBeforeLaterAliasingRead(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, splitSpec(), 8)
	h, d := splitRequest(c, 128)
	c.Ports.Top.Deliver(h)
	modelingtest.Tick(c)
	walk1 := outgoing(t, c.Ports.Translation)
	c.Ports.Top.Deliver(readGroup(c, 128))
	translatedReply(c, walk1, 0x200000)
	modelingtest.Tick(c)
	translatedReply(c, outgoing(t, c.Ports.Translation), 0x200000)
	modelingtest.Tick(c)
	_, issued := c.Ports.Bottom.PeekOutgoing()
	g.Expect(issued).To(gomega.BeFalse())

	c.Ports.StoreData[0].Deliver(d)
	tickStoreAT(c, 4)
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d.ID))
	w := outgoing(t, c.Ports.Bottom)
	write := w.Payload.(vectorcacheprotocol.SectorWriteReq).Write
	line := d.Payload.(storedata.Batch).Lines[0]
	g.Expect(write.Address).To(gomega.Equal(uint64(0x200080)))
	g.Expect(write.Data).To(gomega.Equal(line.Data))
	g.Expect(write.DirtyMask).To(gomega.Equal(line.DirtyMask))
	g.Expect(outgoing(t, c.Ports.Bottom).Payload).To(gomega.BeAssignableToTypeOf(memprotocol.ReadReq{}))
	_, retired := c.Ports.Top.PeekOutgoing()
	g.Expect(retired).To(gomega.BeFalse())
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: w.ID, Payload: memprotocol.WriteDoneRsp{}})
	modelingtest.Tick(c)
	g.Expect(outgoing(t, c.Ports.Top).RspTo).To(gomega.Equal(h.ID))
}

func TestEarlyStoreDataCheckpointAndFIFOPairing(t *testing.T) {
	g := gomega.NewWithT(t)
	s, c := testAT(t, splitSpec(), 8)
	h, d := splitRequest(c, 128)
	h2, d2 := splitRequest(c, 256)
	d2.Payload.(storedata.Batch).Lines[0].Data[3] = 99
	c.Ports.StoreData[0].Deliver(d)
	c.Ports.StoreData[0].Deliver(d2)
	tickStoreAT(c, 5)
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d.ID))
	g.Expect(c.State.StoreIngress.Early).To(gomega.HaveLen(1))
	g.Expect(c.State.StoreIngress.Assembly).To(gomega.HaveLen(1))
	_, acknowledged := c.Ports.StoreData[0].PeekOutgoing()
	g.Expect(acknowledged).To(gomega.BeFalse())
	path := filepath.Join(t.TempDir(), "split.zip")
	g.Expect(s.SaveCheckpoint(path)).To(gomega.Succeed())
	rs, restored := testAT(t, splitSpec(), 8)
	g.Expect(rs.LoadCheckpoint(path)).To(gomega.Succeed())
	restored.Ports.Top.Deliver(h)
	restored.Ports.Top.Deliver(h2)
	tickStoreAT(restored, 2)
	g.Expect(outgoing(t, restored.Ports.StoreData[0]).RspTo).To(gomega.Equal(d2.ID))
	for range 2 {
		translatedReply(restored, outgoing(t, restored.Ports.Translation), 0x200000)
	}
	modelingtest.Tick(restored)
	for _, value := range []byte{77, 99} {
		write := outgoing(t, restored.Ports.Bottom).Payload.(vectorcacheprotocol.SectorWriteReq).Write
		g.Expect(write.Data[3]).To(gomega.Equal(value))
	}
}

func TestHoldBeforePayloadRetranslatesSplitStore(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, splitSpec(), 8)
	h, d := splitRequest(c, 128)
	c.Ports.Top.Deliver(h)
	modelingtest.Tick(c)
	translatedReply(c, outgoing(t, c.Ports.Translation), 0x200000)
	modelingtest.Tick(c)
	hold := control(c, memcontrolprotocol.CmdHold)
	c.Ports.StoreData[0].Deliver(d)
	tickStoreAT(c, 4)
	g.Expect(outgoing(t, c.Ports.Control).RspTo).To(gomega.Equal(hold.ID))
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d.ID))
	_, issued := c.Ports.Bottom.PeekOutgoing()
	g.Expect(issued).To(gomega.BeFalse())
	control(c, memcontrolprotocol.CmdRelease)
	modelingtest.Tick(c)
	translatedReply(c, outgoing(t, c.Ports.Translation), 0x400000)
	modelingtest.Tick(c)
	write := outgoing(t, c.Ports.Bottom).Payload.(vectorcacheprotocol.SectorWriteReq).Write
	g.Expect(write.Address).To(gomega.Equal(uint64(0x400080)))
	g.Expect(write.Data[3]).To(gomega.Equal(byte(77)))
}

func TestResetDropsLateHalfOfSplitStore(t *testing.T) {
	for _, first := range []string{"address", "data"} {
		t.Run(first, func(t *testing.T) {
			g := gomega.NewWithT(t)
			_, c := testAT(t, splitSpec(), 8)
			h, d := splitRequest(c, 128)
			if first == "address" {
				c.Ports.Top.Deliver(h)
			} else {
				c.Ports.StoreData[0].Deliver(d)
			}
			modelingtest.Tick(c)
			control(c, memcontrolprotocol.CmdReset)
			modelingtest.Tick(c)
			if first == "address" {
				c.Ports.StoreData[0].Deliver(d)
			} else {
				c.Ports.Top.Deliver(h)
			}
			tickStoreAT(c, 5)
			g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d.ID))
			g.Expect(c.State.Groups).To(gomega.BeEmpty())
			g.Expect(c.State.StoreIngress.Assembly).To(gomega.BeEmpty())
			g.Expect(c.State.StoreIngress.Early).To(gomega.BeEmpty())
			_, wrote := c.Ports.Bottom.PeekOutgoing()
			g.Expect(wrote).To(gomega.BeFalse())
			newHeader, newData := splitRequest(c, 256)
			c.Ports.Top.Deliver(newHeader)
			c.Ports.StoreData[0].Deliver(newData)
			tickStoreAT(c, 4)
			g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(newData.ID))
			g.Expect(c.State.Groups).To(gomega.HaveLen(1))
			g.Expect(c.State.Groups[0].Slots[0].Req.Payload.(memprotocol.WriteReq).Data[3]).To(gomega.Equal(byte(77)))
		})
	}
}

// A drain retires an admitted header even when its bytes arrive later. The next
// data batch may already be on the link; its header is still upstream.
func TestDrainFinishesPairedStoreAndPreservesLaterInput(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, splitSpec(), 8)
	h, d := splitRequest(c, 128)
	nextHeader, nextData := splitRequest(c, 256)
	c.Ports.Top.Deliver(h)
	modelingtest.Tick(c)
	translatedReply(c, outgoing(t, c.Ports.Translation), 0x200000)
	drain := control(c, memcontrolprotocol.CmdDrain)
	c.Ports.StoreData[0].Deliver(d)
	c.Ports.StoreData[0].Deliver(nextData)
	tickStoreAT(c, 5)
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d.ID))
	_, prematurelyDrained := c.Ports.Control.PeekOutgoing()
	g.Expect(prematurelyDrained).To(gomega.BeFalse())
	w := outgoing(t, c.Ports.Bottom)
	c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: w.ID, Payload: memprotocol.WriteDoneRsp{}})
	tickStoreAT(c, 2)
	g.Expect(outgoing(t, c.Ports.Control).RspTo).To(gomega.Equal(drain.ID))
	_, accepted := c.Ports.StoreData[0].PeekOutgoing()
	g.Expect(accepted).To(gomega.BeFalse())
	c.Ports.Top.Deliver(nextHeader)
	control(c, memcontrolprotocol.CmdEnable)
	tickStoreAT(c, 4)
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(nextData.ID))
	g.Expect(c.State.Groups).To(gomega.HaveLen(1))
	g.Expect(c.State.Groups[0].PayloadID).To(gomega.BeZero())
}
