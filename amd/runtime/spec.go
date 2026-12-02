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
	// HostMemoryBytes is the physical address space before the first GPU. Zero uses 4 GiB.
	HostMemoryBytes uint64 `json:"host_memory_bytes,omitempty"`
	Log2PageSize    uint64 `json:"log2_page_size"`
	// CPUPageTableBytes and GPUPageTableBytes reserve a prefix in each
	// physical device for the timing walkers. Zero keeps ordinary allocation.
	CPUPageTableBytes uint64             `json:"cpu_page_table_bytes"`
	GPUPageTableBytes uint64             `json:"gpu_page_table_bytes"`
	Allocator         AllocatorType      `json:"allocator"`
	Devices           []DeviceProperties `json:"devices"`
}

func DefaultRuntimeSpec() RuntimeSpec { return RuntimeSpec{Log2PageSize: 12} }
