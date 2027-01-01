package runtime

import (
	"encoding/binary"
	"fmt"

	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

// The runtime fires these hooks once per application kernel, including device
// copy kernels but excluding the internal helpers for host copies. Register
// hooks before submission. Hooks must not recursively submit application
// commands or advance simulation. Runtime staging helpers such as
// AllocateZeroedBuffer may enqueue internal uploads during launch preparation.
var (
	HookPosBeforeKernelLaunch = &hooking.HookPos{Name: "BeforeKernelLaunch"}
	HookPosKernelCompleted    = &hooking.HookPos{Name: "KernelCompleted"}
)

// LaunchInfo describes the submitted work after resolving local pointers.
// Hooks cannot change its identity, geometry or group allocation.
type LaunchInfo struct {
	LaunchID         int
	Queue            CommandQueue
	GPU              int
	Grid             [3]uint32
	Group            [3]uint16
	GroupSegmentSize uint32
}

// KernelLaunch is the *KernelLaunch item of HookPosBeforeKernelLaunch.
// Hooks may replace the private code and argument copies synchronously.
// Kernargs contains explicit bytes before zero padding. ImageAddress is
// the ELF address of the upload for CodeAtImageOffset placement.
type KernelLaunch struct {
	LaunchInfo
	CodeObject      *insts.KernelCodeObject
	Kernargs        []byte
	ImageAddress    uint64
	SharedImage     bool
	HostKernargs    bool
	TrailingRelease bool
	// FinalizeKernargs may fill addresses that depend on image placement.
	// Called once after placing the first image and before staging any
	// arguments. No callback is retained by the submitted command.
	FinalizeKernargs func([]byte)
}

// KernelCompletion is delivered by value before private launch storage is
// released. LaunchID matches the submission even across out-of-order queues.
type KernelCompletion struct {
	LaunchID  int
	Queue     CommandQueue
	CommandID CommandID
}

// LaunchCount counts application submissions across all queues.
func (r *Runtime) LaunchCount() int { return r.state.NextLaunch }

// SimulationEnded reports whether the host has completed all workload steps.
func (r *Runtime) SimulationEnded() bool { return r.state.TraceEnded }

func (r *Runtime) captureLaunch(cmd *Command, l KernelLaunch, args any) (KernelLaunch, any) {
	co := l.CodeObject
	if co.Symbol != nil {
		l.ImageAddress = co.Symbol.Value
		// A linked upload can start before the entry symbol. A launch hook
		// replacing the image still supplies its own upload address.
		if r.config.CodeAtImageOffset && r.config.PlaceLinkedImageAtBase && co.LinkedReadOnlyData && !l.SharedImage {
			if co.KernelCodeEntryByteOffset > l.ImageAddress {
				panic("runtime: linked kernel entry offset exceeds its symbol address")
			}
			l.ImageAddress -= co.KernelCodeEntryByteOffset
		}
	}
	l.GroupSegmentSize = co.GroupSegmentByteSize
	if args != nil {
		var packet kernels.HsaKernelDispatchPacket
		args = prepareLocalMemory(co, args, &packet)
		l.GroupSegmentSize = packet.GroupSegmentSize
	}
	if cmd.Kind == LaunchKernel {
		l.LaunchID = r.state.NextLaunch + 1
		if r.NumHooks() != 0 {
			r.applyLaunchHooks(&l, args)
			if l.Kernargs != nil {
				args = l.Kernargs
			} else {
				args = nil
			}
			cmd.TrailingRelease = l.TrailingRelease
		}
		if args == nil && l.CodeObject.KernargSegmentByteSize > 0 {
			panic("runtime: kernel arguments must be a non-nil pointer")
		}
		r.state.NextLaunch = l.LaunchID
		cmd.LaunchID = l.LaunchID
	}
	return l, args
}

func (r *Runtime) applyLaunchHooks(l *KernelLaunch, args any) {
	l.CodeObject = l.CodeObject.Clone()
	if args != nil {
		// An empty struct supplies zero explicit bytes for an implicit-only
		// segment. Preserve the distinction from a missing argument pointer.
		encoded, err := binary.Append([]byte{}, binary.LittleEndian, args)
		if err != nil {
			panic(fmt.Sprintf("runtime: kernel arguments cannot be encoded: %v", err))
		}
		l.Kernargs = encoded
	}
	info := l.LaunchInfo
	r.InvokeHook(hooking.HookCtx{Domain: r, Pos: HookPosBeforeKernelLaunch, Item: l})
	if l.LaunchInfo != info {
		panic("runtime: launch hook changed read-only launch information")
	}
	if l.CodeObject.KernargSegmentByteSize == 0 && len(l.Kernargs) != 0 {
		panic("runtime: zero-argument kernel requires nil arguments")
	}
}
