package pagemigration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// Run the existing no-return FP32 add kernel on alternate GPUs. Its
// first atomic faults on the other GPU's page. Each migration must
// preserve the updates made by the preceding owner.
func TestAtomicUpdatesFollowMigratingPage(t *testing.T) {
	s := newSystem(t, "mi300x")
	data, err := os.ReadFile(filepath.Join("..", "..", "benchmarks", "microbench", "atomicops", "atomic_operations.hsaco"))
	if err != nil {
		t.Fatal(err)
	}
	co := insts.LoadKernelCodeObjectFromBytes(data, "atomic_add_f32")
	if co == nil {
		t.Fatal("missing atomic_add_f32 kernel")
	}
	const threads = 256
	const ops = 8
	shared := s.unified(threads * floatBytes)
	want := ramp(1, threads)
	s.upload(shared, want)
	args := struct {
		Counters, Results       gpuruntime.Ptr
		Ops, Stride, LogSharing uint32
	}{Counters: shared, Ops: ops, Stride: floatBytes}
	for _, gpu := range []int{2, 1} {
		s.rt.EnqueueLaunchKernel(s.queues[gpu-1], co, [3]uint32{threads, 1, 1}, [3]uint16{threads, 1, 1}, &args)
		s.run()
		if owner := s.page(shared).DeviceID; owner != uint64(gpu) {
			t.Fatalf("page still on device %d, expected %d", owner, gpu)
		}
		for i := range want {
			want[i] += ops
		}
		mustEqualFloats(t, "atomic counters", s.download(shared, threads), want)
	}
	if st := s.stats(); st.Migrations < 2 || st.Faults < 2 {
		t.Fatalf("missing migrations: %+v", st)
	}
}
