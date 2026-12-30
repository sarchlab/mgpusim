package dispatching

import (
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func TestQueueHistory(t *testing.T) {
	cfg := XCDTiming{Pipes: 4, GlobalIdle: 130, LocalIdle: 125}
	for _, tc := range []struct {
		name   string
		middle int
		gap    timing.VTimeInPicoSec
		want   protocol.XCDStartup
	}{
		{"same", 1, 15, protocol.XCDReuse},
		{"different pipe", 2, 15, protocol.XCDReuse},
		{"same pipe, different slot", 5, 15, protocol.XCDSwitch},
		{"expired", 5, 220, protocol.XCDCold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h XCDHistory
			launch := func(q int, now timing.VTimeInPicoSec) protocol.XCDStartup {
				rank := 8 - q + 2
				r := h.begin(cfg, now, protocol.LaunchKernelReq{QueueID: uint64(q)}, rank, (-rank)&7, 8, 8)
				for d := range 8 {
					h.retire(d, now+1)
				}
				return r[rank%8] // Physical XCD 0.
			}
			if launch(1, 0) != protocol.XCDCold {
				t.Fatal("first use must be cold")
			}
			launch(tc.middle, 16)
			if got := launch(1, 17+tc.gap); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHistoryTracksOnlyParticipatingDies(t *testing.T) {
	var h XCDHistory
	cfg := XCDTiming{Pipes: 4, GlobalIdle: 130, LocalIdle: 125}
	req := protocol.LaunchKernelReq{QueueID: 1}
	launch := func(at timing.VTimeInPicoSec, count int) []protocol.XCDStartup {
		return h.begin(cfg, at, req, 1, 3, 4, count)
	}
	if launch(0, 0) != nil || h.Pipes != nil {
		t.Fatal("empty selection changed queue history")
	}
	launch(1, 3) // 3, 0, 1
	h.retire(3, 100)
	h.retire(0, 50)
	h.retire(1, 110)
	// XCD 0 uses the global end (110), XCD 3 just expired, XCD 2 never ran.
	got := launch(225, 4)
	want := []protocol.XCDStartup{protocol.XCDWake, protocol.XCDReuse, protocol.XCDReuse, protocol.XCDCold}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// One overlapping partition keeps the device active. Late response
	// delivery cannot move its completion timestamp backwards.
	for d := range 3 {
		h.retire(d, 230)
	}
	if launch(500, 1)[0] != protocol.XCDReuse {
		t.Fatal("forgot active XCD")
	}
	h.retire(3, 510)
	h.retire(3, 490)
	if launch(639, 1)[0] != protocol.XCDWake {
		t.Fatal("lost most recent completion")
	}
	h.retire(3, 640)
	if launch(770, 1)[0] != protocol.XCDCold {
		t.Fatal("device idle boundary")
	}
}

func TestHistoryNeedsLocalCompletionForWake(t *testing.T) {
	var h XCDHistory
	cfg := XCDTiming{Pipes: 4, GlobalIdle: 130, LocalIdle: 125}
	req := protocol.LaunchKernelReq{QueueID: 1}
	launch := func(at timing.VTimeInPicoSec, groups int) []protocol.XCDStartup {
		return h.begin(cfg, at, req, 2, 6, 8, groups)
	}
	// A two-group driver copy touched only XCDs 6 and 7.
	launch(1, 2)
	h.retire(6, 10)
	h.retire(7, 11)
	starts := launch(15, 8)
	for stripe, got := range starts {
		die := (stripe + 6) % 8
		want := protocol.XCDCold
		if die == 0 || die == 6 || die == 7 {
			want = protocol.XCDReuse
		}
		if got != want {
			t.Fatalf("XCD %d got %d, want %d", die, got, want)
		}
	}
	// XCD 1 is active but has not yet completed any work. Only XCD 2
	// has a measured idle interval at the threshold.
	h.retire(2, 20)
	starts = launch(145, 8)
	if starts[3] != protocol.XCDReuse || starts[4] != protocol.XCDWake {
		t.Fatalf("active/expired XCD misclassified: %v", starts)
	}
}
