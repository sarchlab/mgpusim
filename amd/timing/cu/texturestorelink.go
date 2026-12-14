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
	// A ready payload held at the TA data exit because the link is occupied.
	Stalled               bool
	StallStart, StallTime timing.VTimeInPicoSec
}

func (s *storeDataSource) wait(now timing.VTimeInPicoSec, blocked bool) {
	if s.Stalled == blocked {
		return
	}
	if blocked {
		s.StallStart = now
	} else {
		s.StallTime += now - s.StallStart
	}
	s.Stalled = blocked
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
// The payload shares the address's TA traversal and then StoreDataLatency
// further data stages; its latches are those stages plus the pair entries.
// The address exit does not wait for the data exit: while the first payload
// of a stream waits for its address at the L1 data banks, StoreDataWaitEntries
// later payloads queue behind it and their addresses go on, so a stream of
// one-beat payloads keeps one batch per cycle after that first wait.
func (u *textureUnit) queueStoreData(b *textureBatch) bool {
	c := u.cu.comp
	if c.Spec.Texture.StorePairEntries == 0 || len(b.Members) == 0 || len(b.Members[0].Sectors) == 0 {
		return true
	}
	s := &u.state().StoreData
	stages := c.Spec.Texture.TALatency + c.Spec.Texture.StoreDataLatency
	if len(s.Pending)+len(s.Sent) >= stages+c.Spec.Texture.StorePairEntries+c.Spec.Texture.StoreDataWaitEntries {
		return false
	}
	b.PayloadID = c.NewID()
	lines := make([]storedata.Line, len(b.Members))
	size, lanes := 0, 0
	for i := range b.Members {
		lanes += b.Members[i].StoreLanes
		m := &b.Members[i].Message
		w := m.Payload.(memprotocol.WriteReq)
		lines[i] = storedata.Line{Data: w.Data, DirtyMask: w.DirtyMask}
		size += len(w.Data)
		w.Data = nil
		w.DirtyMask = nil
		m.Payload = w
		m.TrafficBytes = 4
	}
	at := c.CurrentTime() + timing.VTimeInPicoSec(stages)*c.Spec.Freq.Period()
	offer := storeDataOffer{
		Msg: messaging.Msg{ID: b.PayloadID, Src: c.Ports.StoreData[0].AsRemote(), Dst: c.Spec.StoreDataTarget,
			TrafficBytes: 4 + size, Payload: storedata.Batch{Lines: lines, Lanes: lanes}},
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
		s.wait(c.CurrentTime(), false)
		return progress
	}
	h := s.Pending[0]
	if h.ReadyAt > c.CurrentTime() {
		s.wait(c.CurrentTime(), false)
		c.TickAt(h.ReadyAt)
		return progress
	}
	s.wait(c.CurrentTime(), !port.CanSend())
	if !port.CanSend() {
		return progress
	}
	port.Send(h.Msg)
	s.Sent = append(s.Sent, sentStoreData{h.Msg.ID, h.Task})
	s.Pending[0] = storeDataOffer{}
	s.Pending = s.Pending[1:]
	return true
}
