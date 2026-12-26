package driver

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// noopConn leaves outgoing messages available to protocol assertions.
type noopConn struct{ hooking.HookableBase }

func (c *noopConn) Name() string                   { return "NoopConn" }
func (c *noopConn) BindPort(p messaging.Port)      { p.BindConnection(c) }
func (c *noopConn) Unplug(messaging.Port)          {}
func (c *noopConn) NotifyAvailable(messaging.Port) {}
func (c *noopConn) NotifySend(messaging.Port)      {}

type fixture struct {
	s    *sim.Simulation
	c    *Comp
	r    *gpuruntime.Runtime
	ctx  gpuruntime.Context
	q    gpuruntime.CommandQueue
	p    *vm.PageTable
	port messaging.Port
	pm   messaging.Port
	pn   messaging.Port
}

func newFixture(t *testing.T, mixed bool) *fixture {
	t.Helper()
	return newConfiguredFixture(t, mixed, func(*Spec) {})
}
func newConfiguredFixture(t *testing.T, mixed bool, configure func(*Spec)) *fixture {
	t.Helper()
	return newRuntimeConfiguredFixture(t, mixed, configure, func(*gpuruntime.RuntimeSpec) {})
}
func newRuntimeConfiguredFixture(
	t *testing.T, mixed bool, configure func(*Spec), configureRuntime func(*gpuruntime.RuntimeSpec),
) *fixture {
	t.Helper()
	return newFixtureWithSimulation(t, mixed, configure, configureRuntime, sim.MakeBuilder())
}

func newFixtureWithSimulation(t *testing.T, mixed bool, configure func(*Spec),
	configureRuntime func(*gpuruntime.RuntimeSpec), builder sim.Builder,
) *fixture {
	t.Helper()
	f := &fixture{s: builder.Build()}
	pageBits := uint64(12)
	if mixed {
		pageBits = 11
	}
	f.p = vm.NewPageTable(pageBits)
	spec := DefaultSpec()
	runtimeSpec := gpuruntime.DefaultRuntimeSpec()
	runtimeSpec.Log2PageSize = pageBits
	for i := 0; i < 2; i++ {
		spec.GPUs = append(spec.GPUs, messaging.RemotePort(fmt.Sprintf("GPU[%d].CommandProcessor", i+1)))
		spec.MigrationAgents = append(spec.MigrationAgents,
			messaging.RemotePort(fmt.Sprintf("GPU[%d].CommandProcessor.PageMigration", i+1)))
		runtimeSpec.Devices = append(runtimeSpec.Devices, gpuruntime.DeviceProperties{CUCount: 4, DRAMSize: 4 * mem.GB})
	}
	configure(&spec)
	configureRuntime(&runtimeSpec)
	// The CPU and every GPU have 4 GB.
	capacity := uint64(len(runtimeSpec.Devices)+1) * 4 * mem.GB
	storage := mem.MakeStorageBuilder().WithSimulation(f.s).WithCapacity(capacity).Build("GlobalStorage")
	f.r = gpuruntime.NewRuntime(f.s, "Runtime", runtimeSpec, f.p, storage)
	f.c = MakeBuilder().WithSimulation(f.s).WithSpec(spec).WithResources(Resources{
		Runtime:       f.r,
		GlobalStorage: storage,
		PageTable:     f.p,
	}).Build("Driver")
	f.port = twowaybuffered.MakeBuilder().WithSimulation(f.s).WithSpec(twowaybuffered.Spec{
		IncomingCapacity: 16,
		OutgoingCapacity: 16,
	}).Build()
	f.c.BindPort(GPUPortName, f.port)
	(&noopConn{}).BindPort(f.port)
	f.pm = twowaybuffered.MakeBuilder().WithSimulation(f.s).WithSpec(twowaybuffered.Spec{
		IncomingCapacity: 1024,
		OutgoingCapacity: 1024,
	}).Build()
	f.c.BindPort(PageMigrationPortName, f.pm)
	(&noopConn{}).BindPort(f.pm)
	f.pn = twowaybuffered.MakeBuilder().WithSimulation(f.s).WithSpec(twowaybuffered.Spec{
		IncomingCapacity: 64,
		OutgoingCapacity: 1,
	}).Build()
	f.c.BindPort(MigrationNotificationPortName, f.pn)
	(&noopConn{}).BindPort(f.pn)
	f.bindDetailedPorts(spec)
	if err := f.s.Initialize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	f.ctx = f.r.Init()
	f.q = f.r.CreateCommandQueue(f.ctx)
	return f
}
func (f *fixture) bindDetailedPorts(spec Spec) {
	if len(spec.PageTables) > 0 {
		for _, name := range []string{"PageFault[0]", "PageTable[0]"} {
			port := twowaybuffered.MakeBuilder().WithSimulation(f.s).WithSpec(twowaybuffered.Spec{
				IncomingCapacity: 16, OutgoingCapacity: 16,
			}).Build()
			f.c.BindPort(name, port)
			(&noopConn{}).BindPort(port)
		}
	}
}
func tickDriver(c *Comp) bool { return c.Middlewares.Execute.Tick() }
func (f *fixture) running(cmd gpuruntime.Command, reqs []messaging.Msg) gpuruntime.CommandID {
	id := f.enqueue(f.q, cmd)
	cmd, _ = f.r.TakeCommand(f.q)
	f.c.State.Executing = append(
		f.c.State.Executing,
		Execution{Queue: f.q, Command: cmd, Requests: append([]messaging.Msg(nil), reqs...)},
	)
	return id
}
func (f *fixture) request(payload any) messaging.Msg {
	return messaging.Msg{ID: f.c.NewID(), Src: f.port.AsRemote(), Dst: f.c.Spec.GPUs[0], Payload: payload}
}
func (f *fixture) reply(req messaging.Msg, payload any) {
	f.port.Deliver(messaging.Msg{ID: f.c.NewID(), RspTo: req.ID, Src: req.Dst, Dst: req.Src, Payload: payload})
	tickDriver(f.c)
}

//nolint:gocognit,funlen // Keep each recovery/protocol scenario with its complete assertions.
func TestCopyRequestPartitioning(t *testing.T) {
	for _, read := range []bool{false, true} {
		t.Run(fmt.Sprint("D2H=", read), func(t *testing.T) {
			f := newFixture(t, true)
			host := f.r.AllocateHostBuffer(f.q, 0x2200)
			sizes := []uint64{0x800, 0x800, 0x1000, 0x1000}
			gpuAddr := f.r.AllocateMemory(f.ctx, 0x3000)
			page, ok := f.p.Find(f.r.QueuePID(f.q), uint64(gpuAddr))
			if !ok {
				t.Fatal("GPU allocation missing")
			}
			v, p := uint64(0x200000000), page.PAddr
			for _, size := range sizes {
				f.p.Insert(vm.Page{PID: 1, VAddr: v, PAddr: p, PageSize: size, Valid: true})
				v += size
				p += size
			}
			if read {
				f.r.EnqueueMemCopyD2H(f.q, host.Address, gpuruntime.Ptr(0x200000100), 4)
			} else {
				f.r.EnqueueMemCopyH2D(f.q, gpuruntime.Ptr(0x200000100), host.Address, 0x2200)
			}
			for i := 0; i < 3; i++ {
				tickDriver(f.c)
			}
			if len(f.snapshot().Queues[f.q-1].Pending) != 0 || f.r.Unfinished()[0] != 1 || len(f.c.State.Executing) != 1 {
				t.Fatal("command did not transfer exactly once to Driver.State")
			}
			e := f.c.State.Executing[0]
			for _, req := range e.Requests {
				if req.Dst != f.c.Spec.GPUs[0] {
					t.Fatal("partition routed to wrong physical owner", req.Dst)
				}
			}
			if len(e.Requests) == 0 {
				t.Fatalf("requests: %+v", e)
			}
			total := uint64(0)
			for _, req := range e.Requests {
				p := req.Payload.(protocol.HostCopyReq)
				total += p.ByteSize
				if req.TrafficBytes != protocol.HostCopyReqBytes {
					t.Fatalf("copy descriptor traffic=%d", req.TrafficBytes)
				}
			}
			if read && total != 4 || !read && total != 0x2200 {
				t.Fatalf("pieces cover %#x bytes", total)
			}
			// Every piece stays in one page of the device: the pages of
			// 0x800 and 0x1000 bytes are in the table, starting at v.
			deviceOffset := uint64(0x100)
			for _, req := range e.Requests {
				n := req.Payload.(protocol.HostCopyReq).ByteSize
				pageStart, pageSize := uint64(0), uint64(0)
				for _, size := range sizes {
					if deviceOffset < pageStart+size {
						pageSize = size
						break
					}
					pageStart += size
				}
				if deviceOffset+n > pageStart+pageSize {
					t.Fatalf("piece of %#x bytes at %#x crosses a device page", n, deviceOffset)
				}
				deviceOffset += n
			}
		})
	}
}

func TestCopyResponseOwnership(t *testing.T) {
	for _, direction := range []protocol.HostCopyDirection{protocol.HostToDevice, protocol.DeviceToHost} {
		for _, count := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/requests=%d", direction, count), func(t *testing.T) {
				f := newFixture(t, false)
				host := f.r.AllocateHostBuffer(f.q, count*4)
				cmd := gpuruntime.Command{Kind: gpuruntime.CopyH2D, Src: host.Address, ByteSize: count * 4}
				if direction == protocol.DeviceToHost {
					cmd = gpuruntime.Command{Kind: gpuruntime.CopyD2H, Dst: host.Address, ByteSize: count * 4}
				}
				reqs := make([]messaging.Msg, count)
				for i := range reqs {
					reqs[i] = f.request(protocol.HostCopyReq{Direction: direction, ByteSize: 4})
				}
				f.running(cmd, reqs)
				for i, req := range reqs {
					f.reply(req, protocol.GeneralRsp{})
					if i+1 < count && (len(f.c.State.Executing) != 1 ||
						len(f.c.State.Executing[0].Requests) != count-i-1 || f.r.Unfinished()[0] != 1) {
						t.Fatal("copy completed before all replies")
					}
				}
				if len(f.c.State.Executing) != 0 || f.r.Unfinished()[0] != 0 {
					t.Fatal("copy did not complete")
				}
			})
		}
	}
}

// The pieces of a copy of dirty memory wait for the flush of every GPU, in
// whatever order the GPUs answer: no copy descriptor leaves the Driver before
// the last flush has finished.
//
//nolint:gocognit // Keep the whole flush-then-copy sequence in one scenario.
func TestCopyWaitsForTheFlushOfEveryGPU(t *testing.T) {
	for _, read := range []bool{false, true} {
		for _, order := range [][]int{{0, 1}, {1, 0}} {
			t.Run(fmt.Sprintf("D2H=%v/%v", read, order), func(t *testing.T) {
				f := newFixture(t, false)
				device := f.r.AllocateMemory(f.ctx, 8)
				host := f.r.AllocateHostBuffer(f.q, 8)
				f.r.MarkBuffersDirty(f.ctx)
				if read {
					f.r.EnqueueMemCopyD2H(f.q, host.Address, device, 8)
				} else {
					f.r.EnqueueMemCopyH2D(f.q, device, host.Address, 8)
				}
				f.enqueue(f.q, gpuruntime.Command{Kind: gpuruntime.Noop})
				tickDriver(f.c)

				flushes := append([]messaging.Msg(nil), f.c.State.Executing[0].Requests...)
				if len(flushes) != 2 || len(f.c.State.RequestsToSend) != 2 {
					t.Fatalf("requests before the flushes finished: %+v", flushes)
				}
				for _, req := range flushes {
					if _, ok := req.Payload.(protocol.FlushReq); !ok {
						t.Fatalf("%T left before the flushes finished", req.Payload)
					}
				}

				f.c.State.RequestsToSend = nil
				f.reply(flushes[order[0]], protocol.GeneralRsp{})
				if len(f.c.State.RequestsToSend) != 0 || len(f.c.State.Executing[0].PendingPieces) != 1 {
					t.Fatal("a copy piece left before the last flush finished")
				}

				f.reply(flushes[order[1]], protocol.GeneralRsp{})
				e := f.c.State.Executing[0]
				if len(e.PendingPieces) != 0 || len(e.Requests) != 1 || len(f.c.State.RequestsToSend) != 1 {
					t.Fatalf("the copy did not start after the last flush: %+v", e)
				}
				if _, ok := e.Requests[0].Payload.(protocol.HostCopyReq); !ok {
					t.Fatalf("%T after the flushes", e.Requests[0].Payload)
				}

				f.reply(e.Requests[0], protocol.GeneralRsp{})
				if f.r.Unfinished()[0] != 0 || len(f.c.State.Executing) != 0 {
					t.Fatal("last reply did not release the copy and the next command")
				}
			})
		}
	}
}

// A launch names the physical ranges of its code image: one for each run of
// physically contiguous pages, from the kernel object to the end of the image,
// leaving out the pages that are not mapped.
func TestKernelLaunchNamesThePhysicalCodeRanges(t *testing.T) {
	f := newFixture(t, false)
	const pid, base = vm.PID(7), uint64(0x7000_0000)
	for i, pAddr := range []uint64{0x10_0000, 0x10_1000, 0x30_0000, 0, 0x40_0000} {
		if pAddr == 0 {
			continue
		}
		f.p.Insert(vm.Page{PID: pid, VAddr: base + uint64(i)*0x1000, PAddr: pAddr, PageSize: 0x1000, Valid: true})
	}

	got := f.c.Middlewares.Execute.codeRanges(pid, base+0x800, 0x4000)
	want := []memcontrolprotocol.AddressRange{
		{Start: 0x10_0800, End: 0x10_2000},
		{Start: 0x30_0000, End: 0x30_1000},
		{Start: 0x40_0000, End: 0x40_0800},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("code ranges %+v, want %+v", got, want)
	}
	if got := f.c.Middlewares.Execute.codeRanges(pid+1, base, 0x1000); len(got) != 0 {
		t.Fatalf("another process's code ranges %+v, want none", got)
	}
}

func TestKernelSubmitAndCompletion(t *testing.T) {
	f := newFixture(t, false)
	preload := kernels.KernargPreload{Dwords: 2}
	preload.Data[4] = 59
	code := insts.CodeObjectValue{Present: true, HasMeta: true, Version: insts.CodeObjectV5,
		Meta: insts.KernelCodeObjectMeta{WFSgprCount: 17}, Data: []byte{1, 2, 3, 4}}
	cmd := gpuruntime.Command{
		Kind: gpuruntime.LaunchKernel,
		Code: code,
		GPUs: []int{1},
		Packets: []kernels.PacketValue{{Preload: preload, Packet: kernels.HsaKernelDispatchPacket{
			GridSizeX:      256,
			GridSizeY:      1,
			GridSizeZ:      1,
			WorkgroupSizeX: 64,
			WorkgroupSizeY: 1,
			WorkgroupSizeZ: 1,
		}}},
		PacketAddresses: []gpuruntime.Ptr{0},
	}
	f.enqueue(f.q, cmd)
	tickDriver(f.c)
	if len(f.c.State.Executing) != 1 || len(f.c.State.Executing[0].Requests) != 1 || len(f.c.State.RequestsToSend) != 1 {
		t.Fatal("kernel not submitted")
	}
	req := f.c.State.Executing[0].Requests[0]
	if req.Payload.(protocol.LaunchKernelReq).PID != 1 {
		t.Fatal("kernel lost PID")
	}
	payload := req.Payload.(protocol.LaunchKernelReq)
	if payload.Preload != preload {
		t.Fatal("launch lost preloaded arguments")
	}
	if !payload.CodeObject.Present || !payload.CodeObject.HasMeta ||
		payload.CodeObject.Version != insts.CodeObjectV5 || payload.CodeObject.Meta.WFSgprCount != 17 {
		t.Fatal("launch lost code metadata")
	}
	if !bytes.Equal(f.c.State.Executing[0].Command.Code.Data, code.Data) {
		t.Fatal("launch modified command executable")
	}
	f.reply(req, protocol.LaunchKernelRsp{})
	if len(f.c.State.Executing) != 0 || f.r.Unfinished()[0] != 0 {
		t.Fatal("kernel did not complete")
	}
}

func TestLaunchPublishesOnlyGPUWaveLogs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ordinal int
		output  gpuruntime.WaveClockBuffer
		publish bool
	}{
		{"ordinary", 0, gpuruntime.WaveClockBuffer{}, false},
		{"legacy CPU log", 1, gpuruntime.WaveClockBuffer{Address: 4096, ByteSize: 16}, false},
		{"GPU log", 1, gpuruntime.WaveClockBuffer{Address: 4096, ByteSize: 16, GPU: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, false)
			f.r.CreateCommandQueue(f.ctx)
			header := kernels.OrderedDispatchHeader(kernels.FenceScopeSystem, kernels.FenceScopeNone)
			packet := kernels.HsaKernelDispatchPacket{
				Header: header, GridSizeX: 64, GridSizeY: 1, GridSizeZ: 1,
				WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1,
			}
			f.enqueue(f.q, gpuruntime.Command{
				Kind: gpuruntime.LaunchKernel, GPUs: []int{1},
				ClockOrdinal: tc.ordinal, ClockOutput: tc.output,
				Packets: []kernels.PacketValue{{Packet: packet}}, PacketAddresses: []gpuruntime.Ptr{0},
			})
			tickDriver(f.c)
			if len(f.c.State.RequestsToSend) != 1 {
				t.Fatal("expected a single launch request")
			}
			req := f.c.State.RequestsToSend[0].Payload.(protocol.LaunchKernelReq)
			if req.QueueID != uint64(f.q) || req.YoungerQueues != 1 || req.ClockOrdinal != tc.ordinal {
				t.Fatalf("unexpected queue %d, younger %d, ordinal %d", req.QueueID, req.YoungerQueues, req.ClockOrdinal)
			}
			if req.PublishWaveLog != tc.publish || req.Packet.Header != header {
				t.Fatalf("PublishWaveLog = %t, header = %#x, want %t, %#x",
					req.PublishWaveLog, req.Packet.Header, tc.publish, header)
			}
		})
	}
}

func TestUnifiedGPULaunchScope(t *testing.T) {
	f := newFixture(t, false)
	ptr := f.r.AllocateUnifiedMemory(f.ctx, 4096)
	single := f.r.CreateUnifiedGPU(f.ctx, []int{2})
	both := f.r.CreateUnifiedGPU(f.ctx, []int{1, 2})
	code := &insts.KernelCodeObject{
		Data:                 []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 8},
	}
	for _, test := range []struct {
		gpu      int
		grid     uint32
		requests int
		multi    bool
	}{
		{1, 512, 1, false}, {2, 512, 1, false}, {single, 512, 1, false},
		{both, 512, 2, true}, {both, 64, 1, true},
	} {
		f.r.SelectGPU(f.ctx, test.gpu)
		q := f.r.CreateCommandQueue(f.ctx)
		f.r.EnqueueLaunchKernel(q, code, [3]uint32{test.grid, 1, 1}, [3]uint16{64, 1, 1}, &ptr)
		pending := f.snapshot().Queues[q-1].Pending
		e := Execution{Queue: q, Command: pending[len(pending)-1]}
		f.c.Middlewares.Execute.launch(&e)
		if len(e.Requests) != test.requests {
			t.Fatalf("GPU %d grid %d: got %d requests", test.gpu, test.grid, len(e.Requests))
		}
		for _, req := range e.Requests {
			selection := req.Payload.(protocol.LaunchKernelReq).Selection
			if selection.MultiMemberUnifiedGPU != test.multi {
				t.Fatalf("GPU %d grid %d: wrong scope %+v", test.gpu, test.grid, selection)
			}
		}
	}
}
