package dispatching

import (
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func TestFetchHistory(t *testing.T) {
	var h FetchHistory
	k := protocol.LaunchKernelReq{PID: 1}
	k.Packet.KernelObject = 4096
	k.CodeObject.Meta.ImageEnd = 65536
	h.begin(k)
	h.record(protocol.InstructionWindows{0, 32768})
	h.record(protocol.InstructionWindows{32768})
	if len(h.Warm) > 0 {
		t.Fatal("uncompleted launch visible")
	}
	h.complete()
	h.begin(k)
	if !slices.Equal(h.Warm, protocol.InstructionWindows{0, 32768}) {
		t.Fatalf("tags: %v", h.Warm)
	}
	h.Invalidate(protocol.PageShootdownReq{PID: 2, VAddr: 4096, PageSize: 4096})
	h.Invalidate(protocol.PageShootdownReq{PID: 1, VAddr: 0, PageSize: 4096})
	h.Invalidate(protocol.PageShootdownReq{PID: 1, VAddr: 69632, PageSize: 4096})
	if len(h.Warm) != 2 {
		t.Fatal("unrelated shootdown cleared instruction tags")
	}
	h.Invalidate(protocol.PageShootdownReq{PID: 1, VAddr: 4096, PageSize: 4096})
	h.record(protocol.InstructionWindows{32768})
	h.complete()
	h.begin(k)
	if len(h.Warm) > 0 {
		t.Fatal("late response reinstated old tags")
	}
	for i := range 4 {
		h.record(protocol.InstructionWindows{0})
		h.complete()
		switch i {
		case 0:
			k.PID++
		case 1:
			k.Packet.KernelObject += 4096
		case 2:
			k.CodeObject.Meta.ImageEnd += 4096
		case 3:
			k.CodeObject.Meta.ImageOffset += 4096
		}
		h.begin(k)
		if len(h.Warm) > 0 {
			t.Fatal("shared tags across distinct mappings")
		}
	}
}
