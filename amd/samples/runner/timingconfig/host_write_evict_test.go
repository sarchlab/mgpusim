package timingconfig

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/dma"
)

func TestMI300XHostWriteEvicts(t *testing.T) {
	p := buildStandaloneGPU(t, "mi300x", 21, false, nil)
	var mall *writethrough.Comp
	var engine *dma.Comp
	for _, component := range p.sim.Components() {
		switch c := component.(type) {
		case *writethrough.Comp:
			if strings.HasSuffix(c.Name(), ".IOD[0].HBM[0].MALL[0]") {
				mall = c
			}
		case *dma.Comp:
			engine = c
		}
	}
	if engine == nil || mall == nil {
		t.Fatal("missing DMA engine or MALL slice")
	}
	client := pageTestClient{p.sim}
	bind := func(name string, target messaging.Port) messaging.Port {
		port := twowaybuffered.MakeBuilder().WithSimulation(p.sim).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 16, OutgoingCapacity: 16}).Build()
		client.BindPort(name, port)
		target.Connection().BindPort(port)
		return port
	}
	kernel := bind("Kernel", mall.Ports.Top)
	host := bind("Host", engine.Ports.ToCP)
	if err := p.sim.Initialize(); err != nil {
		t.Fatal(err)
	}
	request := func(src, dst messaging.Port, payload any) any {
		t.Helper()
		id := p.sim.NewID()
		dst.Deliver(messaging.Msg{ID: id, Src: src.AsRemote(), Dst: dst.AsRemote(), Payload: payload})
		if err := p.sim.Run(); err != nil {
			t.Fatal(err)
		}
		rsp, ok := src.RetrieveIncoming()
		if !ok || rsp.RspTo != id {
			t.Fatalf("no response to %T", payload)
		}
		return rsp.Payload
	}
	resident := func(address uint64) bool {
		_, _, hit := mall.Spec.SetIndexing.Lookup(&mall.State.DirectoryState, mall.Spec.NumSets,
			1<<mall.Spec.Log2BlockSize, 0, address)
		return hit
	}
	line := func(value byte) []byte { return bytes.Repeat([]byte{value}, 64) }
	read := func(address uint64) []byte {
		return request(kernel, mall.Ports.Top, memprotocol.ReadReq{Address: address, AccessByteSize: 64}).(memprotocol.DataReadyRsp).Data
	}

	// Channel 0 has the first stripe of 128 bytes, lines a and b, and every
	// 128th stripe after it.
	const a, b, c = uint64(deviceBytes), uint64(deviceBytes) + 64, uint64(deviceBytes) + 128*128
	for i, address := range []uint64{a, b, c} {
		request(kernel, mall.Ports.Top, memprotocol.WriteReq{Address: address, Data: line(byte(0x11 * (i + 1)))})
	}
	if !resident(a) || !resident(b) || !resident(c) {
		t.Fatal("the MALL does not hold the lines that a kernel wrote")
	}

	// The host writes 100 bytes from the eleventh byte of line a.
	copied := bytes.Repeat([]byte{0xee}, 100)
	request(host, engine.Ports.ToCP, protocol.MemCopyH2DReq{SrcBuffer: copied, DstAddress: a + 10})
	if resident(a) || resident(b) || !resident(c) {
		t.Fatalf("after a host write of lines a and b the MALL holds a: %v, b: %v, c: %v; want only c",
			resident(a), resident(b), resident(c))
	}
	want := slices.Concat(line(0x11)[:10], copied, line(0x22)[46:])
	if got := slices.Concat(read(a), read(b)); !bytes.Equal(got, want) {
		t.Fatalf("a kernel reads %x after the host write, want %x", got, want)
	}

	const cold = c + 64
	request(host, engine.Ports.ToCP, protocol.MemCopyH2DReq{SrcBuffer: line(0x44), DstAddress: cold})
	if resident(cold) {
		t.Fatal("a host write miss allocated a MALL line")
	}
	if got := read(cold); !bytes.Equal(got, line(0x44)) {
		t.Fatalf("cold line after host write = %x", got)
	}
}
