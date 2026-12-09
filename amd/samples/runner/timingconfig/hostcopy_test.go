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

// hostCopyRig is an MI300X with a client that plays a kernel at MALL channel
// 0 and the host at the DMA engine.
type hostCopyRig struct {
	t            *testing.T
	p            standaloneGPU
	mall         *writethrough.Comp
	engine       *dma.Comp
	kernel, host messaging.Port
}

func newHostCopyRig(t *testing.T) hostCopyRig {
	t.Helper()
	r := hostCopyRig{t: t, p: buildStandaloneGPU(t, "mi300x", 21, false, nil)}
	for _, component := range r.p.sim.Components() {
		switch c := component.(type) {
		case *writethrough.Comp:
			if strings.HasSuffix(c.Name(), ".IOD[0].HBM[0].MALL[0]") {
				r.mall = c
			}
		case *dma.Comp:
			r.engine = c
		}
	}
	client := pageTestClient{r.p.sim}
	bind := func(name string, target messaging.Port) messaging.Port {
		port := twowaybuffered.MakeBuilder().WithSimulation(r.p.sim).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 16, OutgoingCapacity: 16}).Build()
		client.BindPort(name, port)
		target.Connection().BindPort(port)
		return port
	}
	r.kernel = bind("Kernel", r.mall.Ports.Top)
	r.host = bind("Host", r.engine.Ports.ToCP)
	if err := r.p.sim.Initialize(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r hostCopyRig) request(src, dst messaging.Port, payload any) any {
	r.t.Helper()
	id := r.p.sim.NewID()
	dst.Deliver(messaging.Msg{ID: id, Src: src.AsRemote(), Dst: dst.AsRemote(), Payload: payload})
	if err := r.p.sim.Run(); err != nil {
		r.t.Fatal(err)
	}
	rsp, ok := src.RetrieveIncoming()
	if !ok || rsp.RspTo != id {
		r.t.Fatalf("no response to %T", payload)
	}
	return rsp.Payload
}

// resident reports which of the lines at the addresses the MALL holds.
func (r hostCopyRig) resident(addresses ...uint64) []bool {
	held := make([]bool, len(addresses))
	for i, address := range addresses {
		_, _, held[i] = r.mall.Spec.SetIndexing.Lookup(&r.mall.State.DirectoryState, r.mall.Spec.NumSets,
			1<<r.mall.Spec.Log2BlockSize, 0, address)
	}
	return held
}

// read is a kernel's read of the line at address, through the MALL.
func (r hostCopyRig) read(address uint64) []byte {
	r.t.Helper()
	rsp := r.request(r.kernel, r.mall.Ports.Top, memprotocol.ReadReq{Address: address, AccessByteSize: 64})
	return rsp.(memprotocol.DataReadyRsp).Data
}

// After a host copy in either direction the MALL of MI300X holds none of the
// lines that the copy touched: a kernel reads what the host wrote, from HBM.
// A line that the copy did not touch stays in the MALL. The model has the
// copy access HBM below the MALL.
func TestMI300XHostCopiesLeaveNoLineInTheMALL(t *testing.T) {
	r := newHostCopyRig(t)
	line := func(value byte) []byte { return bytes.Repeat([]byte{value}, 64) }
	// Channel 0 has the first stripe of 128 bytes, lines a and b, and every
	// 128th stripe after it.
	const a, b, c = uint64(deviceBytes), uint64(deviceBytes) + 64, uint64(deviceBytes) + 128*128
	for i, address := range []uint64{a, b, c} {
		r.request(r.kernel, r.mall.Ports.Top, memprotocol.WriteReq{Address: address, Data: line(byte(0x11 * (i + 1)))})
	}
	if held := r.resident(a, b, c); !slices.Equal(held, []bool{true, true, true}) {
		t.Fatalf("the MALL holds %v of the three lines that a kernel wrote", held)
	}

	// The host writes 100 bytes from the eleventh byte of line a.
	copied := bytes.Repeat([]byte{0xee}, 100)
	r.request(r.host, r.engine.Ports.ToCP, protocol.MemCopyH2DReq{SrcBuffer: copied, DstAddress: a + 10})
	if held := r.resident(a, b, c); !slices.Equal(held, []bool{false, false, true}) {
		t.Fatalf("after a host write of lines a and b the MALL holds %v of a, b and c; want only c", held)
	}
	want := slices.Concat(line(0x11)[:10], copied, line(0x22)[46:])
	if got := slices.Concat(r.read(a), r.read(b)); !bytes.Equal(got, want) {
		t.Fatalf("a kernel reads %x after the host write, want %x", got, want)
	}

	// The host reads line c.
	rsp := r.request(r.host, r.engine.Ports.ToCP, protocol.MemCopyD2HReq{SrcAddress: c, ByteSize: 64})
	if got := rsp.(protocol.MemCopyD2HRsp).Data; !bytes.Equal(got, line(0x33)) {
		t.Fatalf("the host reads %x, want the bytes of the kernel", got)
	}
	if held := r.resident(a, b, c); !slices.Equal(held, []bool{true, true, false}) {
		t.Fatalf("after a host read of line c the MALL holds %v of a, b and c; want a and b", held)
	}
	if got := r.read(c); !bytes.Equal(got, line(0x33)) {
		t.Fatalf("a kernel reads %x after the host read, want its bytes", got)
	}
}
