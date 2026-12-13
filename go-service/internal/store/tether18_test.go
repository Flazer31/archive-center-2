package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestTether18(t *testing.T) {
	db := testDB(t)
	const (
		oldBody = "은열쇠로 금고를 열 수 있다"
		newBody = "은열쇠는 단순 장식품이다"
		view    = "토마스는 은열쇠의 용도를 알고 있다"
		edited  = "사용자가 은열쇠 기록을 고쳤다"
	)
	for _, tc := range []struct {
		name, body, secretAbout  string
		mention, retain, unaware bool
		emptySubject             bool
	}{
		{name: "T9a", body: newBody},
		{name: "T9b", body: oldBody},
		{name: "T9c", body: oldBody, mention: true},
		{name: "T9d", body: oldBody, retain: true},
		{name: "T9e", body: "금고는 은으로 된 열쇠가 있어야 열린다", secretAbout: "은열쇠"},
		{name: "T9e/unrelated", body: "청동열쇠는 탑 문을 연다", secretAbout: "청동열쇠"},
		{name: "T9e/empty_subject", body: "청동열쇠는 탑 문을 연다", emptySubject: true},
		{name: "T9f/unmatched", body: newBody, unaware: true},
		{name: "T9f/refreshed", body: oldBody, mention: true, retain: true, unaware: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := lifecycle.Restore("chat:tether18:"+tc.name, []*lifecycle.Turn{
				detailFixtureTurn(1, oldBody), detailFixtureTurn(2, view), detailFixtureTurn(3, "은열쇠"),
			}, nil)
			detailSaveSession(t, db, s)
			src := turnSource(s, 0)
			kind := "hide_from"
			if tc.unaware {
				kind = "unaware"
			}
			extra := fmt.Sprintf(`{"id":"m2","kind":"fact","body":"은열쇠 기록",%q:["브람"]}`, kind)
			pin := tc.unaware && tc.retain
			about, slot := "은열쇠", "용도"
			if tc.emptySubject {
				about, slot = "", ""
			}
			first := fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":%q,"slot":%q,"body":%q,%q:["레나"]}`, about, slot, oldBody, kind)
			if tc.retain {
				first += "," + extra
			}
			if pin {
				first += `,{"id":"m3","kind":"fact","body":"사용자 고정 사실","unaware":["도윤"]}`
			}
			old, originals := detailSave(t, db, src, first+"]}")
			id := originals.Memories[0].ID
			if tc.retain {
				body := edited
				if err := db.EditMemory(s.Key, originals.Memories[1].ID, &body, nil); err != nil {
					t.Fatal(err)
				}
			}
			if pin {
				if _, err := db.SetMemoryHold(s.Key, originals.Memories[2].ID, HoldPin); err != nil {
					t.Fatal(err)
				}
			}
			second := fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":"토마스","body":%q,"basis":{"ref":%q}}`, view, id)
			if tc.retain {
				second += fmt.Sprintf(`,{"ref":%q,%q:["토마스"]}`, id, kind)
			}
			later, derived := detailSave(t, db, turnSource(s, 1), second+"]}")
			tether18Rows(t, db, s.Key, "before remake")

			if err := db.RemakeGeneration(src); err != nil {
				t.Fatal(err)
			}
			// Place the mention before the refreshed fact in the same output.
			remake := `{"memories":[`
			if tc.mention {
				remake += fmt.Sprintf(`{"ref":%q,%q:["브람"]},`, id, kind)
			}
			if tc.secretAbout != "" {
				about = tc.secretAbout
			}
			newSecret := tc.secretAbout != "" || tc.emptySubject
			remake += fmt.Sprintf(`{"id":"m1","kind":"fact","about":%q,"slot":%q,"body":%q`, about, slot, tc.body)
			if newSecret {
				remake += `,"hide_from":["레나"]`
			}
			remake += "}"
			if tc.retain {
				remake += "," + extra
			}
			next, current := detailSave(t, db, src, remake+"]}")
			t.Logf("old job=%d later job=%d new job=%d original=%s", old.ID, later.ID, next.ID, id)
			tether18Rows(t, db, s.Key, "after remake")
			out, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{
				Input: oldBody + "\n" + tc.body + "\n" + view, Payload: printsOf(turnSource(s, 2)), Chars: 10000, Secret: 10000,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("Deliver window=%d (%s), candidates=%d, IDs=%v\nDeliver.Block:\n%s", out.Window, out.WindowFrom, out.Candidates, out.IDs, out.Block)
			if len(current.Memories) == 0 || !has(out.IDs, current.Memories[0].ID) || !has(out.IDs, derived.Memories[0].ID) {
				t.Fatal("remade fact or later view missing from Deliver")
			}
			if !newSecret && strings.Contains(out.Block, ": 레나") {
				t.Error("old secret survives in Deliver")
			}
			if newSecret {
				if !out.SecretIDs[current.Memories[0].ID] {
					t.Error("replacement fact lost its own secret boundary")
				}
				wantHidden := tc.secretAbout == "은열쇠"
				viewID := derived.Memories[0].ID
				k, _, err := db.knownScope(memory.ScopeOf(s), true)
				if err != nil {
					t.Fatal(err)
				}
				got := NewAwarenessBook(k).PersonKnowsRecord("레나", viewID, AwarenessPlacement{OmitBasis: true})
				wantStatus := PublicDefault
				if wantHidden {
					wantStatus = HiddenOrUnaware
				}
				if got.Status != wantStatus || got.SecretLane != wantHidden || out.SecretIDs[viewID] != wantHidden {
					t.Errorf("reworded secret, want view status %s: %+v\n%s", wantStatus, got, out.Block)
				}
				public, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{
					Input: tc.body + "\n" + view, Payload: printsOf(turnSource(s, 2)), Chars: 10000, Secret: 0,
				})
				if err != nil {
					t.Fatal(err)
				}
				if has(public.IDs, viewID) == wantHidden || strings.Contains(public.Block, view) == wantHidden ||
					strings.Contains(public.Block, tc.body) || strings.Contains(public.Block, oldBody) || public.SecretChars != 0 {
					t.Errorf("reworded secret, want view hidden=%t at secret budget 0:\n%s", wantHidden, public.Block)
				}
				if wantHidden {
					t.Cleanup(func() {
						for _, audience := range []string{`,"unaware":["레나"]`, ""} {
							if err := db.RemakeGeneration(src); err != nil {
								t.Fatal(err)
							}
							detailSave(t, db, src, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"은열쇠","slot":"용도","body":%q%s}]}`, tc.body, audience))
							req := DeliveryRequest{Input: tc.body + "\n" + view, Payload: printsOf(turnSource(s, 2)), Chars: 10000, Secret: 0}
							out, err := db.Deliver(memory.ScopeOf(s), req)
							if err != nil {
								t.Fatal(err)
							}
							wantView := audience == ""
							if has(out.IDs, viewID) != wantView || strings.Contains(out.Block, oldBody) {
								t.Errorf("subsequent remake, want public view=%t and no retired text:\n%s", wantView, out.Block)
							}
						}
					})
				}
			}
			if !tc.mention && !tc.retain && strings.Contains(out.Block, "what: "+oldBody) {
				t.Error("stale what: secret text survives in Deliver")
			}
			if tc.body != oldBody && strings.Contains(out.Block, oldBody) {
				t.Error("replaced body survives in Deliver")
			}
			var oldOnNew int
			if err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=? AND kind=? AND who='레나'`, next.ID, id, kind).Scan(&oldOnNew); err != nil || oldOnNew != 0 {
				t.Errorf("remake has %d stale rows, want 0: %v", oldOnNew, err)
			}
			var idJob int64
			if err := db.sql.QueryRow(`SELECT job_id FROM memories WHERE CONCAT('M',id)=?`, id).Scan(&idJob); err != nil {
				t.Error(err)
			} else {
				want := next.ID
				if tc.body != oldBody {
					want = old.ID
				}
				if idJob != want {
					t.Errorf("old memory %s belongs to job %d after remake, want %d", id, idJob, want)
				}
			}
			if tc.mention {
				tether18Awareness(t, db, next.ID, id, kind, "브람")
				if !out.SecretIDs[id] || !strings.Contains(out.Block, "브람") {
					t.Error("new same-turn secret missing from Deliver")
				}
			}
			if pin {
				pinID := originals.Memories[2].ID
				tether18Awareness(t, db, next.ID, pinID, "unaware", "도윤")
				if !out.SecretIDs[pinID] || !strings.Contains(out.Block, "사용자 고정 사실") {
					t.Error("unmatched user pin lost its protection")
				}
			}
			if tc.retain {
				tether18Awareness(t, db, later.ID, id, kind, "토마스")
				if !strings.Contains(out.Block, ": 토마스") {
					t.Error("later-turn secret missing from Deliver")
				}
				editedID := originals.Memories[1].ID
				tether18Awareness(t, db, next.ID, editedID, kind, "브람")
				var got string
				if err := db.sql.QueryRow(`SELECT body FROM memories WHERE job_id=? AND CONCAT('M',id)=?`, next.ID, editedID).Scan(&got); err != nil || got != edited {
					t.Errorf("retained memory body = %q: %v", got, err)
				}
			}
		})
	}
	t.Run("T9f/refreshed_disclosed", func(t *testing.T) {
		s := lifecycle.Restore("chat:tether18:refreshed_disclosed", []*lifecycle.Turn{
			detailFixtureTurn(1, oldBody), detailFixtureTurn(2, "레나에게 은열쇠의 용도를 알려 줬다"),
		}, nil)
		detailSaveSession(t, db, s)
		src := turnSource(s, 0)
		_, originals := detailSave(t, db, src, fmt.Sprintf(
			`{"memories":[{"id":"m1","kind":"fact","body":%q,"unaware":["레나"]}]}`, oldBody))
		id := originals.Memories[0].ID
		later := turnSource(s, 1)
		detailSave(t, db, later, fmt.Sprintf(
			`{"memories":[{"ref":%q,"knows":[{"who":"레나","via":"reveal"}]}]}`, id))

		remake := func() {
			t.Helper()
			if err := db.RemakeGeneration(src); err != nil {
				t.Fatal(err)
			}
			_, current := detailSave(t, db, src, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":%q}]}`, oldBody))
			if len(current.Memories) != 1 || current.Memories[0].ID != id {
				t.Fatalf("remake did not preserve fact %s: %+v", id, current.Memories)
			}
		}
		asOf := func(through Through) *Snapshot {
			t.Helper()
			snap, err := db.OpenSnapshot(context.Background(), s.Key, through)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { snap.Close() })
			return snap
		}
		checkKnowledge := func(snap *Snapshot, want EpistemicStatus) {
			t.Helper()
			k, err := snap.Known()
			if err != nil {
				t.Fatal(err)
			}
			got := NewAwarenessBook(k).PersonKnowsRecord("레나", id, AwarenessPlacement{})
			if got.Status != want {
				t.Errorf("레나's knowledge of %s = %s, want %s", id, got.Status, want)
			}
			if want == Known && len(got.Unresolved) != 0 {
				t.Errorf("disclosed fact %s has unresolved boundaries: %+v", id, got.Unresolved)
			}
		}

		remake()
		before := asOf(1)
		checkKnowledge(before, HiddenOrUnaware)
		before.Close()
		after := asOf(2)
		checkKnowledge(after, Known)
		out, err := after.Deliver(DeliveryRequest{Input: oldBody, Chars: 10000, Secret: 10000})
		after.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !has(out.IDs, id) || !strings.Contains(out.Block, "unaware at T1: 레나") ||
			!strings.Contains(out.Block, "knows at T2: 레나") || strings.Contains(out.Block, "[text B1") {
			t.Errorf("disclosed fact %s should deliver both historical annotations without a ghost secret:\n%s", id, out.Block)
		}

		if err := db.RemakeGeneration(later); err != nil {
			t.Fatal(err)
		}
		remake()
		checkKnowledge(asOf(1), PublicDefault)
	})
	for _, tc := range []struct {
		name, via, extent string
	}{
		{name: "guess", via: "guess"},
		{name: "추측", via: "추측"},
		{name: "partial", via: "reveal", extent: "partial"},
		{name: "부분", via: "reveal", extent: "부분"},
	} {
		t.Run("T9f/refreshed_"+tc.name, func(t *testing.T) {
			s := lifecycle.Restore("chat:tether18:refreshed_"+tc.name, []*lifecycle.Turn{
				detailFixtureTurn(1, oldBody), detailFixtureTurn(2, "레나는 은열쇠의 용도를 어렴풋이 알았다"),
			}, nil)
			detailSaveSession(t, db, s)
			src := turnSource(s, 0)
			_, originals := detailSave(t, db, src, fmt.Sprintf(
				`{"memories":[{"id":"m1","kind":"fact","body":%q,"unaware":["레나"]}]}`, oldBody))
			id := originals.Memories[0].ID
			detailSave(t, db, turnSource(s, 1), fmt.Sprintf(
				`{"memories":[{"ref":%q,"knows":[{"who":"레나","via":%q,"extent":%q},{"who":"도윤","via":"reveal"}]}]}`, id, tc.via, tc.extent))
			if err := db.RemakeGeneration(src); err != nil {
				t.Fatal(err)
			}
			_, current := detailSave(t, db, src, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":%q}]}`, oldBody))
			if len(current.Memories) != 1 || current.Memories[0].ID != id {
				t.Fatalf("remake did not preserve fact %s: %+v", id, current.Memories)
			}
			for _, phase := range []struct {
				through Through
				status  EpistemicStatus
			}{
				{1, PublicDefault},
				{2, PartialOrGuess},
			} {
				snap, err := db.OpenSnapshot(context.Background(), s.Key, phase.through)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { snap.Close() })
				k, err := snap.Known()
				if err != nil {
					t.Fatal(err)
				}
				got := NewAwarenessBook(k).PersonKnowsRecord("레나", id, AwarenessPlacement{})
				if got.Status != phase.status || len(got.Unresolved) != 0 {
					t.Errorf("T%d knowledge = %+v, want %s without a boundary", phase.through, got, phase.status)
				}
				out, err := snap.Deliver(DeliveryRequest{Input: oldBody, Chars: 10000, Secret: 0})
				snap.Close()
				if err != nil {
					t.Fatal(err)
				}
				if !has(out.IDs, id) || !strings.Contains(out.PDFBlock, oldBody) ||
					out.SecretIDs[id] || strings.Contains(out.Block, "unaware") {
					t.Errorf("T%d fact %s should be public without historical unaware:\n%s", phase.through, id, out.Block)
				}
			}
		})
	}
}

func tether18Awareness(t *testing.T, db *DB, job int64, target, kind, who string) {
	t.Helper()
	var count int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=? AND kind=? AND who=?`, job, target, kind, who).Scan(&count); err != nil || count != 1 {
		t.Errorf("job %d target %s %s %s: %d rows, want 1: %v", job, target, kind, who, count, err)
	}
}

func tether18Rows(t *testing.T, db *DB, session, stage string) {
	t.Helper()
	memories, err := db.sql.Query(`SELECT id, job_id, origin_job, body FROM memories WHERE session_key=? ORDER BY id`, session)
	if err != nil {
		t.Fatal(err)
	}
	for memories.Next() {
		var id, job int64
		var origin sql.NullInt64
		var body string
		if err := memories.Scan(&id, &job, &origin, &body); err != nil {
			memories.Close()
			t.Fatal(err)
		}
		t.Logf("%s memories: M%d job=%d origin=%v body=%s", stage, id, job, origin, body)
	}
	memories.Close()
	if err := memories.Err(); err != nil {
		t.Fatal(err)
	}
	rows, err := db.sql.Query(`SELECT id, job_id, target, kind, who FROM awareness WHERE session_key=? ORDER BY id`, session)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, job int64
		var target, kind, who string
		if err := rows.Scan(&id, &job, &target, &kind, &who); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s awareness: id=%d job=%d target=%s kind=%s who=%s", stage, id, job, target, kind, who)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
