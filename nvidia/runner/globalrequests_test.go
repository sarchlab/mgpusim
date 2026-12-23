package runner_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/nvidia/benchmark"
	"github.com/sarchlab/mgpusim/v5/nvidia/platform"
	"github.com/sarchlab/mgpusim/v5/nvidia/smsp"
)

// requestLog collects the line address of every request that an SMSP sends.
type requestLog struct{ lines []uint64 }

func (l *requestLog) Func(ctx hooking.HookCtx) {
	if ctx.Pos != messaging.HookPosPortMsgSend {
		return
	}

	switch req := ctx.Item.(messaging.Msg).Payload.(type) {
	case memprotocol.ReadReq:
		l.lines = append(l.lines, req.Address/128*128)
	case memprotocol.WriteReq:
		l.lines = append(l.lines, req.Address/128*128)
	}
}

// globalRequests simulates one warp that runs the given instructions (mask
// included) and returns the lines it requests, sorted, and the number of
// instructions executed.
func globalRequests(t *testing.T, insts ...string) ([]uint64, uint64) {
	t.Helper()

	dir := writeMaskedTrace(t, [][]string{insts})

	s := sim.MakeBuilder().Build()
	defer func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	}()

	device := platform.H100()
	device.LaunchOverheadLatency = 5
	device.GPU.NumSMs = 2
	p := platform.Build(s, device)

	log := &requestLog{}
	for _, port := range s.Ports() {
		if strings.HasSuffix(string(port.AsRemote()), ".ToVectorMem") {
			port.AcceptHook(log)
		}
	}

	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}

	for _, exec := range benchmark.Load(dir).TraceExecs {
		exec.Run(p.Driver)
	}

	p.Driver.TickLater()

	if err := s.Engine().Run(); err != nil {
		t.Fatal(err)
	}

	if n := p.Driver.UnfinishedKernels(); n != 0 {
		t.Fatalf("%d kernels did not finish", n)
	}

	var count uint64
	for _, sm := range p.Devices[0].SMList {
		for _, sp := range sm.SMSPs {
			count += sp.GetTotalInstsCount()
		}
	}

	slices.Sort(log.lines)

	return log.lines, count
}

func TestGlobalRequestsCoverEveryActiveLane(t *testing.T) {
	cases := []struct {
		name  string
		inst  string
		lines []uint64
	}{
		{"address list beyond int32", "00000007 0 STG.E 2 R6 R9 4 0 0x1000 0x80001000 0x80001080 0",
			[]uint64{0x1000, 0x80001000, 0x80001080}},
		{"deltas beyond int32", "00000007 0 STG.E 2 R6 R9 4 2 0x1000 2147483648 128 0",
			[]uint64{0x1000, 0x80001000, 0x80001080}},
		{"negative delta beyond int32", "00000003 1 R4 LDG.E 1 R6 4 2 0x90000000 -2147483776 0",
			[]uint64{0xfffff80, 0x90000000}},
		{"coalesced load", "ffffffff 1 R4 LDG.E 1 R6 4 1 0x1000 4 0", []uint64{0x1000}},
		{"load without active lanes", "00000000 1 R4 LDG.E 1 R6 4 1 0x1000 4 0", nil},
		{"store without active lanes", "00000000 0 STG.E 2 R6 R9 4 2 0x0 0", nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The dependent add runs only once the access has completed.
			got, insts := globalRequests(t, c.inst, "ffffffff 1 R5 IADD3 1 R4 0 0")

			want := make([]uint64, 0, len(c.lines))
			for _, line := range c.lines {
				want = append(want, smsp.HashAddress(line, 7))
			}

			slices.Sort(want)

			if !slices.Equal(got, want) {
				t.Errorf("requested lines %#x, want %#x", got, want)
			}

			if insts != 3 {
				t.Errorf("%d instructions executed, want 3", insts)
			}
		})
	}
}

// A shared load without active lanes only takes its issue slot, not the
// shared-memory latency.
func TestSharedAccessWithoutActiveLanes(t *testing.T) {
	cycles := func(inst string) uint64 {
		insts := make([]string, 200)
		for i := range insts {
			insts[i] = inst
		}

		return simCycles(t, writeMaskedTrace(t, [][]string{insts}))
	}

	off := cycles("00000000 1 R4 LDS 1 R4 4 1 0x0 0 0")
	on := cycles("ffffffff 1 R4 LDS 1 R4 4 1 0x7efb00000000 4 0")

	if on < off+200*30 {
		t.Fatalf("200 dependent loads: %d cycles without active lanes, %d with", off, on)
	}
}
