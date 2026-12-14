package vectorat

import (
	"testing"

	"github.com/onsi/gomega"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/storedata"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// Manual ticks do not advance time, so these tests leave the bank latency at zero.
func serialSpec() Spec {
	s := splitSpec()
	s.StoreDataSerial, s.StoreLanesPerBeat = true, 4
	return s
}

func withLanes(d messaging.Msg, lanes int) messaging.Msg {
	b := d.Payload.(storedata.Batch)
	b.Lanes = lanes
	d.Payload = b
	return d
}

func translateHead(t *testing.T, c *Comp, h messaging.Msg) {
	t.Helper()
	c.Ports.Top.Deliver(h)
	modelingtest.Tick(c)
	translatedReply(c, outgoing(t, c.Ports.Translation), 0x200000)
	modelingtest.Tick(c)
}

// The payload is acknowledged when it enters the queue. Its sixteen lanes take
// four beats before the bytes join their address and leave for L1.
func TestSerialStoreDataTakesABeatPerFourLanes(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, serialSpec(), 8)
	h, d := splitRequest(c, 128)
	translateHead(t, c, h)
	c.Ports.StoreData[0].Deliver(withLanes(d, 16))
	modelingtest.Tick(c) // admission; the banks see the payload on the next edge
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d.ID))
	for range 3 {
		modelingtest.Tick(c)
		_, issued := c.Ports.Bottom.PeekOutgoing()
		g.Expect(issued).To(gomega.BeFalse())
	}
	modelingtest.Tick(c)
	write := outgoing(t, c.Ports.Bottom).Payload.(vectorcacheprotocol.SectorWriteReq).Write
	g.Expect(write.Address).To(gomega.Equal(uint64(0x200080)))
	g.Expect(write.Data[3]).To(gomega.Equal(byte(77)))
	g.Expect(c.State.StoreIngress.Assembly).To(gomega.BeEmpty())
}

// Two lines at one dword position take two beats, one payload at a time, and
// a full queue holds the next payload at the data input.
func TestSerialStoreDataQueuesInOrderAndStallsWhenFull(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, serialSpec(), 8)
	_, d1 := splitRequest(c, 128)
	_, d2 := splitRequest(c, 256)
	_, d3 := splitRequest(c, 384)
	for _, d := range []messaging.Msg{d1, d2, d3} {
		c.Ports.StoreData[0].Deliver(d)
	}
	tickStoreAT(c, 4)
	// No address has arrived: both entries wait, already acknowledged, in order.
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d1.ID))
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d2.ID))
	_, third := c.Ports.StoreData[0].PeekOutgoing()
	g.Expect(third).To(gomega.BeFalse())
	g.Expect(c.State.StoreIngress.Assembly).To(gomega.HaveLen(2))
	g.Expect(c.State.StoreIngress.Stalled).To(gomega.BeTrue())

	a := newAssembly(messaging.Msg{Payload: storedata.Batch{Lines: []storedata.Line{
		d1.Payload.(storedata.Batch).Lines[0], d2.Payload.(storedata.Batch).Lines[0]}}}, c.Spec.Log2LineSize)
	g.Expect(a.Banks[0]).To(gomega.Equal(2))
}

func TestSerialHoldBeforePayloadRetranslatesSplitStore(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, serialSpec(), 8)
	h, d := splitRequest(c, 128)
	translateHead(t, c, h)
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
	tickStoreAT(c, 3)
	write := outgoing(t, c.Ports.Bottom).Payload.(vectorcacheprotocol.SectorWriteReq).Write
	g.Expect(write.Address).To(gomega.Equal(uint64(0x400080)))
	g.Expect(write.Data[3]).To(gomega.Equal(byte(77)))
}

func TestSerialResetDropsLateHalfOfSplitStore(t *testing.T) {
	for _, first := range []string{"address", "data"} {
		t.Run(first, func(t *testing.T) {
			g := gomega.NewWithT(t)
			_, c := testAT(t, serialSpec(), 8)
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
				outgoing(t, c.Ports.Translation) // the discarded batch's lookup
				c.Ports.StoreData[0].Deliver(d)
			} else {
				c.Ports.Top.Deliver(h)
			}
			tickStoreAT(c, 5)
			g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(d.ID))
			_, twice := c.Ports.StoreData[0].PeekOutgoing()
			g.Expect(twice).To(gomega.BeFalse())
			g.Expect(c.State.Groups).To(gomega.BeEmpty())
			g.Expect(c.State.StoreIngress.Assembly).To(gomega.BeEmpty())
			_, wrote := c.Ports.Bottom.PeekOutgoing()
			g.Expect(wrote).To(gomega.BeFalse())
			newHeader, newData := splitRequest(c, 256)
			c.Ports.Top.Deliver(newHeader)
			c.Ports.StoreData[0].Deliver(newData)
			tickStoreAT(c, 2)
			translatedReply(c, outgoing(t, c.Ports.Translation), 0x200000)
			tickStoreAT(c, 3)
			g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(newData.ID))
			write := outgoing(t, c.Ports.Bottom).Payload.(vectorcacheprotocol.SectorWriteReq).Write
			g.Expect(write.Data[3]).To(gomega.Equal(byte(77)))
		})
	}
}

func TestSerialDrainFinishesPairedStoreAndPreservesLaterInput(t *testing.T) {
	g := gomega.NewWithT(t)
	_, c := testAT(t, serialSpec(), 8)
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
	tickStoreAT(c, 2)
	translatedReply(c, outgoing(t, c.Ports.Translation), 0x200000)
	tickStoreAT(c, 3)
	g.Expect(outgoing(t, c.Ports.StoreData[0]).RspTo).To(gomega.Equal(nextData.ID))
	g.Expect(c.State.Groups).To(gomega.HaveLen(1))
	g.Expect(c.State.Groups[0].PayloadID).To(gomega.BeZero())
}
