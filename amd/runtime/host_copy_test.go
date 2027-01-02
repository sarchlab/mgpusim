package runtime

import (
	"bytes"
	"encoding/binary"
	"testing"
)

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

func TestUploadDiscardsItsSourceOnCompletion(t *testing.T) {
	f := newPageFixture(t, 12, func(*RuntimeSpec) {})
	r := f.r
	dst := r.AllocateMemory(f.ctx, 10000)
	data := bytes.Repeat([]byte{1, 2, 3, 4, 5}, 2000)
	for _, size := range []int{10000, 100} {
		// The two small buffers share a page.
		upload, kept := r.AllocateHostBuffer(f.q, size), r.AllocateHostBuffer(f.q, size)
		for _, b := range []HostBuffer{upload, kept} {
			if err := r.WriteHost(b, data[:size]); err != nil {
				t.Fatal(err)
			}
		}
		r.EnqueueUpload(f.q, dst, upload)
		r.EnqueueMemCopyH2D(f.q, dst, kept.Address, size)

		check := func(when string, b HostBuffer, want []byte) {
			t.Helper()
			got := make([]byte, size)
			if err := r.ReadHost(b, got); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%d bytes, %s: unexpected contents", size, when)
			}
		}
		for range 2 {
			cmd, ok := r.TakeCommand(f.q)
			if !ok {
				t.Fatal("missing copy")
			}
			if cmd.Src == upload.Address {
				check("source of a running upload", upload, data[:size])
			}
			r.CompleteCommand(f.q, cmd, 0)
		}
		check("source of a completed upload", upload, make([]byte, size))
		check("source of a completed plain copy", kept, data[:size])
		if err := r.FreeMemory(f.ctx, upload.Address); err != nil {
			t.Fatal("the buffer must stay allocated:", err)
		}
	}
}

func TestWriteHostEncodesLikeBinaryWrite(t *testing.T) {
	type pair struct {
		A uint16
		B [3]float32
	}
	words, pairs := make([]uint32, 2*hostWritePart+3), make([]pair, hostWritePart+1)
	for i := range words {
		words[i] = uint32(i) * 0x01020305
	}
	for i := range pairs {
		pairs[i] = pair{uint16(i), [3]float32{float32(i), 0.5, -1}}
	}
	f := newRuntimeFixture(t)
	for _, src := range []any{
		words, pairs, words[:hostWritePart], &words, pairs[1], uint64(7), []byte{1, 2, 3}, []bool{true}, []uint32{},
	} {
		var want bytes.Buffer
		if err := binary.Write(&want, binary.LittleEndian, src); err != nil {
			t.Fatal(err)
		}
		b := f.r.AllocateHostBuffer(f.q, want.Len())
		if err := f.r.WriteHost(b, src); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, want.Len())
		if err := f.r.ReadHost(b, got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want.Bytes()) {
			t.Fatalf("%T: wrong bytes", src)
		}
		b.ByteSize++
		if f.r.WriteHost(b, src) == nil {
			t.Fatalf("%T: accepted a buffer of another size", src)
		}
	}
	if f.r.WriteHost(f.r.AllocateHostBuffer(f.q, 8), []int{1}) == nil {
		t.Fatal("accepted a type without a fixed size")
	}
}
