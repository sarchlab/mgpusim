package main

import (
	"slices"
	"strings"
	"testing"
)

// A case always names its architecture, GCN3 when it has none, and names a GPU
// model only when it has one: the samples infer the model of an architecture.
func TestPopulateArgsTarget(t *testing.T) {
	b := benchmark{executable: "fir", sizeArgs: []string{"-length=64"}}

	for _, tc := range []struct {
		name string
		c    benchmarkCase
		want []string
	}{
		{"legacy emulation", benchmarkCase{gpus: []int{1}}, []string{"-arch=gcn3"}},
		{"legacy timing", benchmarkCase{gpus: []int{1, 2}, timing: true}, []string{"-arch=gcn3"}},
		{"cdna3", benchmarkCase{gpus: []int{1}, arch: "cdna3"}, []string{"-arch=cdna3"}},
		{"cdna4", benchmarkCase{gpus: []int{1}, arch: "cdna4"}, []string{"-arch=cdna4"}},
		{
			"cdna3 on mi300x",
			benchmarkCase{gpus: []int{1}, timing: true, arch: "cdna3", gpuType: "mi300x"},
			[]string{"-arch=cdna3", "-gpu=mi300x"},
		},
		{
			"cdna4 on mi355x",
			benchmarkCase{gpus: []int{1}, timing: true, arch: "cdna4", gpuType: "mi355x"},
			[]string{"-arch=cdna4", "-gpu=mi355x"},
		},
		{
			"legacy on waferscale",
			benchmarkCase{gpus: []int{1}, timing: true, gpuType: "waferscale"},
			[]string{"-arch=gcn3", "-gpu=waferscale"},
		},
		{
			"cdna3 on r9nano",
			benchmarkCase{gpus: []int{1}, timing: true, arch: "cdna3", gpuType: "r9nano"},
			[]string{"-arch=cdna3", "-gpu=r9nano"},
		},
	} {
		var got []string
		for _, arg := range b.populateArgs(tc.c) {
			if strings.HasPrefix(arg, "-arch=") || strings.HasPrefix(arg, "-gpu=") {
				got = append(got, arg)
			}
		}

		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: target flags %v; want %v", tc.name, got, tc.want)
		}
	}
}
