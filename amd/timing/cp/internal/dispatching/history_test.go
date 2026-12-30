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
				return r[rank%8].Mode // Physical XCD 0.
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
	launch := func(at timing.VTimeInPicoSec, count int) []xcdStart {
		return h.begin(cfg, at, req, 1, 3, 4, count)
	}
	if launch(0, 0) != nil || h.Global.Pipes != nil {
		t.Fatal("empty selection changed queue history")
	}
	launch(1, 3) // 3, 0, 1
	h.retire(3, 100)
	h.retire(0, 50)
	h.retire(1, 110)
	// XCD 0 uses the global end (110), XCD 3 just expired, XCD 2 never ran.
	got := launch(225, 4)
	want := []xcdStart{{Mode: protocol.XCDWake}, {Mode: protocol.XCDReuse},
		{Mode: protocol.XCDReuse}, {Mode: protocol.XCDCold}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// One overlapping partition keeps the device active. Late response
	// delivery cannot move its completion timestamp backwards.
	for d := range 3 {
		h.retire(d, 230)
	}
	if launch(500, 1)[0].Mode != protocol.XCDReuse {
		t.Fatal("forgot active XCD")
	}
	h.retire(3, 510)
	h.retire(3, 490)
	if launch(639, 1)[0].Mode != protocol.XCDWake {
		t.Fatal("lost most recent completion")
	}
	h.retire(3, 640)
	if launch(770, 1)[0].Mode != protocol.XCDCold {
		t.Fatal("device idle boundary")
	}
}

func TestHistoryNeedsLocalCompletionForWake(t *testing.T) {
	var h XCDHistory
	cfg := XCDTiming{Pipes: 4, GlobalIdle: 130, LocalIdle: 125}
	req := protocol.LaunchKernelReq{QueueID: 1}
	launch := func(at timing.VTimeInPicoSec, groups int) []xcdStart {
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
		if got.Mode != want {
			t.Fatalf("XCD %d got %d, want %d", die, got.Mode, want)
		}
	}
	// XCD 1 is active but has not yet completed any work. Only XCD 2
	// has a measured idle interval at the threshold.
	h.retire(2, 20)
	starts = launch(145, 8)
	if starts[3].Mode != protocol.XCDReuse || starts[4].Mode != protocol.XCDWake {
		t.Fatalf("active/expired XCD misclassified: %v", starts)
	}
}

func TestLocalExpiryDropsAllPipes(t *testing.T) {
	var h XCDHistory
	cfg := XCDTiming{Pipes: 2, GlobalIdle: 130, LocalIdle: 125, Exit: []timing.VTimeInPicoSec{30, 20}}
	launch := func(tick timing.VTimeInPicoSec, q, die int) xcdStart {
		return h.begin(cfg, tick, protocol.LaunchKernelReq{QueueID: uint64(q)}, q, die, 2, 1)[0]
	}
	launch(1, 1, 1)
	h.retire(1, 10)
	launch(11, 2, 1)
	h.retire(1, 12)
	// XCD 0 tracks the second launch even though only XCD 1 saw work.
	if got := launch(136, 2, 0); got.Mode != protocol.XCDReuse {
		t.Fatal(got)
	}
	if got := launch(137, 2, 1); got.Mode != protocol.XCDWake || got.NotBefore != 157 {
		t.Fatal(got)
	}
	// Another pipe arrives during exit. It cannot revive the original slot
	// or escape the release deadline held by the queued partition.
	if got := launch(145, 1, 1); got.Mode != protocol.XCDCold || got.NotBefore != 157 {
		t.Fatal(got)
	}
	if got := launch(149, 3, 1); got.Mode != protocol.XCDSwitch || got.NotBefore != 157 {
		t.Fatal(got)
	}
	h.retire(1, 165)
	h.retire(1, 166)
	h.retire(1, 167)
	if got := launch(168, 1, 0); got.Mode != protocol.XCDSwitch {
		t.Fatal(got)
	}
}

func TestExitWindowBoundaries(t *testing.T) {
	cfg := XCDTiming{Pipes: 2, GlobalIdle: 130, LocalIdle: 125, Exit: []timing.VTimeInPicoSec{30, 20}}
	for _, tc := range []struct {
		at, until timing.VTimeInPicoSec
		mode      protocol.XCDStartup
	}{
		{139, 0, protocol.XCDReuse},
		{140, 170, protocol.XCDCold},
		{141, 170, protocol.XCDCold},
		{169, 170, protocol.XCDCold},
		{170, 0, protocol.XCDCold},
		{171, 0, protocol.XCDCold},
	} {
		var h XCDHistory
		req := protocol.LaunchKernelReq{QueueID: 1}
		h.begin(cfg, 1, req, 1, 1, 2, 1)
		h.retire(1, 10)
		got := h.begin(cfg, tc.at, req, 1, 0, 2, 1)[0]
		if got.Mode != tc.mode || got.NotBefore != tc.until {
			t.Fatalf("time %d: %+v", tc.at, got)
		}
	}
}
