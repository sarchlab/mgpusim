package runtime

// AllocatorType selects physical-memory allocation for this platform.
type AllocatorType int

const (
	AllocatorDefault AllocatorType = iota
	AllocatorBuddy
)

type DeviceProperties struct {
	CUCount  int    `json:"cu_count"`
	DRAMSize uint64 `json:"dram_size"`
}

// RuntimeSpec owns allocation and device properties independently of Driver timing.
type RuntimeSpec struct {
	// AQLSlots is the number of 64-byte dispatch packets per physical GPU
	// queue. Zero keeps command-by-command submission.
	AQLSlots int  `json:"aql_slots,omitempty"`
	AQLHost  bool `json:"aql_host,omitempty"`
	// HostCopyKernelMaxBytes selects GPU dispatch for small user copies.
	// Only gfx942 timing platforms with GPU access to host memory may enable it.
	// Keep zero for emulation or magic copies. Bootstrap uploads always use the mover.
	HostCopyKernelMaxBytes uint64 `json:"host_copy_kernel_max_bytes,omitempty"`
	// HostMemoryBytes is the physical address space before the first GPU. Zero uses 4 GiB.
	HostMemoryBytes uint64 `json:"host_memory_bytes,omitempty"`
	Log2PageSize    uint64 `json:"log2_page_size"`
	// CPUPageTableBytes and GPUPageTableBytes reserve a prefix in each
	// physical device for the timing walkers. Zero keeps ordinary allocation.
	CPUPageTableBytes uint64             `json:"cpu_page_table_bytes"`
	GPUPageTableBytes uint64             `json:"gpu_page_table_bytes"`
	Allocator         AllocatorType      `json:"allocator"`
	Devices           []DeviceProperties `json:"devices"`
	// CacheLineBytes is the largest cache line of the GPUs, a power of two.
	// The allocations that share a page start at multiples of it, and of 256
	// bytes at least, so that no line holds bytes of two allocations. Zero
	// means 256 bytes, which covers the stock platforms. With lines of a page
	// or more, every allocation has whole pages of its own.
	CacheLineBytes uint64 `json:"cache_line_bytes,omitempty"`
	// CodeAtImageOffset places a kernel's code at the offset in a page that
	// it has in its code object image, the address a loader gives it that
	// maps the whole image at a page boundary. Caches that index by address
	// bits above the line number then see the layout of the image. Without
	// it the code starts its first page.
	CodeAtImageOffset bool `json:"code_at_image_offset,omitempty"`
	// PlaceLinkedImageAtBase makes CodeAtImageOffset use the address of
	// the first uploaded byte when .rodata precedes a kernel's entry.
	// Otherwise retain the historical placement at the entry symbol.
	PlaceLinkedImageAtBase bool `json:"place_linked_image_at_base,omitempty"`
}

func DefaultRuntimeSpec() RuntimeSpec { return RuntimeSpec{Log2PageSize: 12} }
