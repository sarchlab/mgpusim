// Package lineadapter splits whole cache-line fills and writebacks into
// lower-cache accesses and rejoins their responses in address order. It can
// pace the fills and record the lines of the cache above that are not yet in
// the lower memory.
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
	// ReadIntervalPicoseconds paces the read fragments. They take turns in
	// arrival order, one turn every ReadIntervalPicoseconds, and a fragment
	// leaves for the lower memory in the first cycle that is not before its
	// turn. An idle adapter saves no turns. Other requests pass the reads
	// that wait. The fetch of a line that an XCD is storing to
	// (Resources.Stores) takes no turn: the modeled L2 allocates a stored
	// line without reading memory. Zero does not pace.
	ReadIntervalPicoseconds int `json:"read_interval_picoseconds"`
	// Upper names the port of a cache above the adapter. A request from
	// another port is a copy that goes around that cache: it takes no turn.
	// Empty treats every requester alike.
	Upper messaging.RemotePort `json:"upper"`
	// UpperLines, when it is not zero, makes the adapter keep a record of the
	// lines of the cache at Upper, which has that many. The simulated cache
	// writes a line through at once. On the device the line stays unwritten
	// in the cache until another line takes its place, and the fill that
	// takes the place waits for the write. The record lists the lines of the
	// cache in the order in which the cache got them and tells which are
	// unwritten: every fill and every write of a line that is not unwritten
	// yet add a line, and the oldest line leaves a full cache. A paced fill
	// that makes an unwritten line leave takes its turn WriteBackPicoseconds
	// later. A copy around the cache takes its line out of the unwritten
	// lines. The fetch of a line that an XCD is storing to adds no line; the
	// write that follows does. UpperUnwrittenEvery starts the record with a
	// full cache in which every UpperUnwrittenEvery-th line is unwritten;
	// zero starts with an empty cache.
	UpperLines           int `json:"upper_lines"`
	UpperUnwrittenEvery  int `json:"upper_unwritten_every"`
	WriteBackPicoseconds int `json:"write_back_picoseconds"`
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
	NextOffset int
	Parents    map[uint64]parentRequest
	Fragments  map[uint64]fragment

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

	// The fields below are used with Spec.ReadIntervalPicoseconds. PacedReads
	// holds the read fragments that have taken a turn and wait for its cycle,
	// in the order of their turns. NextReadTurn is the time in picoseconds of
	// the first turn that a read can still take. Every entry belongs to a
	// fragment of one of the at most Spec.MaxOutstanding requests in Parents.
	PacedReads   []pacedRead
	NextReadTurn uint64

	// The fields below are used with Spec.UpperLines. UpperCount is the
	// number of lines in the cache above. UpperOrder lists them from the
	// oldest, after the UpperInitial lines that the record started with.
	// Unwritten holds the unwritten lines; an unwritten line in UpperOrder
	// that is not in Unwritten has left the cache. UpperStarted is set once
	// the record has its first lines (Spec.UpperUnwrittenEvery).
	UpperStarted bool
	UpperCount   int
	UpperInitial int
	UpperOrder   []upperRun
	Unwritten    map[uint64]bool
}

// upperRun is a part of the lines of the cache above in the order in which
// the cache got them: Clean lines that the cache read, or the unwritten line
// at Line when Clean is zero.
type upperRun struct {
	Clean int
	Line  uint64
}

// pacedRead is a read fragment that leaves for the lower memory in the cycle
// SendAt.
type pacedRead struct {
	PID      vm.PID
	Fragment fragment
	SendAt   uint64
}

// StoreQuery reports whether an XCD is storing to the line at an address and
// has not written it back.
type StoreQuery interface{ Storing(address uint64) bool }

// Resources holds the record of the XCDs' lines, which an interface between
// the L2s and the memory side keeps, and the stores whose fetches take no
// turn and add no line (Spec.ReadIntervalPicoseconds, Spec.UpperLines). Both
// are optional.
type Resources struct {
	XCDDirectory *xcd.Directory
	Stores       StoreQuery
}
type Ports struct {
	Top    messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.responder"`
	Bottom messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
}
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Middlewares struct{ Forward *forwarder }
type forwarder struct{ c *Comp }

func (m *Middlewares) Initialize(c *Comp) {
	if c.Spec.LowerLineBytes <= 0 || c.Spec.Width <= 0 || c.Spec.MaxOutstanding <= 0 ||
		c.Spec.ReadIntervalPicoseconds < 0 || c.Spec.UpperLines < 0 || c.Spec.UpperUnwrittenEvery < 0 ||
		c.Spec.WriteBackPicoseconds < 0 {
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
func (m *forwarder) Tick() bool               { return m.step(m.c.Spec.Freq.Cycle(m.c.CurrentTime())) }

// step is one cycle of the adapter, the cycle now of its clock.
func (m *forwarder) step(now uint64) bool {
	progress := false
	for i := 0; i < m.c.Spec.Width && m.respond(); i++ {
		progress = true
	}
	// Combined writes, paced reads whose turn has come and the fragments of
	// the requests at Top share Width. A combined write leaves before the
	// requests still at Top, so a fill at Top follows the write it waited for.
	issued := 0
	for ; issued < m.c.Spec.Width && m.sendCombined(); issued++ {
		progress = true
	}
	for ; issued < m.c.Spec.Width && m.sendPaced(now); issued++ {
		progress = true
	}
	for ; issued < m.c.Spec.Width && m.issue(now); issued++ {
		progress = true
	}
	// A read whose turn is in the cycle it arrived.
	for ; issued < m.c.Spec.Width && m.sendPaced(now); issued++ {
		progress = true
	}
	return progress
}

// pace gives the read fragment f, which arrives in the cycle now, its turn and
// puts it among the paced reads, unless an XCD is storing to the line of f or
// reads are not paced. A fill that replaces an unwritten line of the cache
// above has its turn after the write of that line.
func (m *forwarder) pace(read memprotocol.ReadReq, f fragment, now uint64) bool {
	c := m.c
	s := &c.State
	if c.Resources.Stores != nil && c.Resources.Stores.Storing(f.Address) {
		return false
	}
	writeBack := uint64(0)
	if c.Spec.UpperLines > 0 && m.fillUpper(m.lowerLine(f.Address)) {
		writeBack = uint64(c.Spec.WriteBackPicoseconds)
	}
	interval := uint64(c.Spec.ReadIntervalPicoseconds)
	if interval == 0 {
		return false
	}
	period := uint64(c.Spec.Freq.Period())
	turn := max(now*period, s.NextReadTurn) + writeBack
	s.NextReadTurn = turn + interval
	s.PacedReads = append(s.PacedReads, pacedRead{PID: read.PID, Fragment: f, SendAt: (turn + period - 1) / period})
	return true
}

// fillUpper records that the cache above reads line, and reports whether the
// line takes the place of an unwritten line.
func (m *forwarder) fillUpper(line uint64) bool {
	s := &m.c.State
	// The simulated cache has lost a line that the record still holds.
	m.dropUpper(line)
	unwritten := m.placeUpper()
	if n := len(s.UpperOrder); n > 0 && s.UpperOrder[n-1].Clean > 0 {
		s.UpperOrder[n-1].Clean++
	} else {
		s.UpperOrder = append(s.UpperOrder, upperRun{Clean: 1})
	}
	return unwritten
}

// writeUpper records that the cache above writes line.
func (m *forwarder) writeUpper(line uint64) {
	s := &m.c.State
	if s.Unwritten[line] {
		return
	}
	m.placeUpper()
	if s.Unwritten == nil {
		s.Unwritten = make(map[uint64]bool)
	}
	s.Unwritten[line] = true
	s.UpperOrder = append(s.UpperOrder, upperRun{Line: line})
}

// dropUpper records that the cache above no longer holds line.
func (m *forwarder) dropUpper(line uint64) {
	s := &m.c.State
	if s.Unwritten[line] {
		delete(s.Unwritten, line)
		s.UpperCount--
	}
}

// placeUpper makes room for one more line in the record of the cache above.
// The oldest line leaves a full cache; placeUpper reports whether that line
// was unwritten.
func (m *forwarder) placeUpper() bool {
	c := m.c
	s := &c.State
	if !s.UpperStarted {
		s.UpperStarted = true
		if c.Spec.UpperUnwrittenEvery > 0 {
			s.UpperCount, s.UpperInitial = c.Spec.UpperLines, c.Spec.UpperLines
		}
	}
	if s.UpperCount < c.Spec.UpperLines {
		s.UpperCount++
		return false
	}
	if s.UpperInitial > 0 {
		s.UpperInitial--
		return s.UpperInitial%c.Spec.UpperUnwrittenEvery == 0
	}
	for len(s.UpperOrder) > 0 {
		oldest := &s.UpperOrder[0]
		if oldest.Clean > 1 {
			oldest.Clean--
			return false
		}
		s.UpperOrder = s.UpperOrder[1:]
		if oldest.Clean == 1 {
			return false
		}
		if s.Unwritten[oldest.Line] {
			delete(s.Unwritten, oldest.Line)
			return true
		}
	}
	return false
}

// sendPaced issues the paced read whose turn is first once its cycle has
// come, and otherwise wakes the adapter for that cycle.
func (m *forwarder) sendPaced(now uint64) bool {
	c := m.c
	s := &c.State
	if len(s.PacedReads) == 0 {
		return false
	}
	r := s.PacedReads[0]
	if now < r.SendAt {
		c.TickAt(timing.VTimeInPicoSec(r.SendAt) * c.Spec.Freq.Period())
		return false
	}
	if !c.Ports.Bottom.CanSend() {
		return false
	}
	s.PacedReads = s.PacedReads[1:]
	m.send(memprotocol.ReadReq{PID: r.PID, Address: r.Fragment.Address, AccessByteSize: uint64(r.Fragment.Size)},
		r.Fragment)
	return true
}

func (m *forwarder) issue(now uint64) bool {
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
	read, isRead := piece.(memprotocol.ReadReq)
	// A request that does not come from the cache above goes around it.
	around := c.Spec.Upper != "" && req.Src != c.Spec.Upper
	if c.Spec.UpperLines > 0 {
		if line := m.lowerLine(address); around {
			m.dropUpper(line)
		} else if f.Written {
			m.writeUpper(line)
		}
	}
	if join {
		m.combine(write, f)
	} else if !isRead || around || !m.pace(read, f, now) {
		m.send(piece, f)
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
			directory.Record(p.Src, f.Address)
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
		directory.Record(p.Src, f.Address)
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
