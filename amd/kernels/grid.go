package kernels

import (
	"slices"

	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// A Grid is a running instance of a kernel.
type Grid struct {
	CodeObject    *insts.KernelCodeObject
	Packet        *HsaKernelDispatchPacket
	PacketAddress uint64

	WorkGroups []*WorkGroup
	WorkItems  []*WorkItem
}

// NewGrid creates and returns a new grid object.
func NewGrid() *Grid {
	g := new(Grid)
	g.WorkGroups = make([]*WorkGroup, 0)
	g.WorkItems = make([]*WorkItem, 0)
	return g
}

// A WorkGroup is part of the kernel that runs on one ComputeUnit.
type WorkGroup struct {
	MultiMemberUnifiedGPU           bool
	UID                             uint64
	CodeObject                      *insts.KernelCodeObject
	Packet                          *HsaKernelDispatchPacket
	Preload                         KernargPreload
	PacketAddress                   uint64
	SizeX, SizeY, SizeZ             int
	IDX, IDY, IDZ                   int
	CurrSizeX, CurrSizeY, CurrSizeZ int

	Wavefronts []*Wavefront
	WorkItems  []*WorkItem
}

// NewWorkGroup creates a workgroup object.
func NewWorkGroup(id uint64) *WorkGroup {
	wg := new(WorkGroup)
	wg.UID = id
	wg.Wavefronts = make([]*Wavefront, 0)
	wg.WorkItems = make([]*WorkItem, 0)
	return wg
}

// addWorkItems adds the items, which stay in the array that the caller
// allocated for all of them.
func (wg *WorkGroup) addWorkItems(items []WorkItem) {
	wg.WorkItems = slices.Grow(wg.WorkItems, len(items))
	for i := range items {
		wg.WorkItems = append(wg.WorkItems, &items[i])
	}
}

// A Wavefront is a collection of work-items.
type Wavefront struct {
	UID           uint64
	CodeObject    *insts.KernelCodeObject
	Packet        *HsaKernelDispatchPacket
	PacketAddress uint64
	FirstWiFlatID int
	WG            *WorkGroup
	InitExecMask  uint64

	WorkItems []*WorkItem
	//for sampling
	FinishTime timing.VTimeInPicoSec
	IssueTime  timing.VTimeInPicoSec
}

// NewWavefront returns a new Wavefront.
func NewWavefront(id uint64) *Wavefront {
	wf := new(Wavefront)
	wf.UID = id
	wf.WorkItems = make([]*WorkItem, 0, 64)
	return wf
}

// A WorkItem defines a set of vector registers.
type WorkItem struct {
	WG            *WorkGroup
	IDX, IDY, IDZ int
}

// FlattenedID returns the work-item flattened ID.
func (wi *WorkItem) FlattenedID() int {
	return wi.IDX + wi.IDY*wi.WG.SizeX + wi.IDZ*wi.WG.SizeX*wi.WG.SizeY
}
