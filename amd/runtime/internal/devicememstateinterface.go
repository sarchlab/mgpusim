package internal

// A DeviceMemoryState handles the internal memory allocation algorithms
type DeviceMemoryState interface {
	setInitialAddress(addr uint64)
	getInitialAddress() uint64
	setStorageSize(size uint64)
	getStorageSize() uint64
	addSinglePAddr(addr uint64)
	popNextAvailablePAddrs() uint64
	noAvailablePAddrs() bool
	allocateMultiplePages(numPages int) []uint64
}

// NewDeviceMemoryState creates a new device memory state based on allocator type.
func NewDeviceMemoryState(log2pagesize uint64, allocator AllocatorType) DeviceMemoryState {
	switch allocator {
	case AllocatorTypeDefault:
		return newDeviceRegularMemoryState(log2pagesize)
	case AllocatorTypeBuddy:
		return newDeviceBuddyMemoryState(log2pagesize)
	default:
		panic("Invalid memory allocator type")
	}
}

func newDeviceRegularMemoryState(log2pagesize uint64) DeviceMemoryState {
	return &deviceMemoryStateImpl{
		log2PageSize: log2pagesize,
	}
}

// original implementation of DeviceMemoryState holding free addresses in array
type deviceMemoryStateImpl struct {
	log2PageSize    uint64
	initialAddress  uint64
	storageSize     uint64
	availablePAddrs []uint64
}

// setInitialAddress places the device at addr and lists its frames: the
// pages that lie whole within its span. A span that is not a multiple of the
// page size ends with a partial frame, which is not listed: a page there
// would reach into the span of the next device, and a write to it would
// reach the memory of that device. A span smaller than a page has no frame.
func (dms *deviceMemoryStateImpl) setInitialAddress(addr uint64) {
	dms.initialAddress = addr

	pageSize := uint64(1 << dms.log2PageSize)
	count := dms.storageSize / pageSize
	for i := uint64(0); i < count; i++ {
		dms.addSinglePAddr(dms.initialAddress + i*pageSize)
	}
}

func (dms *deviceMemoryStateImpl) getInitialAddress() uint64 {
	return dms.initialAddress
}

func (dms *deviceMemoryStateImpl) setStorageSize(size uint64) {
	dms.storageSize = size
}

func (dms *deviceMemoryStateImpl) getStorageSize() uint64 {
	return dms.storageSize
}

// addSinglePAddr lists a frame as free: at initialization, and when a page
// that maps it is freed. A frame that does not lie whole within the span of
// the device is not listed. The allocator of an older executable could map a
// page at the partial frame that ends a span which is not a multiple of the
// page size, reaching into the next device; a checkpoint restores that page
// as it was, and when it is freed the frame is discarded rather than handed
// out again.
func (dms *deviceMemoryStateImpl) addSinglePAddr(addr uint64) {
	pageSize := uint64(1) << dms.log2PageSize
	if addr < dms.initialAddress || addr-dms.initialAddress > dms.storageSize ||
		dms.storageSize-(addr-dms.initialAddress) < pageSize {
		return
	}

	dms.availablePAddrs = append(dms.availablePAddrs, addr)
}

func (dms *deviceMemoryStateImpl) popNextAvailablePAddrs() uint64 {
	nextPAddr := dms.availablePAddrs[0]
	dms.availablePAddrs = dms.availablePAddrs[1:]
	return nextPAddr
}

func (dms *deviceMemoryStateImpl) noAvailablePAddrs() bool {
	return len(dms.availablePAddrs) == 0
}

func (dms *deviceMemoryStateImpl) allocateMultiplePages(
	numPages int,
) (pAddrs []uint64) {
	for i := 0; i < numPages; i++ {
		pAddr := dms.popNextAvailablePAddrs()
		pAddrs = append(pAddrs, pAddr)
	}
	return pAddrs
}
