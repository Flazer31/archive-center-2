package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func fix16Session(t *testing.T, db *DB, chat string) *lifecycle.Session {
	t.Helper()
	s := lifecycle.Restore(chat, []*lifecycle.Turn{detailFixtureTurn(1, "one"), detailFixtureTurn(2, "two"), detailFixtureTurn(3, "three"), detailFixtureTurn(4, "four")}, nil)
	detailSaveSession(t, db, s)
	return s
}

func TestFix16EffectReferencesKeepFact(t *testing.T) {
	db := testDB(t)
	for _, variant := range []string{"swapped", "removed", "ambiguous"} {
		s := fix16Session(t, db, "chat:effects-"+variant)
		src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
		_, old := detailSave(t, db, src, `{"entities":[{"id":"n1","name":"Ada","type":"person"}],"memories":[{"id":"m1","kind":"event","body":"change","q":"same evidence","effects":[{"about":"n1","slot":"location","value":"Paris"},{"about":"n1","slot":"mood","value":"happy"}]}]}`)
		id := old.Memories[0].ID
		ref := id + ".1"
		downstream, views := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[3]), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":"Bob","via":"reveal"}]},{"id":"m1","kind":"view","body":"Ada is in Paris","basis":{"ref":%q,"via":"reveal"}}]}`, ref, ref))
		effects := `[{"about":"n1","slot":"mood","value":"happy"},{"about":"n1","slot":"location","value":"Paris"}]`
		if variant == "removed" {
			effects = `[{"about":"n1","slot":"mood","value":"happy"}]`
		}
		if variant == "ambiguous" {
			effects = `[{"about":"n1","slot":"location","value":"Paris"},{"about":"n1","slot":"location","value":"Paris"}]`
		}
		for repeat := 0; repeat < 2; repeat++ {
			if err := db.RemakeGeneration(src); err != nil {
				t.Fatal(err)
			}
			_, now := detailSave(t, db, src, `{"entities":[{"id":"n1","name":"Ada","type":"person"}],"memories":[{"id":"m1","kind":"event","body":"change","q":"same evidence","effects":`+effects+`},{"id":"m2","kind":"view","body":"fresh view","basis":{"ref":"m1.1","via":"experience"}}]}`)
			var value, slot string
			if err := db.sql.QueryRow(`SELECT slot,value FROM `+canonicalEffectsSQL+` effects WHERE memory_id=? AND k=1`, id[1:]).Scan(&slot, &value); err != nil || value != "Paris" || slot != "location" {
				t.Fatalf("%s: reference changed to %s/%s: %v", variant, slot, value, err)
			}
			it, err := db.ItemsOf([]int64{downstream.ID})
			if err != nil {
				t.Fatal(err)
			}
			if it.Memories[0].ID != views.Memories[0].ID || it.Memories[0].Basis.Ref != ref {
				t.Fatal("downstream basis moved", it)
			}
			var n int
			if err = db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=? AND kind='knows'`, downstream.ID, ref).Scan(&n); err != nil || n != 1 {
				t.Fatal("reveal changed", n, err)
			}
			// A fresh same-turn temporary effect reference must follow the new fact,
			// even though its stable stored slot is different after reordering.
			var target string
			for _, m := range now.Memories {
				if m.Body == "fresh view" {
					target = m.Basis.Ref
				}
			}
			parts := strings.Split(target, ".")
			if len(parts) != 2 {
				t.Fatal("unresolved fresh reference", target)
			}
			if err = db.sql.QueryRow(`SELECT value FROM `+canonicalEffectsSQL+` effects WHERE memory_id=? AND k=?`, parts[0][1:], parts[1]).Scan(&value); err != nil {
				t.Fatal(err)
			}
			want := "happy"
			if variant == "ambiguous" {
				want = "Paris"
			}
			if value != want {
				t.Fatal("fresh effect ref retargeted", value, want)
			}
		}
	}
}

func TestStableRevisionEffectsNoDirectRefsMultiAndReordered(t *testing.T) {
	old := memory.Memory{
		Effects: []memory.Effect{
			{About: "M1", Status: "fulfilled", EffectUID: 4},
			{About: "M2", Status: "fulfilled", How: "old evidence", EffectUID: 7},
			{About: "M3", Status: "fulfilled", How: "retained evidence", EffectUID: 9},
		},
		EffectSeq: 9,
	}
	detail, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(&revisionEffectsFixture{detail: string(detail)})
	defer db.Close()

	fresh := []memory.Effect{
		{About: "M1", Status: "fulfilled", How: "added evidence"},
		{About: "M2", Status: "fulfilled", How: "updated evidence"},
		{About: "M3", Status: "fulfilled"},
	}
	wantHow := []string{"added evidence", "updated evidence", "retained evidence"}
	for _, tc := range []struct {
		name  string
		order []int
	}{
		{"same_order", []int{0, 1, 2}},
		{"swapped_order", []int{1, 0, 2}},
		{"rotated_order", []int{2, 0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()

			var input memory.Memory
			for _, i := range tc.order {
				input.Effects = append(input.Effects, fresh[i])
			}
			got, err := stableRevisionEffects(tx, 12, input, "", &resolver{}, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Effects) != len(tc.order) || got.EffectSeq != old.EffectSeq {
				t.Fatalf("got %d effects with sequence %d, want %d with sequence %d",
					len(got.Effects), got.EffectSeq, len(tc.order), old.EffectSeq)
			}
			for pos, i := range tc.order {
				e := got.Effects[pos]
				if e.About != fresh[i].About || e.EffectUID != old.Effects[i].EffectUID || e.How != wantHow[i] {
					t.Errorf("effect %d = (%s, %d, %q), want (%s, %d, %q)",
						pos, e.About, e.EffectUID, e.How, fresh[i].About, old.Effects[i].EffectUID, wantHow[i])
				}
			}
		})
	}
}

type revisionEffectsFixture struct {
	driver.Connector
	driver.Conn
	detail string
}

func (f *revisionEffectsFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *revisionEffectsFixture) Close() error                                 { return nil }
func (f *revisionEffectsFixture) Begin() (driver.Tx, error)                    { return f, nil }
func (f *revisionEffectsFixture) Rollback() error                              { return nil }
func (f *revisionEffectsFixture) Commit() error                                { return nil }

func (f *revisionEffectsFixture) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case query == "SELECT detail FROM memories WHERE id=?":
		return &cleanupRows{column: "detail", values: []driver.Value{f.detail}}, nil
	case strings.HasPrefix(query, "SELECT (EXISTS(SELECT 1 FROM search_refs WHERE ref LIKE ?)"):
		return &cleanupRows{column: "has_refs", values: []driver.Value{int64(0)}}, nil
	default:
		return nil, fmt.Errorf("unexpected revision query: %s", query)
	}
}

func TestRemakeClosureHowPreservesEffectReferences(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:closure-remake")
	turns := s.ActiveTurns()
	_, prior := detailSave(t, db, memory.SourceOf(s.Key, turns[0]),
		`{"memories":[{"id":"m1","kind":"fact","body":"Deliver the sealed receipt"}]}`)
	about := prior.Memories[0].ID
	src := memory.SourceOf(s.Key, turns[1])
	const answer = `{"memories":[{"id":"m1","kind":"event","body":"The receipt arrived","q":"same evidence"%s},
		{"ref":"m1.1","hide_from":["Ben"]}],
		"body_events":[{"kind":"pregnancy_confirmed","who":"Ada","knows":[{"who":"Ada","ref":"m1.1"}]}]%s}`
	inline := fmt.Sprintf(answer, fmt.Sprintf(`,"effects":[{"about":%q,"status":"fulfilled"}]`, about), "")
	_, old := detailSave(t, db, src, inline)
	id := old.Memories[0].ID
	before := c16Memory(t, db, id)
	if len(before.Effects) != 1 || before.Effects[0].How != "" || before.Effects[0].EffectUID == 0 {
		t.Fatalf("legacy effect fixture: %+v", before.Effects)
	}
	ref := before.EffectRef(0)
	later, _ := detailSave(t, db, memory.SourceOf(s.Key, turns[2]), fmt.Sprintf(`{
		"memories":[{"ref":%q,"knows":[{"who":"Ada","via":"saw"}]}],
		"body_events":[{"kind":"pregnancy_confirmed","who":"Ada","knows":[{"who":"Ada","ref":%q}]}]}`, ref, ref))
	const how = "Ada signed for the receipt"
	withHow := fmt.Sprintf(answer, "", fmt.Sprintf(`,"closed":[{"ref":%q,"status":"fulfilled","how":%q}]`, about, how))
	for _, raw := range []string{withHow, inline} {
		if err := db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		job, err := db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		out, notes := memory.Fold(parse(t, raw), memory.Known{})
		if len(notes) != 0 {
			t.Fatalf("fold notes: %v", notes)
		}
		if _, err := db.SaveGeneration(job, Generation{Output: out}); err != nil {
			t.Fatal(err)
		}
		items, err := db.ItemsOf([]int64{job.ID})
		if err != nil || len(items.Memories) != 1 || items.Memories[0].ID != id {
			t.Fatalf("remade memories: %+v, %v", items.Memories, err)
		}
		got := c16Memory(t, db, id)
		if len(got.Effects) != 1 || got.Effects[0].EffectUID != before.Effects[0].EffectUID ||
			got.EffectSeq != before.EffectSeq || got.Effects[0].How != how {
			t.Fatalf("remade effects: %+v (sequence %d), want %s with how %q", got.Effects, got.EffectSeq, ref, how)
		}
		for _, check := range []struct {
			id   int64
			kind string
		}{{job.ID, "hide_from"}, {later.ID, "knows"}} {
			var count int
			if err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND kind=? AND target=?`, check.id, check.kind, ref).Scan(&count); err != nil || count != 1 {
				t.Fatalf("awareness for %s (job %d): count %d, %v", ref, check.id, count, err)
			}
			var bodyRef string
			if err := db.sql.QueryRow(`SELECT JSON_UNQUOTE(JSON_EXTRACT(detail,'$.knows[0].ref')) FROM body_events WHERE job_id=?`, check.id).Scan(&bodyRef); err != nil || bodyRef != ref {
				t.Fatalf("body reference for job %d: %q, %v", check.id, bodyRef, err)
			}
		}
	}
}

func TestFix16EntityCarryAndDeletedReferences(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:entity-carry")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	raw := `{"entities":[{"id":"n1","name":"Ada","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","owner":"n1","body":"edit","q":"edit quote"},{"id":"m2","kind":"fact","about":"n1","owner":"n1","body":"pin","q":"pin quote"},{"id":"m3","kind":"fact","about":"n1","owner":"n1","body":"mute","q":"mute quote"},{"id":"m4","kind":"fact","about":"n1","owner":"n1","body":"delete","q":"delete quote"}]}`
	_, old := detailSave(t, db, src, raw)
	ids := map[string]string{}
	for _, m := range old.Memories {
		ids[m.Body] = m.ID
	}
	body := "user value"
	if err := db.EditMemory(s.Key, ids["edit"], &body, nil); err != nil {
		t.Fatal(err)
	}
	for label, hold := range map[string]string{"pin": HoldPin, "mute": HoldMute} {
		if _, err := db.SetMemoryHold(s.Key, ids[label], hold); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DeleteMemory(s.Key, ids["delete"]); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		regen := strings.TrimSuffix(raw, "}") + `,"links":[{"id":"l1","from":"m4","rel":"causes","to":"m1"}]}`
		// Include a view of the suppressed temporary ID: it must stay unresolved,
		// never materialize as the deleted persistent ID.
		regen = strings.Replace(regen, `"body":"delete","q":"delete quote"}]`, `"body":"delete","q":"delete quote"},{"id":"m5","kind":"view","body":"new view","basis":{"ref":"m4","via":"experience"}}]`, 1)
		j, it := detailSave(t, db, src, regen)
		if len(it.Memories) != 4 {
			t.Fatal("duplicate or resurrected memory", len(it.Memories))
		}
		foundEdit := false
		for _, m := range it.Memories {
			foundEdit = foundEdit || (m.ID == ids["edit"] && m.Body == body)
			if m.ID == ids["delete"] {
				t.Fatal("resurrected deleted ID")
			}
			if m.Body == "new view" && m.Basis.Ref != "m4" {
				t.Fatal("deleted temp ID registered live", m.Basis.Ref)
			}
		}
		if !foundEdit {
			t.Fatal("edit lost")
		}
		holds, err := db.holdsOf([]int64{j.ID})
		if err != nil || holds[ids["pin"]] != HoldPin || holds[ids["mute"]] != HoldMute {
			t.Fatal("holds lost", holds, err)
		}
		var n int
		if err = db.sql.QueryRow(`SELECT COUNT(*) FROM gen_items WHERE job_id=? AND temp_id='m4'`, j.ID).Scan(&n); err != nil || n != 0 {
			t.Fatal("deleted ID issued", n, err)
		}
		if err = db.sql.QueryRow(`SELECT COUNT(*) FROM links WHERE job_id=? AND (from_ref=? OR to_ref=?)`, j.ID, ids["delete"], ids["delete"]).Scan(&n); err != nil || n != 0 {
			t.Fatal("dangling deleted link", n, err)
		}
	}
}

func TestFix16RepeatedRemakeReusesDependencies(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:deps")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	raw := `{"entities":[{"id":"n1","name":"Ada","type":"person"},{"id":"n2","name":"Alias","type":"person","same_as":"n1","relation":"r1","how":"alias"}],"scenes":[{"id":"s1","change":"open","q":"scene evidence"}],"memories":[{"id":"m1","kind":"event","body":"event","about":"n1","scene":"s1","q":"event evidence"}],"links":[{"id":"l1","from":"m1","rel":"causes","to":"n1","q":"link evidence"}]}`
	j, old := detailSave(t, db, src, raw)
	id := old.Memories[0].ID
	for repeat := 0; repeat < 4; repeat++ {
		if err := db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		j, _ = detailSave(t, db, src, raw)
		for table, want := range map[string]int{"names": 2, "scenes": 1, "links": 1, "name_relations": 1, "scene_marks": 1} {
			var n int
			if err := db.sql.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE session_key=?`, s.Key).Scan(&n); err != nil || n != want {
				t.Fatalf("%s accumulated: %d want %d (%v)", table, n, want, err)
			}
		}
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM memories WHERE job_id=? AND id=?`, j.ID, id[1:]).Scan(&n); err != nil || n != 1 {
			t.Fatal("linked memory identity changed", n, err)
		}
	}
	// Unreferenced dependencies not reproduced by the new revision stay retired.
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	j, _ = detailSave(t, db, src, `{}`)
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE job_id=?`, j.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("unreferenced relation carried", n, err)
	}
}

func TestFix16DeletedItemIsNotIssuedLive(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:deleted-issuance")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	_, old := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"fact","body":"removed","q":"original evidence"}]}`)
	deleted := old.Memories[0].ID
	if err := db.DeleteMemory(s.Key, deleted); err != nil {
		t.Fatal(err)
	}
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	j, it := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"fact","body":"removed","q":"original evidence"},{"id":"m2","kind":"view","body":"belief","basis":{"ref":"m1","via":"experience"}}],"links":[{"id":"l1","from":"m1","rel":"causes","to":"m2"}]}`)
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM gen_items WHERE job_id=? AND item_id=?`, j.ID, deleted).Scan(&n); err != nil || n != 0 {
		t.Fatal("tombstone registered live", n, err)
	}
	if len(it.Memories) != 1 || it.Memories[0].Basis.Ref != "m1" {
		t.Fatal("view resolved to a deleted row", it)
	}
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM links WHERE job_id=? AND from_ref=?`, j.ID, deleted).Scan(&n); err != nil || n != 0 {
		t.Fatal("link resolved to a deleted row", n, err)
	}
}

func TestFix16ChatCopyMoveMarksAndAncestry(t *testing.T) {
	db := testDB(t)
	for _, op := range []string{"copy", "move"} {
		s := fix16Session(t, db, "chat:marks-"+op)
		dest := fix16Session(t, db, "chat:dest-"+op)
		src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
		to := memory.SourceOf(dest.Key, dest.ActiveTurns()[2])
		raw := `{"entities":[{"id":"n1","name":"Ada","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"edit","q":"edit quote"},{"id":"m2","kind":"fact","about":"n1","body":"deleted","q":"delete quote"}]}`
		_, it := detailSave(t, db, src, raw)
		editID := it.Memories[0].ID
		deletedID := it.Memories[1].ID
		body := "edited by user"
		if err := db.EditMemory(s.Key, editID, &body, nil); err != nil {
			t.Fatal(err)
		}
		if err := db.DeleteMemory(s.Key, deletedID); err != nil {
			t.Fatal(err)
		}
		if err := db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		detailSave(t, db, src, raw)
		if _, err := db.ChatOperation(op, s.Key, dest.Key, false); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM memory_user_marks WHERE session_key=?`, dest.Key).Scan(&n); err != nil || n != 2 {
			t.Fatal("marks lost", n, err)
		}
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM gen_jobs g LEFT JOIN gen_jobs p ON p.job_id=g.parent_job WHERE g.session_key=? AND g.parent_job IS NOT NULL AND (p.job_id IS NULL OR p.session_key<>g.session_key)`, dest.Key).Scan(&n); err != nil || n != 0 {
			t.Fatal("foreign ancestry", n, err)
		}
		for repeat := 0; repeat < 2; repeat++ {
			if err := db.RemakeGeneration(to); err != nil {
				t.Fatal(err)
			}
			_, got := detailSave(t, db, to, raw)
			if len(got.Memories) != 1 || got.Memories[0].Body != body {
				t.Fatal("destination marks did not carry", got)
			}
		}
	}
}

func TestFix16MigrationVectorInventory(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:vector-counts")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	_, it := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"fact","body":"indexed"},{"id":"m2","kind":"fact","body":"missing"}]}`)
	used, orphan := TextHash("used"), TextHash("orphan")
	if err := db.SaveEmbeddings("fixture", []string{used, orphan}, [][]float32{{1, 0, 0}, {0, 1, 0}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDocHashes(map[string]string{it.Memories[0].ID: used}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`CREATE TABLE ac16bak_embedding_vectors_3 AS SELECT * FROM embedding_vectors_3`); err != nil {
		t.Fatal(err)
	}
	got, err := db.MigrationVectorCounts()
	if err != nil || got != (MigrationVectors{2, 2, 1, 1}) {
		t.Fatal("inventory conflates cache and active reuse", got, err)
	}
}

// An entity without an ID must not rename blank about/owner fields in the
// remake origin key, or the user's edit is shadowed by a fresh duplicate.
func TestFix16BlankEntityIDKeepsOriginKey(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:blank-entity")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	raw := `{"entities":[{"name":"Ghost","type":"person"}],"memories":[{"id":"m1","kind":"fact","body":"plain","q":"plain quote"}]}`
	_, old := detailSave(t, db, src, raw)
	if len(old.Memories) != 1 {
		t.Fatal("fixture", old)
	}
	id := old.Memories[0].ID
	body := "user edit"
	if err := db.EditMemory(s.Key, id, &body, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		_, it := detailSave(t, db, src, raw)
		if len(it.Memories) != 1 || it.Memories[0].ID != id || it.Memories[0].Body != body {
			t.Fatal("blank about/owner rebound to an ID-less entity", it.Memories)
		}
	}
}

// A retained memory's scene (and its marks) moves with it even when the new
// output no longer states the scene.
func TestFix16RetainedMemoryKeepsScene(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:retained-scene")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	_, old := detailSave(t, db, src, `{"scenes":[{"id":"s1","change":"open","q":"scene evidence"}],"memories":[{"id":"m1","kind":"event","body":"event","scene":"s1","q":"event evidence"}]}`)
	m := old.Memories[0]
	if m.Scene == "" {
		t.Fatal("fixture scene missing", m)
	}
	body := "kept by user"
	if err := db.EditMemory(s.Key, m.ID, &body, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	j, _ := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"event","body":"event","q":"event evidence"}]}`)
	var scenes, marks int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM scenes WHERE job_id=? AND id=?`, j.ID, m.Scene[1:]).Scan(&scenes); err != nil || scenes != 1 {
		t.Fatal("scene left on the retired job", scenes, err)
	}
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM scene_marks WHERE job_id=? AND scene=?`, j.ID, m.Scene).Scan(&marks); err != nil || marks != 1 {
		t.Fatal("scene marks left on the retired job", marks, err)
	}
}

// Two same-name, same-type entities (and two scenes opened by the same
// evidence) pair 1-to-1 with the earlier rows on every remake.
func TestFix16RepeatedIdentitiesPairOneToOne(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:twin-names")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	raw := `{"entities":[{"id":"n1","name":"Bob","type":"person"},{"id":"n2","name":"Bob","type":"person"}],"scenes":[{"id":"s1","change":"open","q":"door"},{"id":"s2","change":"open","q":"door"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"first","q":"first bob"},{"id":"m2","kind":"fact","about":"n2","body":"second","q":"second bob"}]}`
	detailSave(t, db, src, raw)
	ids := func() []string {
		var out []string
		rows, err := db.sql.Query(`SELECT CONCAT(id) FROM names WHERE session_key=? ORDER BY id`, s.Key)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			rows.Scan(&id)
			out = append(out, id)
		}
		return out
	}
	first := ids()
	for repeat := 0; repeat < 3; repeat++ {
		if err := db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		j, _ := detailSave(t, db, src, raw)
		if got := ids(); fmt.Sprint(got) != fmt.Sprint(first) {
			t.Fatalf("names accumulated: %v want %v", got, first)
		}
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM scenes WHERE session_key=?`, s.Key).Scan(&n); err != nil || n != 2 {
			t.Fatal("scenes accumulated", n, err)
		}
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM names WHERE job_id=?`, j.ID).Scan(&n); err != nil || n != 2 {
			t.Fatal("names not rebound to the live job", n, err)
		}
	}
}

// A scrubbed origin keeps its opaque key through copy and move, so a deleted
// memory does not return when the destination turn is remade.
func TestFix16ChatCopyMoveKeepsScrubbedOriginKey(t *testing.T) {
	db := testDB(t)
	for _, op := range []string{"copy", "move"} {
		s := fix16Session(t, db, "chat:scrub-"+op)
		dest := fix16Session(t, db, "chat:scrub-dest-"+op)
		src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
		to := memory.SourceOf(dest.Key, dest.ActiveTurns()[2])
		raw := `{"memories":[{"id":"m1","kind":"fact","body":"gone","q":"gone quote"},{"id":"m2","kind":"fact","body":"kept","q":"kept quote"}]}`
		j, it := detailSave(t, db, src, raw)
		if err := db.DeleteMemory(s.Key, it.Memories[0].ID); err != nil {
			t.Fatal(err)
		}
		var want string
		if err := db.sql.QueryRow(`SELECT origin_key FROM memory_user_marks WHERE session_key=?`, s.Key).Scan(&want); err != nil {
			t.Fatal(err)
		}
		tx, err := db.sql.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err = scrubMarks16(tx, j.ID, func(string) bool { return false }); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ChatOperation(op, s.Key, dest.Key, false); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := db.sql.QueryRow(`SELECT origin_key FROM memory_user_marks WHERE session_key=?`, dest.Key).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: scrubbed origin key recomputed: %q want %q (%v)", op, got, want, err)
		}
		if err := db.RemakeGeneration(to); err != nil {
			t.Fatal(err)
		}
		_, now := detailSave(t, db, to, raw)
		for _, m := range now.Memories {
			if m.Body == "gone" {
				t.Fatal(op, ": deleted memory returned", now.Memories)
			}
		}
	}
}

// A reroll's superseded job keeps its own (non-remade) source key; its memories
// are not live and count neither as reused nor as needing a rebuild.
func TestFix16MigrationVectorsExcludeSupersededReroll(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:vector-reroll")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	_, it := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"fact","body":"live"}]}`)
	live, stale := TextHash("live"), TextHash("stale")
	if err := db.SaveEmbeddings("fixture", []string{live, stale}, [][]float32{{1, 0, 0}, {0, 1, 0}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetDocHashes(map[string]string{it.Memories[0].ID: live}); err != nil {
		t.Fatal(err)
	}
	res, err := db.sql.Exec(`INSERT INTO gen_jobs (session_key,turn_id,source_key,source,state,created_at) VALUES (?,?,?,?,'done',NOW())`, s.Key, src.Turn, "superseded-reroll-key", "{}")
	if err != nil {
		t.Fatal(err)
	}
	old, _ := res.LastInsertId()
	for _, h := range []string{stale, ""} {
		if _, err := db.sql.Exec(`INSERT INTO memories (session_key,job_id,kind,body,q,detail,doc_hash) VALUES (?,?,'fact','old','','{}',?)`, s.Key, old, h); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.sql.Exec(`CREATE TABLE ac16bak_embedding_vectors_3 AS SELECT * FROM embedding_vectors_3`); err != nil {
		t.Fatal(err)
	}
	got, err := db.MigrationVectorCounts()
	if err != nil || got != (MigrationVectors{2, 2, 1, 0}) {
		t.Fatal("superseded reroll counted as active", got, err)
	}
}

// Two same-(name, type) entities keep their own permanent IDs by quote when a
// remake emits them in reversed order.
func TestFix16SameNameTypeMatchesByQuote(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:twin-quotes")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	first := `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"N1"},{"id":"n2","name":"Bob","type":"person","q":"N2"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"first","q":"first bob"},{"id":"m2","kind":"fact","about":"n2","body":"second","q":"second bob"}]}`
	reversed := `{"entities":[{"id":"n2","name":"Bob","type":"person","q":"N2"},{"id":"n1","name":"Bob","type":"person","q":"N1"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"first","q":"first bob"},{"id":"m2","kind":"fact","about":"n2","body":"second","q":"second bob"}]}`
	detailSave(t, db, src, first)
	byQ := func() map[string]string {
		out := map[string]string{}
		rows, err := db.sql.Query(`SELECT CONCAT('N',id), q FROM names WHERE session_key=?`, s.Key)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, q string
			rows.Scan(&id, &q)
			out[q] = id
		}
		return out
	}
	want := byQ()
	if len(want) != 2 || want["N1"] == "" || want["N2"] == "" {
		t.Fatalf("setup names: %v", want)
	}
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	j, _ := detailSave(t, db, src, reversed)
	if got := byQ(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("names changed: %v want %v", got, want)
	}
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM names WHERE session_key=?`, s.Key).Scan(&n); err != nil || n != 2 {
		t.Fatal("names count", n, err)
	}
	rows, err := db.sql.Query(`SELECT detail FROM memories WHERE job_id=?`, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var raw string
		rows.Scan(&raw)
		var m memory.Memory
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		q := map[string]string{"first": "N1", "second": "N2"}[m.Body]
		if q == "" || m.About != want[q] {
			t.Fatalf("memory %q about %q, want %q", m.Body, m.About, want[q])
		}
		seen++
	}
	if seen != 2 {
		t.Fatal("memories", seen)
	}
}
