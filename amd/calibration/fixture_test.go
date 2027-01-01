package calibration

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

type fixture struct {
	t       *testing.T
	s       *sim.Simulation
	r       *runtime.Runtime
	q       runtime.CommandQueue
	ctx     runtime.Context
	storage *mem.Storage
	table   *vm.PageTable
	path    string
	replay  *waveReplay
	publish func() error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "run.sqlite3")
	s := sim.MakeBuilder().WithOutputPath(path).Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	storage := mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(12 * mem.GB).Build("GlobalStorage")
	spec := runtime.DefaultRuntimeSpec()
	spec.Log2PageSize = 12
	spec.AQLSlots, spec.AQLHost, spec.CodeAtImageOffset = 64, true, true
	spec.PlaceLinkedImageAtBase = true
	spec.Devices = []runtime.DeviceProperties{{CUCount: 4, DRAMSize: 4 * mem.GB}, {CUCount: 4, DRAMSize: 4 * mem.GB}}
	table := vm.NewPageTable(12)
	rt := runtime.NewRuntime(s, "Runtime", spec, table, storage)
	ctx := rt.Init()
	return &fixture{t: t, s: s, r: rt, ctx: ctx, q: rt.CreateCommandQueue(ctx), path: path, storage: storage, table: table}
}

func (f *fixture) install(path, arch string) {
	f.t.Helper()
	f.installWithTrace(path, arch, false)
}

func (f *fixture) installWithTrace(path, arch string, trace bool) {
	f.t.Helper()
	publish, err := InstallWaveClockWithTrace(f.s, f.r, path, arch, trace)
	if err != nil {
		f.t.Fatal(err)
	}
	f.publish = publish
	f.replay = f.r.Hooks()[0].(*waveHook).waveReplay
}

// Simulate the driver's small uploads and kernel writes using the same
// simulated page mappings. The synthetic code object is never executed.
func (f *fixture) page(ptr runtime.Ptr) vm.Page {
	f.t.Helper()
	page, ok := f.table.Find(f.r.QueuePID(f.q), uint64(ptr))
	if !ok {
		f.t.Fatalf("no mapping at %#x", ptr)
	}
	return page
}
func (f *fixture) write(ptr runtime.Ptr, data []byte) {
	f.t.Helper()
	for len(data) > 0 {
		page := f.page(ptr)
		offset := uint64(ptr) - page.VAddr
		n := min(page.PageSize-offset, uint64(len(data)))
		f.storage.Write(page.PAddr+offset, data[:n])
		ptr += runtime.Ptr(n)
		data = data[n:]
	}
}
func (f *fixture) read(ptr runtime.Ptr, n int) []byte {
	var result []byte
	f.r.InspectMemory(f.ctx, ptr, uint64(n), func(_ uint64, b []byte) { result = append(result, b...) })
	return result
}

func (f *fixture) takeKernel(q runtime.CommandQueue) runtime.Command {
	f.t.Helper()
	for cmd, ok := f.r.TakeCommand(q); ok; cmd, ok = f.r.TakeCommand(q) {
		if cmd.Kind == runtime.LaunchKernel {
			return cmd
		}
		if cmd.Kind != runtime.CopyH2D {
			f.t.Fatalf("unexpected command %v", cmd.Kind)
		}
		f.write(cmd.Dst, f.read(cmd.Src, cmd.ByteSize))
		f.r.CompleteCommand(q, cmd, 0)
	}
	f.t.Fatal("no launch")
	return runtime.Command{}
}

func (f *fixture) roundTrip() {
	f.t.Helper()
	if err := f.s.Initialize(); err != nil {
		f.t.Fatal(err)
	}
	file := filepath.Join(f.t.TempDir(), "checkpoint")
	if err := f.s.SaveCheckpoint(file); err != nil {
		f.t.Fatal(err)
	}
	*f.replay = waveReplay{}
	if err := f.s.LoadCheckpoint(file); err != nil {
		f.t.Fatal(err)
	}
}

func mustPanic(t *testing.T, want string, run func()) {
	t.Helper()
	defer func() {
		if got := recover(); got == nil || !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("panic = %v, want %q", got, want)
		}
	}()
	run()
}
