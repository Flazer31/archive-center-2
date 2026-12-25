package store

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func deltaRows(turns int) []lifecycle.Row {
	var rows []lifecycle.Row
	for i := 1; i <= turns; i++ {
		rows = append(rows, lrow(fmt.Sprintf("u%d", i), "user", "", fmt.Sprintf("input %d", i)),
			lrow(fmt.Sprintf("a%d", i), "char", fmt.Sprintf("g%d", i), fmt.Sprintf("reply %d", i)))
	}
	return rows
}

// noteOf is the note of a session every row of which is written now.
func noteOf(s *lifecycle.Session) *storedSession {
	out := newStoredSession(nil, s.Key)
	out.written(s, changesSince(s, nil))
	return out
}

// One more turn writes the same few rows in a long chat as in a short one.
func TestSaveDeltaWritesOneTurnInALongChat(t *testing.T) {
	written := func(turns int) (input, reply int) {
		rows := deltaRows(turns)
		s := lifecycle.NewSession("chat:A")
		s.Apply(lsnap(lifecycle.SourceLoad, rows...))
		s.Progress["boot"] = 4
		s.TakeEvents()
		was := noteOf(s)
		if len(was.turns) != turns || len(was.members) != turns || len(was.revisions) != turns {
			t.Fatalf("fixture: %d turns, %d members", len(was.turns), len(was.members))
		}
		if c := changesSince(s, was); c.rows(s) != 0 {
			t.Fatalf("an unchanged chat of %d turns writes %d rows", turns, c.rows(s))
		}
		rows = append(rows, lrow("next", "user", "", "one more"))
		s.Apply(lsnap(lifecycle.SourceBeforeRequest, rows...))
		s.Progress["boot"] = 8
		c := changesSince(s, was)
		was.written(s, c)
		// the turn and its input; the turn before confirmed with its text; the progress
		if len(c.turns) != 2 || len(c.members) != 1 || len(c.responses) != 0 || len(c.revisions) != 1 || len(c.progress) != 1 {
			t.Fatalf("the next input of %d turns writes %+v", turns, c)
		}
		input = c.rows(s)
		rows = append(rows, lrow("answer", "char", "gn", "its reply"))
		s.Apply(lsnap(lifecycle.SourceOutputEvent, rows...))
		s.Progress["boot"] = 12
		c = changesSince(s, was)
		if len(c.members) != 0 || len(c.responses) != 1 || len(c.revisions) != 1 {
			t.Fatalf("the reply writes %+v", c)
		}
		return input, c.rows(s)
	}
	shortInput, shortReply := written(5)
	longInput, longReply := written(500)
	if longInput != shortInput || longReply != shortReply || longInput > 5 || longReply > 4 {
		t.Fatalf("rows written: 5 turns %d+%d, 500 turns %d+%d", shortInput, shortReply, longInput, longReply)
	}
}

// deltaSteps are the observations a chat's stored rows must follow.
func deltaSteps() []struct {
	name string
	snap lifecycle.Snapshot
} {
	u := func(id, text string) lifecycle.Row { return lrow(id, "user", "", text) }
	c := func(id, gen, text string) lifecycle.Row { return lrow(id, "char", gen, text) }
	off := func(r lifecycle.Row) lifecycle.Row { r.Disabled = "true"; return r }
	type step = struct {
		name string
		snap lifecycle.Snapshot
	}
	g, t1u, t1a := c("g", "", "greeting"), u("u1", "one"), c("a1", "g1", "reply one")
	a, cc, r2 := u("A", "a"), u("C", "c"), c("r2", "g2", "reply two")
	t3 := []lifecycle.Row{u("u3", "three"), c("a3", "g3", "reply three")}
	all := func(mid ...lifecycle.Row) []lifecycle.Row {
		return append(append([]lifecycle.Row{g, t1u, t1a}, mid...), t3...)
	}
	dated := lsnap(lifecycle.SourceLoad, all(a, u("B", "b"), cc, r2)...)
	dated.Dates = map[string]string{"date": "2026-12-24"}
	return []step{
		{"first load, a row without id", lsnap(lifecycle.SourceLoad, g, t1u, c("", "", "reply one"), a, cc, r2)},
		{"the row gets its id", lsnap(lifecycle.SourceBeforeRequest, append([]lifecycle.Row{g, t1u, t1a, a, cc, r2}, t3[0])...)},
		{"the reply", lsnap(lifecycle.SourceOutputEvent, all(a, cc, r2)...)},
		{"[A,C] becomes [A,B,C]", lsnap(lifecycle.SourceLoad, all(a, u("B", "b"), cc, r2)...)},
		{"a story date", dated},
		{"an input edited", lsnap(lifecycle.SourceLoad, all(a, u("B", "b edited"), cc, r2)...)},
		{"a new generation of the same text", lsnap(lifecycle.SourceLoad, all(a, u("B", "b edited"), cc, c("r2", "g2-new", "reply two"))...)},
		{"the last reply removed", lsnap(lifecycle.SourceBeforeRequest, all(a, u("B", "b edited"), cc, r2)[:8]...)},
		{"rerolled", lsnap(lifecycle.SourceOutputEvent, append(all(a, u("B", "b edited"), cc, r2)[:8], c("a3-new", "g4", "rerolled"))...)},
		{"disabled", lsnap(lifecycle.SourceLoad, g, t1u, t1a, a, off(u("B", "b edited")), cc, off(r2), t3[0], c("a3-new", "g4", "rerolled"))},
		{"cut inside a turn", lsnap(lifecycle.SourceLoad, cc, r2, t3[0], c("a3-new", "g4", "rerolled"))},
		{"the next input confirms", lsnap(lifecycle.SourceBeforeRequest, cc, r2, t3[0], c("a3-new", "g4", "rerolled"), u("u5", "five"))},
		{"a middle turn deleted", lsnap(lifecycle.SourceLoad, cc, r2, u("u5", "five"))},
		{"everything back", lsnap(lifecycle.SourceLoad, append(all(a, u("B", "b edited"), cc, r2)[:8], c("a3-new", "g4", "rerolled"), u("u5", "five"))...)},
	}
}

// After every step the note kept by writing only the changes is the note of
// the whole session.
func TestSaveDeltaNotesTheWholeSession(t *testing.T) {
	s := lifecycle.NewSession("chat:A")
	was := newStoredSession(nil, s.Key)
	for i, step := range deltaSteps() {
		s.Apply(step.snap)
		s.Progress["boot"] = int64(i + 1)
		s.TakeEvents()
		s.TakePruned()
		was.rename(s.TakeRenames())
		was.written(s, changesSince(s, was))
		want := noteOf(s)
		if !reflect.DeepEqual(was.turns, want.turns) || !reflect.DeepEqual(was.members, want.members) || !reflect.DeepEqual(was.responses, want.responses) ||
			!reflect.DeepEqual(was.revisions, want.revisions) || !reflect.DeepEqual(was.progress, want.progress) {
			t.Fatalf("%s:\n got %+v\nwant %+v", step.name, was, want)
		}
	}
}

// The database after saving only the changes reads back as the session in
// memory, step by step, for a session kept and for one read anew each time.
func TestSaveDeltaReloadParity(t *testing.T) {
	for _, reload := range []bool{false, true} {
		t.Run(fmt.Sprintf("reload=%v", reload), func(t *testing.T) {
			db := testDB(t)
			s := lifecycle.NewSession("chat:A")
			for i, step := range deltaSteps() {
				s.Apply(step.snap)
				s.Progress["boot"] = int64(i + 1)
				if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
				got, ok, err := db.LoadSession(s.Key)
				if err != nil || !ok {
					t.Fatalf("%s: reload %v %v", step.name, ok, err)
				}
				if !reflect.DeepEqual(got.Turns, s.Turns) || !reflect.DeepEqual(got.Progress, s.Progress) {
					for j := range s.Turns {
						t.Logf("want %s %s\n got %s %s", detailRows(s.Turns[j]), s.Turns[j].Dates, detailRows(got.Turns[j]), got.Turns[j].Dates)
					}
					t.Fatalf("%s: the reloaded chat differs", step.name)
				}
				kept, read := s.Stored().(*storedSession), got.Stored().(*storedSession)
				if !reflect.DeepEqual(kept.members, read.members) || !reflect.DeepEqual(kept.responses, read.responses) ||
					!reflect.DeepEqual(kept.revisions, read.revisions) || !reflect.DeepEqual(kept.turns, read.turns) {
					t.Fatalf("%s: noted %+v\nstored %+v", step.name, kept, read)
				}
				if reload {
					s = got
				}
			}
		})
	}
}

func detailRows(t *lifecycle.Turn) string {
	var b strings.Builder
	fmt.Fprintf(&b, "turn %d", t.ID)
	for _, m := range t.Members {
		fmt.Fprintf(&b, " %+v", *m)
	}
	for _, r := range t.Responses {
		fmt.Fprintf(&b, " %+v", *r)
	}
	return b.String()
}

// The rows of earlier turns are not written again; a stored chat that is no
// longer what was noted is written whole.
func TestSaveDeltaLeavesEarlierRowsAlone(t *testing.T) {
	db := testDB(t)
	rows := deltaRows(40)
	s := lifecycle.NewSession("chat:A")
	s.Apply(lsnap(lifecycle.SourceLoad, rows...))
	save := func() {
		t.Helper()
		if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
			t.Fatal(err)
		}
	}
	save()
	// a mark the session does not know of: it stays while the row is not written
	if _, err := db.sql.Exec(`UPDATE turn_members SET data='marked' WHERE session_key='chat:A' AND member_key='c:u3'`); err != nil {
		t.Fatal(err)
	}
	stored := func() (text string) {
		t.Helper()
		if err := db.sql.QueryRow(`SELECT data FROM turn_members WHERE session_key='chat:A' AND member_key='c:u3'`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	rows = append(rows, lrow("next", "user", "", "one more"))
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, rows...))
	save()
	if got := stored(); got != "marked" {
		t.Fatalf("an earlier row was written again: %q", got)
	}
	if _, err := db.sql.Exec(`DELETE FROM logical_turns WHERE session_key='chat:A' AND turn_id=7`); err != nil {
		t.Fatal(err)
	}
	rows = append(rows, lrow("answer", "char", "gn", "its reply"))
	s.Apply(lsnap(lifecycle.SourceOutputEvent, rows...))
	save()
	got, _, err := db.LoadSession("chat:A")
	if err != nil || !reflect.DeepEqual(got.Turns, s.Turns) || stored() != "input 3" {
		t.Fatalf("a chat changed under the note was not written whole: %v, row %q", err, stored())
	}
}

// Metadata that changes without a text is saved: a confirmation, a grant
// moved to the text as edited, the recorded copies and their parent.
func TestSaveDeltaKeepsMetadata(t *testing.T) {
	db := testDB(t)
	rows := deltaRows(3)
	s := lifecycle.NewSession("chat:A")
	s.Apply(lsnap(lifecycle.SourceLoad, rows...))
	save := func() *lifecycle.Session {
		t.Helper()
		if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
			t.Fatal(err)
		}
		got, _, err := db.LoadSession(s.Key)
		if err != nil || !reflect.DeepEqual(got.Turns, s.Turns) {
			t.Fatalf("reload differs: %v", err)
		}
		return got
	}
	save()
	if err := db.Grant(s.Key, []memory.Source{memory.SourceOf(s.Key, s.Turns[0])}); err != nil {
		t.Fatal(err)
	}
	if !s.ConfirmLast(s.Turns[2].ID, "test") {
		t.Fatal("fixture: not confirmed")
	}
	if got := save(); !got.Turns[2].Confirmed || !got.Turns[2].Responses[0].Revisions[0].Confirmed {
		t.Fatal("the confirmation was not saved")
	}
	rows[0].Data = "input 1 edited"
	s.Apply(lsnap(lifecycle.SourceLoad, rows...))
	save()
	var granted string
	if err := db.sql.QueryRow(`SELECT source_key FROM gen_grants WHERE session_key=? AND turn_id=?`, s.Key, s.Turns[0].ID).Scan(&granted); err != nil || granted != memory.SourceOf(s.Key, s.Turns[0]).Key() {
		t.Fatalf("the grant did not move with the edit: %v", err)
	}
	parent := [2]string{"chat:P", "c:x"}
	s.BranchOf = parent
	s.RecordCopies(parent, map[int]lifecycle.Copy{1: {Own: "k1", Source: "{}"}, 2: {Own: "k2", Source: "{}"}})
	if got := save(); got.BranchOf != parent || got.CopiesOf != parent || !reflect.DeepEqual(got.Copies, s.Copies) {
		t.Fatalf("copies %+v of %v", got.Copies, got.CopiesOf)
	}
	s.RecordCopies(parent, map[int]lifecycle.Copy{1: {Own: "k1", Source: `{"turn":2}`}})
	if got := save(); !reflect.DeepEqual(got.Copies, s.Copies) {
		t.Fatalf("copies recorded again: %+v", got.Copies)
	}
}

// A save that fails leaves nothing noted as stored: the same session saved
// again writes all of it, with the texts it forgot.
func TestSaveDeltaFailureIsWrittenAgain(t *testing.T) {
	db := testDB(t)
	rows := deltaRows(3)
	s := lifecycle.NewSession("chat:A")
	s.Apply(lsnap(lifecycle.SourceLoad, rows...))
	if err := db.SaveSession(s, s.TakeEvents(), nil); err != nil {
		t.Fatal(err)
	}
	before, _, err := db.LoadSession(s.Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`CREATE TRIGGER save_delta_reject BEFORE INSERT ON lifecycle_events
		FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'forced rollback'`); err != nil {
		t.Fatal(err)
	}
	rows[5] = lrow("a3", "char", "g3-new", "another reply 3")
	s.Apply(lsnap(lifecycle.SourceOutputEvent, append(rows, lrow("u4", "user", "", "input 4"))...))
	events := s.TakeEvents()
	if err := db.SaveSession(s, events, nil); err == nil || !strings.Contains(err.Error(), "forced rollback") {
		t.Fatalf("wanted the forced rollback, got %v", err)
	}
	if s.Stored() != nil || len(s.PrunedTexts()) != 1 {
		t.Fatalf("after the failure: noted %v, forgotten %v", s.Stored(), s.PrunedTexts())
	}
	if got, _, err := db.LoadSession(s.Key); err != nil || !reflect.DeepEqual(got.Turns, before.Turns) {
		t.Fatalf("the failed save left something behind: %v", err)
	}
	if _, err := db.sql.Exec(`DROP TRIGGER save_delta_reject`); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSession(s, events, nil); err != nil {
		t.Fatal(err)
	}
	got, _, err := db.LoadSession(s.Key)
	if err != nil || !reflect.DeepEqual(got.Turns, s.Turns) {
		t.Fatalf("the repeated save differs: %v", err)
	}
	var old int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM revisions WHERE session_key=? AND data='reply 3'`, s.Key).Scan(&old); err != nil || old != 0 {
		t.Fatalf("the forgotten text is still stored: %d %v", old, err)
	}
}
