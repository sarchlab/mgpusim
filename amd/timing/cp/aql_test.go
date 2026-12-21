package cp

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func aqlRig(t *testing.T) fenceRig {
	t.Helper()
	s, c := checkpointCP(t, "round-robin", func(spec *Spec) {
		spec.AQLPrefetch = 2
		spec.QueueMemory.Destinations = []messaging.RemotePort{"HBM.Top"}
	})
	return fenceRig{t, s, c}
}

// The doorbell carries no grid. Only the read response supplies it.
func publishSlot(r fenceRig, slot uint64) messaging.Msg {
	r.t.Helper()
	c := r.cp
	c.Ports.ToDriver.Deliver(messaging.Msg{ID: c.NewID(), Src: c.Spec.Driver, Dst: c.Ports.ToDriver.AsRemote(),
		Payload: protocol.LaunchKernelReq{QueueID: 1, Doorbell: slot, PacketPA: slot * 64,
			CodeObject: insts.CodeObjectMetadataSnapshot(&insts.KernelCodeObject{
				KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{WFSgprCount: 16, WIVgprCount: 4}})}})
	for range 5 {
		r.tick()
		if read, ok := c.Ports.ToQueue[0].RetrieveOutgoing(); ok {
			return read
		}
	}
	r.t.Fatal("no packet read")
	return messaging.Msg{}
}

func returnSlot(r fenceRig, req messaging.Msg, index uint64) {
	r.t.Helper()
	p := kernels.HsaKernelDispatchPacket{
		Header:    kernels.OrderedDispatchHeader(kernels.FenceScopeAgent, kernels.FenceScopeAgent),
		GridSizeX: 64, GridSizeY: 1, GridSizeZ: 1, WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1,
		CompletionSignal: index,
	}
	data := make([]byte, 64)
	if n, err := binary.Encode(data, binary.LittleEndian, p); err != nil || n != len(data) {
		r.t.Fatalf("packet size %d, error %v", n, err)
	}
	r.cp.Ports.ToQueue[0].Deliver(messaging.Msg{ID: r.cp.NewID(), Src: req.Dst, Dst: req.Src, RspTo: req.ID,
		Payload: memprotocol.DataReadyRsp{Data: data}})
}

// Save with an outstanding head and a younger packet that returned first.
// Both executions must consume the queued bytes in order at identical times.
func TestAQLCheckpoint(t *testing.T) {
	r := aqlRig(t)
	first := publishSlot(r, 1)
	second := publishSlot(r, 2)
	returnSlot(r, second, 2)
	r.tick()
	q := &r.cp.State.Queues[0]
	if len(q.Pending) != 2 || q.Pending[0].Ready || !q.Pending[1].Ready {
		t.Fatal("did not hold the younger response behind the first")
	}
	path := filepath.Join(t.TempDir(), "queue")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	returnSlot(r, first, 1)
	finishCheckpointCP(t, r.s, r.cp, path+".normal")
	restored := aqlRig(t)
	if err := restored.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	returnSlot(restored, first, 1)
	finishCheckpointCP(t, restored.s, restored.cp, path+".resumed")
	for _, suffix := range []string{"", ".json"} {
		want, err := os.ReadFile(path + ".normal" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path + ".resumed" + suffix)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("divergent state or dispatches %s: %v", suffix, err)
		}
	}
}
