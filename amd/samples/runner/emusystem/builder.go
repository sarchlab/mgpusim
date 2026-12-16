// Package emusystem contains the configuration for emulation.
package emusystem

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/driver"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem/emugpu"
)

// driverGPUPortBufSize is the buffer size of the driver's "GPU" port. The v4
// driver auto-created 40M-deep buffers; 4096 is plenty for the emulation
// platform's per-cycle traffic.
const driverGPUPortBufSize = 4096

// Builder builds a hardware platform for emulation.
type Builder struct {
	simulation   *simulation.Simulation
	numGPUs      int
	log2PageSize uint64
	memoryBytes  uint64
	debugISA     bool
	archType     arch.Type
}

// MakeBuilder creates a new Builder with default parameters.
func MakeBuilder() Builder {
	return Builder{
		numGPUs:      4,
		memoryBytes:  4 * mem.GB,
		log2PageSize: 12,
	}
}

// WithSimulation sets the simulation to use.
func (b Builder) WithSimulation(s *simulation.Simulation) Builder {
	b.simulation = s
	return b
}

// WithNumGPUs sets the number of GPUs to use.
func (b Builder) WithNumGPUs(n int) Builder {
	b.numGPUs = n
	return b
}

// WithMemoryBytes sets the address range per host and GPU. Zero keeps the default.
func (b Builder) WithMemoryBytes(size uint64) Builder {
	if size != 0 {
		b.memoryBytes = size
	}
	return b
}

// WithLog2PageSize sets the page size as a power of 2.
func (b Builder) WithLog2PageSize(n uint64) Builder {
	b.log2PageSize = n
	return b
}

// WithDebugISA enables the ISA debugging feature, which dumps the wavefront
// states after each instruction. Call emugpu.CloseISADebuggers after execution
// to complete and close the logs; the sample finish function does this.
func (b Builder) WithDebugISA() Builder {
	b.debugISA = true
	return b
}

// WithArchitecture sets the GPU architecture for emulation.
func (b Builder) WithArchitecture(archType arch.Type) Builder {
	b.archType = archType
	return b
}

// Build registers the hardware platform and returns its Runtime. The Driver,
// GPUs, and all the connections register themselves with the simulation.
func (b Builder) Build() *gpuruntime.Runtime {
	storage := mem.MakeStorageBuilder().WithSimulation(b.simulation).
		WithCapacity(uint64(b.numGPUs+1) * b.memoryBytes).Build("GlobalStorage")
	pageTable := vm.MakePageTableBuilder().WithSimulation(b.simulation).
		WithLog2PageSize(b.log2PageSize).Build("PageTable")
	spec := driver.DefaultSpec()
	runtimeSpec := gpuruntime.DefaultRuntimeSpec()
	runtimeSpec.Log2PageSize = b.log2PageSize
	runtimeSpec.HostMemoryBytes = b.memoryBytes
	// The emulated GPUs have no address translation and no caches: they read
	// and write the storage that the driver copies to and from, so every copy
	// of the driver is magic, the runtime's own included, there are no page
	// faults, and nothing migrates.
	spec.UseMagicMemoryCopy = true
	spec.UncachedGPUs = true
	spec.PageMigration.Policy = driver.PageMigrationNone
	externalConn := directconnection.NewConnection("ExternalConn", b.simulation, timing.GHz)
	gpuBuilder := b.createGPUBuilder(pageTable, storage)
	cuCount := 64
	if b.archType == arch.CDNA4 {
		cuCount = 256
	}
	var ports []messaging.Port
	for i := 0; i < b.numGPUs; i++ {
		gpu := gpuBuilder.Build(fmt.Sprintf("GPU[%d]", i+1))
		ports = append(ports, gpu.CommandProcessorPort)
		spec.GPUs = append(spec.GPUs, gpu.CommandProcessorPort.AsRemote())
		runtimeSpec.Devices = append(runtimeSpec.Devices, gpuruntime.DeviceProperties{
			DRAMSize: b.memoryBytes, CUCount: cuCount,
		})
	}
	runtime := gpuruntime.NewRuntime(b.simulation, "Runtime", runtimeSpec, pageTable, storage)
	comp := driver.MakeBuilder().WithSimulation(b.simulation).WithSpec(spec).
		WithResources(driver.Resources{Runtime: runtime, PageTable: pageTable, GlobalStorage: storage}).Build("Driver")
	port := twowaybuffered.MakeBuilder().WithSimulation(b.simulation).
		WithSpec(twowaybuffered.Spec{
			IncomingCapacity: driverGPUPortBufSize,
			OutgoingCapacity: driverGPUPortBufSize,
		}).Build()
	comp.BindPort(driver.GPUPortName, port)
	externalConn.BindPort(port)
	for _, name := range []string{
		driver.PageMigrationPortName, driver.MigrationNotificationPortName,
	} {
		migrationPort := twowaybuffered.MakeBuilder().WithSimulation(b.simulation).
			WithSpec(twowaybuffered.DefaultSpec()).Build()
		comp.BindPort(name, migrationPort)
		externalConn.BindPort(migrationPort)
	}
	for _, p := range ports {
		externalConn.BindPort(p)
	}
	return runtime
}

func (b Builder) createGPUBuilder(
	pageTable *vm.PageTable,
	storage *mem.Storage,
) emugpu.Builder {
	gpuBuilder := emugpu.MakeBuilder().
		WithSimulation(b.simulation).
		WithPageTable(pageTable).
		WithLog2PageSize(b.log2PageSize).
		WithStorage(storage).
		WithArchitecture(b.archType)

	if b.debugISA {
		gpuBuilder = gpuBuilder.WithISADebugging()
	}

	return gpuBuilder
}
