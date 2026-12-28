package cdnakernel

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
)

func TestSymbolMatchesLinkedEntry(t *testing.T) {
	const c, cpp = "kernel", "_Z6kernelv"
	for _, tc := range []struct {
		target arch.Type
		names  map[string]bool
		want   string
	}{
		{arch.CDNA3, nil, c},
		{arch.CDNA3, map[string]bool{c: true, cpp: true}, c},
		{arch.CDNA3, map[string]bool{cpp: true}, cpp},
		{arch.CDNA4, nil, cpp},
	} {
		p := Program{target: tc.target, names: tc.names}
		if got := p.symbol(c, cpp); got != tc.want {
			t.Fatalf("linked entries %v selected %q, want %q", tc.names, got, tc.want)
		}
	}
}
