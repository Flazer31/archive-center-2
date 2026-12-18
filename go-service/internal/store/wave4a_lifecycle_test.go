package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestWave4ABatchedLifecycle(t *testing.T) {
	db := testDB(t)
	s := lifecycle.NewSession("chat:A")
	const turns = sessionBatchRows*2 + 1
	rows := make([]lifecycle.Row, 0, 2*turns)
	for i := range turns {
		rows = append(rows,
			lrow(fmt.Sprintf("u%d", i), "user", "", strings.Repeat("question ", 220)),
			lrow(fmt.Sprintf("a%d", i), "char", fmt.Sprintf("g%d", i), "same reply"))
	}
	save := func(s *lifecycle.Session) {
		t.Helper()
		if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
			t.Fatal(err)
		}
	}
	load := func() *lifecycle.Session {
		t.Helper()
		got, ok, err := db.LoadSession("chat:A")
		if err != nil || !ok {
			t.Fatalf("cold reload: found=%v err=%v", ok, err)
		}
		return got
	}
	check := func(want *lifecycle.Session) *lifecycle.Session {
		t.Helper()
		got := load()
		if !reflect.DeepEqual(got.Turns, want.Turns) {
			t.Fatalf("reloaded turns differ: got %d, want %d", len(got.Turns), len(want.Turns))
		}
		if !reflect.DeepEqual(got.Copies, want.Copies) || got.CopiesOf != want.CopiesOf ||
			got.BranchOf != want.BranchOf || !reflect.DeepEqual(got.Progress, want.Progress) {
			t.Fatalf("reloaded branch or progress differs: copies=%d, progress=%v", len(got.Copies), got.Progress)
		}
		return got
	}
	s.Apply(lsnap(lifecycle.SourceOutputEvent, rows...))
	if len(s.Turns) != turns {
		t.Fatalf("fixture: got %d turns, want %d", len(s.Turns), turns)
	}
	parent := [2]string{"chat:parent", "c:reply"}
	s.BranchOf = parent
	copies := make(map[int]lifecycle.Copy, turns)
	for _, turn := range s.Turns {
		own := memory.SourceOf(s.Key, turn)
		inherited := memory.SourceOf(parent[0], turn)
		raw, err := json.Marshal(inherited)
		if err != nil {
			t.Fatal(err)
		}
		copies[turn.ID] = lifecycle.Copy{Own: own.Key(), Source: string(raw)}
	}
	s.RecordCopies(parent, copies)
	s.Progress["boot"] = 12
	save(s)
	s = check(s)
	granted := memory.SourceOf(s.Key, s.Turns[0])
	if err := db.Grant(s.Key, []memory.Source{granted}); err != nil {
		t.Fatal(err)
	}
	checkGrant := func(want string) {
		t.Helper()
		var got string
		err := db.sql.QueryRow(`SELECT source_key FROM gen_grants WHERE session_key=? AND turn_id=?`,
			s.Key, granted.Turn).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("grant source key = %q, want %q (err %v)", got, want, err)
		}
	}

	// A text edit and an identical-text reroll both carry new persisted state.
	rows[0].Data = "earlier input edited"
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, rows[:len(rows)-1]...))
	save(s)
	s = check(s)
	edited := memory.SourceOf(s.Key, s.Turns[0]).Key()
	if edited == granted.Key() {
		t.Fatal("earlier input edit did not change its source key")
	}
	checkGrant(edited)
	last := len(rows) - 1
	rows[last] = lrow("reroll", "char", "new-generation", "same reply")
	s.Apply(lsnap(lifecycle.SourceOutputEvent, rows...))
	save(s)
	s = check(s)
	var state, text string
	if err := db.sql.QueryRow(`SELECT r.state, v.data FROM response_rows r JOIN revisions v
		ON r.session_key=v.session_key AND r.row_key=v.row_key WHERE r.session_key=? AND r.row_key=?`,
		s.Key, fmt.Sprintf("c:a%d", turns-1)).Scan(&state, &text); err != nil || state != string(lifecycle.Replaced) || text != "" {
		t.Fatalf("pruned reroll: state=%q text=%q err=%v", state, text, err)
	}
	if got := s.Turns[turns-1].Responses[1]; got.Gen != "new-generation" || got.Revisions[len(got.Revisions)-1].Data != "same reply" {
		t.Fatalf("replacement reply: %+v", got)
	}

	// Delete and restore an earlier reply, then toggle chat memory off and on.
	without := append(append([]lifecycle.Row(nil), rows[:3]...), rows[4:]...)
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, without...))
	save(s)
	s = check(s)
	// 1.10: a disabled user row with an enabled reply keeps the turn on (the
	// row alone is off, stored in its state); with the reply disabled too
	// the turn is off
	rows[4].Disabled = "true"
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, rows...))
	save(s)
	s = check(s)
	if s.Turns[2].Off || !s.Turns[2].Members[0].Off {
		t.Fatal("disabled user row with an enabled reply did not survive reload")
	}
	rows[5].Disabled = "true"
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, rows...))
	save(s)
	s = check(s)
	if !s.Turns[2].Off {
		t.Fatal("disabled turn did not survive reload")
	}
	rows[4].Disabled, rows[5].Disabled = "", ""
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, rows...))
	s.RecordCopies(parent, map[int]lifecycle.Copy{1: copies[1]})
	save(s)
	s = check(s)
	if s.Turns[2].Off {
		t.Fatal("re-enabled turn did not survive reload")
	}

	// The event insert runs after row batches, copy replacement and progress.
	// Reject it to check rollback of all of those writes.
	if _, err := db.sql.Exec(`CREATE TRIGGER wave4a_reject_event BEFORE INSERT ON lifecycle_events
		FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'wave4a forced rollback'`); err != nil {
		t.Fatal(err)
	}
	before := load()
	rows[0].Data = "uncommitted edit"
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, rows...))
	s.RecordCopies(parent, copies)
	s.Progress["boot"] = 16
	if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err == nil || !strings.Contains(err.Error(), "wave4a forced rollback") {
		t.Fatalf("wanted forced rollback, got %v", err)
	}
	check(before)
	checkGrant(edited)
}
