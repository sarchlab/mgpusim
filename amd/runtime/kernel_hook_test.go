package runtime

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

type launchHook struct {
	visit func(hooking.HookCtx)
}

func (h *launchHook) Func(ctx hooking.HookCtx) { h.visit(ctx) }

func TestLaunchHookStagesPrivateArgumentsAfterCode(t *testing.T) {
	f := newPageFixture(t, 12, keepSpec)
	original := &insts.KernelCodeObject{
		Data: []byte{0, 0, 0x81, 0xbf}, Version: insts.CodeObjectV5,
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 4, GroupSegmentByteSize: 8},
	}
	args := struct{ Local LocalPtr }{32}
	calls := 0
	var address Ptr
	f.r.AcceptHook(&launchHook{func(ctx hooking.HookCtx) {
		if ctx.Pos != HookPosBeforeKernelLaunch {
			t.Fatalf("unexpected hook %s", ctx.Pos.Name)
		}
		l := ctx.Item.(*KernelLaunch)
		if l.LaunchID != 1 || l.GroupSegmentSize != 40 || binary.LittleEndian.Uint32(l.Kernargs) != 8 {
			t.Fatalf("expected a launch with resolved LDS, got %+v", l)
		}
		l.CodeObject.KernargSegmentByteSize = 8
		l.CodeObject.KernargPreloadLength = 2
		l.CodeObject.Data = make([]byte, 260)
		l.Kernargs = make([]byte, 8)
		l.FinalizeKernargs = func(segment []byte) {
			calls++
			if len(f.r.state.Codes) != 1 || len(f.r.queue(f.q).Pending) != 1 {
				t.Fatal("expected exactly the code upload before finalizing arguments")
			}
			address = f.r.AllocateZeroedBuffer(l.Queue, 16, false)
			binary.LittleEndian.PutUint64(segment, uint64(address))
		}
	}})
	_, _, staged := f.stagedKernarg(original, &args)
	pending := f.r.queue(f.q).Pending
	cmd := pending[len(pending)-1]
	preload := cmd.Packets[0].Preload
	if calls != 1 || address == 0 || binary.LittleEndian.Uint64(staged) != uint64(address) ||
		preload.Dwords != 2 || !bytes.Equal(preload.Data[:8], staged) {
		t.Fatal("finalized bytes were not captured in both the kernarg and its preload")
	}
	if args.Local != 32 || original.KernargSegmentByteSize != 4 || len(original.Data) != 4 {
		t.Fatal("hook modified caller-owned code or arguments")
	}
}

func TestPassiveLaunchHookPreservesImplicitOnlyArguments(t *testing.T) {
	co := &insts.KernelCodeObject{Data: []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 64}}
	for _, hook := range []*launchHook{nil, {func(hooking.HookCtx) {}}} {
		f := newPageFixture(t, 12, keepSpec)
		if hook != nil {
			f.r.AcceptHook(hook)
		}
		_, _, data := f.stagedKernarg(co, &struct{}{})
		if !bytes.Equal(data, make([]byte, 64)) {
			t.Fatalf("expected 64 zero bytes for implicit arguments, got %x", data)
		}
	}
}

func TestLaunchHookRejectsInvalidInput(t *testing.T) {
	co := &insts.KernelCodeObject{Data: []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 4}}
	for _, hook := range []*launchHook{nil, {func(hooking.HookCtx) {}}} {
		f := newPageFixture(t, 12, keepSpec)
		if hook != nil {
			f.r.AcceptHook(hook)
		}
		mustPanic(t, "non-nil pointer", func() { f.stagedKernarg(co, nil) })
	}
	f := newPageFixture(t, 12, keepSpec)
	f.r.AcceptHook(&launchHook{func(ctx hooking.HookCtx) {
		ctx.Item.(*KernelLaunch).Grid[0]++
	}})
	mustPanic(t, "read-only launch", func() { f.stagedKernarg(co, new(uint32)) })
}

func TestLaunchHooksExcludeHostCopies(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.HostCopyKernelMaxBytes = 1024 })
	count := 0
	f.r.AcceptHook(&launchHook{func(hooking.HookCtx) { count++ }})
	buf := f.r.AllocateMemory(f.ctx, 256)
	host := f.r.AllocateHostBuffer(f.q, 256)
	f.r.EnqueueMemCopyH2D(f.q, buf, host.Address, 256)
	commands := f.r.queue(f.q).Pending
	if count != 0 || len(commands[len(commands)-1].Packets) != 1 || f.r.LaunchCount() != 0 {
		t.Fatal("host transfer helpers must not trigger application hooks")
	}
	f.r.EnqueueMemCopyD2D(f.q, buf, buf, 256)
	if count != 1 || f.r.LaunchCount() != 1 {
		t.Fatal("missing application copy kernel hook")
	}
}

func TestRecycledScratchBuffer(t *testing.T) {
	f := newPageFixture(t, 12, func(s *RuntimeSpec) { s.Allocator = AllocatorBuddy })
	const size = 4096 + 16
	r := f.r
	stale := r.AllocateMemory(f.ctx, size)
	r.writeBytes(f.ctx, stale, bytes.Repeat([]byte{0x4f}, size))
	frame := f.frame(stale)
	r.MarkBuffersDirty(f.ctx)
	f.free(stale)
	out := r.AllocateZeroedBuffer(f.q, size, false)
	if f.frame(out) != frame {
		t.Fatal("fixture failed to recycle a GPU page")
	}
	upload, ok := r.TakeCommand(f.q)
	if !ok || upload.Kind != CopyH2D || !upload.Internal || upload.Dst != out ||
		upload.ByteSize != size || !r.NeedsFlush(f.ctx, upload.Dst, size) {
		t.Fatal("recycled buffer missing coherent initialization")
	}
	zero := r.readBytes(f.ctx, upload.Src, size)
	if !bytes.Equal(zero, make([]byte, size)) {
		t.Fatal("nonzero staging buffer")
	}
	r.writeBytes(f.ctx, upload.Dst, zero)
	r.CompleteCommand(f.q, upload, 0)
	n := 0
	r.InspectMemory(f.ctx, out, size, func(offset uint64, b []byte) {
		if int(offset) != n || !bytes.Equal(b, make([]byte, len(b))) {
			t.Fatal("uncleared buffer")
		}
		n += len(b)
	})
	if n != size {
		t.Fatal("incomplete buffer")
	}
}
