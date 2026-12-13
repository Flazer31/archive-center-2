package store

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
)

// 1.8 ⑦⑩: the reasons read again in the model are the ones the store
// replaces (the SQL list is made from body.Redrawn), the two of 1.8 among
// them; a reason kept (a world setting) is not.
func TestRedrawnReasonsInSQL(t *testing.T) {
	for r := range body.Redrawn {
		if !strings.Contains(redrawnIn, "'"+r+"'") {
			t.Fatalf("%s missing from %s", r, redrawnIn)
		}
	}
	for _, r := range []string{body.InfertileReason, body.PausedReason, "modeled_pregnancy_ongoing", "exposure_context_not_modeled", "contraception_context_not_modeled"} {
		if !body.Redrawn[r] || !strings.Contains(redrawnIn, "'"+r+"'") {
			t.Fatalf("%s not read again: %s", r, redrawnIn)
		}
	}
	if strings.Contains(redrawnIn, "explicit_exposure_or_world_setting") || strings.Count(redrawnIn, "'") != 2*len(body.Redrawn) {
		t.Fatalf("list: %s", redrawnIn)
	}
}
