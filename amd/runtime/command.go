package runtime

import (
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

type CommandKind uint8

const (
	CopyH2D CommandKind = iota
	CopyD2H
	LaunchKernel
	RecordEvent
	Noop
)

// Command contains an immutable submission descriptor. Kernel values are
// captured; copies refer to storage addresses. Ownership transfers from Runtime
// to component State when execution starts.
type Command struct {
	ID CommandID
	// AQLIndex is one-based, zero for a direct (non-ring) launch.
	AQLIndex uint64
	// LaunchID is one-based across all queues, zero for non-kernel work.
	LaunchID int
	// TrailingRelease requests a release after the dispatch, including
	// when the application's packet specifies no release of its own.
	TrailingRelease bool
	Kind            CommandKind
	Src, Dst        Ptr
	// Owned lists the allocations of the runtime itself that the command
	// releases when it completes: the host staging of an upload, and the
	// kernel arguments and packets of a launch, on every GPU it ran on.
	Owned []Ptr
	// Internal marks a copy that initializes an allocation of the runtime
	// itself: the code of a kernel, or the arguments or the packet of a
	// launch. The driver keeps such a copy coherent with the caches of a GPU
	// that may hold lines of its destination (see driver.Spec.UncachedGPUs).
	Internal bool
	// DiscardSource drops the contents of the host source when the copy
	// completes. The source stays allocated and reads as zero.
	DiscardSource   bool
	ByteSize        int
	Code            insts.CodeObjectValue
	Packets         []kernels.PacketValue
	PacketAddresses []Ptr
	GPUs            []int
}
