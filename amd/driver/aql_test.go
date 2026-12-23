package driver

import (
	"testing"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

type aqlStream struct {
	*fixture
	t *testing.T
}

func newAQLStream(t *testing.T, slots int) aqlStream {
	t.Helper()
	f := newRuntimeConfiguredFixture(t, false, func(*Spec) {}, func(s *rt.RuntimeSpec) {
		s.AQLSlots = slots
		s.CacheLineBytes = 128
	})
	return aqlStream{f, t}
}

func (f aqlStream) enqueueKernel(expose bool) {
	code := &insts.KernelCodeObject{Data: []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{EnableSgprDispatchPtr: expose}}
	f.r.EnqueueLaunchKernel(f.q, code, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, nil)
}

func (f aqlStream) next() messaging.Msg {
	f.t.Helper()
	for range 10 {
		if req, ok := f.port.RetrieveOutgoing(); ok {
			return req
		}
		tickDriver(f.c)
	}
	f.t.Fatal("no command issued")
	return messaging.Msg{}
}

func (f aqlStream) blocked() {
	f.t.Helper()
	for range 5 {
		tickDriver(f.c)
		if req, ok := f.port.RetrieveOutgoing(); ok {
			f.t.Fatalf("unexpected command %T before completion", req.Payload)
		}
	}
}

func (f aqlStream) upload(size uint64) {
	f.t.Helper()
	req := f.next()
	if copy, ok := req.Payload.(protocol.HostCopyReq); !ok || copy.ByteSize != size {
		f.t.Fatalf("expected %d-byte upload, got %T", size, req.Payload)
	}
	f.reply(req, protocol.GeneralRsp{})
}

func (f aqlStream) dispatch(index uint64) messaging.Msg {
	f.t.Helper()
	req := f.next()
	if launch, ok := req.Payload.(protocol.LaunchKernelReq); !ok || launch.Doorbell != index {
		f.t.Fatalf("expected launch %d, got %T", index, req.Payload)
	}
	return req
}

// Two launches can be published without a single kernel completion. The
// third packet write needs the first credit even after the CP got its bell.
func TestAQLCredits(t *testing.T) {
	f := newAQLStream(t, 2)
	for range 3 {
		f.enqueueKernel(false)
	}
	f.upload(4)
	f.upload(64)
	first := f.dispatch(1)
	f.upload(64)
	second := f.dispatch(2)
	f.blocked()
	f.reply(first, protocol.LaunchKernelRsp{})
	f.upload(64)
	third := f.dispatch(3)
	if third.Payload.(protocol.LaunchKernelReq).PacketPA != first.Payload.(protocol.LaunchKernelReq).PacketPA {
		t.Fatal("slot did not wrap")
	}
	f.reply(second, protocol.LaunchKernelRsp{})
	f.reply(third, protocol.LaunchKernelRsp{})
	if f.r.Unfinished()[0] != 0 {
		t.Fatal("stream did not drain")
	}
}

func TestAQLUserCopyDrains(t *testing.T) {
	f := newAQLStream(t, 4)
	dst := f.r.AllocateMemory(f.ctx, 16)
	host := f.r.AllocateHostBuffer(f.q, 16)
	f.enqueueKernel(false)
	f.r.EnqueueMemCopyH2D(f.q, dst, host.Address, 16)
	f.enqueueKernel(false)
	f.upload(4)
	f.upload(64)
	first := f.dispatch(1)
	f.blocked()
	f.reply(first, protocol.LaunchKernelRsp{})
	for range f.c.Spec.GPUs {
		req := f.next()
		if _, ok := req.Payload.(protocol.FlushReq); !ok {
			t.Fatal("user destination must be flushed before the copy")
		}
		f.reply(req, protocol.GeneralRsp{})
	}
	copy := f.next()
	if req, ok := copy.Payload.(protocol.HostCopyReq); !ok || req.ByteSize != 16 {
		t.Fatal("expected user copy")
	}
	f.blocked()
	f.reply(copy, protocol.GeneralRsp{})
	f.upload(64)
	f.reply(f.dispatch(2), protocol.LaunchKernelRsp{})
}

// A dispatch pointer may have filled both 64-byte slots of one 128-byte
// line. Wait for its kernel, invalidate the second slot, then allow
// overlapping launches into the next line. A later lap cleans slot zero.
func TestAQLDispatchPointerFlush(t *testing.T) {
	f := newAQLStream(t, 4)
	f.enqueueKernel(true)
	for range 5 {
		f.enqueueKernel(false)
	}
	f.upload(4)
	f.upload(64)
	first := f.dispatch(1)
	base := rt.Ptr(first.Payload.(protocol.LaunchKernelReq).PacketAddress)
	// The second code object may upload early, but its packet cannot.
	f.upload(4)
	f.blocked()
	f.reply(first, protocol.LaunchKernelRsp{})
	f.flushSlot(base + 64)
	if !f.r.NeedsFlush(f.ctx, base, 64) {
		t.Fatal("flushing the second slot also cleared the first")
	}
	var live []messaging.Msg
	for i := uint64(2); i <= 4; i++ {
		f.upload(64)
		live = append(live, f.dispatch(i))
	}
	f.blocked()
	for _, req := range live {
		f.reply(req, protocol.LaunchKernelRsp{})
	}
	f.flushSlot(base)
	f.upload(64)
	fifth := f.dispatch(5)
	f.upload(64)
	sixth := f.dispatch(6)
	f.reply(fifth, protocol.LaunchKernelRsp{})
	f.reply(sixth, protocol.LaunchKernelRsp{})
}

func (f aqlStream) flushSlot(addr rt.Ptr) {
	f.t.Helper()
	for range f.c.Spec.GPUs {
		req := f.next()
		if flush, ok := req.Payload.(protocol.FlushReq); !ok || flush.ByteSize != 64 ||
			!f.r.NeedsFlush(f.ctx, addr, 64) {
			f.t.Fatal("dirty packet was reused before all flush replies arrived")
		}
		f.reply(req, protocol.GeneralRsp{})
	}
	if f.r.NeedsFlush(f.ctx, addr, 64) {
		f.t.Fatal("packet still dirty after maintenance")
	}
}
