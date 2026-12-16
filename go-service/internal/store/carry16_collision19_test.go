package store

import (
	"fmt"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// A remake binds a new item to a stored anchor only by its source evidence,
// the 5-tuple (kind, about, owner, slot, q or body). Ambiguous evidence is
// never rebound: the anchor keeps its own id and text, and the new items get
// new ids (1.9 collision suite; carry16.go is unchanged by it).

func TestCarry19OriginKeyUnit(t *testing.T) {
	base := memory.Memory{Kind: "fact", About: "Ada", Owner: "Bob", Slot: "지금/위치", Q: "q", Body: "body"}
	key := originKey(base)
	if len(key) != 64 {
		t.Fatalf("key %q", key)
	}
	// array position, temporary id, body (with a quote) and other fields
	// are not evidence
	same := base
	same.ID, same.Body, same.Was, same.Scope, same.Status = "m9", "another body", memory.Refs{"M1"}, "flashback", "fulfilled"
	if originKey(same) != key {
		t.Fatal("a field outside the 5-tuple changed the key")
	}
	// an empty quote falls back to the body
	if originKey(memory.Memory{Kind: "fact", Body: "x"}) != originKey(memory.Memory{Kind: "fact", Q: "x", Body: "y"}) {
		t.Fatal("an empty q did not fall back to the body")
	}
	if originKey(memory.Memory{Kind: "fact", Body: "x"}) == originKey(memory.Memory{Kind: "fact", Body: "y"}) {
		t.Fatal("bodies without a quote collided")
	}
	// each part of the tuple tells items apart
	keys := map[string]string{"base": key}
	for name, change := range map[string]func(*memory.Memory){
		"kind":  func(m *memory.Memory) { m.Kind = "view" },
		"about": func(m *memory.Memory) { m.About = "Cid" },
		"owner": func(m *memory.Memory) { m.Owner = "Dan" },
		"slot":  func(m *memory.Memory) { m.Slot = "지금/몸" },
		"q":     func(m *memory.Memory) { m.Q = "q2" },
	} {
		m := base
		change(&m)
		k := originKey(m)
		for other, ok := range keys {
			if ok == k {
				t.Fatalf("%s collides with %s", name, other)
			}
		}
		keys[name] = k
	}
	// parts are not joined into one string: moving text between parts
	// is another tuple
	a := originKey(memory.Memory{Kind: "fact", About: "a", Owner: "b,c"})
	b := originKey(memory.Memory{Kind: "fact", About: "a,b", Owner: "c"})
	if a == b {
		t.Fatal("parts joined ambiguously")
	}
	// the basis subject key is the subject only
	if basisSubjectKey(memory.Memory{Kind: "fact", Body: "x"}) != "" {
		t.Fatal("a fact with no subject has a subject key")
	}
	if basisSubjectKey(memory.Memory{Kind: "fact", About: "Ada", Slot: "s", Q: "1", Body: "a"}) !=
		basisSubjectKey(memory.Memory{Kind: "fact", About: "Ada", Slot: "s", Q: "2", Body: "b"}) {
		t.Fatal("the subject key read the evidence")
	}
}

// carry19Chat saves a chat of two turns; the first is remade, the second
// refers to it.
func carry19Chat(t *testing.T, db *DB, chat string) (memory.Source, memory.Source) {
	t.Helper()
	s := lifecycle.Restore(chat, []*lifecycle.Turn{detailFixtureTurn(1, "source"), detailFixtureTurn(2, "later")}, nil)
	detailSaveSession(t, db, s)
	turns := s.ActiveTurns()
	return memory.SourceOf(s.Key, turns[0]), memory.SourceOf(s.Key, turns[1])
}

func carry19Remake(t *testing.T, db *DB, src memory.Source, raw string) (Job, Items) {
	t.Helper()
	if e := db.RemakeGeneration(src); e != nil {
		t.Fatal(e)
	}
	return detailSave(t, db, src, raw)
}

func carry19Bodies(it Items) map[string]string {
	out := map[string]string{}
	for _, m := range it.Memories {
		out[m.ID] = m.Body
	}
	return out
}

func carry19IDs(it Items) []string {
	var out []string
	for _, m := range it.Memories {
		out = append(out, m.ID)
	}
	return out
}

func carry19Hold(t *testing.T, db *DB, chat, id, hold string) {
	t.Helper()
	if _, e := db.SetMemoryHold(chat, id, hold); e != nil {
		t.Fatal(e)
	}
}

// newIDs lists the ids of it that are not in old.
func carry19New(it Items, old ...string) []string {
	var out []string
	for _, id := range carry19IDs(it) {
		if !slices.Contains(old, id) {
			out = append(out, id)
		}
	}
	return out
}

func TestCarry19Reorder(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c19r"
	src, _ := carry19Chat(t, db, chat)
	_, items := detailSave(t, db, src, `{"memories":[
	 {"id":"m1","kind":"fact","body":"alpha","q":"alpha evidence"},
	 {"id":"m2","kind":"fact","body":"beta","q":"beta evidence"},
	 {"id":"m3","kind":"fact","body":"gamma","q":"gamma evidence"}]}`)
	ids := carry19IDs(items)
	for _, id := range ids {
		carry19Hold(t, db, chat, id, HoldPin)
	}
	// the remake writes them in another order under other temporary ids
	j, it := carry19Remake(t, db, src, `{"memories":[
	 {"id":"m7","kind":"fact","body":"gamma 2","q":"gamma evidence"},
	 {"id":"m8","kind":"fact","body":"alpha 2","q":"alpha evidence"},
	 {"id":"m9","kind":"fact","body":"beta 2","q":"beta evidence"}]}`)
	got := carry19Bodies(it)
	want := map[string]string{ids[0]: "alpha 2", ids[1]: "beta 2", ids[2]: "gamma 2"}
	if len(got) != 3 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	holds, e := db.holdsOf([]int64{j.ID})
	if e != nil {
		t.Fatal(e)
	}
	for _, id := range ids {
		if holds[id] != HoldPin {
			t.Fatalf("hold of %s lost: %v", id, holds)
		}
	}
}

// 2 old -> 1 new and 2 old -> 2 new: two anchors of one tuple are never
// rebound, whatever the new count.
func TestCarry19TwoOldAnchors(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c19o"
	src, _ := carry19Chat(t, db, chat)
	_, items := detailSave(t, db, src, `{"memories":[
	 {"id":"m1","kind":"fact","body":"first","q":"same evidence"},
	 {"id":"m2","kind":"fact","body":"second","q":"same evidence"}]}`)
	old := carry19IDs(items)
	for _, id := range old {
		carry19Hold(t, db, chat, id, HoldPin)
	}
	for _, tc := range []struct {
		raw  string
		news []string
	}{
		{`{"memories":[{"id":"m1","kind":"fact","body":"one new","q":"same evidence"}]}`, []string{"one new"}},
		{`{"memories":[{"id":"m5","kind":"fact","body":"new a","q":"same evidence"},{"id":"m6","kind":"fact","body":"new b","q":"same evidence"}]}`, []string{"new a", "new b"}},
	} {
		_, it := carry19Remake(t, db, src, tc.raw)
		got := carry19Bodies(it)
		if got[old[0]] != "first" || got[old[1]] != "second" {
			t.Fatalf("an ambiguous anchor was rebound: %v", got)
		}
		fresh := carry19New(it, old...)
		var bodies []string
		for _, id := range fresh {
			bodies = append(bodies, got[id])
		}
		slices.Sort(bodies)
		if !slices.Equal(bodies, tc.news) {
			t.Fatalf("new items %v, want %v (all %v)", bodies, tc.news, got)
		}
	}
}

// 1 old -> 2 new: the new pair is ambiguous; the anchor keeps its text.
func TestCarry19OneOldTwoNew(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c19n"
	src, _ := carry19Chat(t, db, chat)
	_, items := detailSave(t, db, src, `{"memories":[
	 {"id":"m1","kind":"fact","body":"original","q":"same evidence"},
	 {"id":"m2","kind":"fact","body":"other","q":"other evidence"}]}`)
	anchor := items.Memories[0].ID
	carry19Hold(t, db, chat, anchor, HoldPin)
	_, it := carry19Remake(t, db, src, `{"memories":[
	 {"id":"m1","kind":"fact","body":"v1","q":"same evidence"},
	 {"id":"m2","kind":"fact","body":"v2","q":"same evidence"},
	 {"id":"m3","kind":"fact","body":"other 2","q":"other evidence"}]}`)
	got := carry19Bodies(it)
	if got[anchor] != "original" || len(got) != 4 {
		t.Fatalf("got %v", got)
	}
	var bodies []string
	for _, id := range carry19New(it, anchor) {
		bodies = append(bodies, got[id])
	}
	slices.Sort(bodies)
	if !slices.Equal(bodies, []string{"other 2", "v1", "v2"}) {
		t.Fatalf("new items %v", bodies)
	}
}

// Edited, pinned, muted and deleted anchors under a collision: each run of
// the remake gives the same result; a deleted tuple stays deleted; a later
// turn's reference still names the anchor.
func TestCarry19MarkedAnchorsCollide(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c19m"
	src, later := carry19Chat(t, db, chat)
	_, items := detailSave(t, db, src, `{"memories":[
	 {"id":"m1","kind":"fact","body":"edit me","q":"edit evidence"},
	 {"id":"m2","kind":"fact","body":"pin me","q":"pin evidence"},
	 {"id":"m3","kind":"fact","body":"mute me","q":"mute evidence"},
	 {"id":"m4","kind":"fact","body":"delete me","q":"delete evidence"}]}`)
	ids := carry19IDs(items)
	edited := "user edit"
	if e := db.EditMemory(chat, ids[0], &edited, nil); e != nil {
		t.Fatal(e)
	}
	carry19Hold(t, db, chat, ids[1], HoldPin)
	carry19Hold(t, db, chat, ids[2], HoldMute)
	if e := db.DeleteMemory(chat, ids[3]); e != nil {
		t.Fatal(e)
	}
	ref, _ := detailSave(t, db, later, fmt.Sprintf(`{"memories":[{"ref":%q,"q":"mentioned later"}]}`, ids[1]))
	raw := `{"memories":[
	 {"id":"m1","kind":"fact","body":"edit a","q":"edit evidence"},{"id":"m2","kind":"fact","body":"edit b","q":"edit evidence"},
	 {"id":"m3","kind":"fact","body":"pin a","q":"pin evidence"},{"id":"m4","kind":"fact","body":"pin b","q":"pin evidence"},
	 {"id":"m5","kind":"fact","body":"mute a","q":"mute evidence"},{"id":"m6","kind":"fact","body":"mute b","q":"mute evidence"},
	 {"id":"m7","kind":"fact","body":"delete a","q":"delete evidence"},{"id":"m8","kind":"fact","body":"delete b","q":"delete evidence"}]}`
	var first []string
	for run := 0; run < 2; run++ {
		j, it := carry19Remake(t, db, src, raw)
		got := carry19Bodies(it)
		if got[ids[0]] != edited || got[ids[1]] != "pin me" || got[ids[2]] != "mute me" {
			t.Fatalf("run %d: an anchor was rebound or lost: %v", run, got)
		}
		if _, ok := got[ids[3]]; ok {
			t.Fatalf("run %d: the deleted anchor came back: %v", run, got)
		}
		var bodies []string
		for _, id := range carry19New(it, ids...) {
			bodies = append(bodies, got[id])
		}
		slices.Sort(bodies)
		if !slices.Equal(bodies, []string{"edit a", "edit b", "mute a", "mute b", "pin a", "pin b"}) {
			t.Fatalf("run %d: new items %v (a deleted tuple must stay deleted)", run, bodies)
		}
		holds, e := db.holdsOf([]int64{j.ID})
		if e != nil {
			t.Fatal(e)
		}
		if holds[ids[1]] != HoldPin || holds[ids[2]] != HoldMute {
			t.Fatalf("run %d: holds %v", run, holds)
		}
		for _, id := range carry19New(it, ids...) {
			if holds[id] != "" {
				t.Fatalf("run %d: a new item took a hold: %s %v", run, id, holds)
			}
		}
		anchors := []string{}
		for _, id := range carry19IDs(it) {
			if slices.Contains(ids, id) {
				anchors = append(anchors, id)
			}
		}
		slices.Sort(anchors)
		if run == 0 {
			first = anchors
		} else if !slices.Equal(first, anchors) {
			t.Fatalf("anchors %v then %v", first, anchors)
		}
		refs, e := db.ItemsOf([]int64{ref.ID})
		if e != nil {
			t.Fatal(e)
		}
		if len(refs.Mentions) != 1 || refs.Mentions[0].Target != ids[1] {
			t.Fatalf("run %d: the later reference changed: %+v", run, refs.Mentions)
		}
	}
}

// A generated secret no remake item matches stays retired, even when a
// later turn refers to it; one the remake matches twice is kept as it was.
func TestCarry19GeneratedSecret(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		chat, raw string
		kept      bool
	}{
		{"chat:c19s0", `{"memories":[{"id":"m1","kind":"fact","body":"public 2","q":"public evidence"}]}`, false},
		{"chat:c19s2", `{"memories":[{"id":"m1","kind":"fact","body":"public 2","q":"public evidence"},
		 {"id":"m2","kind":"fact","body":"secret a","q":"secret evidence"},{"id":"m3","kind":"fact","body":"secret b","q":"secret evidence"}]}`, true},
	} {
		src, later := carry19Chat(t, db, tc.chat)
		_, items := detailSave(t, db, src, `{"memories":[
		 {"id":"m1","kind":"fact","body":"public","q":"public evidence"},
		 {"id":"m2","kind":"fact","body":"secret","q":"secret evidence","unaware":["Ada"]}]}`)
		secret := items.Memories[1].ID
		ref, _ := detailSave(t, db, later, fmt.Sprintf(`{"memories":[{"ref":%q,"q":"mentioned later"}]}`, secret))
		_, it := carry19Remake(t, db, src, tc.raw)
		got := carry19Bodies(it)
		if body, ok := got[secret]; ok != tc.kept || (ok && body != "secret") {
			t.Fatalf("%s: secret kept=%t body %q, want kept=%t unchanged: %v", tc.chat, ok, body, tc.kept, got)
		}
		refs, e := db.ItemsOf([]int64{ref.ID})
		if e != nil {
			t.Fatal(e)
		}
		if len(refs.Mentions) != 1 || refs.Mentions[0].Target != secret {
			t.Fatalf("%s: the later reference changed: %+v", tc.chat, refs.Mentions)
		}
	}
}

// Name ids read as the name text, so a remake that names the person under a
// new temporary id still finds the anchor.
func TestCarry19NameIDsReadAsNames(t *testing.T) {
	db := testDB(t)
	const chat = "chat:c19k"
	src, _ := carry19Chat(t, db, chat)
	_, items := detailSave(t, db, src, `{"entities":[{"id":"n1","name":"Ada","type":"person"}],
	 "memories":[{"id":"m1","kind":"fact","about":"n1","slot":"지금/위치","body":"Ada is at the gate.","q":"at the gate"},
	  {"id":"m2","kind":"view","owner":"n1","aspect":"belief","body":"Ada trusts Bob.","q":"trusts Bob"}]}`)
	if len(items.Names) == 0 {
		t.Fatal("no name stored")
	}
	nid := items.Names[0].ID
	tx, e := db.sql.Begin()
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	for _, tc := range []struct{ byID, byName memory.Memory }{
		{memory.Memory{Kind: "fact", About: nid, Slot: "지금/위치", Q: "at the gate"}, memory.Memory{Kind: "fact", About: "Ada", Slot: "지금/위치", Q: "at the gate"}},
		{memory.Memory{Kind: "view", Owner: nid, Q: "trusts Bob"}, memory.Memory{Kind: "view", Owner: "Ada", Q: "trusts Bob"}},
		{memory.Memory{Kind: "fact", About: "N999999", Q: "x"}, memory.Memory{Kind: "fact", About: "N999999", Q: "x"}},
	} {
		got, e := originKeyOn(tx, tc.byID)
		if e != nil {
			t.Fatal(e)
		}
		if got != originKey(tc.byName) {
			t.Fatalf("%+v did not read as %+v", tc.byID, tc.byName)
		}
	}
	tx.Rollback()
	ids := carry19IDs(items)
	for _, id := range ids {
		carry19Hold(t, db, chat, id, HoldPin)
	}
	_, it := carry19Remake(t, db, src, `{"entities":[{"id":"n7","name":"Ada","type":"person"}],
	 "memories":[{"id":"m4","kind":"view","owner":"n7","aspect":"belief","body":"Ada still trusts Bob.","q":"trusts Bob"},
	  {"id":"m3","kind":"fact","about":"n7","slot":"지금/위치","body":"Ada waits at the gate.","q":"at the gate"}]}`)
	got := carry19Bodies(it)
	if got[ids[0]] != "Ada waits at the gate." || got[ids[1]] != "Ada still trusts Bob." || len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}
