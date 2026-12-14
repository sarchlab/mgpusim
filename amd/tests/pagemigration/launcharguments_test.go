package pagemigration

import (
	"testing"

	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// leaveRoomForOneLaunch fills the page that the small allocations of a GPU
// share but for two slots: the arguments and the packet of one launch, which
// the launch after it must then take again.
func (s *system) leaveRoomForOneLaunch(gpu int) {
	s.t.Helper()

	page := s.page(s.ones[gpu-1]).VAddr

	var fillers []gpuruntime.Ptr
	for {
		ptr := s.local(gpu, 8)
		if s.page(ptr).VAddr != page {
			s.free(ptr) // The page is full: the overflow returns its own page.
			break
		}

		fillers = append(fillers, ptr)
	}

	for _, ptr := range fillers[len(fillers)-2:] {
		s.free(ptr)
	}
}

// A kernel reads the arguments of its own launch when they take the slot of
// an earlier launch's arguments, which its kernel read, and the copies are
// magic. On MI300X the MALL keeps the lines of the first arguments, which a
// magic copy does not reach: the runtime's copy of the second arguments
// therefore flushes the caches and goes through the GPU, and the second
// kernel copies its own input. The test fills the shared page of GPU 1 but
// for the slots of one launch, so that the second launch must reuse them.
// R9 Nano keeps kernel output in its L2, which a magic download does not
// see, so its path is checked in the driver tests instead.
func TestReusedLaunchArgumentsReachTheKernelWithMagicCopies(t *testing.T) {
	t.Run("mi300x", func(t *testing.T) {
		s := newSystem(t, "mi300x", magicCopies)

		const floats = groupFloats

		first := ramp(1, floats)
		second := ramp(5000, floats)

		// The data has pages of its own, so that only the launches use the
		// shared page of GPU 1.
		in1, out1 := s.local(1, s.pageSize), s.local(1, s.pageSize)
		in2, out2 := s.local(1, s.pageSize), s.local(1, s.pageSize)
		s.upload(in1, first)
		s.upload(in2, second)
		s.leaveRoomForOneLaunch(1)

		s.touch(1, out1, in1, floats)
		s.run()
		s.touch(1, out2, in2, floats)
		s.run()

		mustEqualFloats(t, "the first copy", s.download(out1, floats), first)
		mustEqualFloats(t, "the second copy, through reused arguments", s.download(out2, floats), second)
	})
}
