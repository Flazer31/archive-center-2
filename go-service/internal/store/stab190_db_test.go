package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// stab190Detail reads a memory's stored detail and its about column.
func stab190Detail(t *testing.T, db *DB, id string) (memory.Memory, string) {
	t.Helper()
	var raw, about string
	if err := db.sql.QueryRow(`SELECT detail, about FROM memories WHERE id=?`, strings.TrimPrefix(id, "M")).Scan(&raw, &about); err != nil {
		t.Fatal(err)
	}
	var m memory.Memory
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m, about
}

func stab190Abouts(t *testing.T, db *DB, ids ...string) []string {
	t.Helper()
	var out []string
	for _, id := range ids {
		m, col := stab190Detail(t, db, id)
		if m.About != col {
			t.Fatalf("%s: detail about %q, column %q", id, m.About, col)
		}
		out = append(out, m.About)
	}
	return out
}

const stab190Raw = `{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Bob","type":"person"},
	{"id":"n3","name":"Carol","type":"person"},{"id":"n4","name":"Dave","type":"person"}],
	"memories":[{"id":"m1","kind":"fact","about":"n1,n2","body":"Alice and Bob are engaged."},
	{"id":"m2","kind":"fact","about":"n1+n2","body":"Alice and Bob share a house."},
	{"id":"m3","kind":"event","body":"The two calm down.","effects":[{"about":"n1,n2","slot":"mood","value":"calm"}]},
	{"id":"m4","kind":"view","owner":"n3","about":"n1","body":"Carol doubts the engagement.","unlike":["m1"]}]}`

func stab190Save(t *testing.T, db *DB) (*lifecycle.Session, map[string]string, []string) {
	t.Helper()
	s := chatOf(t, [][2]string{{"Alice waits.", "Bob arrives."}}, "next")
	_, it, _ := a24Save(t, db, turnSource(s, 0), stab190Raw)
	_, ids := p17Names(it)
	if len(it.Memories) != 4 || len(ids) != 4 {
		t.Fatalf("saved %+v", it)
	}
	var mems []string
	for _, m := range it.Memories {
		mems = append(mems, m.ID)
	}
	return s, ids, mems
}

// C5 + N2: a composite about is saved with persistent ids, in the detail,
// the about column and the effect; a view's unlike names the stored record.
func TestStab190CompositeAboutSaveMariaDB(t *testing.T) {
	db := testDB(t)
	_, ids, mems := stab190Save(t, db)
	a, b := ids["Alice"], ids["Bob"]
	got := stab190Abouts(t, db, mems[0], mems[1])
	if want := []string{a + "," + b, a + "+" + b}; !slices.Equal(got, want) {
		t.Fatalf("abouts %q, want %q", got, want)
	}
	ev, _ := stab190Detail(t, db, mems[2])
	var effect string
	if err := db.sql.QueryRow(`SELECT about FROM `+canonicalEffectsSQL+` effects WHERE memory_id=?`, strings.TrimPrefix(mems[2], "M")).Scan(&effect); err != nil {
		t.Fatal(err)
	}
	if ev.Effects[0].About != a+","+b || effect != a+","+b {
		t.Fatalf("effect about %q / %q", ev.Effects[0].About, effect)
	}
	view, _ := stab190Detail(t, db, mems[3])
	if !slices.Equal(view.Unlike, memory.Refs{mems[0]}) {
		t.Fatalf("unlike %q, want [%s]", view.Unlike, mems[0])
	}
	for _, id := range []string{a, b} {
		if !slices.Contains(memory.NameRefs(ev), id) {
			t.Fatalf("NameRefs of the event lack %s", id)
		}
	}
}

// C5: merging each subject rewrites only its part and undoing either merge,
// in either order, restores exactly that part; the preview counts the
// composite references.
func TestStab190CompositeAboutMergeUnmergeOrder01MariaDB(t *testing.T) {
	stab190CompositeAboutMergeUnmerge(t, [2]int{0, 1})
}

func TestStab190CompositeAboutMergeUnmergeOrder10MariaDB(t *testing.T) {
	stab190CompositeAboutMergeUnmerge(t, [2]int{1, 0})
}

func stab190CompositeAboutMergeUnmerge(t *testing.T, order [2]int) {
	t.Helper()
	db := testDB(t)
	s, ids, mems := stab190Save(t, db)
	a, b, c, d := ids["Alice"], ids["Bob"], ids["Carol"], ids["Dave"]
	preview, err := db.PreviewMergeNames(s.Key, c, a)
	if err != nil {
		t.Fatal(err)
	}
	// m1, m2 and m3 name Alice only inside a composite; m4 alone
	if n := preview.Counts["memories"].Count; n == nil || *n != 4 {
		t.Fatalf("preview memories %+v", preview.Counts["memories"])
	}
	if n := preview.Counts["effects"].Count; n == nil || *n != 1 {
		t.Fatalf("preview effects %+v", preview.Counts["effects"])
	}
	if n := preview.Counts["documents_changed"].Count; n == nil || *n != 4 {
		t.Fatalf("preview documents %+v", preview.Counts["documents_changed"])
	}
	if _, err := db.MergeNames(s.Key, c, a); err != nil {
		t.Fatal(err)
	}
	if got := stab190Abouts(t, db, mems[0], mems[1]); !slices.Equal(got, []string{c + "," + b, c + "+" + b}) {
		t.Fatalf("after A->C %q", got)
	}
	if _, err := db.MergeNames(s.Key, d, b); err != nil {
		t.Fatal(err)
	}
	if got := stab190Abouts(t, db, mems[0], mems[1]); !slices.Equal(got, []string{c + "," + d, c + "+" + d}) {
		t.Fatalf("after B->D %q", got)
	}
	if ev, _ := stab190Detail(t, db, mems[2]); ev.Effects[0].About != c+","+d {
		t.Fatalf("effect after merges %q", ev.Effects[0].About)
	}
	merges, err := db.NameMerges(s.Key)
	if err != nil || len(merges) != 2 {
		t.Fatalf("merges %+v %v", merges, err)
	}
	first, second := merges[order[0]], merges[order[1]]
	if _, err := db.UnmergeNames(s.Key, first.ID); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{a: a, b: b, c: c, d: d}
	want[second.Merge] = second.Keep // the other merge still holds
	if got := stab190Abouts(t, db, mems[0]); got[0] != want[a]+","+want[b] {
		t.Fatalf("after undoing %+v: %q", first, got)
	}
	if _, err := db.UnmergeNames(s.Key, second.ID); err != nil {
		t.Fatal(err)
	}
	if got := stab190Abouts(t, db, mems[0], mems[1]); !slices.Equal(got, []string{a + "," + b, a + "+" + b}) {
		t.Fatalf("after undoing both %q", got)
	}
	if ev, _ := stab190Detail(t, db, mems[2]); ev.Effects[0].About != a+","+b {
		t.Fatalf("effect after undoing both %q", ev.Effects[0].About)
	}
}

// C5 + N2: a copied chat's composite about names the copied names, and its
// unlike the copied record.
func TestStab190CompositeAboutCopyMariaDB(t *testing.T) {
	db := testDB(t)
	s, ids, mems := stab190Save(t, db)
	from := turnSource(s, 0)
	to := from
	to.Session = "chat:B"
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := copyChatJobs(tx, []chatCopy{{from: from, to: to}}, false, false); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	copied := map[string]string{}
	if err := db.each(`SELECT CONCAT('N',id), name FROM names WHERE session_key='chat:B'`, nil, func(rows *sql.Rows) error {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		copied[name] = id
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, b := copied["Alice"], copied["Bob"]
	if a == "" || b == "" || a == ids["Alice"] || b == ids["Bob"] {
		t.Fatalf("copied names %v (source %v)", copied, ids)
	}
	byBody := map[string]memory.Memory{}
	idOf := map[string]string{}
	if err := db.each(`SELECT id, detail, about FROM memories WHERE session_key='chat:B'`, nil, func(rows *sql.Rows) error {
		var id int64
		var raw, about string
		if err := rows.Scan(&id, &raw, &about); err != nil {
			return err
		}
		var m memory.Memory
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return err
		}
		if m.About != about {
			return fmt.Errorf("M%d: detail about %q, column %q", id, m.About, about)
		}
		byBody[m.Body], idOf[m.Body] = m, fmt.Sprintf("M%d", id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := byBody["Alice and Bob are engaged."].About; got != a+","+b {
		t.Fatalf("copied composite about %q, want %s,%s", got, a, b)
	}
	if got := byBody["Alice and Bob share a house."].About; got != a+"+"+b {
		t.Fatalf("copied composite about %q", got)
	}
	if got := byBody["The two calm down."].Effects; len(got) != 1 || got[0].About != a+","+b {
		t.Fatalf("copied effect %+v", got)
	}
	unlike := byBody["Carol doubts the engagement."].Unlike
	if want := idOf["Alice and Bob are engaged."]; !slices.Equal(unlike, memory.Refs{want}) || want == mems[0] {
		t.Fatalf("copied unlike %q, want [%s] (source %s)", unlike, want, mems[0])
	}
}

// C5: a remake keeps the identity of a composite-about fact a later turn
// depends on (its origin key reads each subject by name on both sides).
func TestStab190CompositeAboutRemakeMariaDB(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:composite-remake")
	src := memory.SourceOf(s.Key, s.ActiveTurns()[2])
	raw := `{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Bob","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1,n2","body":"Alice and Bob hide a key.","q":"key evidence"}]}`
	_, old := detailSave(t, db, src, raw)
	id := old.Memories[0].ID
	detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[3]), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","body":"Carol suspects a key","basis":{"ref":%q,"via":"experience"}}]}`, id))
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	_, now := detailSave(t, db, src, raw)
	if len(now.Memories) != 1 || now.Memories[0].ID != id {
		t.Fatalf("remake changed the composite fact's identity: %s -> %+v", id, now.Memories)
	}
}

// N3: a constitution, a body load or a flashback does not block a scan; a
// tracked cycle event still does.
func TestStab190BodyScanSideEventsMariaDB(t *testing.T) {
	db := testDB(t)
	t10On(t, db)
	const chat = "chat:stab190-scan"
	t1 := t10Turn(chat, 1, "2027/03/10", "장면")
	j, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"하나"},{"id":"n2","name":"두나"},{"id":"n3","name":"세나"},{"id":"n4","name":"네나"}]}`)
	_, ids := p17Names(it)
	// the rows as stored, whatever a save's own checks would keep
	for i, e := range []memory.BodyEvent{
		{Kind: "constitution", Who: ids["하나"], Trait: "cramps", Level: "severe"},
		{Kind: "body_load", Who: ids["두나"], Load: "strain"},
		{Kind: "period_start", Who: ids["세나"], Scope: "flashback"},
		{Kind: "period_start", Who: ids["네나"]},
	} {
		b, _ := json.Marshal(e)
		if _, err := db.sql.Exec(`INSERT INTO body_events (session_key, job_id, pos, kind, who, detail, day_text) VALUES (?,?,?,?,?,?,'')`, chat, j.ID, i, e.Kind, e.Who, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := db.bodyScanScope(chat, []memory.ScopedTurn{{Source: t1, Confirmed: true}}, false)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rules, err := db.bodyScanEligibility(tx, chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	for who, blocked := range map[string]bool{"하나": false, "두나": false, "세나": false, "네나": true} {
		if rules.blocked[ids[who]] != blocked {
			t.Errorf("%s blocked=%v, want %v", who, rules.blocked[ids[who]], blocked)
		}
	}
}

// D2-7: a user fact names a person of the chat, never one of an unrelated
// chat.
func TestStab190RecordBodyFactForeignPersonMariaDB(t *testing.T) {
	db := testDB(t)
	_, own, _ := a24Save(t, db, c18Turn("chat:stab190-own", 1, "2027/03/10"), `{"entities":[{"id":"n1","name":"미나","type":"person"}]}`)
	_, other, _ := a24Save(t, db, c18Turn("chat:stab190-other", 1, "2027/03/10"), `{"entities":[{"id":"n1","name":"타인","type":"person"}]}`)
	_, mine := p17Names(own)
	_, theirs := p17Names(other)
	if _, err := db.RecordBodyFact("chat:stab190-own", mine["미나"], "period_start", "Day 1"); err != nil {
		t.Fatalf("own person refused: %v", err)
	}
	if _, err := db.RecordBodyFact("chat:stab190-own", theirs["타인"], "period_start", "Day 1"); !errors.Is(err, ErrBodyFact) {
		t.Fatalf("foreign person: err=%v, want ErrBodyFact", err)
	}
	// a chat that attached the other chat's past sees its people
	src, _ := json.Marshal(c18Turn("chat:stab190-other", 1, "2027/03/10"))
	if err := db.SetPast("chat:stab190-own", []lifecycle.PastTurn{{From: "chat:stab190-other", Source: string(src)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordBodyFact("chat:stab190-own", theirs["타인"], "period_start", "Day 2"); err != nil {
		t.Fatalf("attached past person refused: %v", err)
	}
}

// D1-2: an attached past that would read the chat itself is refused,
// directly (A -> A) or through another chat's past (B -> A -> B).
func TestStab190PastCycleMariaDB(t *testing.T) {
	db := testDB(t)
	turn := func(chat string) lifecycle.PastTurn {
		b, _ := json.Marshal(memory.Source{Session: chat, Turn: 1})
		return lifecycle.PastTurn{From: chat, Source: string(b)}
	}
	if err := db.SetPast("chat:A", []lifecycle.PastTurn{turn("chat:A")}); !errors.Is(err, ErrPastCycle) {
		t.Fatalf("A -> A: %v", err)
	}
	if err := db.SetPast("chat:A", []lifecycle.PastTurn{turn("chat:B")}); err != nil {
		t.Fatalf("A -> B: %v", err)
	}
	if err := db.SetPast("chat:B", []lifecycle.PastTurn{turn("chat:A")}); !errors.Is(err, ErrPastCycle) {
		t.Fatalf("B -> A -> B: %v", err)
	}
	if err := db.SetPast("chat:C", []lifecycle.PastTurn{turn("chat:A")}); err != nil {
		t.Fatalf("C -> A -> B: %v", err)
	}
	if err := db.SetPast("chat:B", []lifecycle.PastTurn{turn("chat:C")}); !errors.Is(err, ErrPastCycle) {
		t.Fatalf("B -> C -> A -> B: %v", err)
	}
	if err := db.CheckPastCycle("chat:B", []lifecycle.PastTurn{turn("chat:C")}); !errors.Is(err, ErrPastCycle) {
		t.Fatalf("check B -> C: %v", err)
	}
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM session_past WHERE session_key='chat:B'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused past was stored: %d %v", n, err)
	}
	// detaching is never a cycle
	if err := db.SetPast("chat:A", nil); err != nil {
		t.Fatal(err)
	}
}
