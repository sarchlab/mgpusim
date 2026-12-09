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

// hostCopyRig is an MI300X with one port that accesses the first MALL channel
// as the L2s do and one that requests host copies from the DMA engine.
type hostCopyRig struct {
	t            *testing.T
	p            standaloneGPU
	mall         *writethrough.Comp
	engine       *dma.Comp
	kernel, host messaging.Port
}

// Channel 0 has the first stripe of 128 bytes, lines a and b, and every
// 128th stripe after it.
const (
	hostCopyLineA = uint64(deviceBytes)
	hostCopyLineB = hostCopyLineA + 64
	hostCopyLineC = hostCopyLineA + 128*128
)

func newHostCopyRig(t *testing.T) *hostCopyRig {
	t.Helper()
	r := &hostCopyRig{t: t, p: buildStandaloneGPU(t, "mi300x", 21, false, nil)}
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
	if r.engine == nil || r.mall == nil {
		t.Fatal("missing DMA engine or MALL slice")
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

func (r *hostCopyRig) request(src, dst messaging.Port, payload any) any {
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

// resident tells whether the MALL channel holds the line at address.
func (r *hostCopyRig) resident(address uint64) bool {
	spec := r.mall.Spec
	_, _, hit := spec.SetIndexing.Lookup(&r.mall.State.DirectoryState, spec.NumSets, 1<<spec.Log2BlockSize, 0, address)
	return hit
}

// store and read access the MALL channel as a kernel does through an L2.
func (r *hostCopyRig) store(address uint64, data []byte) {
	r.t.Helper()
	r.request(r.kernel, r.mall.Ports.Top, memprotocol.WriteReq{Address: address, Data: data})
}

func (r *hostCopyRig) read(address uint64) []byte {
	r.t.Helper()
	req := memprotocol.ReadReq{Address: address, AccessByteSize: 64}
	return r.request(r.kernel, r.mall.Ports.Top, req).(memprotocol.DataReadyRsp).Data
}

// upload and download are host copies to and from the device.
func (r *hostCopyRig) upload(address uint64, data []byte) {
	r.t.Helper()
	r.request(r.host, r.engine.Ports.ToCP, protocol.MemCopyH2DReq{SrcBuffer: data, DstAddress: address})
}

func (r *hostCopyRig) download(address, size uint64) []byte {
	r.t.Helper()
	req := protocol.MemCopyD2HReq{SrcAddress: address, ByteSize: size}
	return r.request(r.host, r.engine.Ports.ToCP, req).(protocol.MemCopyD2HRsp).Data
}

func hostCopyLine(value byte) []byte { return bytes.Repeat([]byte{value}, 64) }

func TestMI300XHostWriteEvicts(t *testing.T) {
	r := newHostCopyRig(t)
	const a, b, c = hostCopyLineA, hostCopyLineB, hostCopyLineC
	for i, address := range []uint64{a, b, c} {
		r.store(address, hostCopyLine(byte(0x11*(i+1))))
	}
	if !r.resident(a) || !r.resident(b) || !r.resident(c) {
		t.Fatal("the MALL does not hold the lines that a kernel wrote")
	}

	// The host writes 100 bytes from the eleventh byte of line a.
	copied := bytes.Repeat([]byte{0xee}, 100)
	r.upload(a+10, copied)
	if r.resident(a) || r.resident(b) || !r.resident(c) {
		t.Fatalf("after a host write of lines a and b the MALL holds a: %v, b: %v, c: %v; want only c",
			r.resident(a), r.resident(b), r.resident(c))
	}
	want := slices.Concat(hostCopyLine(0x11)[:10], copied, hostCopyLine(0x22)[46:])
	if got := slices.Concat(r.read(a), r.read(b)); !bytes.Equal(got, want) {
		t.Fatalf("a kernel reads %x after the host write, want %x", got, want)
	}

	const cold = c + 64
	r.upload(cold, hostCopyLine(0x44))
	if r.resident(cold) {
		t.Fatal("a host write miss allocated a MALL line")
	}
	if got := r.read(cold); !bytes.Equal(got, hostCopyLine(0x44)) {
		t.Fatalf("cold line after host write = %x", got)
	}
}

// The MALL treats only the writes of a host copy differently. A kernel's
// write still brings its line in, a write of part of a line that the host
// wrote included, and a copy to the host reads through the MALL, which keeps
// the lines that it has and takes in the others.
func TestMI300XHostCopyChangesNoOtherMALLAccess(t *testing.T) {
	r := newHostCopyRig(t)
	const partial, unread = hostCopyLineA, hostCopyLineB
	r.store(hostCopyLineC, hostCopyLine(0x33))
	r.upload(partial, bytes.Repeat([]byte{0x55}, 128))
	r.store(partial+8, []byte{1, 2, 3, 4})
	if !r.resident(partial) || r.resident(unread) {
		t.Fatalf("after a kernel write to the first of two lines that the host wrote the MALL holds the first: %v, "+
			"the second: %v; want only the first", r.resident(partial), r.resident(unread))
	}

	want := slices.Concat(hostCopyLine(0x55)[:8], []byte{1, 2, 3, 4}, hostCopyLine(0x55)[12:], hostCopyLine(0x55))
	if got := r.download(partial, 128); !bytes.Equal(got, want) {
		t.Fatalf("the host reads %x back, want %x", got, want)
	}
	if !r.resident(partial) || !r.resident(unread) || !r.resident(hostCopyLineC) {
		t.Fatalf("after a copy to the host the MALL holds the line it had: %v, the line it read from memory: %v, "+
			"an untouched line: %v; want all three", r.resident(partial), r.resident(unread), r.resident(hostCopyLineC))
	}
}
