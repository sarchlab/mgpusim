package globalmemoryconcurrency

import "testing"

func TestCFDGeometry(t *testing.T) {
	for _, tc := range []struct {
		bytes  int
		groups int
		pitch  int
	}{
		{65536, 13, 3328},
		{1500160, 293, 75008},
		{3000320, 586, 150016},
		{128 << 20, 26215, 6710912},
	} {
		got, err := (Parameters{tc.bytes, "cfd5", "read"}).geometry()
		if err != nil || got != (geometry{tc.groups, tc.pitch, tc.pitch}) {
			t.Errorf("%d bytes: got %+v, %v", tc.bytes, got, err)
		}
	}
}

func TestFixedGeometry(t *testing.T) {
	for _, tc := range []struct {
		grid         string
		groups, step int
	}{
		{"fixed8", 8, 2048},
		{"fixed64", 64, 16384},
		{"fixed256", 256, 65536},
	} {
		got, err := (Parameters{65536, tc.grid, "write"}).geometry()
		if err != nil || got != (geometry{tc.groups, 16384, tc.step}) {
			t.Errorf("%s: got %+v, %v", tc.grid, got, err)
		}
	}
}

func TestCustomGeometry(t *testing.T) {
	// The cfd5 launch of 8 MiB, a payload size outside the sweep with three
	// field planes, and sixteen groups that loop over 20 MiB.
	for _, tc := range []struct {
		bytes int
		grid  string
		want  geometry
	}{
		{8 << 20, "custom:1639:419456:419456", geometry{1639, 419456, 419456}},
		{20 << 20, "custom:6827:1747648:1747648", geometry{6827, 1747648, 1747648}},
		{20 << 20, "custom:16:5242880:4096", geometry{16, 5242880, 4096}},
	} {
		got, err := (Parameters{tc.bytes, tc.grid, "read"}).geometry()
		if err != nil || got != tc.want {
			t.Errorf("%s: got %+v, %v", tc.grid, got, err)
		}
	}
	cfd, _ := (Parameters{8 << 20, "cfd5", "read"}).geometry()
	custom, _ := (Parameters{8 << 20, "custom:1639:419456:419456", "read"}).geometry()
	if cfd != custom {
		t.Errorf("the custom geometry %+v differs from cfd5 %+v", custom, cfd)
	}
}

func TestInvalidParameters(t *testing.T) {
	for _, p := range []Parameters{
		{65535, "fixed8", "write"},
		{20 << 20, "fixed8", "write"},
		{25 << 20, "fixed8", "write"},
		{136 << 20, "fixed8", "write"},
		{65536, "fixed32", "read"},
		{65536, "cfd5", "copy"},
		{65536, "custom:8:16384", "read"},
		{65536, "custom:0:16384:2048", "read"},
		{65536, "custom:8:16384:100", "read"},
		{65536, "custom:8:32768:2048", "read"},
		{65000, "custom:8:64:2048", "read"},
		{2 << 30, "custom:8:64:2048", "read"},
		{65536, "custom:8:16384:2048", "copy"},
	} {
		if err := p.Validate(); err == nil {
			t.Errorf("accepted invalid parameters %+v", p)
		}
	}
}

func TestLargePayloadSweep(t *testing.T) {
	for mib := 24; mib <= 128; mib += 8 {
		p := Parameters{mib << 20, "fixed8", "read"}
		if err := p.Validate(); err != nil {
			t.Errorf("%d MiB: %v", mib, err)
		}
	}
}
