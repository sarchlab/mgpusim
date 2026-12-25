package kernels

// DispatchPacketBytes is the size and alignment of a slot in an AQL ring.
const DispatchPacketBytes = 64

// An HsaKernelDispatchPacket is an AQL packet for launching a kernel on a
// GPU. Reserved fields retain their zero values: the runtime never writes
// them, and JSON checkpoints omit them. Their positions preserve the AQL
// packet layout for binary encoding.
type HsaKernelDispatchPacket struct {
	Header             uint16
	Setup              uint16
	WorkgroupSizeX     uint16
	WorkgroupSizeY     uint16
	WorkgroupSizeZ     uint16
	_                  uint16
	GridSizeX          uint32
	GridSizeY          uint32
	GridSizeZ          uint32
	PrivateSegmentSize uint32
	GroupSegmentSize   uint32
	KernelObject       uint64
	KernargAddress     uint64
	_                  uint64
	CompletionSignal   uint64
}

// FenceScope is the two-bit HSA AQL acquire or release fence scope.
type FenceScope uint16

const (
	FenceScopeNone FenceScope = iota
	FenceScopeAgent
	FenceScopeSystem
)

const (
	aqlKernelDispatchType = 2
	aqlPacketTypeMask     = 0xff
	aqlBarrierBit         = 1 << 8
	aqlAcquireFenceShift  = 9
	aqlReleaseFenceShift  = 11
	aqlFenceScopeMask     = 3
)

// OrderedDispatchHeader encodes a kernel dispatch with the barrier bit set.
func OrderedDispatchHeader(acquire, release FenceScope) uint16 {
	if acquire > FenceScopeSystem || release > FenceScopeSystem {
		panic("kernels: invalid AQL fence scope")
	}
	return aqlKernelDispatchType | aqlBarrierBit |
		uint16(acquire)<<aqlAcquireFenceShift |
		uint16(release)<<aqlReleaseFenceShift
}

// AcquireFence reports the acquire scope of an explicitly encoded dispatch.
// Legacy runtime dispatches leave the header zero.
func (p HsaKernelDispatchPacket) AcquireFence() (FenceScope, bool) {
	if p.Header&aqlPacketTypeMask != aqlKernelDispatchType {
		return 0, false
	}
	return FenceScope((p.Header >> aqlAcquireFenceShift) & aqlFenceScopeMask), true
}

// ReleaseFence reports the release scope of an explicitly encoded dispatch.
// Legacy runtime dispatches leave the header zero.
func (p HsaKernelDispatchPacket) ReleaseFence() (FenceScope, bool) {
	if p.Header&aqlPacketTypeMask != aqlKernelDispatchType {
		return 0, false
	}
	return FenceScope((p.Header >> aqlReleaseFenceShift) & aqlFenceScopeMask), true
}
