package smsp

import "testing"

// Test that an unseen opcode similar to an existing one returns the existing
// pipeline when similarity >= SimilarityThreshold.
func TestGetPipelineStages_SimilarMatch(t *testing.T) {
	// make threshold permissive for this test
	SimilarityThreshold = 0.50
	resolvedTemplates.Clear()

	// "MOV" exists in PipelineTable and belongs to no instruction family;
	// create a near miss.
	unseen := "MOVX"

	tpl := getPipelineStages(unseen)
	if tpl.Opcode != "MOV" {
		t.Fatalf("expected similar opcode 'MOV', got '%s' (threshold=%.2f)", tpl.Opcode, SimilarityThreshold)
	}
}

// Test that an unknown opcode with no similar entry falls back to default.
func TestGetPipelineStages_FallbackDefault(t *testing.T) {
	// make threshold very high to force fallback
	SimilarityThreshold = 0.99
	resolvedTemplates.Clear()

	unseen := "THIS_OPCODE_DOES_NOT_EXIST_AT_ALL"

	tpl := getPipelineStages(unseen)
	if tpl.Opcode != unseen {
		t.Fatalf("expected defaultStages for '%s', got template opcode '%s'", unseen, tpl.Opcode)
	}
}

// Test that PipelineMatch reports how each kind of opcode resolves.
func TestPipelineMatch(t *testing.T) {
	SimilarityThreshold = 0.60
	defer func() { SimilarityThreshold = 0.60 }()

	cases := []struct{ opcode, kind, template string }{
		{"FFMA", "exact", "FFMA"},
		{"ffma", "exact", "FFMA"},
		{"MOVX", "similar", "MOV"},
		{"FFMA.RMX", "family", "FFMA.RMX"},
		{"THIS_OPCODE_DOES_NOT_EXIST_AT_ALL", "default", ""},
	}
	for _, c := range cases {
		kind, tpl := PipelineMatch(c.opcode)
		if kind != c.kind || tpl != c.template {
			t.Errorf("PipelineMatch(%q) = (%q, %q), want (%q, %q)", c.opcode, kind, tpl, c.kind, c.template)
		}
	}
}

// Test that opcodes outside PipelineTable get the execution unit of their
// instruction family instead of a similarly spelled opcode's.
func TestFamilyPipelineStages(t *testing.T) {
	resolvedTemplates.Clear()

	cases := []struct {
		opcode string
		stage  string
		unit   ExecUnitKind
	}{
		{"STL", "Issue", UnitLdSt},
		{"LDL.64", "Issue", UnitLdSt},
		{"LDG.E.64", "MemoryPipeRead", UnitLdSt},
		{"HFMA2", "Issue", UnitFP32},
		{"FSETP.GT.AND", "Issue", UnitFP32},
		{"DADD", "Issue", UnitFP64},
		{"LDS.U8", "Issue", UnitLdSt},
		{"LDSM.16.M88.4", "Issue", UnitLdSt},
		{"ATOMS.POPC.INC.32", "Issue", UnitLdSt},
		{"YIELD", "Issue", UnitNone},
	}
	for _, c := range cases {
		tpl := getPipelineStages(c.opcode)
		st := tpl.Stages[1] // after Decode
		if st.Name != c.stage || st.Unit != c.unit {
			t.Errorf("%s: stage %s on %v, want %s on %v", c.opcode, st.Name, st.Unit, c.stage, c.unit)
		}
	}

	if tpl := getPipelineStages("LDS.U8"); tpl.Stages[2].Name != sharedMemStageName {
		t.Errorf("LDS.U8 does not use the shared-memory stage: %+v", tpl.Stages)
	}
}
