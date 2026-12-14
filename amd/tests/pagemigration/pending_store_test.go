package pagemigration

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/sarchlab/akita/v5/mem/cache/writeback"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
)

// A store that overlaps a migration can leave a private L2 dirty even when
// completed kernels publish all their writes. Use the real L2 request path
// so the migration must write the new value back before it starts the copy.
func withPendingStores(cfg *config) { cfg.pendingStores = true }

type testStorePort struct {
	name     string
	cache    *writeback.Comp
	response messaging.Port
}

func (p *testStorePort) Name() string                { return p.name }
func (*testStorePort) NotifyRecv(messaging.Port)     {}
func (*testStorePort) NotifyPortFree(messaging.Port) {}

func (p *testStorePort) BindPort(name string, port messaging.Port) {
	port.BindOwner(p, p.name+"."+name)
	p.response = port
}

func (s *system) attachTestStores(cfg config) {
	s.t.Helper()
	if !cfg.pendingStores || s.gpuType != "mi300x" {
		return
	}
	s.storePorts = make([]testStorePort, cfg.numGPUs)
	for i := range s.storePorts {
		p := &s.storePorts[i]
		p.name = fmt.Sprintf("TestStore[%d]", i)
		name := fmt.Sprintf("GPU[%d].XCD[7].L2Cache[0]", i+1)
		for _, c := range s.sim.Components() {
			if c.Name() == name {
				p.cache = c.(*writeback.Comp)
				break
			}
		}
		port := twowaybuffered.MakeBuilder().WithSimulation(s.sim).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 1, OutgoingCapacity: 1}).Build()
		p.BindPort("Response", port)
		s.sim.RegisterPort(p.response)
		p.cache.Ports.Top.Connection().BindPort(p.response)
	}
}

func (s *system) leavePendingStore(gpu int, frame uint64, old float32) float32 {
	s.t.Helper()
	if s.gpuType != "mi300x" {
		// The previous kernel's output is already dirty in the R9 Nano L2.
		return old
	}
	p := &s.storePorts[gpu-1]
	value := old + 7
	data := binary.LittleEndian.AppendUint32(nil, math.Float32bits(value))
	id := s.sim.NewID()
	p.cache.Ports.Top.Deliver(messaging.Msg{ID: id, Src: p.response.AsRemote(), Dst: p.cache.Ports.Top.AsRemote(),
		Payload: memprotocol.WriteReq{Address: frame, Data: data}})
	if err := s.sim.Run(); err != nil {
		s.t.Fatal(err)
	}
	rsp, ok := p.response.RetrieveIncoming()
	if !ok || rsp.RspTo != id {
		s.t.Fatalf("missing XCD store acknowledgement for %d", id)
	}
	if lower := binary.LittleEndian.Uint32(s.storage.Read(frame, 4)); lower != math.Float32bits(old) {
		s.t.Fatalf("store at %#x already changed lower memory: %g, want %g", frame, math.Float32frombits(lower), old)
	}
	return value
}
