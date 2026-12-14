package timingconfig

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// Reuse both host addresses across CPU writes. Exercise the byte tail, both
// sides of the measured dispatch cutoff and a full workgroup boundary.
func TestMI300XHostCopyDispatchAndReuse(t *testing.T) {
	p := buildMigrationPlatform(t, "mi300x", func(b Builder) Builder { return b.WithNumGPUs(1) })
	r := p.driver.Resources.Runtime
	ctx := r.Init()
	q := r.CreateCommandQueue(ctx)
	const n = 16385
	src, dst := r.AllocateHostBuffer(q, n), r.AllocateHostBuffer(q, n)
	dev := r.AllocateMemory(ctx, n)
	var launches []protocol.LaunchKernelReq
	p.driver.Ports.GPU.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		if h.Pos != messaging.HookPosPortMsgSend {
			return
		}
		if req, ok := h.Item.(messaging.Msg).Payload.(protocol.LaunchKernelReq); ok {
			launches = append(launches, req)
		}
	}})
	for i, size := range []int{16384, 16384, 16385, 259, 1} {
		launches = nil
		in := make([]byte, n)
		for j := range in {
			in[j] = byte(1 + 17*j + i)
		}
		if err := r.WriteHost(src, in); err != nil {
			t.Fatal(err)
		}
		if err := r.WriteHost(dst, make([]byte, n)); err != nil {
			t.Fatal(err)
		}
		r.EnqueueMemCopyH2D(q, dev, src.Address, size)
		r.EnqueueMemCopyD2H(q, dst.Address, dev, size)
		p.driver.TickLater()
		if err := p.sim.Run(); err != nil {
			t.Fatal(err)
		}
		if r.Unfinished()[0] != 0 {
			t.Fatalf("size %d stalled", size)
		}
		out := make([]byte, n)
		if err := r.ReadHost(dst, out); err != nil {
			t.Fatal(err)
		}
		clear(in[size:])
		if !bytes.Equal(in, out) {
			t.Fatalf("size %d: got %x, want %x", size, out[:20], in[:20])
		}
		checkCopyGeometry(t, launches, size)
	}
}

func TestHostCopyPreservesNeighborAndUnrelatedLines(t *testing.T) {
	r := newXCDReleaseRig(t)
	const addr, hot = sliceZeroFrame, sliceZeroFrame + 128
	for die := range r.cache {
		r.read(t, die, addr)
		r.read(t, die, hot)
	}
	r.write(t, 0, addr, 0xa1)
	cp := r.p.gpu.CommandProcessorPort
	r.request(t, r.dispatch, cp, protocol.FlushReq{Address: addr + 1, ByteSize: 1})
	for die := range r.cache {
		if r.resident(die, addr) || !r.resident(die, hot) {
			t.Fatalf("XCD %d invalidation not selective", die)
		}
	}
	r.p.driver.Resources.GlobalStorage.Write(512, []byte{0xb2})
	r.request(t, r.dispatch, cp, protocol.HostCopyReq{
		Direction: protocol.HostToDevice, HostAddress: 512, DeviceAddress: addr + 1, ByteSize: 1})
	if got := r.read(t, 0, addr); !bytes.Equal(got, []byte{0xa1, 0xb2}) {
		t.Fatalf("stale MALL line or lost dirty neighbor: %x", got)
	}
	r.request(t, r.dispatch, cp, protocol.FlushReq{Address: addr, ByteSize: 1, ReadOnly: true})
	if !r.resident(0, addr) {
		t.Fatal("readback discarded a clean line")
	}
}

func checkCopyGeometry(t *testing.T, launches []protocol.LaunchKernelReq, size int) {
	t.Helper()
	if size > 16384 {
		if len(launches) != 0 {
			t.Fatal("large copy dispatched a GPU kernel")
		}
		return
	}
	if len(launches) != 2 || !launches[0].InternalCopy || !launches[1].InternalCopy {
		t.Fatalf("size %d: %d internal launches", size, len(launches))
	}
	if size == 16384 && (launches[0].Packet.GridSizeX != 1024 || launches[0].Packet.WorkgroupSizeX != 512) {
		t.Fatal("incorrect copy geometry")
	}
}

// A single descriptor cannot describe a discontiguous virtual buffer. Cross
// differently aligned pages in each direction and check destination guards.
func TestMoverAcrossUnalignedPages(t *testing.T) {
	for _, gpu := range []string{"mi300x", "r9nano", "waferscale"} {
		t.Run(gpu, func(t *testing.T) {
			p := buildMigrationPlatform(t, gpu, func(b Builder) Builder {
				if gpu == "waferscale" {
					return b.WithWaferScaleMesh(3, 3)
				}
				return b.WithNumGPUs(1).WithHostCopyKernelMaxBytes(0)
			})
			r := p.driver.Resources.Runtime
			ctx := r.Init()
			if gpu == "waferscale" {
				r.SelectGPU(ctx, 8)
			}
			q := r.CreateCommandQueue(ctx)
			page := 1 << p.driver.Resources.PageTable.Log2PageSize()
			const n = 531
			src := r.AllocateHostBuffer(q, page+n)
			dst := r.AllocateHostBuffer(q, page+n)
			dev := r.AllocateMemory(ctx, uint64(page+n))
			in := make([]byte, page+n)
			for i := range in {
				in[i] = byte(i*7 + 13)
			}
			if err := r.WriteHost(src, in); err != nil {
				t.Fatal(err)
			}
			r.EnqueueMemCopyH2D(q, dev+gpuruntime.Ptr(page-99), src.Address+gpuruntime.Ptr(page-25), n)
			r.EnqueueMemCopyD2H(q, dst.Address+gpuruntime.Ptr(page-157), dev+gpuruntime.Ptr(page-99), n)
			p.driver.TickLater()
			if err := p.sim.Run(); err != nil {
				t.Fatal(err)
			}
			out := make([]byte, page+n)
			if err := r.ReadHost(dst, out); err != nil {
				t.Fatal(err)
			}
			want := make([]byte, page+n)
			copy(want[page-157:], in[page-25:page-25+n])
			if !bytes.Equal(want, out) || r.Unfinished()[0] != 0 {
				t.Fatal("unaligned page copy failed")
			}
		})
	}
}
