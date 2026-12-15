package main

import "testing"

func TestLegacyOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pattern string
		given   map[string]bool
		want    legacyOptions
	}{
		{"loop_control", nil, legacyOptions{"head_offset_8", "v_fma_f32", 4, 65536}},
		{"loop_layout", nil, legacyOptions{"entry_offset_0", "v_add_u32", 2, 65536}},
		{"loop_layout", map[string]bool{"iterations": true}, legacyOptions{"entry_offset_0", "v_add_u32", 2, 4096}},
	} {
		o := legacyOptions{"head_offset_8", "v_fma_f32", 4, 4096}
		if err := o.resolve(tc.pattern, tc.given); err != nil || o != tc.want {
			t.Errorf("%s: got %+v, %v, want %+v", tc.pattern, o, err, tc.want)
		}
	}
}

func TestRejectLegacyConflicts(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"layout", "num-waves", "instruction-pair", "instruction-gap", "dependency"} {
		o := legacyOptions{layout: "head_offset_8"}
		if err := o.resolve("loop_layout", map[string]bool{key: true}); err == nil {
			t.Errorf("loop_layout accepted incompatible flag -%s", key)
		}
	}
}
