package platform_test

import (
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/nvidia/platform"
)

func TestL2PartitionsInvalidConfigPanics(t *testing.T) {
	cases := []struct {
		name  string
		banks int
		parts int
	}{
		{name: "5_banks_2_partitions", banks: 5, parts: 2},
		{name: "2_banks_3_partitions", banks: 2, parts: 3},
		{name: "0_banks_2_partitions", banks: 0, parts: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := sim.MakeBuilder().Build()
			t.Cleanup(func() {
				if err := s.Terminate(); err != nil {
					t.Errorf("terminate simulation: %v", err)
				}
			})

			device := platform.H100()
			device.GPU.NumSMs = 2
			device.GPU.L2ArrayLatency = 0
			device.GPU.NumMemoryBanks = tc.banks
			device.GPU.L2Partitions = tc.parts

			want := fmt.Sprintf(
				"GPU: %d L2 banks must divide evenly across %d partitions",
				tc.banks, tc.parts,
			)
			defer func() {
				if got := recover(); got != want {
					t.Fatalf("panic = %v, want %q", got, want)
				}
			}()

			platform.Build(s, device)
		})
	}
}

func TestUnsupportedLineSizePanics(t *testing.T) {
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Errorf("terminate simulation: %v", err)
		}
	})

	device := platform.H100()
	device.GPU.Log2CacheLineSize = 6

	defer func() {
		want := "GPU: 64-byte cache lines are not supported, only 128-byte lines"
		if got := recover(); got != want {
			t.Fatalf("panic = %v, want %q", got, want)
		}
	}()

	platform.Build(s, device)
}

func TestH100L2PartitionConnectivity(t *testing.T) {
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Errorf("terminate simulation: %v", err)
		}
	})

	device := platform.H100()
	device.GPU.NumSMs = 2
	device.GPU.L2ArrayLatency = 0
	platform.Build(s, device)

	conns := make(map[string]messaging.Connection)
	for _, port := range s.Ports() {
		conns[string(port.AsRemote())] = port.Connection()
	}

	for p := range 2 {
		for line := range 20 {
			nearPort := fmt.Sprintf("GPU[0].L2Part[%d][%d].Bottom", p, line%10)
			homePort := fmt.Sprintf("GPU[0].L2Home[%d].Top", line%20)
			nearConn := conns[nearPort]
			homeConn := conns[homePort]
			if nearConn == nil {
				t.Fatalf("missing connection for %s", nearPort)
			}
			if nearConn != homeConn {
				t.Fatalf(
					"%s conn %v != %s conn %v",
					nearPort, nearConn, homePort, homeConn,
				)
			}
		}
	}
}
