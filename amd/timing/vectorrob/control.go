package vectorrob

import (
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

type controlState int

const (
	controlStateEnabled controlState = iota
	controlStatePaused
	controlStateDraining
)

// processControlMsg advances one control command. Drain holds subsequent commands until all
// admitted work retires. Synchronous commands commit once the ACK can be sent.
func (m *pipeline) processControlMsg() bool {
	c := &m.comp.State
	port := m.comp.Ports.Control
	if c.ControlState == controlStateDraining {
		if len(c.Entries) != 0 || !port.CanSend() {
			return false
		}
		sendReply(port, m.comp.NewID(), c.CurrentCmdID, c.CurrentCmdSrc, memcontrolprotocol.CmdDrain, "")
		c.ControlState = controlStatePaused
		return true
	}
	msg, ok := port.PeekIncoming()
	if !ok {
		return false
	}
	req, ok := msg.Payload.(memcontrolprotocol.Req)
	if !ok {
		port.RetrieveIncoming()
		return true
	}
	if req.Command == memcontrolprotocol.CmdDrain {
		c.ControlState, c.CurrentCmdID, c.CurrentCmdSrc = controlStateDraining, msg.ID, msg.Src
		port.RetrieveIncoming()
		return true
	}
	if !port.CanSend() {
		return false
	}
	reason := ""
	switch req.Command {
	case memcontrolprotocol.CmdReset:
		m.reset()
		c.ControlState, c.CurrentCmdID, c.CurrentCmdSrc = controlStateEnabled, 0, ""
	case memcontrolprotocol.CmdEnable:
		c.ControlState = controlStateEnabled
	case memcontrolprotocol.CmdPause:
		c.ControlState = controlStatePaused
	default:
		reason = memcontrolprotocol.ErrUnsupported
	}
	sendReply(port, m.comp.NewID(), msg.ID, msg.Src, req.Command, reason)
	port.RetrieveIncoming()
	return true
}

func sendReply(
	port messaging.Port, id, reqID uint64, dst messaging.RemotePort, cmd memcontrolprotocol.Command, reason string,
) {
	port.Send(messaging.Msg{ID: id, Src: port.AsRemote(), Dst: dst, RspTo: reqID,
		Payload: memcontrolprotocol.Rsp{Command: cmd, Success: reason == "", Error: reason}})
}

// drainIncoming releases all queued input and closes the corresponding port-buffer tasks.
func drainIncoming(port messaging.Port) {
	for {
		if _, ok := port.RetrieveIncoming(); !ok {
			return
		}
	}
}
