package runtime

import (
	"bytes"
	"debug/elf"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

func TestCodeCacheHashIndexRebuildAndCollisionCheck(t *testing.T) {
	f := newRuntimeFixture(t)
	first := &insts.KernelCodeObject{Data: []byte{1, 2, 3, 4},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 4}}
	second := &insts.KernelCodeObject{Data: []byte{5, 6, 7, 8},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernargSegmentByteSize: 4}}
	args := uint32(1)
	launch := func(c *insts.KernelCodeObject) {
		f.r.EnqueueLaunchKernel(f.q, c, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, &args)
	}
	launch(first)
	launch(second)
	key := codeKey{f.q, f.r.context(f.ctx).PID, 1, hashCode(insts.CodeObjectSnapshot(first))}
	f.r.codeIndex[key] = []int{1, 0} // Deliberately exercise a hash bucket collision.
	before := len(f.r.queue(f.q).Pending)
	launch(first)
	if len(f.r.state.Codes) != 2 || len(f.r.queue(f.q).Pending)-before != 3 {
		t.Fatal("cache did not reuse matching code")
	}
	last := f.r.queue(f.q).Pending[len(f.r.queue(f.q).Pending)-1]
	if Ptr(last.Packets[0].Packet.KernelObject) != f.r.state.Codes[0].Address {
		t.Fatal("collision matched unequal code")
	}
	var saved bytes.Buffer
	if err := f.r.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	if err := f.r.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	launch(second)
	if len(f.r.state.Codes) != 2 {
		t.Fatal("restored cache index did not reuse canonical entries")
	}
	changed := insts.CodeObjectSnapshot(first)
	changed.Meta.KernargSegmentByteSize++
	if hashCode(changed) == hashCode(insts.CodeObjectSnapshot(first)) {
		t.Fatal("hash omitted code metadata")
	}
}

func TestLinkedEntriesShareAnImageAcrossCheckpointRestore(t *testing.T) {
	f := newRuntimeFixture(t)
	data := make([]byte, 8192)
	entryFor := func(name string, offset uint64) *insts.KernelCodeObject {
		return &insts.KernelCodeObject{
			Data:                 data,
			KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{KernelCodeEntryByteOffset: offset},
			Symbol:               &elf.Symbol{Name: name, Size: 4},
			Version:              insts.CodeObjectV5,
		}
	}
	launch := func(entry *insts.KernelCodeObject) Command {
		f.r.EnqueueLaunchKernelWithSharedImage(f.q, entry, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1},
			nil, kernels.FenceScopeAgent, kernels.FenceScopeAgent)
		pending := f.r.queue(f.q).Pending
		return pending[len(pending)-1]
	}
	first := launch(entryFor("first", 256))
	var saved bytes.Buffer
	if err := f.r.SaveCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	if err := f.r.LoadCheckpoint(&saved); err != nil {
		t.Fatal(err)
	}
	second := launch(entryFor("second", 512))
	firstPacket, secondPacket := first.Packets[0].Packet, second.Packets[0].Packet
	if firstPacket.KernelObject != secondPacket.KernelObject || len(f.r.state.Codes) != 1 {
		t.Fatalf("entry arguments named two images: %#x, %#x", firstPacket.KernelObject, secondPacket.KernelObject)
	}
	if second.Code.Meta.KernelCodeEntryByteOffset != 512 || second.Code.Symbol.Name != "second" {
		t.Fatalf("second launch lost distinct entry metadata: %v, %q",
			second.Code.Meta.KernelCodeEntryByteOffset, second.Code.Symbol.Name)
	}
	if got := secondPacket.Header; got != kernels.OrderedDispatchHeader(kernels.FenceScopeAgent, kernels.FenceScopeAgent) {
		t.Fatalf("second launch has wrong AQL header %#x", got)
	}
}
