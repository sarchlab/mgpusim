package runtime

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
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

// A private destination can be backed by a previously used physical page.
// Its first timed upload must still order against cache lines from that page.
func TestRecycledLaunchMetadataStillNeedsFlush(t *testing.T) {
	f := newRecycleFixture(t)
	q := f.r.CreateCommandQueue(f.ctx)
	used := f.allocate(1, 1)
	frame := f.page(used).PAddr
	f.free(used)
	dst := f.r.stageLaunchMetadata(q, 4, uint32(17))
	if f.page(dst).PAddr != frame {
		t.Fatal("fixture did not recycle the launch metadata frame")
	}
	if !f.r.NeedsFlush(f.ctx, dst, 4) {
		t.Fatal("launch upload could see stale data from recycled frame")
	}
}
