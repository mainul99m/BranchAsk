package model

import (
	"testing"
)

func TestValidateAndNormalizeSectionsAndRouting(t *testing.T) {
	raw := `[
		{
			"id": "sec_1",
			"title": "Triage",
			"questions": [
				{
					"id": "q_route",
					"type": "single_choice",
					"label": "Topic?",
					"required": true,
					"options": ["Bug", "Feature", "General"],
					"branch_rules": {"Bug": "sec_2", "Feature": "sec_3", "NonExistent": "sec_99"}
				}
			]
		},
		{
			"id": "sec_2",
			"title": "Bug Details",
			"questions": [{"id": "q_bug", "type": "short_text", "label": "Steps?", "required": true}]
		},
		{
			"id": "sec_3",
			"title": "Feature Request",
			"questions": [{"id": "q_feat", "type": "short_text", "label": "Use case?", "required": true}]
		},
		{
			"id": "sec_4",
			"title": "Miscellaneous",
			"questions": [{"id": "q_misc", "type": "short_text", "label": "Comments", "required": false}]
		}
	]`

	sections, _, err := ValidateAndNormalizeSections(raw)
	if err != nil {
		t.Fatalf("ValidateAndNormalizeSections: %v", err)
	}
	if len(sections) != 4 {
		t.Fatalf("expected 4 sections, got %d", len(sections))
	}
	if _, ok := sections[0].Questions[0].BranchRules["NonExistent"]; ok {
		t.Fatalf("expected invalid branch rule option/target to be pruned")
	}

	// Pick Bug -> sec_1 -> sec_2 -> sec_4 (skipping sec_3)
	pathBug := ResolveActivePath(sections, map[string]string{"q_route": "Bug"})
	if len(pathBug) != 3 || pathBug[0].ID != "sec_1" || pathBug[1].ID != "sec_2" || pathBug[2].ID != "sec_4" {
		t.Fatalf("unexpected Bug path: %+v", pathBug)
	}

	// Pick General ("Continue to next main section") -> sec_1 -> sec_4 (skipping sec_2 and sec_3)
	pathGen := ResolveActivePath(sections, map[string]string{"q_route": "General"})
	if len(pathGen) != 2 || pathGen[0].ID != "sec_1" || pathGen[1].ID != "sec_4" {
		t.Fatalf("unexpected General path: %+v", pathGen)
	}

	// Enforce at most 1 routing question per section
	badRaw := `[
		{
			"id": "sec_1",
			"title": "Triage",
			"questions": [
				{"id": "q1", "type": "single_choice", "label": "A", "options": ["X"], "branch_rules": {"X": "sec_2"}},
				{"id": "q2", "type": "single_choice", "label": "B", "options": ["Y"], "branch_rules": {"Y": "sec_2"}}
			]
		},
		{
			"id": "sec_2",
			"title": "Target",
			"questions": [{"id": "q3", "type": "short_text", "label": "C"}]
		}
	]`
	if _, _, err := ValidateAndNormalizeSections(badRaw); err == nil {
		t.Fatalf("expected error when >1 routing question exists in a single section")
	}
}
