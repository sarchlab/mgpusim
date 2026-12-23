// Package gpubuilder defines the interface for GPU builders used in timing
// simulation.
package gpubuilder

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm/pagetablemmu"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
)

// GPU is the externally visible handle of a built GPU. It replaces the v4
// sim.Domain: instead of registering external ports on a domain, the GPU
// builders return the port instances that the platform needs to wire the GPU
// to the driver, the MMU, and the other GPUs.
type GPU struct {
	// PageTableMMU is the optional GPU-local walker. Its Memory port is wired to the ordinary L2 banks.
	PageTableMMU *pagetablemmu.Comp

	// Name is the name the GPU was built with (e.g., "GPU[1]").
	Name string

	// CommandProcessor is the GPU's command processor. The platform
	// configuration uses it to set the driver destination port
	// (CommandProcessor.Spec.Driver) before the GPU is built.
	CommandProcessor *cp.Comp

	// CommandProcessorPort is the command processor's driver-facing port
	// (the CP's "ToDriver" port; v4 domain port "CommandProcessor").
	CommandProcessorPort messaging.Port

	// RDMARequestPort is the RDMA engine's outside request port (v4 domain
	// port "RDMARequest").
	RDMARequestPort messaging.Port

	// RDMADataPort is the RDMA engine's outside data port (v4 domain port
	// "RDMAData").
	RDMADataPort messaging.Port

	// TranslationPorts are the bottom ports of the L2 TLBs. They send
	// translation requests to the MMU over the inter-device network (v4
	// domain ports "Translation_xx").
	TranslationPorts []messaging.Port

	// PageMigrationPort is the command processor's "PageMigration" port,
	// which receives the driver's migration commands.
	PageMigrationPort messaging.Port

	// HostCopyPort accesses host DRAM independently of migration.
	HostCopyPort messaging.Port
	// QueuePort reads host-resident AQL packets over PCIe.
	QueuePort messaging.Port

	// DataMoverPort is the Outside port of the data mover, which reads the
	// pages that migrate to this GPU from the other GPUs. It is nil when the
	// GPU has no data mover: its builder was not told where the memory of
	// other GPUs is (PageMigrationConfig.PeerMemory).
	DataMoverPort messaging.Port

	// MigrationDataPort is the RDMA engine's "MigrationOutside" port, where
	// the data movers of the other GPUs reach the memory below the L2 caches
	// of this GPU.
	MigrationDataPort messaging.Port

	// AccessCounterPort is the RDMA engine's "AccessCounter" port, which
	// sends the access-counter notifications to the driver.
	AccessCounterPort messaging.Port

	// CacheLineBytes is the largest cache line of the GPU as built, which the
	// platform gives the runtime (RuntimeSpec.CacheLineBytes) so that no two
	// allocations share a line. The stock builders set it; a builder that
	// leaves it zero gets the runtime's default slot of 256 bytes, and a
	// platform whose GPUs have larger lines must configure the runtime
	// itself.
	CacheLineBytes uint64
}

// ExternalPorts returns all the ports of the GPU that connect to the
// inter-device network (the v4 Domain.Ports() equivalent).
func (g *GPU) ExternalPorts() []messaging.Port {
	ports := []messaging.Port{
		g.CommandProcessorPort,
		g.RDMARequestPort,
		g.RDMADataPort,
		g.PageMigrationPort, g.HostCopyPort,
	}

	if g.QueuePort != nil {
		ports = append(ports, g.QueuePort)
	}
	if g.DataMoverPort != nil {
		ports = append(ports, g.DataMoverPort)
	}

	ports = append(ports, g.MigrationDataPort, g.AccessCounterPort)
	if c := g.PageTableMMU; c != nil {
		ports = append(ports, c.Ports.Control, c.Ports.PageFault, c.Ports.FaultIn)
	} else {
		ports = append(ports, g.TranslationPorts...)
	}

	return ports
}

// GPUBuilder is the interface for building GPUs of different types.
type GPUBuilder interface {
	WithGPUID(id uint64) GPUBuilder
	WithMemAddrOffset(offset uint64) GPUBuilder
	WithRDMAAddressMapper(mapper mem.AddressMapper) GPUBuilder
	WithDriverPort(port messaging.RemotePort) GPUBuilder
	WithPageMigration(cfg PageMigrationConfig) GPUBuilder
	Build(name string) *GPU
}
