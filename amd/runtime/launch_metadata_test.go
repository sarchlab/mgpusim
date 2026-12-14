package runtime

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

func TestConsecutiveLaunchMetadata(t *testing.T) {
	f := newRuntimeFixture(t)
	sibling := f.r.InitWithExistingPID(f.ctx)
	user := f.r.AllocateMemory(f.ctx, 64)
	kernel := &insts.KernelCodeObject{Data: []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 4}}
	for _, arg := range []uint32{17, 29} {
		f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, &arg)
	}
	code, _ := f.r.TakeCommand(f.q)
	f.r.CompleteCommand(f.q, code, 0)
	checkMetadataLaunch(t, f, 17)

	// Restore while the next launch's private snapshots are queued. Even a
	// launch through a different context of the same PID may use the user data.
	var checkpoint bytes.Buffer
	if err := f.r.SaveCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := f.r.LoadCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	f.r.MarkBuffersDirty(sibling)
	if !f.r.NeedsFlush(f.ctx, user, 64) {
		t.Fatal("ordinary data lost its cache maintenance")
	}
	checkMetadataLaunch(t, f, 29)
}

func checkMetadataLaunch(t *testing.T, f *runtimeFixture, want uint32) {
	t.Helper()
	args, _ := f.r.TakeCommand(f.q)
	if args.Kind != CopyH2D || args.ByteSize != 4 {
		t.Fatalf("expected a timed argument upload, got %+v", args)
	}
	if f.r.NeedsFlush(f.ctx, args.Dst, uint64(args.ByteSize)) {
		t.Errorf("fresh kernarg for launch %d would flush GPU caches", want)
	}
	var got uint32
	if err := f.r.ReadHost(HostBuffer{f.ctx, args.Src, args.ByteSize}, &got); err != nil || got != want {
		t.Fatalf("staged arguments: got %d, want %d, error %v", got, want, err)
	}
	f.r.CompleteCommand(f.q, args, 0)
	packet, _ := f.r.TakeCommand(f.q)
	var staged [64]byte
	if packet.Kind != CopyH2D || packet.ByteSize != binary.Size(staged) {
		t.Fatalf("expected a timed packet upload, got %+v", packet)
	}
	if f.r.NeedsFlush(f.ctx, packet.Dst, uint64(packet.ByteSize)) {
		t.Errorf("fresh packet for launch %d would flush GPU caches", want)
	}
	if err := f.r.ReadHost(HostBuffer{f.ctx, packet.Src, packet.ByteSize}, &staged); err != nil {
		t.Fatal(err)
	}
	f.r.CompleteCommand(f.q, packet, 0)
	launch, _ := f.r.TakeCommand(f.q)
	if launch.Kind != LaunchKernel || launch.PacketAddresses[0] != packet.Dst ||
		launch.Packets[0].Packet.KernargAddress != uint64(args.Dst) {
		t.Fatal("dispatch did not refer to the published packet and arguments")
	}
	var expected bytes.Buffer
	if err := binary.Write(&expected, binary.LittleEndian, launch.Packets[0].Packet); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(staged[:], expected.Bytes()) {
		t.Fatal("staged packet differs from launch")
	}
	f.r.MarkBuffersDirty(f.ctx)
	if !f.r.NeedsFlush(f.ctx, args.Dst, 4) || !f.r.NeedsFlush(f.ctx, packet.Dst, uint64(packet.ByteSize)) {
		t.Fatal("an overwrite of published metadata could reuse stale GPU cache lines")
	}
	f.r.CompleteCommand(f.q, launch, 0)
}

// A program's second kernel uploads its code after the first kernel has run.
// The upload initializes an allocation that no kernel has accessed, so it
// must not flush the caches that the first kernel filled.
func TestCodeUploadAfterAnotherKernelDoesNotFlush(t *testing.T) {
	f := newRuntimeFixture(t)
	for _, code := range [][]byte{{0, 0, 0x81, 0xbf}, {0, 0, 0x80, 0xbf, 0, 0, 0x81, 0xbf}} {
		kernel := &insts.KernelCodeObject{Data: code, KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{}}
		f.r.EnqueueLaunchKernel(f.q, kernel, [3]uint32{1, 1, 1}, [3]uint16{1, 1, 1}, nil)
	}
	for _, kind := range []CommandKind{CopyH2D, CopyH2D, LaunchKernel} {
		cmd, _ := f.r.TakeCommand(f.q)
		if cmd.Kind != kind {
			t.Fatalf("first launch: expected command kind %v, got %+v", kind, cmd)
		}
		if kind == LaunchKernel {
			f.r.MarkBuffersDirty(f.ctx)
		}
		f.r.CompleteCommand(f.q, cmd, 0)
	}
	code, _ := f.r.TakeCommand(f.q)
	if code.Kind != CopyH2D || code.ByteSize != 8 {
		t.Fatalf("expected the second kernel's code upload, got %+v", code)
	}
	if f.r.NeedsFlush(f.ctx, code.Dst, uint64(code.ByteSize)) {
		t.Fatal("the first upload of new code would flush the GPU caches")
	}
	f.r.CompleteCommand(f.q, code, 0)
	f.r.MarkBuffersDirty(f.ctx)
	if !f.r.NeedsFlush(f.ctx, code.Dst, uint64(code.ByteSize)) {
		t.Fatal("an overwrite of published code could reuse stale GPU cache lines")
	}
}

// A private destination can be backed by a previously used physical page.
// Its first timed upload must still order against cache lines from that page.
func TestRecycledLaunchMetadataStillNeedsFlush(t *testing.T) {
	f := newRecycleFixture(t)
	q := f.r.CreateCommandQueue(f.ctx)
	used := f.allocate(1, 1)
	frame := f.page(used).PAddr
	f.free(used)
	dst := f.r.allocateLaunchMetadata(q, 4, 0)
	f.r.stageFirstUpload(q, dst, uint32(17))
	if f.page(dst).PAddr != frame {
		t.Fatal("fixture did not recycle the launch metadata frame")
	}
	if !f.r.NeedsFlush(f.ctx, dst, 4) {
		t.Fatal("launch upload could see stale data from recycled frame")
	}
}

func TestLaunchStagesExplicitAQLFenceScopes(t *testing.T) {
	f := newRuntimeFixture(t)
	kernel := &insts.KernelCodeObject{Data: []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{}}
	grid, group := [3]uint32{128, 1, 1}, [3]uint16{128, 1, 1}
	f.r.EnqueueLaunchKernel(f.q, kernel, grid, group, nil)
	for _, scope := range []kernels.FenceScope{kernels.FenceScopeNone, kernels.FenceScopeAgent, kernels.FenceScopeSystem} {
		f.r.EnqueueLaunchKernelWithReleaseFence(f.q, kernel, grid, group, nil, scope)
	}
	for _, scope := range []kernels.FenceScope{kernels.FenceScopeAgent, kernels.FenceScopeSystem} {
		f.r.EnqueueLaunchKernelWithFenceScopes(f.q, kernel, grid, group, nil, scope, scope)
	}
	code, _ := f.r.TakeCommand(f.q)
	f.r.CompleteCommand(f.q, code, 0)

	for i, header := range []uint16{0, 0x502, 0xd02, 0x1502, 0x0b02, 0x1502} {
		upload, _ := f.r.TakeCommand(f.q)
		var staged [64]byte
		if upload.Kind != CopyH2D || upload.ByteSize != len(staged) {
			t.Fatalf("expected a packet upload, got %+v", upload)
		}
		if err := f.r.ReadHost(HostBuffer{f.ctx, upload.Src, upload.ByteSize}, &staged); err != nil {
			t.Fatal(err)
		}
		f.r.CompleteCommand(f.q, upload, 0)
		dispatch, _ := f.r.TakeCommand(f.q)
		if dispatch.Kind != LaunchKernel || len(dispatch.Packets) != 1 {
			t.Fatalf("expected a single dispatch packet, got %+v", dispatch)
		}
		packet := dispatch.Packets[0].Packet
		var setup uint16
		if i > 0 {
			setup = 1
		}
		if packet.Header != header || packet.Setup != setup ||
			binary.LittleEndian.Uint16(staged[0:2]) != header || binary.LittleEndian.Uint16(staged[2:4]) != setup {
			t.Fatalf("dispatch %d got header=%#x setup=%d and staged bytes=%x, want %#x/%d",
				i, packet.Header, packet.Setup, staged[:4], header, setup)
		}
		f.r.CompleteCommand(f.q, dispatch, 0)
	}
}
