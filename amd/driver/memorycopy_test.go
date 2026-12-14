package driver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// mustPanicWith runs a Driver tick and checks every part of the panic message.
func mustPanicWith(t *testing.T, f *fixture, parts ...string) {
	t.Helper()

	defer func() {
		t.Helper()

		got := fmt.Sprint(recover())
		for _, part := range parts {
			if !strings.Contains(got, part) {
				t.Fatalf("panic %q does not name %q", got, part)
			}
		}
	}()

	tickDriver(f.c)
}

func (f *fixture) enqueueCopy(direction protocol.HostCopyDirection, host, device gpuruntime.Ptr, size int) {
	if direction == protocol.HostToDevice {
		f.r.EnqueueMemCopyH2D(f.q, device, host, size)
	} else {
		f.r.EnqueueMemCopyD2H(f.q, host, device, size)
	}
}

func (f *fixture) pagePAddr(addr gpuruntime.Ptr) uint64 {
	page, _ := f.p.Find(f.r.QueuePID(f.q), uint64(addr))
	return page.PAddr + uint64(addr) - page.VAddr
}

// A copy names the wrong kind of memory on either side: each direction, timed
// and magic, panics with the direction, addresses, and actual owner.
func TestHostCopyOfTheWrongOwnerPanics(t *testing.T) {
	for _, magic := range []bool{false, true} {
		for _, direction := range []protocol.HostCopyDirection{protocol.HostToDevice, protocol.DeviceToHost} {
			t.Run(fmt.Sprintf("magic=%v/%s/host-side-on-a-GPU", magic, direction), func(t *testing.T) {
				f := newConfiguredFixture(t, false, func(s *Spec) { s.UseMagicMemoryCopy = magic })
				device := f.r.AllocateMemory(f.ctx, 64)
				other := f.r.AllocateMemory(f.ctx, 64)
				f.enqueueCopy(direction, other, device, 8)
				mustPanicWith(t, f, string(direction), fmt.Sprintf("%#x", uint64(other)),
					fmt.Sprintf("%#x", f.pagePAddr(other)), "device 1", "not on the CPU")
			})

			t.Run(fmt.Sprintf("magic=%v/%s/device-side-on-the-CPU", magic, direction), func(t *testing.T) {
				f := newConfiguredFixture(t, false, func(s *Spec) { s.UseMagicMemoryCopy = magic })
				host := f.r.AllocateHostBuffer(f.q, 64)
				other := f.r.AllocateHostBuffer(f.q, 64)
				f.enqueueCopy(direction, host.Address, other.Address, 8)
				mustPanicWith(t, f, string(direction), fmt.Sprintf("%#x", uint64(other.Address)),
					fmt.Sprintf("%#x", f.pagePAddr(other.Address)), "device 0", "not on a GPU")
			})

			t.Run(fmt.Sprintf("magic=%v/%s/range-crosses-onto-the-CPU", magic, direction), func(t *testing.T) {
				f := newConfiguredFixture(t, false, func(s *Spec) { s.UseMagicMemoryCopy = magic })
				host := f.r.AllocateHostBuffer(f.q, 3*4096)
				gpuFrame := f.pagePAddr(f.r.AllocateMemory(f.ctx, 4096))
				cpuFrame := f.pagePAddr(host.Address)
				pid := f.r.QueuePID(f.q)
				const device = uint64(0x300000000)
				f.p.Insert(vm.Page{PID: pid, VAddr: device, PAddr: gpuFrame, PageSize: 4096, Valid: true})
				f.p.Insert(vm.Page{PID: pid, VAddr: device + 4096, PAddr: cpuFrame, PageSize: 4096, Valid: true})

				f.enqueueCopy(direction, host.Address, gpuruntime.Ptr(device+4000), 200)
				mustPanicWith(t, f, string(direction), fmt.Sprintf("%#x", device+4096),
					fmt.Sprintf("%#x", cpuFrame), "not on a GPU")
			})
		}
	}
}

// A copy of no bytes checks no address, whatever it names.
func TestHostCopyOfNoBytesChecksNoAddress(t *testing.T) {
	for _, magic := range []bool{false, true} {
		for _, direction := range []protocol.HostCopyDirection{protocol.HostToDevice, protocol.DeviceToHost} {
			t.Run(fmt.Sprintf("magic=%v/%s", magic, direction), func(t *testing.T) {
				f := newConfiguredFixture(t, false, func(s *Spec) { s.UseMagicMemoryCopy = magic })
				host := f.r.AllocateHostBuffer(f.q, 8)
				f.enqueueCopy(direction, 0xdead000, host.Address, 0)
				tickDriver(f.c)

				if f.r.Unfinished()[0] != 0 || len(f.c.State.RequestsToSend) != 0 {
					t.Fatal("the copy of no bytes did not finish at once")
				}
			})
		}
	}
}

// Each piece stays within a page on both sides, whose boundaries differ, and
// goes to the GPU that owns its device page.
func TestHostCopySplitsAtThePagesOfBothSidesAndRoutesByDevicePage(t *testing.T) {
	f := newFixture(t, false)
	host := f.r.AllocateHostBuffer(f.q, 3*4096)
	f.r.SelectGPU(f.ctx, 1)
	first := f.pagePAddr(f.r.AllocateMemory(f.ctx, 4096))
	f.r.SelectGPU(f.ctx, 2)
	second := f.pagePAddr(f.r.AllocateMemory(f.ctx, 4096))
	pid := f.r.QueuePID(f.q)
	const device = uint64(0x300000000)
	f.p.Insert(vm.Page{PID: pid, VAddr: device, PAddr: first, PageSize: 4096, Valid: true})
	f.p.Insert(vm.Page{PID: pid, VAddr: device + 4096, PAddr: second, PageSize: 4096, Valid: true})

	// Host pages end 96 bytes in, device pages 1000 bytes in.
	hostStart := host.Address + 4000
	f.r.EnqueueMemCopyH2D(f.q, gpuruntime.Ptr(device+3096), hostStart, 2000)
	tickDriver(f.c)

	want := []struct {
		gpu  string
		host uint64
		dev  uint64
		size uint64
	}{
		{"GPU[1]", f.pagePAddr(hostStart), first + 3096, 96},
		{"GPU[1]", f.pagePAddr(hostStart + 96), first + 3192, 904},
		{"GPU[2]", f.pagePAddr(hostStart + 1000), second, 1000},
	}

	reqs := f.c.State.Executing[0].Requests
	if len(reqs) != len(want) {
		t.Fatalf("%d pieces, want %d", len(reqs), len(want))
	}

	for i, w := range want {
		got := reqs[i].Payload.(protocol.HostCopyReq)
		if !strings.HasPrefix(string(reqs[i].Dst), w.gpu) || got.HostAddress != w.host ||
			got.DeviceAddress != w.dev || got.ByteSize != w.size {
			t.Fatalf("piece %d: %s %+v, want %+v", i, reqs[i].Dst, got, w)
		}
	}
}

// The Driver keeps at most MaxHostCopyPiecesPerGPU pieces at a GPU, and sends
// the next as answers arrive.
func TestHostCopyPiecesWaitForTheLimitOfTheGPU(t *testing.T) {
	f := newConfiguredFixture(t, false, func(s *Spec) { s.MaxHostCopyPiecesPerGPU = 2 })
	device := f.r.AllocateMemory(f.ctx, 5*4096)
	host := f.r.AllocateHostBuffer(f.q, 5*4096)
	f.r.EnqueueMemCopyH2D(f.q, device, host.Address, 5*4096)
	tickDriver(f.c)

	for left := 5; left > 0; left-- {
		e := &f.c.State.Executing[0]
		if want := min(left, 2); len(e.Requests) != want || len(e.PendingPieces) != left-want {
			t.Fatalf("%d pieces left: %d sent, %d waiting", left, len(e.Requests), len(e.PendingPieces))
		}

		f.reply(e.Requests[0], protocol.GeneralRsp{})
	}

	if f.r.Unfinished()[0] != 0 || len(f.c.State.Executing) != 0 {
		t.Fatal("the copy did not finish")
	}
}
