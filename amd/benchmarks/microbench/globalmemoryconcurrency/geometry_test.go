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
	} {
		got, err := (Parameters{tc.bytes, "cfd5", "read"}).geometry()
		if err != nil || got != (geometry{tc.groups, tc.pitch, tc.pitch}) {
			t.Errorf("%d bytes: got %+v, %v", tc.bytes, got, err)
		}
	}
}
