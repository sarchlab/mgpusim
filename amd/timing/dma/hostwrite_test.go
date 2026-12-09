package dma

import (
	"reflect"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// hostWrites records the host-to-device copies an engine reports.
type hostWrites [][2]uint64

func (h *hostWrites) HostWrote(address, length uint64) { *h = append(*h, [2]uint64{address, length}) }

func TestHostToDeviceCopiesAreReported(t *testing.T) {
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() { _ = s.Terminate() })
	spec := DefaultSpec()
	spec.LocalDataSource = mem.AddressMapper{Destinations: []messaging.RemotePort{"MALL.Top"}}
	var seen hostWrites
	c := MakeBuilder().WithSimulation(s).WithSpec(spec).WithResources(Resources{HostWrites: &seen}).Build("DMA")
	link := direct.NewConnection("Link", s, spec.Freq)
	for _, name := range []string{"ToCP", "ToMem"} {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 4, OutgoingCapacity: 4}).Build()
		c.BindPort(name, p)
		link.BindPort(p)
	}
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}

	// A copy to the device of 100 bytes at 4000, then a copy from the device.
	c.Ports.ToCP.Deliver(messaging.Msg{ID: c.NewID(), Src: "CP.ToDMA",
		Payload: protocol.MemCopyH2DReq{SrcBuffer: make([]byte, 100), DstAddress: 4000}})
	modelingtest.Tick(c)
	c.Ports.ToCP.Deliver(messaging.Msg{ID: c.NewID(), Src: "CP.ToDMA",
		Payload: protocol.MemCopyD2HReq{SrcAddress: 8192, ByteSize: 64}})
	modelingtest.Tick(c)

	if want := (hostWrites{{4000, 100}}); !reflect.DeepEqual(seen, want) {
		t.Fatalf("reported host copies %v, want %v", seen, want)
	}
}
