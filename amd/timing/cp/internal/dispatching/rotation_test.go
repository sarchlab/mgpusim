package dispatching

import (
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/sim/messaging"
)

// The 16-WG probe issues two groups per XCD per launch. Eight XCDs
// together repeat 8, 0, 8 CUs at distances 18, 19, 20 respectively.
func TestMI300XRotation(t *testing.T) {
	sizes := []int{9, 10, 9, 10}
	r := NewRotation(sizes, 38)
	var launches [100][2]int
	for i := range launches {
		r.StartGrid()
		for j := range launches[i] {
			r.Reserve(sizes, func(id int) bool { launches[i][j] = id; return true })
		}
		for j, want := range []int{1, 0, 1} {
			lag := 18 + j
			if i < lag {
				continue
			}
			overlap := 0
			for _, id := range launches[i] {
				if slices.Contains(launches[i-lag][:], id) {
					overlap++
				}
			}
			if overlap != want {
				t.Fatalf("launch %d lag %d shares %d CUs on one XCD, want %d", i, lag, overlap, want)
			}
		}
	}
}

func TestMI300XFullSweeps(t *testing.T) {
	sizes := []int{9, 10, 9, 10}
	r := NewRotation(sizes, 38)
	want := []int{
		0, 9, 19, 28, 1, 10, 20, 29, 2, 11, 21, 30,
		3, 12, 22, 31, 4, 13, 23, 32, 5, 14, 24, 33,
		6, 15, 25, 34, 7, 16, 26, 35, 8, 17, 27, 36,
		18, 37, // Only the two larger engines still have an unused CU.
	}
	for range 2 {
		var got []int
		for range want {
			r.Reserve(sizes, func(id int) bool { got = append(got, id); return true })
		}
		if !slices.Equal(got, want) {
			t.Fatalf("unexpected CU sweep %v", got)
		}
	}
}

func TestRotationBlocked(t *testing.T) {
	sizes := []int{2, 1}
	r := NewRotation(sizes, 3)
	// CU 0 is busy. Remember its sibling's successful placement.
	if !r.Reserve(sizes, func(id int) bool { return id == 1 }) {
		t.Fatal("skipped available CU")
	}
	var tried []int
	if r.Reserve(sizes, func(id int) bool { tried = append(tried, id); return false }) ||
		!slices.Equal(tried, []int{2, 0, 1}) || r.NextSE != 1 ||
		!slices.Equal(r.NextCU, []int{0, 0}) || !slices.Equal(r.Used, []bool{false, true, false}) {
		t.Fatalf("blocked search tried %v and left %+v", tried, r)
	}
	if !r.Reserve(sizes, func(id int) bool { return id == 1 }) {
		t.Fatal("stalled although a previously used CU could accept the work-group")
	}
}

func TestQueueStartXCD(t *testing.T) {
	d := DispatcherImpl{hws: make([]messaging.RemotePort, 8), queueStartXCD: 6}
	for _, want := range [][]int{{6}, {3, 4, 5, 6}, {7, 0, 1, 2, 3, 4, 5, 6}} {
		for i, xcd := range want {
			if got := d.firstXCD(len(want) - 1 - i); got != xcd {
				t.Fatalf("queue %d of %d starts at %d, want %d", i+1, len(want), got, xcd)
			}
		}
	}
	d.queueStartXCD = 0
	if d.firstXCD(3) != 0 {
		t.Fatal("rotated legacy placement")
	}
}

// A 512-group launch assigns 64 groups per XCD. After 38 groups, two
// longer shader engines finish the sweep. The next sweep starts again
// on the original SE, independently of which SE issued group 37.
func TestMI300XRestartSweepAtGridStart(t *testing.T) {
	sizes := []int{9, 10, 9, 10}
	r := NewRotation(sizes, 38)
	r.NextSE = 1
	r.NextCU = []int{8, 9, 7, 1}
	next := []int{8, 9, 7, 1}
	for launch, start := range []int{1, 3, 1} {
		r.StartGrid()
		for i := range 64 {
			pos := i % 38
			if pos == 37 {
				pos++
			}
			se := (start + pos) % 4
			want := []int{0, 9, 19, 28}[se] + next[se]
			next[se] = (next[se] + 1) % sizes[se]
			got := -1
			r.Reserve(sizes, func(cu int) bool { got = cu; return true })
			if got != want {
				t.Fatalf("launch %d local group %d: got CU %d, want %d", launch+1, i, got, want)
			}
		}
	}
}

// These probe series distinguish an in-grid restart from an exact
// multiple of 38 groups followed by a new dispatch. The hardware SE
// numbers below are converted to the scheduler's issue order.
func TestMI300XGridBoundarySE(t *testing.T) {
	sizes := []int{9, 10, 9, 10}
	for _, tc := range []struct {
		groups  int
		initial [3]int
	}{
		{296, [3]int{1, 3, 0}},
		{304, [3]int{1, 0, 0}},
		{305, [3]int{1, 0, 0}},
		{312, [3]int{1, 3, 2}},
		{320, [3]int{1, 2, 1}},
		{608, [3]int{1, 0, 0}},
		{1024, [3]int{1, 2, 1}},
	} {
		for stripe := range 8 {
			r := NewRotation(sizes, 38)
			r.NextSE = 1
			want := tc.initial
			if tc.groups == 305 && stripe == 0 {
				want = [3]int{1, 3, 2}
			}
			for launch, se := range want {
				r.StartGrid()
				for i := range PartitionCount(tc.groups, 8, stripe) {
					got := -1
					r.Reserve(sizes, func(cu int) bool { got = cu; return true })
					if i%38 == 0 && (got < [4]int{0, 9, 28, 19}[se] || got >= [4]int{9, 19, 38, 28}[se]) {
						t.Fatalf("%d groups stripe %d launch %d local group %d on CU %d, want SE %d",
							tc.groups, stripe, launch+1, i, got, se)
					}
				}
			}
		}
	}
}
