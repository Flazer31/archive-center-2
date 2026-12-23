package store

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestSaveGenerationNormalizesInvalidKinds(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j1, err := db.JobFor(turnSource(s, 0))
	if err != nil {
		t.Fatal(err)
	}
	// Bypass Parse to exercise the storage boundary independently.
	out := memory.Output{
		Memories: []memory.Memory{
			{ID: "m1", Kind: "event", Body: "valid event"},
			{ID: "m2", Kind: "12345678901234567", Body: "invalid long kind", Scene: "s2", Was: []string{"m1"}, Effects: []memory.Effect{{About: "m1", Slot: "state", Value: "preserved"}}},
			{ID: "m3", Kind: " Fact ", Body: "valid fact"},
			{ID: "m4", Kind: "unknown", Body: "invalid kind"},
			{ID: "m5", Body: "missing kind"},
			{ID: "m6", Kind: "VIEW", Body: "valid view", Was: []string{"m2"}},
		},
		Scenes: []memory.Scene{
			{ID: "s1", Change: " OPEN ", Q: "valid scene"},
			{ID: "s2", Change: "1234567890123456789", Q: "invalid scene"},
			{ID: "s3", Q: "missing change"},
			{Ref: "s2", Change: "unknown", Q: "invalid referenced scene"},
			{Ref: "s3", Q: "missing referenced change"},
		},
	}
	notes, err := db.SaveGeneration(j1, Generation{Output: out})
	if err != nil {
		t.Fatal(err)
	}
	it, err := db.ItemsOf([]int64{j1.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(it.Memories) != len(out.Memories) {
		t.Fatalf("memories = %+v; notes %v", it.Memories, notes)
	}
	for i, want := range []string{"event", "", "fact", "", "", "view"} {
		if it.Memories[i].Kind != want {
			t.Errorf("memory %d kind = %q, want %q", i, it.Memories[i].Kind, want)
		}
		var kind, id string
		if err := db.sql.QueryRow(`SELECT m.kind, gi.item_id FROM memories m JOIN gen_items gi ON gi.item_id=CONCAT('M',m.id) WHERE gi.job_id=? AND gi.arr='memories' AND gi.pos=?`, j1.ID, i).Scan(&kind, &id); err != nil || kind != want || id != it.Memories[i].ID {
			t.Errorf("memory %d stored kind = %q, issued ID = %q, err %v", i, kind, id, err)
		}
		if it.Memories[i].Body != out.Memories[i].Body || !strings.HasPrefix(it.Memories[i].ID, "M") {
			t.Errorf("memory %d body/ID not preserved: %+v", i, it.Memories[i])
		}
	}
	var got int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM ` + canonicalEffectsSQL + ` effects`).Scan(&got); err != nil || got != 1 {
		t.Errorf("effects = %d, want 1", got)
	}
	if m := it.Memories[1]; len(m.Was) != 1 || m.Was[0] != it.Memories[0].ID || len(m.Effects) != 1 || m.Effects[0].About != it.Memories[0].ID || m.Effects[0].Value != "preserved" {
		t.Errorf("normalized memory references/effects not preserved: %+v", m)
	}
	if m := it.Memories[5]; len(m.Was) != 1 || m.Was[0] != it.Memories[1].ID {
		t.Errorf("reference to normalized memory not resolved: %+v", m)
	}
	if got := count(t, db, "scenes"); got != 3 {
		t.Fatalf("scenes = %d, want 3", got)
	}
	var orphans int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM scenes s WHERE NOT EXISTS(SELECT 1 FROM scene_marks sm WHERE sm.scene=CONCAT('S',s.id))`).Scan(&orphans); err != nil || orphans != 0 {
		t.Errorf("orphan scenes = %d, err %v", orphans, err)
	}
	if got := count(t, db, "scene_marks"); got != len(out.Scenes) {
		t.Fatalf("scene marks = %d, want %d", got, len(out.Scenes))
	}
	for i, want := range []string{"open", "", "", "", ""} {
		var change, scene string
		if err := db.sql.QueryRow(`SELECT change_kind, scene FROM scene_marks WHERE job_id=? AND q=?`, j1.ID, out.Scenes[i].Q).Scan(&change, &scene); err != nil || change != want || !strings.HasPrefix(scene, "S") {
			t.Errorf("scene %d change = %q, scene = %q, err %v", i, change, scene, err)
		}
		if i == 1 && it.Memories[1].Scene != scene {
			t.Errorf("memory scene = %q, want %q", it.Memories[1].Scene, scene)
		}
	}
	if len(notes) != 4 {
		t.Errorf("notes = %v, want only four nonempty invalid values", notes)
	}
	for _, original := range []string{"12345678901234567", "unknown", "1234567890123456789"} {
		if !strings.Contains(strings.Join(notes, "\n"), original) {
			t.Errorf("missing original value %q in notes: %v", original, notes)
		}
	}
	j2, err := db.JobFor(turnSource(s, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveGeneration(j2, Generation{Output: memory.Output{Memories: []memory.Memory{{Ref: it.Memories[1].ID, Q: "mentioned"}}}}); err != nil {
		t.Fatal(err)
	}
	if got := count(t, db, "mentions"); got != 1 {
		t.Errorf("mentions = %d, want 1", got)
	}
}
