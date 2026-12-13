package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestCarryRetiredBasisFromMariaDB(t *testing.T) {
	db := testDB(t)
	const oldBody = "은열쇠로 지하 금고를 연다"
	const newBody = "은열쇠로 북쪽 금고를 연다"
	s := chatOf(t, [][2]string{
		{"첫 장면", "첫 대답"}, {"둘째 장면", "둘째 대답"}, {"셋째 장면", "추측한다"},
		{"넷째 장면", "일부만 알게 된다"}, {"다섯째 장면", "모두 알게 된다"},
	}, "은열쇠의 용도를 살핀다.")
	detailSaveSession(t, db, s)
	src := turnSource(s, 0)
	old, original := detailSave(t, db, src, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":"은열쇠","slot":"용도","body":%q,"unaware":["레나"],"hide_from":["브람"]},
		{"id":"m2","kind":"fact","body":"오래된 열쇠에는 장식이 있다"}]}`, oldBody))
	retired, other := original.Memories[0].ID, original.Memories[1].ID
	later, derived := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"토마스","aspect":"memory","body":"은열쇠로 금고를 열었던 기억","basis":{"from":%q}},
		{"id":"m2","kind":"view","owner":"토마스","aspect":"memory","body":"은열쇠의 장식과 용도를 함께 떠올린다","basis":{"from":[%q,%q]}}]}`,
		retired, other, retired+".p1"))
	for i, refs := range [][]string{{retired}, {other, retired + ".p1"}} {
		view := derived.Memories[i]
		if view.About != "" || view.At != "" || view.Basis == nil || view.Basis.Ref != "" ||
			!slices.Equal(memory.SourceParts(view.Basis.From), refs) {
			t.Fatalf("expected a basis.from-only view: %+v, basis=%+v", view, view.Basis)
		}
		for _, ref := range refs {
			var field string
			err := db.sql.QueryRow(`SELECT field FROM search_refs WHERE job_id=? AND item=? AND ref=?`, later.ID, view.ID, ref).Scan(&field)
			if err != nil || field != "basis_from" {
				t.Fatalf("%s -> %s indexed as %q: %v", view.ID, ref, field, err)
			}
		}
	}

	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	remade, _ := detailSave(t, db, src, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":"은열쇠","slot":"용도","body":%q,"unaware":["레나"],"hide_from":["브람"]}]}`, newBody))
	if remade.ID == old.ID {
		t.Fatal("remake reused the original job")
	}
	for _, who := range []string{"레나", "브람"} {
		var marks int
		err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=? AND kind=? AND who=? AND part=? AND q=''`,
			remade.ID, retiredBasisPrefix+retired, retiredBasisKind, who, basisSubjectKey(original.Memories[0].Memory)).Scan(&marks)
		if err != nil || marks != 1 {
			t.Fatalf("remake stored %d retired_basis markers for %s/%s, want 1: %v", marks, retired, who, err)
		}
	}

	assertDelivery := func(stage string, protected bool) {
		t.Helper()
		for _, ceiling := range []int{0, 4000} {
			out, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{
				Input: "은열쇠로 금고를 열었던 기억과 장식", Chars: 4000, Secret: ceiling,
			})
			if err != nil {
				t.Fatal(err)
			}
			if has(out.IDs, retired) || strings.Contains(out.Block, oldBody) {
				t.Fatalf("%s: retired evidence leaked:\n%s", stage, out.Block)
			}
			for _, view := range derived.Memories {
				i := slices.Index(out.IDs, view.ID)
				wantView := !protected || ceiling > 0
				if (i >= 0) != wantView || strings.Contains(out.Block, view.Body) != wantView {
					t.Fatalf("%s: view %s with secret budget %d, want delivered=%t:\n%s", stage, view.ID, ceiling, wantView, out.Block)
				}
				if i < 0 {
					continue
				}
				line := out.Lines[i]
				if out.SecretIDs[view.ID] != protected || strings.Contains(line, "unaware: 레나") != protected ||
					strings.Contains(line, "hide from: 브람") != protected {
					t.Errorf("%s: view %s with secret budget %d, want protected=%t: %q", stage, view.ID, ceiling, protected, line)
				}
			}
		}
	}
	assertDelivery("remake", true)
	for i, qualification := range []string{`,"via":"추측"`, `,"extent":"부분"`, ""} {
		job, _, _ := a24Save(t, db, turnSource(s, i+2), fmt.Sprintf(`{"memories":[
			{"ref":%q,"knows":[{"who":"레나"%s},{"who":"브람"%s}]}]}`, retired, qualification, qualification))
		for _, who := range []string{"레나", "브람"} {
			k := memory.KnownAwareness{Kind: "knows"}
			err := db.sql.QueryRow(`SELECT via,extent FROM awareness WHERE job_id=? AND target=? AND kind='knows' AND who=?`,
				job.ID, retired, who).Scan(&k.Via, &k.Extent)
			if full := qualification == ""; err != nil || IsFullKnowledge(k) != full {
				t.Fatalf("stored disclosure %q for %s, want full=%t: %+v, %v", qualification, who, full, k, err)
			}
		}
		assertDelivery(fmt.Sprintf("disclosure T%d", i+3), qualification != "")
	}
}
