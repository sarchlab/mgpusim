package runtime

import "testing"

func TestNonlocalCopiesSkipDispatchStaging(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.HostCopyKernelMaxBytes = 16384 })
	r := f.r
	local := r.AllocateMemory(f.ctx, 8192)
	r.SelectGPU(f.ctx, 2)
	peer := r.AllocateMemory(f.ctx, 8192)
	host := r.AllocateHostBuffer(f.q, 8192)
	r.SelectGPU(f.ctx, r.CreateUnifiedGPU(f.ctx, []int{1, 2}))
	unified := r.CreateCommandQueue(f.ctx)
	r.EnqueueMemCopyH2D(f.q, peer, host.Address, 8192)
	r.EnqueueMemCopyD2H(unified, host.Address, local, 8192)
	for _, q := range []CommandQueue{f.q, unified} {
		cmd, ok := r.TakeCommand(q)
		if !ok || cmd.Internal || len(cmd.Packets) != 0 || len(cmd.Owned) != 0 || len(r.queue(q).Pending) != 0 {
			t.Fatal("nonlocal copy staged dispatch metadata")
		}
		r.CompleteCommand(q, cmd, 0)
	}
}

func TestCopyPlacementChecksTheLastPage(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.HostCopyKernelMaxBytes = 16384 })
	local := f.r.AllocateMemory(f.ctx, 8192)
	f.r.SelectGPU(f.ctx, 2)
	peer := f.r.AllocateMemory(f.ctx, 4096)
	last, _ := f.table.Find(f.pid(), uint64(local)+4096)
	remote, _ := f.table.Find(f.pid(), uint64(peer))
	last.PAddr = remote.PAddr
	last.DeviceID = remote.DeviceID
	f.table.Update(last)
	cmd := Command{Kind: CopyH2D, Dst: local + 4095, ByteSize: 1}
	if !f.r.canDispatchCopy(f.q, cmd) {
		t.Fatal("one local byte should be eligible")
	}
	cmd.ByteSize++
	if f.r.canDispatchCopy(f.q, cmd) {
		t.Fatal("copy runs into a remote page")
	}
}
