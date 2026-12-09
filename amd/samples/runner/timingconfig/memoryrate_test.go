package timingconfig

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/gpubuilder"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi300x"
	"github.com/sarchlab/mgpusim/v5/amd/timing/lineadapter"
)

// streamTimes builds an MI300X and reads the same 100 L2 lines of MALL
// channel 0 twice at the interface between the L2s and that channel, all
// requests of a pass at once. It returns the duration of each pass: the first
// reads the 200 64-byte lines from HBM, the second from the MALL.
func streamTimes(
	t *testing.T, configure func(gpubuilder.GPUBuilder) gpubuilder.GPUBuilder,
) (fromHBM, fromMALL float64) {
	t.Helper()
	p := buildStandaloneGPU(t, "mi300x", 21, false, configure)
	var channel *lineadapter.Comp
	for _, component := range p.sim.Components() {
		if component.Name() == "GPU[1].IOD[0].HBM[0].MALL[0].MALLInterface" {
			channel = component.(*lineadapter.Comp)
		}
	}
	reader := twowaybuffered.MakeBuilder().WithSimulation(p.sim).
		WithSpec(twowaybuffered.Spec{IncomingCapacity: 128, OutgoingCapacity: 128}).Build()
	pageTestClient{p.sim}.BindPort("Reader", reader)
	channel.Ports.Top.Connection().BindPort(reader)
	if err := p.sim.Initialize(); err != nil {
		t.Fatal(err)
	}
	pass := func() float64 {
		start := channel.CurrentTime()
		for line := uint64(0); line < 100; line++ {
			// The lines of a channel are 128 stripes of 128 bytes apart.
			channel.Ports.Top.Deliver(messaging.Msg{ID: p.sim.NewID(), Src: reader.AsRemote(),
				Dst:     channel.Ports.Top.AsRemote(),
				Payload: memprotocol.ReadReq{Address: deviceBytes + line*128*128, AccessByteSize: 128}})
		}
		if err := p.sim.Run(); err != nil {
			t.Fatal(err)
		}
		for answered := 0; answered < 100; answered++ {
			if _, ok := reader.RetrieveIncoming(); !ok {
				t.Fatalf("%d of 100 reads were answered", answered)
			}
		}
		return float64(channel.CurrentTime()-start) / 1000 // picoseconds
	}
	fromHBM = pass()
	return fromHBM, pass()
}

// A MALL channel answers a stream of reads at one 64-byte line every 1.55 ns.
// A stream of lines that the MALL does not hold comes from HBM at one line
// every 2.15 ns, and a line that replaces an unwritten line of the MALL
// waits 1.5 ns longer: every second line in the MALL that a GPU starts with.
func TestMI300XStreamsFromTheMALLAndFromHBMAtTheirRates(t *testing.T) {
	const fragments = 200
	warm, held := streamTimes(t, nil)
	empty, _ := streamTimes(t, func(b gpubuilder.GPUBuilder) gpubuilder.GPUBuilder {
		return b.(mi300x.Builder).WithMALLWriteBack(1500, 0)
	})
	t.Logf("200 lines: %.1f ns from the MALL, %.1f ns from HBM into an empty MALL, %.1f ns into the MALL of a new GPU",
		held, empty, warm)
	// The last line of a pass leaves its interface 199 turns after the first.
	// Beyond the turns a pass has the latency of one read, below 300 ns.
	for _, pass := range []struct {
		what        string
		got, atMost float64
		turns       float64
	}{
		{"from the MALL", held, 300, (fragments - 1) * 1.55},
		{"from HBM into an empty MALL", empty, 300, (fragments - 1) * 2.15},
	} {
		if pass.got < pass.turns || pass.got > pass.turns+pass.atMost {
			t.Errorf("200 lines %s took %.1f ns, want %.1f ns of turns and at most %.0f ns more", pass.what, pass.got,
				pass.turns, pass.atMost)
		}
	}
	// 100 of the 200 lines replace an unwritten line.
	if extra := warm - empty; extra < 100*1.5-3 || extra > 100*1.5+3 {
		t.Errorf("replacing the lines of a new GPU took %.1f ns longer, want 150 ns", extra)
	}
}
