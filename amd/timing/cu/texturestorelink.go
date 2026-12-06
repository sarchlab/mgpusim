package cu

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/storedata"
)

type storeDataOffer struct {
	Msg     messaging.Msg
	ReadyAt timing.VTimeInPicoSec
	Task    uint64
}

type sentStoreData struct{ ID, Task uint64 }
type storeDataSource struct {
	Pending []storeDataOffer
	Sent    []sentStoreData
}

func (u *textureUnit) setAddressWait(blocked bool) {
	c := u.cu.comp
	s := u.state()
	if s.AddressStalled == blocked {
		return
	}
	if blocked {
		s.AddressWaitStart = c.CurrentTime()
	} else {
		s.AddressStallTime += c.CurrentTime() - s.AddressWaitStart
	}
	s.AddressStalled = blocked
}

// Fork the batch into ordered address and payload streams at TA admission.
// ReadyAt is the same TA traversal as the address; no second pipeline is inserted.
func (u *textureUnit) queueStoreData(b *textureBatch) bool {
	c := u.cu.comp
	if c.Spec.Texture.StorePairEntries == 0 || b.NonTemporal || len(b.Members) == 0 || len(b.Members[0].Sectors) == 0 {
		return true
	}
	s := &u.state().StoreData
	if len(s.Pending)+len(s.Sent) >= c.Spec.Texture.TALatency+c.Spec.Texture.StorePairEntries {
		return false
	}
	b.PayloadID = c.NewID()
	lines := make([]storedata.Line, len(b.Members))
	size := 0
	for i := range b.Members {
		m := &b.Members[i].Message
		w := m.Payload.(memprotocol.WriteReq)
		lines[i] = storedata.Line{Data: w.Data, DirtyMask: w.DirtyMask}
		size += len(w.Data)
		w.Data = nil
		w.DirtyMask = nil
		m.Payload = w
		m.TrafficBytes = 4
	}
	at := c.CurrentTime() + timing.VTimeInPicoSec(c.Spec.Texture.TALatency)*c.Spec.Freq.Period()
	offer := storeDataOffer{
		Msg: messaging.Msg{ID: b.PayloadID, Src: c.Ports.StoreData[0].AsRemote(), Dst: c.Spec.StoreDataTarget,
			TrafficBytes: 4 + size, Payload: storedata.Batch{Lines: lines}},
		ReadyAt: at, Task: u.pipelineTask(b.Inst, "TA"),
	}
	s.Pending = append(s.Pending, offer)
	c.TickAt(at)
	return true
}

func (u *textureUnit) serviceStoreData() bool {
	c := u.cu.comp
	if len(c.Ports.StoreData) == 0 {
		return false
	}
	port := c.Ports.StoreData[0]
	s := &u.state().StoreData
	progress := false
	if msg, ok := port.RetrieveIncoming(); ok {
		if _, accepted := msg.Payload.(storedata.Accepted); !accepted || len(s.Sent) == 0 || msg.RspTo != s.Sent[0].ID {
			panic("cu: out-of-order store data handshake")
		}
		c.TaskTracker().EndTask(s.Sent[0].Task)
		s.Sent = s.Sent[1:]
		progress = true
	}
	if len(s.Pending) == 0 {
		return progress
	}
	h := s.Pending[0]
	if h.ReadyAt > c.CurrentTime() {
		c.TickAt(h.ReadyAt)
		return progress
	}
	if !port.CanSend() {
		return progress
	}
	port.Send(h.Msg)
	s.Sent = append(s.Sent, sentStoreData{h.Msg.ID, h.Task})
	s.Pending[0] = storeDataOffer{}
	s.Pending = s.Pending[1:]
	return true
}
