package cuissue

import "testing"

func TestDispatchShapes(t *testing.T) {
	tests := []struct {
		p                  Parameters
		symbol             string
		groups, threads, k int
	}{
		{Parameters{Family: Loop, Program: "address_serial_k16", WavesPerGroup: 16, Rounds: 64},
			"cu_loop_address_serial_k16", 1, 1024, 0},
		{Parameters{Family: Grid, Program: "control_write", Workgroups: 8192},
			"cu_grid_control_write", 8192, 256, 0},
		{Parameters{Family: VMem, Shape: "k64_g1", Rounds: 8, Operation: "write", Pattern: "rotate"},
			"cu_vmem_write_k64", 1, 64, 64},
		{Parameters{Family: VMem, Shape: "k16_g64", Rounds: 32, Operation: "control_read", Pattern: "reuse"},
			"cu_vmem_control_read_k16", 64, 64, 16},
	}
	for _, tt := range tests {
		g, err := tt.p.geometry()
		if err != nil || g.symbol != tt.symbol || g.groups != tt.groups || g.block != tt.threads || g.k != tt.k {
			t.Errorf("%+v: geometry %+v, error %v", tt.p, g, err)
		}
	}
}

func TestUnsupportedGroups(t *testing.T) {
	p := Parameters{Family: VMem, Operation: "read", Pattern: "rotate", Rounds: 8}
	for _, shape := range []string{"k1_g0", "k4_g63", "k32_g8", "k3_g64", "1_g1", "k04_g1"} {
		p.Shape = shape
		if err := p.Validate(); err == nil {
			t.Fatalf("accepted %q", shape)
		}
	}
}

func TestBranchCountOncePerRound(t *testing.T) {
	p := Parameters{Family: Loop, Program: "address_independent_k4"}
	// One iteration changes all four chains from 0 to 4, and the odd
	// iteration increments the branch result once.
	if got := p.loopStatus(1, 0); got != 17 {
		t.Fatalf("got %d, want 17", got)
	}
}
