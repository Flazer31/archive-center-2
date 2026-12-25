package store

import (
	"database/sql"
	"maps"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// grantPolishChat stores a chat of three turns of earlier history (not
// confirmed) and answers it with its turns' sources.
func grantPolishChat(t *testing.T, db *DB) (*lifecycle.Session, []memory.Source) {
	t.Helper()
	s := lifecycle.NewSession("chat:A")
	s.Apply(lsnap(lifecycle.SourceLoad, lrow("u1", "user", "", "하나"), lrow("a1", "char", "g1", "첫째"),
		lrow("u2", "user", "", "둘"), lrow("a2", "char", "g2", "둘째"), lrow("u3", "user", "", "셋"), lrow("a3", "char", "g3", "셋째")))
	if err := db.SaveSession(s, nil, nil); err != nil {
		t.Fatal(err)
	}
	var srcs []memory.Source
	for i, turn := range s.ActiveTurns() {
		if turn.Confirmed {
			t.Fatalf("fixture: turn %d is confirmed", turn.ID)
		}
		srcs = append(srcs, turnSource(s, i))
	}
	if len(srcs) != 3 {
		t.Fatalf("fixture: %d turns", len(srcs))
	}
	return s, srcs
}

// grantPolishIs checks which turns are asked for and by whom.
func grantPolishIs(t *testing.T, when string, db *DB, want map[int]string) {
	t.Helper()
	got := map[int]string{}
	if err := db.each(`SELECT turn_id, origin FROM gen_grants WHERE session_key=?`, []any{"chat:A"}, func(rows *sql.Rows) error {
		var turn int
		var origin string
		if err := rows.Scan(&turn, &origin); err != nil {
			return err
		}
		got[turn] = origin
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s: grants %v, want %v", when, got, want)
	}
}

func grantPolishDrop(t *testing.T, db *DB, want int, keep ...int) {
	t.Helper()
	n, err := db.DropColdStartGrants("chat:A", func(turn int) bool {
		for _, k := range keep {
			if k == turn {
				return true
			}
		}
		return false
	})
	if err != nil || n != want {
		t.Fatalf("dropped %d %v, want %d", n, err, want)
	}
}

func grantPolishMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A turn the user asked for stays the user's through later starts and an
// edit of its text, and a cancel drops the cold start's turns alone.
func TestGrantPolishTheUsersTurnStaysTheUsers(t *testing.T) {
	db := testDB(t)
	s, srcs := grantPolishChat(t, db)
	grantPolishMust(t, db.GrantColdStart(s.Key, srcs))
	grantPolishIs(t, "after a start", db, map[int]string{1: grantColdStart, 2: grantColdStart, 3: grantColdStart})
	grantPolishMust(t, db.RemakeGeneration(srcs[1]))
	want := map[int]string{1: grantColdStart, 2: grantRemake, 3: grantColdStart}
	grantPolishIs(t, "after the user's remake", db, want)
	grantPolishMust(t, db.GrantColdStart(s.Key, srcs))
	grantPolishIs(t, "after a later start", db, want)
	grantPolishMust(t, db.RemakeColdStart(srcs[1]))
	grantPolishIs(t, "after a later start's remake", db, want)

	s.Apply(lsnap(lifecycle.SourceLoad, lrow("u1", "user", "", "하나"), lrow("a1", "char", "g1", "첫째"),
		lrow("u2", "user", "", "고친 둘"), lrow("a2", "char", "g2", "둘째"), lrow("u3", "user", "", "셋"), lrow("a3", "char", "g3", "셋째")))
	edited := turnSource(s, 1)
	if edited.Key() == srcs[1].Key() {
		t.Fatal("fixture: the edit keeps the text")
	}
	grantPolishMust(t, db.SaveSession(s, nil, nil))
	grantPolishIs(t, "after an edit", db, want)
	var key string
	if err := db.sql.QueryRow(`SELECT source_key FROM gen_grants WHERE session_key=? AND turn_id=2`, s.Key).Scan(&key); err != nil || key != edited.Key() {
		t.Fatalf("the grant asks for %q %v, want the edited text", key, err)
	}

	grantPolishDrop(t, db, 1, 3) // turn 3 is held back by the caller
	grantPolishIs(t, "after a cancel holding turn 3 back", db, map[int]string{2: grantRemake, 3: grantColdStart})
	grantPolishDrop(t, db, 1)
	grantPolishIs(t, "after a cancel", db, map[int]string{2: grantRemake})
}

// A retry makes the turn the user's: the cold start's grant is taken over,
// and one a cancel dropped is asked for again. A turn that needs no asking
// (made, or the chat went on past it) gets none.
func TestGrantPolishARetryIsTheUsersOwn(t *testing.T) {
	db := testDB(t)
	s, srcs := grantPolishChat(t, db)
	grantPolishMust(t, db.GrantColdStart(s.Key, srcs[:2]))
	for _, src := range srcs {
		j, err := db.JobFor(src)
		grantPolishMust(t, err)
		grantPolishMust(t, db.StartAttempt(j))
		grantPolishMust(t, db.FailJob(j, "fake", "request", "[]", "provider down", time.Now().Add(time.Hour)))
	}
	grantPolishMust(t, db.RearmHUDTurn(srcs[0]))
	grantPolishIs(t, "after a retry", db, map[int]string{1: grantRetry, 2: grantColdStart})
	if j, err := db.JobFor(srcs[0]); err != nil || j.Attempts != 0 || !j.NextAt.IsZero() {
		t.Fatalf("the retried job %+v %v", j, err)
	}
	grantPolishMust(t, db.GrantColdStart(s.Key, srcs[:2]))
	grantPolishDrop(t, db, 1)
	grantPolishIs(t, "after a cancel", db, map[int]string{1: grantRetry})
	grantPolishMust(t, db.RearmHUDTurn(srcs[1]))
	grantPolishIs(t, "after a retry of a cancelled turn", db, map[int]string{1: grantRetry, 2: grantRetry})

	v20Exec(t, db, `DELETE FROM gen_grants`, `UPDATE gen_jobs SET state='done' WHERE turn_id=1`, `UPDATE logical_turns SET confirmed=1 WHERE turn_id=3`)
	grantPolishMust(t, db.RearmHUDTurn(srcs[0]))
	grantPolishMust(t, db.RearmHUDTurn(srcs[2]))
	grantPolishIs(t, "after a retry of turns that need no asking", db, map[int]string{})
}

// A 2.0.0 database, whose grants do not say who asked, opens and gets the
// column. Its grants are kept as the user's: no start takes them over and no
// cancel drops them. Opened again, nothing changes.
func TestGrantPolishA200DatabaseUpgrades(t *testing.T) {
	old := testDB(t)
	s, srcs := grantPolishChat(t, old)
	grantPolishMust(t, old.Grant(s.Key, srcs[:1]))
	v20Exec(t, old, `ALTER TABLE gen_grants DROP COLUMN origin`)

	db, err := Open(dbDSNForTest(t))
	grantPolishMust(t, err)
	defer db.Close()
	grantPolishIs(t, "once upgraded", db, map[int]string{1: ""})
	grantPolishMust(t, db.GrantColdStart(s.Key, srcs))
	grantPolishMust(t, db.RemakeGeneration(srcs[1]))
	want := map[int]string{1: "", 2: grantRemake, 3: grantColdStart}
	grantPolishIs(t, "after a start and a remake", db, want)

	again, err := Open(dbDSNForTest(t))
	grantPolishMust(t, err)
	defer again.Close()
	grantPolishIs(t, "opened again", again, want)
	grantPolishDrop(t, again, 1)
	grantPolishIs(t, "after a cancel", again, map[int]string{1: "", 2: grantRemake})
}
