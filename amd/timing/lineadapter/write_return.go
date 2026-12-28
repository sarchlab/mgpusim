package lineadapter

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
)

type writeReturn struct {
	ID, Due uint64
}

// returnWrites takes one response and releases at most one per tick.
// With one input per cycle and a maximum delay D, at most D replies
// remain after a tick. A blocked completion also stops admission.
func (m *forwarder) returnWrites() bool {
	c := m.c
	s := &c.State
	now := s.ReturnCycle
	retired := false
	if lane := s.readyReturn(now); lane >= 0 {
		q := s.WriteReturns[lane]
		if !m.complete(q[0].ID, memprotocol.WriteDoneRsp{}) {
			return false
		}
		s.WriteReturns[lane] = q[1:]
		retired = true
	}

	if rsp, ok := c.Ports.Bottom.PeekIncoming(); ok {
		_, write := rsp.Payload.(memprotocol.WriteDoneRsp)
		distant := write && slices.Contains(c.Spec.DistantWritePorts, rsp.Src)
		switch {
		case distant:
			due := now + uint64(c.Spec.WriteReturnCycles)
			s.WriteReturns[1] = append(s.WriteReturns[1], writeReturn{rsp.RspTo, due})
			c.Ports.Bottom.RetrieveIncoming()
		case !retired:
			retired = m.respond()
		case write:
			// The output is busy. Buffer the direct acknowledgement so
			// a following distant one can enter on the next cycle.
			s.WriteReturns[0] = append(s.WriteReturns[0], writeReturn{rsp.RspTo, now})
			c.Ports.Bottom.RetrieveIncoming()
		}
	}
	if len(s.WriteReturns[0])+len(s.WriteReturns[1]) > 0 {
		s.ReturnCycle++
		return true
	}
	return retired
}

// The older distant acknowledgement wins a tie. Each lane is FIFO.
func (s *State) readyReturn(now uint64) int {
	near, far := s.WriteReturns[0], s.WriteReturns[1]
	if len(far) > 0 && far[0].Due <= now && (len(near) == 0 || far[0].Due <= near[0].Due) {
		return 1
	}
	if len(near) > 0 {
		return 0
	}
	return -1
}
