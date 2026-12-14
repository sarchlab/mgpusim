package lineadapter

import (
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// The lower line and private L2 line are both 128 bytes. An unaligned peer
// store can still span two independent channels and two directory entries.
func TestPeerWriteAcrossStripes(t *testing.T) {
	for _, bothDirty := range []bool{true, false} {
		spec := DefaultSpec()
		spec.LowerLineBytes = 128
		spec.LowerMemory = mem.AddressMapper{InterleavingSize: 128, Destinations: []messaging.RemotePort{"M0", "M1"}}
		_, c := newAdapterWithSpec(t, false, spec, func(s *sim.Simulation) Resources {
			d := xcd.NewDirectory(s, "Directory", 1, 128, 128)
			d.AddSlice(0, "L0.Bottom", "L0.Control")
			d.AddSlice(0, "L1.Bottom", "L1.Control")
			return Resources{XCDDirectory: d}
		})
		id := c.NewID()
		mask := []bool{true, false, false, bothDirty}
		c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: "RDMA.Inside",
			Payload: memprotocol.WriteReq{Address: 126, Data: []byte{1, 2, 3, 4}, DirtyMask: mask}})
		modelingtest.Tick(c)
		for i, dest := range spec.LowerMemory.Destinations {
			msg, ok := c.Ports.Bottom.RetrieveOutgoing()
			if !ok || msg.Dst != dest {
				t.Fatalf("fragment %d routed to %s", i, msg.Dst)
			}
			req := msg.Payload.(memprotocol.WriteReq)
			if req.Address != uint64(126+2*i) || !slices.Equal(req.DirtyMask, mask[2*i:2*i+2]) {
				t.Fatalf("fragment %d: %#v", i, req)
			}
			c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: msg.ID, Payload: memprotocol.WriteDoneRsp{}})
			modelingtest.Tick(c)
			rsp, ok := c.Ports.Top.RetrieveOutgoing()
			if ok != (i == 1) || ok && rsp.RspTo != id {
				t.Fatalf("premature or missing upstream ACK after fragment %d", i)
			}
		}
		stale := c.Resources.XCDDirectory.Take().Stale
		if !slices.Equal(stale["L0.Control"], []uint64{0}) ||
			slices.Contains(stale["L1.Control"], 128) != bothDirty {
			t.Fatalf("wrong invalidations for dirty mask %v: %v", mask, stale)
		}
	}
}

// Both private L2s fill a 128-byte line through 64-byte lower lines. One of
// them then writes back the line with only its upper half dirty: each L2
// evicts one written sector.
func TestFillsAndWritebacksReachTheDirectory(t *testing.T) {
	spec := DefaultSpec()
	spec.Destination = "MALL.Top"
	_, c := newAdapterWithSpec(t, false, spec, func(s *sim.Simulation) Resources {
		d := xcd.NewDirectory(s, "Directory", 2, 128, 128).WithPresence(64, 0)
		d.AddSlice(0, "L0.Bottom", "L0.Control")
		d.AddSlice(1, "L1.Bottom", "L1.Control")
		return Resources{XCDDirectory: d}
	})
	serve := func(src messaging.RemotePort, payload any) {
		t.Helper()
		c.Ports.Top.Deliver(messaging.Msg{ID: c.NewID(), Src: src, Payload: payload})
		modelingtest.Tick(c)
		for range 2 {
			msg, ok := c.Ports.Bottom.RetrieveOutgoing()
			if !ok {
				t.Fatal("missing lower fragment")
			}
			var rsp any = memprotocol.WriteDoneRsp{}
			if _, read := msg.Payload.(memprotocol.ReadReq); read {
				rsp = memprotocol.DataReadyRsp{Data: make([]byte, 64)}
			}
			c.Ports.Bottom.Deliver(messaging.Msg{ID: c.NewID(), RspTo: msg.ID, Payload: rsp})
		}
		modelingtest.Tick(c)
		if _, ok := c.Ports.Top.RetrieveOutgoing(); !ok {
			t.Fatal("missing upstream response")
		}
	}
	serve("L0.Bottom", memprotocol.ReadReq{Address: 256, AccessByteSize: 128})
	serve("L1.Bottom", memprotocol.ReadReq{Address: 256, AccessByteSize: 128})
	mask := make([]bool, 128)
	mask[100] = true
	serve("L1.Bottom", memprotocol.WriteReq{Address: 256, Data: make([]byte, 128), DirtyMask: mask})
	release := c.Resources.XCDDirectory.Take()
	if !slices.Equal(release.New, []int{0, 1}) || !slices.Equal(release.Peer, []int{1, 0}) ||
		!slices.Equal(release.Stale["L0.Control"], []uint64{256}) ||
		!slices.Equal(release.Stale["L1.Control"], []uint64{256}) {
		t.Fatalf("release after a shared fill and one written sector: %v", release)
	}
}
