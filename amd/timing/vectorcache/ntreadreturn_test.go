package vectorcache

import "testing"

// Remote completion and the set port run concurrently. When the optional
// bypass return pipeline is present, it follows the later of those events.
func TestNTReadReturnTiming(t *testing.T) {
	for _, turns := range []int{0, 2, 8} {
		for _, wait := range []int{0, 2, 20} {
			for _, latency := range []int{2, 13} {
				checkNTReadReturnTiming(t, turns, wait, latency)
			}
		}
	}
}

func checkNTReadReturnTiming(t *testing.T, turns, wait, latency int) {
	t.Helper()
	var answers [2][2]uint64
	var free [2]uint64
	for mode := 0; mode <= 1; mode++ {
		r := newRig(t)
		r.c.Spec.NTReadReturnPipeline = mode == 1
		r.c.Spec.SetPortReadCycles = turns
		r.c.Spec.BankLatency = latency
		b := r.c.Ports.Bottom
		x, y := r.read(true, 0), r.read(true, 4*128)
		rx, ry := r.take(b), r.take(b)
		r.step(wait)
		r.data(rx.ID, []byte{1, 2, 3, 4})
		r.data(ry.ID, []byte{5, 6, 7, 8})
		result := r.answered(2)
		answers[mode] = [2]uint64{result[x], result[y]}
		free[mode] = r.c.State.SetPortFreeAt[0]
		for _, n := range r.c.State.BankQueued {
			if n != 0 {
				t.Fatal("a bypass consumed a bank queue entry")
			}
		}
	}
	for i := 0; i < 2; i++ {
		if answers[1][i] != answers[0][i]+uint64(latency)+1 || free[0] != free[1] {
			t.Fatalf("port %d, wait %d, latency %d, answers %v, port free at %v", turns, wait, latency, answers, free)
		}
	}
}
