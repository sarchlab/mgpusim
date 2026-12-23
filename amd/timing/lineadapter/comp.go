// Package lineadapter splits whole cache-line fills and writebacks into
// lower-cache accesses and rejoins their responses in address order.
package lineadapter

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

type Spec struct {
	Freq           timing.Freq `json:"freq"`
	LowerLineBytes int         `json:"lower_line_bytes"`
	// LowerMemory selects the memory channel independently for each fragment.
	LowerMemory    mem.AddressMapper    `json:"lower_memory"`
	Destination    messaging.RemotePort `json:"destination"`
	Width          int                  `json:"width"`
	MaxOutstanding int                  `json:"max_outstanding"`
	// CombineWrites keeps at most one write in flight to each lower line. A
	// write that arrives while an earlier write to its lower line is
	// unanswered joins the waiting write of that line: its dirty bytes go over
	// the earlier ones and the dirty masks are joined. The waiting write
	// leaves when the write in flight is answered, and every request in it is
	// answered only after the lower memory has answered that combined write.
	// A fill stays behind a write to its lower line that has not left yet.
	// Accesses to other lines, and a line that a single request writes, are
	// forwarded as without the option. A combined write that leaves counts
	// against Width like a fragment taken from Top in that cycle.
	CombineWrites bool `json:"combine_writes"`
	// A nonzero beat size serializes a write on a single-lane link.
	WriteBeatBytes int `json:"write_beat_bytes"`
}

func DefaultSpec() Spec {
	return Spec{Freq: timing.GHz, LowerLineBytes: 64, Width: 64, MaxOutstanding: 1024}
}

type parentRequest struct {
	RecvTaskID uint64
	Src        messaging.RemotePort
	Remaining  int
	Data       []byte
}

type fragment struct {
	Address    uint64
	Written    bool
	SendTaskID uint64
	ParentID   uint64
	Offset     int
	Size       int
}

// combinedWrite is the waiting write of a lower line: the data of the line
// with the dirty bytes of every write fragment that joined it, in the order
// they arrived.
type combinedWrite struct {
	PID       vm.PID
	Data      []byte
	DirtyMask []bool
	Members   []fragment
}

// combinedGroup is a combined write in flight and the fragments it carries
// that are still to be completed. Answered is set when the lower memory has
// answered the write and its first fragment is completed.
type combinedGroup struct {
	Line       uint64
	SendTaskID uint64
	Answered   bool
	Members    []fragment
}

type State struct {
	// The partially issued request stays at Top until its final fragment is sent.
	NextOffset     int
	WriteBeatsLeft int
	Parents        map[uint64]parentRequest
	Fragments      map[uint64]fragment

	// The fields below are used with Spec.CombineWrites. WriteInFlight maps a
	// lower line to the unanswered write that was sent to it. Waiting holds
	// the combined write of such a line. Ready lists the lines whose combined
	// write can leave, in the order in which their writes in flight were
	// answered. Combined maps a combined write in flight to its fragments.
	// Every entry belongs to a fragment of one of the at most
	// Spec.MaxOutstanding requests in Parents.
	WriteInFlight map[uint64]uint64
	Waiting       map[uint64]combinedWrite
	Ready         []uint64
	Combined      map[uint64]combinedGroup
}

type Resources struct{ XCDDirectory *xcd.Directory }
type Ports struct {
	Top    messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.responder"`
	Bottom messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
}
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Middlewares struct{ Forward *forwarder }
type forwarder struct{ c *Comp }

func (m *Middlewares) Initialize(c *Comp) {
	if c.Spec.WriteBeatBytes < 0 || (c.Spec.WriteBeatBytes > 0 && (c.Spec.Width != 1 || c.Spec.CombineWrites)) {
		panic("write beats require a single non-combining link")
	}
	if c.Spec.LowerLineBytes <= 0 || c.Spec.Width <= 0 || c.Spec.MaxOutstanding <= 0 {
		panic("invalid line adapter configuration")
	}
	if len(c.Spec.LowerMemory.Destinations) > 0 {
		if err := c.Spec.LowerMemory.Validate(); err != nil || c.Spec.Destination != "" {
			panic("lineadapter: invalid lower memory routing")
		}
		// A combined write goes where the fragments of its lower line go.
		if c.Spec.CombineWrites && spansDestinations(c.Spec.LowerMemory, uint64(c.Spec.LowerLineBytes)) {
			panic("lineadapter: a lower line spans two destinations")
		}
	} else if c.Spec.Destination == "" {
		panic("lineadapter: destination required")
	}
	m.Forward = &forwarder{c}
}

// spansDestinations reports whether two bytes of one lower line can have
// different routes: a stripe of several destinations ends inside a line, or a
// bound of the range beyond which requests go to the fallback lies inside one.
func spansDestinations(routes mem.AddressMapper, lower uint64) bool {
	if len(routes.Destinations) > 1 && routes.InterleavingSize%lower != 0 {
		return true
	}
	return routes.RangeHigh != 0 && (routes.RangeLow%lower != 0 || routes.RangeHigh%lower != 0)
}
func (m *forwarder) Handle(timing.Event) bool { return m.Tick() }
func (m *forwarder) Tick() bool {
	progress := false
	for i := 0; i < m.c.Spec.Width && m.respond(); i++ {
		progress = true
	}
	if m.c.State.WriteBeatsLeft > 0 {
		m.c.State.WriteBeatsLeft--
		return true
	}
	// Combined writes and the fragments of the requests at Top share Width. A
	// combined write leaves before the requests still at Top, so a fill at
	// Top follows the write it waited for.
	issued := 0
	for ; issued < m.c.Spec.Width && m.sendCombined(); issued++ {
		progress = true
	}
	// Retire one local writeback per tick. A following private writeback
	// gets its turn next tick. Fills and publications may use the lower
	// link in parallel with the local acknowledgement.
	retired := m.retirePublished()
	if retired {
		progress = true
		if _, _, private := m.privateWriteback(); private {
			return true
		}
	}
	for ; issued < m.c.Spec.Width && m.issue(); issued++ {
		progress = true
		// The last fragment exposes a new FIFO head. It can still use
		// this tick's local reply slot if it was free before issue.
		if !retired && m.c.State.NextOffset == 0 && m.retirePublished() {
			return true
		}
	}
	return progress
}

func (m *forwarder) privateWriteback() (messaging.Msg, memprotocol.WriteReq, bool) {
	req, ok := m.c.Ports.Top.PeekIncoming()
	w, write := req.Payload.(memprotocol.WriteReq)
	return req, w, ok && write && m.c.Resources.XCDDirectory.TracksSlice(req.Src)
}

func (m *forwarder) retirePublished() bool {
	c, s := m.c, &m.c.State
	d := c.Resources.XCDDirectory
	// When the reply port is full, preserve the normal forwarding path.
	// It has independent buffering and checks reply credit at completion.
	if d == nil || !c.Spec.CombineWrites || c.Spec.LowerLineBytes != 64 ||
		c.Spec.Width != 1 || s.NextOffset != 0 || !c.Ports.Top.CanSend() {
		return false
	}
	req, w, ok := m.privateWriteback()
	if !ok {
		return false
	}
	for _, addr := range []uint64{w.Address, w.Address + 64} {
		if _, busy := s.WriteInFlight[addr]; busy {
			return false
		}
		if _, waiting := s.Waiting[addr]; waiting {
			return false
		}
	}
	if !d.RetirePublished(req.Src, w) {
		return false
	}
	task := c.TaskTracker().StartReqIn(c, req)
	c.Ports.Top.RetrieveIncoming()
	c.Ports.Top.Send(messaging.Msg{ID: c.NewID(), RspTo: req.ID, Src: c.Ports.Top.AsRemote(), Dst: req.Src,
		Payload: memprotocol.WriteDoneRsp{}, TrafficBytes: 4})
	c.TaskTracker().EndReqIn(task)
	return true
}

func (m *forwarder) issue() bool {
	c := m.c
	req, ok := c.Ports.Top.PeekIncoming()
	if !ok || !c.Ports.Bottom.CanSend() {
		return false
	}
	s := &c.State
	offset := s.NextOffset
	if offset == 0 && len(s.Parents) >= c.Spec.MaxOutstanding {
		return false
	}
	lower := c.Spec.LowerLineBytes
	piece, total, bytes := split(req.Payload, offset, lower)
	address := addressOf(piece)
	join, wait := m.lineOrder(piece, address)
	if wait {
		return false
	}
	if offset == 0 {
		m.admit(req, piece, address, total)
	}
	write, isWrite := piece.(memprotocol.WriteReq)
	f := fragment{ParentID: req.ID, Offset: offset, Size: bytes, Address: address,
		Written: isWrite && (write.DirtyMask == nil || slices.Contains(write.DirtyMask, true))}
	if join {
		m.combine(write, f)
	} else {
		m.send(piece, f)
		if n := c.Spec.WriteBeatBytes; isWrite && n > 0 {
			s.WriteBeatsLeft = (bytes - 1) / n
		}
	}
	s.NextOffset = offset + bytes
	if s.NextOffset == total {
		s.NextOffset = 0
		c.Ports.Top.RetrieveIncoming()
	}
	return true
}

// admit starts the request at the head of Top, whose first fragment is piece.
func (m *forwarder) admit(req messaging.Msg, piece any, address uint64, total int) {
	c := m.c
	s := &c.State
	lower := c.Spec.LowerLineBytes
	if s.Parents == nil {
		s.Parents = make(map[uint64]parentRequest)
		s.Fragments = make(map[uint64]fragment)
	}
	p := parentRequest{
		Src: req.Src, Remaining: (int(address%uint64(lower)) + total + lower - 1) / lower,
		RecvTaskID: c.TaskTracker().StartReqIn(c, req),
	}
	if _, ok := piece.(memprotocol.ReadReq); ok {
		p.Data = make([]byte, total)
	} else if d := c.Resources.XCDDirectory; d != nil && d.TracksSlice(req.Src) {
		// Keep a racing publication ineligible while this eviction is
		// in flight, including the gap before its first lower reply.
		d.BlockStore(address)
	}
	s.Parents[req.ID] = p
}

// send issues the fragment f, whose request is piece, to the lower memory.
func (m *forwarder) send(piece any, f fragment) {
	c := m.c
	s := &c.State
	_, isWrite := piece.(memprotocol.WriteReq)
	id := c.NewID()
	traffic := 12
	if isWrite {
		traffic += f.Size
	}
	msg := messaging.Msg{
		ID: id, Src: c.Ports.Bottom.AsRemote(), Dst: m.lowerPort(f.Address),
		Payload: piece, TrafficBytes: traffic,
	}
	f.SendTaskID = c.TaskTracker().StartReqOut(c, msg, s.Parents[f.ParentID].RecvTaskID)
	c.Ports.Bottom.Send(msg)
	s.Fragments[id] = f
	if c.Spec.CombineWrites && isWrite {
		if s.WriteInFlight == nil {
			s.WriteInFlight = make(map[uint64]uint64)
		}
		s.WriteInFlight[m.lowerLine(f.Address)] = id
	}
}

func (m *forwarder) lowerPort(address uint64) messaging.RemotePort {
	if len(m.c.Spec.LowerMemory.Destinations) != 0 {
		return m.c.Spec.LowerMemory.Find(address)
	}
	return m.c.Spec.Destination
}

func (m *forwarder) lowerLine(address uint64) uint64 {
	lower := uint64(m.c.Spec.LowerLineBytes)
	return address / lower * lower
}

// lineOrder decides how the next fragment follows the earlier accesses to its
// lower line. Without Spec.CombineWrites it is sent at once. Otherwise a write
// joins the combined write of its line when the line has a write in flight or
// waiting, and a fill waits at Top while a write to its line has not left
// yet. So does a write of another address space than the waiting write.
func (m *forwarder) lineOrder(piece any, address uint64) (join, wait bool) {
	if !m.c.Spec.CombineWrites {
		return false, false
	}
	s := &m.c.State
	line := m.lowerLine(address)
	waiting, isWaiting := s.Waiting[line]
	write, isWrite := piece.(memprotocol.WriteReq)
	if !isWrite {
		return false, isWaiting
	}
	if isWaiting {
		return true, waiting.PID != write.PID
	}
	_, inFlight := s.WriteInFlight[line]
	return inFlight, false
}

// combine adds the write fragment f to the combined write of its lower line.
// The bytes of a later fragment replace those of an earlier one.
func (m *forwarder) combine(write memprotocol.WriteReq, f fragment) {
	s := &m.c.State
	line := m.lowerLine(write.Address)
	entry, ok := s.Waiting[line]
	if !ok {
		n := m.c.Spec.LowerLineBytes
		entry = combinedWrite{PID: write.PID, Data: make([]byte, n), DirtyMask: make([]bool, n)}
	}
	base := int(write.Address - line)
	for i, b := range write.Data {
		if write.DirtyMask == nil || write.DirtyMask[i] {
			entry.Data[base+i] = b
			entry.DirtyMask[base+i] = true
		}
	}
	entry.Members = append(entry.Members, f)
	if s.Waiting == nil {
		s.Waiting = make(map[uint64]combinedWrite)
	}
	s.Waiting[line] = entry
}

// sendCombined issues the combined write of the next line whose write in
// flight has been answered.
func (m *forwarder) sendCombined() bool {
	c := m.c
	s := &c.State
	if len(s.Ready) == 0 || !c.Ports.Bottom.CanSend() {
		return false
	}
	line := s.Ready[0]
	s.Ready = s.Ready[1:]
	w := s.Waiting[line]
	delete(s.Waiting, line)
	id := c.NewID()
	msg := messaging.Msg{
		ID: id, Src: c.Ports.Bottom.AsRemote(), Dst: m.lowerPort(line),
		Payload:      memprotocol.WriteReq{PID: w.PID, Address: line, Data: w.Data, DirtyMask: w.DirtyMask},
		TrafficBytes: 12 + len(w.Data),
	}
	// The combined write is traced under the first request that joined it.
	taskID := c.TaskTracker().StartReqOut(c, msg, s.Parents[w.Members[0].ParentID].RecvTaskID)
	c.Ports.Bottom.Send(msg)
	if s.Combined == nil {
		s.Combined = make(map[uint64]combinedGroup)
	}
	s.Combined[id] = combinedGroup{Line: line, SendTaskID: taskID, Members: w.Members}
	if s.WriteInFlight == nil {
		s.WriteInFlight = make(map[uint64]uint64)
	}
	s.WriteInFlight[line] = id
	return true
}

// writeAnswered frees the lower line of the answered write id and queues the
// combined write that waited for the line.
func (m *forwarder) writeAnswered(address, id uint64) {
	s := &m.c.State
	line := m.lowerLine(address)
	if inFlight, ok := s.WriteInFlight[line]; !ok || inFlight != id {
		return
	}
	delete(s.WriteInFlight, line)
	if _, waiting := s.Waiting[line]; waiting {
		s.Ready = append(s.Ready, line)
	}
}

// L2 sends aligned line fills and whole-line writebacks, including dirty masks.
func split(payload any, offset, lower int) (any, int, int) {
	switch r := payload.(type) {
	case memprotocol.ReadReq:
		total := int(r.AccessByteSize)
		size := fragmentSize(r.Address, total, offset, lower)
		r.Address += uint64(offset)
		r.AccessByteSize = uint64(size)
		return r, total, size
	case memprotocol.WriteReq:
		total := len(r.Data)
		size := fragmentSize(r.Address, total, offset, lower)
		r.Address += uint64(offset)
		r.Data = r.Data[offset : offset+size]
		if r.DirtyMask != nil {
			r.DirtyMask = r.DirtyMask[offset : offset+size]
		}
		return r, total, size
	default:
		panic("unexpected L2 request")
	}
}

func addressOf(payload any) uint64 {
	switch r := payload.(type) {
	case memprotocol.ReadReq:
		return r.Address
	case memprotocol.WriteReq:
		return r.Address
	}
	panic("unexpected lower-cache request")
}

func fragmentSize(address uint64, total, offset, lower int) int {
	if total <= offset {
		panic("empty lower-memory fragment")
	}
	return min(total-offset, lower-int((address+uint64(offset))%uint64(lower)))
}

func (m *forwarder) respond() bool {
	c := m.c
	rsp, ok := c.Ports.Bottom.PeekIncoming()
	if !ok {
		return false
	}
	s := &c.State
	if group, combined := s.Combined[rsp.RspTo]; combined {
		return m.respondCombined(rsp, group)
	}
	f, ok := s.Fragments[rsp.RspTo]
	if !ok {
		panic("unknown lower-cache response")
	}
	p := s.Parents[f.ParentID]
	if p.Remaining == 1 && !c.Ports.Top.CanSend() {
		return false
	}
	switch r := rsp.Payload.(type) {
	case memprotocol.DataReadyRsp:
		if p.Data == nil || len(r.Data) != f.Size {
			panic("invalid lower-cache read response")
		}
		copy(p.Data[f.Offset:], r.Data)
	case memprotocol.WriteDoneRsp:
		if p.Data != nil {
			panic("write response to a read")
		}
	default:
		panic("unexpected lower-cache response")
	}
	if directory := c.Resources.XCDDirectory; directory != nil {
		if f.Written {
			directory.RecordReply(p.Src, f.Address, f.ParentID)
		} else if p.Data != nil {
			directory.RecordFill(p.Src, f.Address)
		}
	}
	c.Ports.Bottom.RetrieveIncoming()
	c.TaskTracker().EndReqOut(f.SendTaskID)
	delete(s.Fragments, rsp.RspTo)
	if c.Spec.CombineWrites {
		m.writeAnswered(f.Address, rsp.RspTo)
	}
	m.finish(f.ParentID, p)
	return true
}

// respondCombined completes one fragment of an answered combined write for
// each call, so that the answer to each request finds room at Top. The lower
// response stays at Bottom until the last fragment is done.
func (m *forwarder) respondCombined(rsp messaging.Msg, group combinedGroup) bool {
	c := m.c
	s := &c.State
	if _, ok := rsp.Payload.(memprotocol.WriteDoneRsp); !ok {
		panic("unexpected response to a combined write")
	}
	f := group.Members[0]
	p := s.Parents[f.ParentID]
	if p.Remaining == 1 && !c.Ports.Top.CanSend() {
		return false
	}
	if directory := c.Resources.XCDDirectory; directory != nil && f.Written {
		directory.RecordReply(p.Src, f.Address, f.ParentID)
	}
	if !group.Answered {
		// The write ends before the first request it was traced under.
		c.TaskTracker().EndReqOut(group.SendTaskID)
		group.Answered = true
	}
	m.finish(f.ParentID, p)
	if group.Members = group.Members[1:]; len(group.Members) > 0 {
		s.Combined[rsp.RspTo] = group
		return true
	}
	c.Ports.Bottom.RetrieveIncoming()
	delete(s.Combined, rsp.RspTo)
	m.writeAnswered(group.Line, rsp.RspTo)
	return true
}

// finish counts an answered fragment of the request id and answers the
// request after its last fragment.
func (m *forwarder) finish(id uint64, p parentRequest) {
	c := m.c
	p.Remaining--
	if p.Remaining > 0 {
		c.State.Parents[id] = p
		return
	}
	var payload any = memprotocol.WriteDoneRsp{}
	if p.Data != nil {
		payload = memprotocol.DataReadyRsp{Data: p.Data}
	}
	c.Ports.Top.Send(messaging.Msg{
		ID: c.NewID(), RspTo: id, Src: c.Ports.Top.AsRemote(), Dst: p.Src,
		Payload: payload, TrafficBytes: 4 + len(p.Data),
	})
	c.TaskTracker().EndReqIn(p.RecvTaskID)
	delete(c.State.Parents, id)
}
