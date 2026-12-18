package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// Disabled active and front-cut user rows keep their marks in state.
func TestMemberStateEncoding(t *testing.T) {
	for _, tc := range []struct {
		m    lifecycle.Member
		want string
	}{
		{lifecycle.Member{State: lifecycle.Active}, "active"},
		{lifecycle.Member{State: lifecycle.Active, Off: true}, "active:off"},
		{lifecycle.Member{State: lifecycle.Active, Cut: true, Off: true}, "cut:off"},
		{lifecycle.Member{State: lifecycle.Deleted}, "deleted"},
		{lifecycle.Member{State: lifecycle.Deleted, Off: true}, "deleted"},
		{lifecycle.Member{State: lifecycle.Replaced}, "replaced"},
	} {
		m := tc.m
		got := memberState(&m)
		if got != tc.want || len(got) > 16 {
			t.Fatalf("memberState(%+v) = %q, want %q", tc.m, got, tc.want)
		}
		var decoded lifecycle.Member
		decodeMemberState(&decoded, got)
		if decoded.State != m.State || decoded.Cut != m.Cut || decoded.Off != (m.Off && m.State == lifecycle.Active) {
			t.Fatalf("decodeMemberState(%q) = %+v, from %+v", got, decoded, tc.m)
		}
	}
}

func TestLegacyMemberOffFrontCut(t *testing.T) {
	db := testDB(t)
	for _, state := range []string{"active", "cut"} {
		t.Run(state, func(t *testing.T) {
			key := "chat:legacy-" + state
			s := lifecycle.NewSession(key)
			user := lrow("u1", "user", "", "legacy disabled text")
			reply := lrow("a1", "char", "g1", "surviving reply")
			next := lrow("u2", "user", "", "next turn")
			user.Disabled, reply.Disabled = "true", "true"
			s.Apply(lsnap(lifecycle.SourceLoad, user, reply, next))
			s.Apply(lsnap(lifecycle.SourceLoad, reply, next))
			id := s.ActiveTurns()[0].ID
			save := func(s *lifecycle.Session) {
				t.Helper()
				if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
					t.Fatal(err)
				}
			}
			load := func() *lifecycle.Session {
				t.Helper()
				got, ok, err := db.LoadSession(key)
				if err != nil || !ok {
					t.Fatalf("reload: %v %v", ok, err)
				}
				return got
			}
			save(s)
			// Legacy databases had a turn off flag and a plain member state.
			if _, err := db.sql.Exec(`UPDATE turn_members SET state=? WHERE session_key=? AND turn_id=?`, state, key, id); err != nil {
				t.Fatal(err)
			}
			s = load()
			tr := s.ActiveTurns()[0]
			if !tr.Off || !tr.Members[0].Off || !tr.Members[0].Cut {
				t.Fatalf("legacy marks: turn off=%v, member=%+v", tr.Off, tr.Members[0])
			}
			detail, _, err := db.detailTurn(key, id)
			if err != nil || !detail.Off || len(detail.Source.Members) != 0 {
				t.Fatalf("legacy detail: %+v, %v", detail, err)
			}

			reply.Disabled = ""
			s.Apply(lsnap(lifecycle.SourceLoad, reply, next))
			tr = s.ActiveTurns()[0]
			source := memory.SourceOf(key, tr)
			if tr.ID != id || tr.Off || !tr.Members[0].Off || len(source.Members) != 0 || !source.Readable() {
				t.Fatalf("reenabled reply: turn off=%v, member=%+v, source=%+v", tr.Off, tr.Members[0], source)
			}
			save(s)
			var stored string
			if err := db.sql.QueryRow(`SELECT state FROM turn_members WHERE session_key=? AND turn_id=?`, key, id).Scan(&stored); err != nil || stored != "cut:off" {
				t.Fatalf("saved member state: %q, %v", stored, err)
			}
			for _, whole := range []bool{false, true} {
				want := source.Key()
				if whole {
					want = memory.WholeSourceOf(key, tr).Key()
				}
				var got string
				err := db.sql.QueryRow(`SELECT `+sqlLocalSourceKey(whole)+` FROM logical_turns t WHERE t.session_key=? AND t.turn_id=?`, key, id).Scan(&got)
				if err != nil || got != want {
					t.Fatalf("whole=%v: SQL source key %q, want %q (%v)", whole, got, want, err)
				}
			}
			detail, _, err = db.detailTurn(key, id)
			if err != nil || detail.Off || detail.Source.Key() != source.Key() {
				t.Fatalf("reenabled detail: %+v, %v", detail, err)
			}
			s = load()
			reply.Disabled = "true"
			s.Apply(lsnap(lifecycle.SourceLoad, reply, next))
			if tr = s.ActiveTurns()[0]; !tr.Off {
				t.Fatal("disabling the surviving reply should turn the turn off again")
			}
			save(s)
			if tr = load().ActiveTurns()[0]; !tr.Off || !tr.Members[0].Off || !tr.Members[0].Cut {
				t.Fatalf("reloaded marks: turn off=%v, member=%+v", tr.Off, tr.Members[0])
			}
		})
	}
}

// Disabled user row, enabled reply: saved, reloaded (both loaders) before the
// next observation, then observed again on the reloaded session.
func TestMemberOffSaveReloadRoundTrip(t *testing.T) {
	db := testDB(t)
	key := "chat:MO-round"
	s := lifecycle.NewSession(key)
	dis := func(r lifecycle.Row) lifecycle.Row { r.Disabled = "true"; return r }
	rows := []lifecycle.Row{lrow("u1", "user", "", "켜진 입력"), lrow("a1", "char", "g1", "첫 답"),
		dis(lrow("u2", "user", "", "(OOC) 끈 입력")), lrow("a2", "char", "g2", "답만 켜짐")}
	s.Apply(lsnap(lifecycle.SourceLoad, rows...))
	if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
		t.Fatal(err)
	}
	var states []string
	if err := db.each(`SELECT state FROM turn_members WHERE session_key=? ORDER BY turn_id, ord`, []any{key}, func(r *sql.Rows) error {
		var st string
		if err := r.Scan(&st); err != nil {
			return err
		}
		states = append(states, st)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(states) != "[active active:off]" {
		t.Fatalf("stored member states %v", states)
	}
	re, ok, err := db.LoadSession(key)
	if err != nil || !ok {
		t.Fatalf("reload: %v %v", ok, err)
	}
	turns := re.ActiveTurns()
	if len(turns) != 2 || turns[1].Off || !turns[1].Members[0].Off || turns[1].Members[0].State != lifecycle.Active || turns[0].Members[0].Off ||
		turns[1].Members[0].Data != "(OOC) 끈 입력" || turns[1].Members[0].Key != s.ActiveTurns()[1].Members[0].Key {
		t.Fatalf("reloaded marks: %+v %+v", turns[0], turns[1])
	}
	want := memory.SourceOf(key, s.ActiveTurns()[1])
	if got := memory.SourceOf(key, turns[1]); got.Key() != want.Key() || len(got.Members) != 0 || !got.Readable() {
		t.Fatalf("reloaded reply-only source %+v, want key %s", got, want.Key())
	}
	// the detail loader reads the mark too
	st, _, err := db.detailTurn(key, turns[1].ID)
	if err != nil || st.Off || len(st.Source.Members) != 0 || st.Source.Key() != want.Key() {
		t.Fatalf("detail turn %+v %v", st, err)
	}
	// the next observation on the reloaded session: no spurious change, then
	// the row enabled again
	re.Apply(lsnap(lifecycle.SourceLoad, rows...))
	for _, e := range re.TakeEvents() {
		if e.Kind == "member_off" || e.Kind == "turn_off" {
			t.Fatalf("reloaded mark re-emitted: %+v", e)
		}
	}
	rows[2].Disabled = ""
	re.Apply(lsnap(lifecycle.SourceLoad, rows...))
	if err := db.SaveSession(re, re.TakeEvents(), re.TakeRenames()); err != nil {
		t.Fatal(err)
	}
	var st2 string
	if err := db.sql.QueryRow(`SELECT state FROM turn_members WHERE session_key=? AND turn_id=?`, key, turns[1].ID).Scan(&st2); err != nil || st2 != "active" {
		t.Fatalf("enabled again: state %q %v", st2, err)
	}
	again, _, err := db.LoadSession(key)
	if err != nil || again.ActiveTurns()[1].Members[0].Off || len(memory.SourceOf(key, again.ActiveTurns()[1]).Members) != 1 {
		t.Fatalf("enabled again reload: %v", err)
	}
}

// The SQL source key projection filters an off user row exactly as
// memory.SourceOf does (also every row filtered: Members null), and the
// whole source keeps it.
func TestMemberOffSourceProjectionMatchesGo(t *testing.T) {
	db := testDB(t)
	resp := func() []*lifecycle.ResponseRow {
		return []*lifecycle.ResponseRow{{Key: "a", State: lifecycle.Active, Revisions: []lifecycle.Revision{{Seq: 1, Data: "답 <&>"}}}}
	}
	for i, members := range [][]*lifecycle.Member{
		{{Key: "u", Data: "입력", State: lifecycle.Active, Off: true}},
		{{Key: "u1", Data: "켜짐", State: lifecycle.Active}, {Key: "u2", Data: "꺼짐", State: lifecycle.Active, Off: true}},
		{{Key: "u1", Data: "꺼짐1", State: lifecycle.Active, Off: true}, {Key: "u2", Data: "꺼짐2", State: lifecycle.Active, Off: true}, {Key: "g", Data: "deleted", State: lifecycle.Deleted}},
		{{Key: "u", Data: "켜짐", State: lifecycle.Active}},
	} {
		tr := &lifecycle.Turn{ID: 3, Members: members, Responses: resp()}
		key := fmt.Sprintf("chat:MO-proj-%d", i)
		s := lifecycle.Restore(key, []*lifecycle.Turn{tr}, nil)
		if err := db.SaveSession(s, nil, nil); err != nil {
			t.Fatal(err)
		}
		re, _, err := db.LoadSession(key)
		if err != nil {
			t.Fatal(err)
		}
		for _, whole := range []bool{false, true} {
			want := memory.SourceOf(key, tr)
			if whole {
				want = memory.WholeSourceOf(key, tr)
			}
			if !whole && i < 3 && len(want.Members) == len(members) {
				t.Fatalf("case %d: off row read into the source", i)
			}
			var got string
			err := db.sql.QueryRow(`SET STATEMENT group_concat_max_len=4294967295 FOR SELECT `+sqlLocalSourceKey(whole)+` FROM logical_turns t WHERE t.session_key=? AND t.turn_id=?`, key, tr.ID).Scan(&got)
			if err != nil || got != want.Key() {
				t.Fatalf("case %d whole=%v: SQL source key %s != Go %s (%v)", i, whole, got, want.Key(), err)
			}
			reloaded := memory.SourceOf(key, re.Turns[0])
			if whole {
				reloaded = memory.WholeSourceOf(key, re.Turns[0])
			}
			if reloaded.Key() != want.Key() {
				t.Fatalf("case %d whole=%v: reloaded key differs", i, whole)
			}
		}
	}
}

// A recorded whole copy is not reused while a user row of the branch turn is
// off (as with an off reply): Go (memory.Own) and the SQL read scope agree.
func TestMemberOffRecordedCopyNotReused(t *testing.T) {
	db := testDB(t)
	for _, off := range []bool{false, true} {
		key := fmt.Sprintf("chat:MO-copy-%v", off)
		tr := &lifecycle.Turn{ID: 1, Confirmed: true,
			Members:   []*lifecycle.Member{{Key: "u", Data: "입력", State: lifecycle.Active, Off: off}},
			Responses: []*lifecycle.ResponseRow{{Key: "a", State: lifecycle.Active, Revisions: []lifecycle.Revision{{Seq: 1, Data: "답"}}}}}
		s := lifecycle.Restore(key, []*lifecycle.Turn{tr}, nil)
		parent := [2]string{"chat:MO-parent", "a"}
		s.BranchOf = parent
		inherited := memory.WholeSourceOf(parent[0], tr)
		raw, _ := json.Marshal(inherited)
		s.RecordCopies(parent, map[int]lifecycle.Copy{1: {Own: memory.WholeSourceOf(key, tr).Key(), Source: string(raw)}})
		if err := db.SaveSession(s, nil, nil); err != nil {
			t.Fatal(err)
		}
		own := memory.Own(s)
		if len(own) != 1 || own[0].Inherited == off || own[0].Off {
			t.Fatalf("off=%v: Go scope %+v", off, own)
		}
		var parentSource *string
		err := db.sql.QueryRow(chatReadCTE()+`SELECT parent_source FROM local_sources WHERE turn_id=1`, key, key).Scan(&parentSource)
		if err != nil || (parentSource != nil) == off {
			t.Fatalf("off=%v: SQL parent source %v, err %v", off, parentSource, err)
		}
		if parentSource != nil && *parentSource != inherited.Key() {
			t.Fatalf("SQL parent source %s != %s", *parentSource, inherited.Key())
		}
	}
}
