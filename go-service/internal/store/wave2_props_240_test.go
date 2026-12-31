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
	"github.com/go-sql-driver/mysql"
)

const wave2PropText = "한😀글 ARCHIVE FIXTURE ORIGINAL"
const wave2PropOutput = `{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Covert Owner","type":"person","hide_from":["Guard"]}],"memories":[{"id":"m1","kind":"fact","body":"Public fixture"},{"id":"m2","kind":"fact","body":"Secret fixture","hide_from":["Guard"]}]}`

func wave2PropFixture(t *testing.T, db *DB, key string, id int) (*lifecycle.Session, *lifecycle.Turn) {
	t.Helper()
	turn := detailFixtureTurn(id, "Shared turn fixture")
	turn.Members[0].Data = wave2PropText
	turn.Responses[0].Revisions[0].Data = wave2PropText
	session := lifecycle.Restore(key, []*lifecycle.Turn{turn}, nil)
	detailSaveSession(t, db, session)
	return session, turn
}

func wave2PropDraft(s *lifecycle.Session, turn *lifecycle.Turn, job Job, role, unit string) SourceLocator {
	row, end := turn.Responses[0].Key, 3
	if role == "user" {
		row = turn.Members[0].Key
	}
	if unit == "utf16" {
		end = 4
	}
	return SourceLocator{ChatID: s.Key, TurnID: turn.ID, JobID: job.ID, SourceSession: s.Key, SourceTurn: turn.ID,
		SourceKey: memory.SourceOf(s.Key, turn).Key(), RowRole: role, RowKey: row, SpanUnit: unit, Start: 1, End: end}
}

func wave2MakeProp(t *testing.T, db *DB, loc SourceLocator, title, memoryID, owner string, secret bool) Prop {
	t.Helper()
	p, status, err := db.CreateProp(t.Context(), loc.ChatID, Prop{Title: title, Kind: "note", MemoryID: memoryID, OwnerRef: owner, Secret: secret, Locator: loc})
	if err != nil || status != SourceAvailable || p.ID == 0 {
		t.Fatalf("create %q: %+v, %s, %v", title, p, status, err)
	}
	return p
}

func wave2OpenProp(t *testing.T, db *DB, chat string, id int64, status SourceLocatorStatus, text string) OpenPropResult {
	t.Helper()
	p, err := db.OpenProp(t.Context(), chat, id, true)
	if err != nil || p.Status != status || p.Text != text {
		t.Fatalf("open %s/%d: %+v, %v want %s %q", chat, id, p, err, status, text)
	}
	return p
}

func wave2SQL(t *testing.T, db *DB, query string, args ...any) {
	t.Helper()
	if _, err := db.sql.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func wave2Count(t *testing.T, db *DB, query string, want int, args ...any) {
	t.Helper()
	var n int
	if err := db.sql.QueryRow(query, args...).Scan(&n); err != nil || n != want {
		t.Fatalf("%s returned %d, %v, want %d", query, n, err, want)
	}
}

func wave2SetPropsEnabled(t *testing.T, db *DB, enabled bool) {
	t.Helper()
	if err := db.SetPropsEnabled(t.Context(), enabled); err != nil {
		t.Fatal(err)
	}
}

func TestWave2PropsSourceAndScrub(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	s, turn := wave2PropFixture(t, db, "chat:props", 7)
	src := memory.SourceOf(s.Key, turn)
	job, _ := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"fact","body":"Public fixture"}]}`)
	user := wave2PropDraft(s, turn, job, "user", "rune")
	assistant := wave2PropDraft(s, turn, job, "assistant", "utf16")
	if enabled, rows, err := db.ListProps(ctx, s.Key, true); enabled || len(rows) != 0 || err != nil {
		t.Fatalf("default list: %t %+v %v", enabled, rows, err)
	}
	if _, _, err := db.CreateProp(ctx, s.Key, Prop{Title: "Disabled", Locator: user}); !errors.Is(err, ErrPropsDisabled) {
		t.Fatalf("disabled create: %v", err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives`, 0)
	if err := db.SetPropsEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	userProp := wave2MakeProp(t, db, user, "Input label", "", "", false)
	assistantProp := wave2MakeProp(t, db, assistant, "Reply label", "", "", false)
	for _, p := range []Prop{userProp, assistantProp} {
		wave2OpenProp(t, db, s.Key, p.ID, SourceAvailable, "😀글")
		if p.Locator.Turn != 1 || p.Locator.TurnID != 7 || p.Locator.RevisionID == "" || p.Locator.ContentHash != sourceHash("😀글") {
			t.Fatalf("seal: %+v", p)
		}
	}
	if _, rows, err := db.ListProps(ctx, s.Key, false); len(rows) != 2 || err != nil || rows[0].Status != SourceAvailable {
		t.Fatalf("list: %+v %v", rows, err)
	}
	var cols string
	err := db.sql.QueryRow(`SELECT GROUP_CONCAT(column_name ORDER BY ordinal_position) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='prop_archives'`).Scan(&cols)
	const wantColumns = "id,session_key,title,kind,secret,memory_id,owner_ref,created_at,updated_at,turn_id,turn_ord,job_id,source_session,source_turn,source_key,inherited,row_role,row_key,revision_id,span_unit,span_start,span_end,content_hash"
	if err != nil || cols != wantColumns {
		t.Fatalf("archive columns %q %v", cols, err)
	}
	archive, err := chatRowsForPropTest(t, db)
	if err != nil || strings.Contains(archive, "ORIGINAL") || strings.Contains(archive, "😀글") {
		t.Fatalf("stored source: %s %v", archive, err)
	}
	name, kind, owner, secret := "Edited title", "letter", "Alice", true
	updated, err := db.UpdateProp(ctx, s.Key, assistantProp.ID, PropPatch{Title: &name, Kind: &kind, Secret: &secret, OwnerRef: &owner})
	if err != nil || updated.Locator != assistantProp.Locator || updated.MemoryID != assistantProp.MemoryID || updated.Title != name || updated.Kind != kind || updated.OwnerRef != owner || !updated.Secret {
		t.Fatalf("metadata edit changed binding: %+v %v", updated, err)
	}
	bad := assistant
	bad.Start = 2 // a UTF-16 surrogate boundary
	if _, status, err := db.CreateProp(ctx, s.Key, Prop{Title: "invalid", Locator: bad}); status != SourceUnverified || err != nil {
		t.Fatalf("invalid span: %s %v", status, err)
	}
	bad = assistant
	bad.ChatID = "chat:other"
	if _, status, err := db.CreateProp(ctx, s.Key, Prop{Title: "invalid", Locator: bad}); status != SourceOutOfScope || err != nil {
		t.Fatalf("foreign seal: %s %v", status, err)
	}
	wave2SQL(t, db, `INSERT INTO raw_observations(received_at,receive_seq,chat_id,event) VALUES(NOW(),1,'props',?)`, `{"data":"`+wave2PropText+`"}`)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := enqueueObservationScrub(tx, "props", wave2PropText, nil); err != nil {
		t.Fatal(err)
	}
	if err := scrubJob(tx, job.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wave2OpenProp(t, db, s.Key, assistantProp.ID, SourceAvailable, "😀글")
	turn.Members[0].Data = "한😀글 user edit"
	reply := turn.Responses[0]
	reply.Revisions = append(reply.Revisions, lifecycle.Revision{Seq: 2, Data: "한😀글 reply edit", GenerationID: reply.Gen})
	detailSaveSession(t, db, s)
	wave2OpenProp(t, db, s.Key, userProp.ID, SourceRevised, "")
	wave2OpenProp(t, db, s.Key, assistantProp.ID, SourceRevised, "")
	for i, next := range []string{"한😀글 reply edit", "different text"} {
		current := memory.SourceOf(s.Key, turn)
		made, _ := detailSave(t, db, current, wave2PropOutput)
		prop := wave2MakeProp(t, db, wave2PropDraft(s, turn, made, "assistant", "rune"), "Reroll check", "", "", false)
		reply.Gen = fmt.Sprintf("reroll-%d", i)
		reply.Revisions = append(reply.Revisions, lifecycle.Revision{Seq: len(reply.Revisions) + 1, Data: next, GenerationID: reply.Gen})
		detailSaveSession(t, db, s)
		wave2OpenProp(t, db, s.Key, prop.ID, SourceRerolled, "")
	}
	turn.Inactive = true
	detailSaveSession(t, db, s)
	wave2OpenProp(t, db, s.Key, assistantProp.ID, SourceDeleted, "")
	wave2Count(t, db, `SELECT COUNT(*) FROM raw_observations WHERE chat_id='props' AND event LIKE '%ORIGINAL%'`, 1)
	wave2Count(t, db, `SELECT COUNT(*) FROM pending_observation_scrubs WHERE chat_id='props' AND dropped_text LIKE '%ORIGINAL%'`, 1)
	tx, err = db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := scrubJob(tx, job.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	wave2OpenProp(t, db, s.Key, assistantProp.ID, SourceDeleted, "")
	archive, err = chatRowsForPropTest(t, db)
	if err != nil || strings.Contains(archive, "ORIGINAL") || strings.Contains(archive, "😀글") {
		t.Fatalf("post-scrub source: %s %v", archive, err)
	}
	if err := db.DeleteProp(ctx, s.Key, userProp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OpenProp(ctx, s.Key, userProp.ID, true); !errors.Is(err, ErrPropNotFound) {
		t.Fatalf("deleted prop: %v", err)
	}
}

func TestWave2PropsReadBoundariesAndDelivery(t *testing.T) {
	db := testDB(t)
	s, turn := wave2PropFixture(t, db, "chat:read-boundaries", 9)
	job, items := detailSave(t, db, memory.SourceOf(s.Key, turn), wave2PropOutput)
	config, err := mysql.ParseDSN(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	config.InterpolateParams = true
	conn, err := mysql.NewConnector(config)
	if err != nil {
		t.Fatal(err)
	}
	meter := &traceReadMeter{}
	watch := &DB{sql: sql.OpenDB(traceMeterConnector{conn, meter})}
	t.Cleanup(func() { watch.Close() })
	request := DeliveryRequest{Input: "Public fixture", Chars: 4000, Secret: 4000}
	req := func() (string, []string) {
		t.Helper()
		*meter = traceReadMeter{}
		d, err := watch.Deliver(memory.ScopeOf(s), request)
		if err != nil || len(d.IDs) == 0 || len(meter.queries) == 0 {
			t.Fatalf("delivery control: %+v, %v", d, err)
		}
		return d.Block, slices.Clone(meter.queries)
	}
	before, disabledQueries := req()
	if err := db.SetPropsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	p := wave2MakeProp(t, db, wave2PropDraft(s, turn, job, "assistant", "rune"), "Archive only", items.Memories[1].ID, "", false)
	after, enabledQueries := req()
	if before != after || !slices.Equal(disabledQueries, enabledQueries) {
		t.Fatalf("delivery changed with archive enabled: %q vs %q, %d vs %d queries", before, after, len(disabledQueries), len(enabledQueries))
	}
	for _, q := range enabledQueries {
		if strings.Contains(q, "prop_archives") {
			t.Fatalf("delivery queried the archive: %s", q)
		}
	}
	*meter = traceReadMeter{}
	if _, err := watch.OpenProp(t.Context(), s.Key, p.ID, false); !errors.Is(err, ErrPropSecret) {
		t.Fatalf("unprivileged linked open: %v", err)
	}
	wave2OpenProp(t, watch, s.Key, p.ID, SourceAvailable, "😀글")
	if _, err := watch.PropTurnRows(t.Context(), s.Key, turn.ID, true); err != nil {
		t.Fatal(err)
	}
	if len(meter.queries) == 0 {
		t.Fatal("archive query trace is empty")
	}
	for _, q := range meter.queries {
		if strings.Contains(q, "raw_observations") || strings.Contains(q, "gen_job_payloads") || strings.Contains(q, "SELECT source FROM gen_jobs") {
			t.Fatalf("archive consulted historical text storage: %s", q)
		}
	}
	wave2SetPropsEnabled(t, db, false)
	wave2Count(t, db, `SELECT COUNT(*) FROM settings WHERE name='props_enabled' AND value='false'`, 1)
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE id=?`, 1, p.ID)
	*meter = traceReadMeter{}
	ctx := t.Context()
	if enabled, rows, err := watch.ListProps(ctx, s.Key, true); enabled || rows == nil || len(rows) != 0 || err != nil {
		t.Fatalf("disabled list: %t %+v %v", enabled, rows, err)
	}
	if !slices.Equal(meter.queries, []string{`SELECT value FROM settings WHERE name=?`}) {
		t.Fatalf("disabled list queries: %v", meter.queries)
	}
	if _, err := db.OpenProp(ctx, s.Key, p.ID, true); !errors.Is(err, ErrPropsDisabled) {
		t.Fatalf("disabled open: %v", err)
	}
	if _, _, err := db.CreateProp(ctx, s.Key, p); !errors.Is(err, ErrPropsDisabled) {
		t.Fatalf("disabled create: %v", err)
	}
	if _, err := db.UpdateProp(ctx, s.Key, p.ID, PropPatch{}); !errors.Is(err, ErrPropsDisabled) {
		t.Fatalf("disabled update: %v", err)
	}
	if err := db.DeleteProp(ctx, s.Key, p.ID); !errors.Is(err, ErrPropsDisabled) {
		t.Fatalf("disabled delete: %v", err)
	}
	if _, err := db.PropTurnRows(ctx, s.Key, turn.ID, true); !errors.Is(err, ErrPropsDisabled) {
		t.Fatalf("disabled turn rows: %v", err)
	}
	if block, queries := req(); block != before || !slices.Equal(queries, disabledQueries) {
		t.Fatalf("delivery changed with preserved archive disabled: %q, queries %v", block, queries)
	}
	wave2SetPropsEnabled(t, db, true)
	if got := wave2OpenProp(t, db, s.Key, p.ID, SourceAvailable, "😀글"); got.Prop != p {
		t.Fatalf("prop changed after re-enable: got %+v, want %+v", got.Prop, p)
	}
}

func chatRowsForPropTest(t *testing.T, db *DB) (string, error) {
	t.Helper()
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	rows, err := chatRows(tx, "prop_archives", `1=1`)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(rows)
	return string(data), err
}

func TestWave2PropsCopyMoveResetAndRollback(t *testing.T) {
	db := testDB(t)
	if err := db.SetPropsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	s, turn := wave2PropFixture(t, db, "chat:source", 7)
	dest, _ := wave2PropFixture(t, db, "chat:copy", 22)
	moved, _ := wave2PropFixture(t, db, "chat:move", 41)
	job, items := detailSave(t, db, memory.SourceOf(s.Key, turn), wave2PropOutput)
	draft := wave2PropDraft(s, turn, job, "assistant", "rune")
	valid := wave2MakeProp(t, db, draft, "Valid", items.Memories[0].ID, items.Names[0].ID, false)
	stale := wave2MakeProp(t, db, draft, "Stale", "", "", false)
	wave2SQL(t, db, `UPDATE prop_archives SET content_hash=? WHERE id=?`, sourceHash("obsolete"), stale.ID)
	if _, err := db.MergeNames(s.Key, items.Names[1].ID, items.Names[0].ID); err != nil {
		t.Fatal(err)
	}
	wave2SetPropsEnabled(t, db, false)
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='prop_archives' AND row_id=?`, 1, valid.ID)
	wave2SQL(t, db, `CREATE TRIGGER wave2_fail_prop BEFORE INSERT ON prop_archives FOR EACH ROW
		BEGIN IF NEW.session_key='chat:copy' AND NEW.title='Stale' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='injected prop failure'; END IF; END`)
	if _, err := db.ChatOperation("copy", s.Key, dest.Key, false); err == nil || !strings.Contains(err.Error(), "injected prop failure") {
		t.Fatalf("expected injected copy error, got %v", err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=?`, 0, dest.Key)
	wave2Count(t, db, `SELECT COUNT(*) FROM gen_jobs WHERE session_key=?`, 0, dest.Key)
	wave2SQL(t, db, `DROP TRIGGER wave2_fail_prop`)
	for _, op := range []struct{ method, to string }{{"copy", dest.Key}, {"move", moved.Key}} {
		if _, err := db.ChatOperation(op.method, s.Key, op.to, false); err != nil {
			t.Fatal(err)
		}
		wave2SetPropsEnabled(t, db, true)
		_, list, err := db.ListProps(t.Context(), op.to, true)
		if err != nil || len(list) != 2 || list[0].Status != SourceAvailable || list[1].Status != SourceUnverified {
			t.Fatalf("%s: %+v %v", op.method, list, err)
		}
		copied := list[0].Prop
		if copied.Locator.ChatID != op.to || copied.Locator.SourceSession != op.to || copied.Locator.JobID == valid.Locator.JobID ||
			copied.Locator.TurnID == valid.Locator.TurnID || copied.Locator.RowKey == valid.Locator.RowKey || copied.OwnerRef == valid.OwnerRef || copied.MemoryID == valid.MemoryID {
			t.Fatalf("not remapped: %+v", copied)
		}
		wave2OpenProp(t, db, op.to, copied.ID, SourceAvailable, "😀글")
		var mergeID int64
		var keep, merge string
		if err := db.sql.QueryRow(`SELECT id,keep_ref,merge_ref FROM name_merges WHERE session_key=? AND undone_at IS NULL`, op.to).Scan(&mergeID, &keep, &merge); err != nil || copied.OwnerRef != keep {
			t.Fatalf("%s lost its copied merge: %d %q %q %v", op.method, mergeID, keep, merge, err)
		}
		if _, err := db.OpenProp(t.Context(), op.to, valid.ID, true); !errors.Is(err, ErrPropNotFound) {
			t.Fatalf("cross chat: %v", err)
		}
		wave2SetPropsEnabled(t, db, false)
		if _, err := db.UnmergeNames(op.to, mergeID); err != nil {
			t.Fatal(err)
		}
		wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=? AND id=? AND owner_ref=?`, 1, op.to, copied.ID, merge)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=?`, 0, s.Key)
	if _, err := db.ChatOperation("delete", dest.Key, "", false); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=?`, 0, dest.Key)
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='prop_archives' AND session_key=?`, 0, dest.Key)
	if err := db.ResetData(t.Context()); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives`, 0)
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='prop_archives'`, 0)
}

func TestWave2PropsRC7ProtectedSourceAndUnlinkedMetadata(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	first := detailFixtureTurn(1, "The scene opens")
	hidden := detailFixtureTurn(2, "Vault code AX17")
	relation := detailFixtureTurn(3, "The alias is disclosed")
	public := detailFixtureTurn(4, "The corridor is clear")
	public.Members = public.Members[:1]
	public.Responses = public.Responses[:1]
	hidden.Responses[0].Revisions[0].Data = "The vault code is AX17"
	public.Responses[0].Revisions[0].Data = wave2PropText
	s := lifecycle.Restore("chat:rc7-props", []*lifecycle.Turn{first, hidden, relation, public}, nil)
	detailSaveSession(t, db, s)
	_, names := detailSave(t, db, memory.SourceOf(s.Key, first), `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},
		{"id":"n2","name":"Raven Vale","type":"person","hide_from":["n1"]}]}`)
	detailSave(t, db, memory.SourceOf(s.Key, hidden), fmt.Sprintf(
		`{"memories":[{"id":"m1","kind":"fact","body":"The vault code is AX17","hide_from":[%q]}]}`, names.Names[0].ID))
	relJob, relItems := detailSave(t, db, memory.SourceOf(s.Key, relation), fmt.Sprintf(
		`{"entities":[{"id":"n1","name":"Scout","same_as":%q,"how":"alias"}]}`, names.Names[0].ID))
	wave2SQL(t, db, `INSERT INTO awareness(session_key,job_id,target,kind,who,part,q) VALUES (?,?,?,'hide_from',?,'','')`,
		s.Key, relJob.ID, relItems.Relations[0].ID, names.Names[0].ID)
	job, _ := detailSave(t, db, memory.SourceOf(s.Key, public), fmt.Sprintf(`{"entities":[
		{"id":"n1","name":"Public alias","same_as":%q,"how":"alias"}],
		"memories":[{"id":"m1","kind":"fact","body":"The corridor is clear"}]}`, names.Names[0].ID))
	snapshot, err := db.ReadAwareness(t.Context(), s.Key)
	if err != nil {
		t.Fatal(err)
	}
	role := NewSpoilerRole(snapshot.Evaluator, []string{names.Names[0].ID})
	for _, tc := range []struct {
		name          string
		includeSecret bool
		role          *SpoilerRole
	}{
		{"public only", false, nil},
		{"player refs", true, role},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, turn := range []*lifecycle.Turn{first, hidden, relation, public} {
				want := 0
				if turn == public {
					want = 2
				}
				rows, err := db.PropTurnRows(t.Context(), s.Key, turn.ID, tc.includeSecret, tc.role)
				if err != nil || len(rows) != want {
					t.Fatalf("turn %d yielded %+v (%v), want %d rows", turn.ID, rows, err, want)
				}
			}
		})
	}
	loc := wave2PropDraft(s, public, job, "assistant", "rune")
	var ids []int64
	for _, p := range []Prop{
		{Title: "Raven Vale's note", Kind: "note", Locator: loc},
		{Title: "Public label", Kind: "Raven Vale", Locator: loc},
	} {
		created, status, err := db.CreateProp(t.Context(), s.Key, p)
		if err != nil || status != SourceAvailable {
			t.Fatalf("create unlinked archive: %+v %s %v", created, status, err)
		}
		ids = append(ids, created.ID)
	}
	for _, tc := range []struct {
		includeSecret bool
		role          *SpoilerRole
	}{{false, nil}, {true, role}} {
		_, props, err := db.ListProps(t.Context(), s.Key, tc.includeSecret, tc.role)
		if err != nil || len(props) != 0 {
			t.Fatalf("unlinked metadata exposed: %+v %v", props, err)
		}
		for _, id := range ids {
			if _, err := db.OpenProp(t.Context(), s.Key, id, tc.includeSecret, tc.role); !errors.Is(err, ErrPropSecret) {
				t.Fatalf("opened protected archive %d: %v", id, err)
			}
		}
		rows, err := db.PropTurnRows(t.Context(), s.Key, public.ID, tc.includeSecret, tc.role)
		if err != nil || len(rows) != 1 || rows[0].RowRole != "user" {
			t.Fatalf("protected archive binding exposed: %+v %v", rows, err)
		}
	}
}

func TestWave2PropsRC7RepeatedCopyWithExistingMemory(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	s, turn := wave2PropFixture(t, db, "chat:repeat-source", 7)
	dest, destTurn := wave2PropFixture(t, db, "chat:repeat-dest", 22)
	job, items := detailSave(t, db, memory.SourceOf(s.Key, turn), wave2PropOutput)
	if result, err := db.ChatOperation("copy", s.Key, dest.Key, false); err != nil || result.CopiedTurns != 1 {
		t.Fatalf("seed destination memory: %+v %v", result, err)
	}
	old := wave2MakeProp(t, db, wave2PropDraft(s, turn, job, "assistant", "rune"), "Copy only once",
		strings.ToLower(items.Memories[0].ID), strings.ToLower(items.Names[0].ID), false)
	var copiedID int64
	for attempt := range 2 {
		result, err := db.ChatOperation("copy", s.Key, dest.Key, false)
		if err != nil || result.CopiedTurns != 0 || result.ExistingTurns != 1 {
			t.Fatalf("copy %d: %+v %v", attempt, result, err)
		}
		_, list, err := db.ListProps(t.Context(), dest.Key, true)
		if err != nil || len(list) != 1 || list[0].Status != SourceAvailable {
			t.Fatalf("copy %d: %+v %v", attempt, list, err)
		}
		p := list[0].Prop
		if p.Secret || p.MemoryID == "" || p.OwnerRef == "" || p.Locator.TurnID != destTurn.ID {
			t.Fatalf("copy %d lost remapped links or locator: %+v", attempt, p)
		}
		wave2Count(t, db, `SELECT COUNT(*) FROM memories WHERE session_key=? AND CONCAT('M',id)=?`, 1, dest.Key, p.MemoryID)
		wave2Count(t, db, `SELECT COUNT(*) FROM names WHERE session_key=? AND CONCAT('N',id)=?`, 1, dest.Key, p.OwnerRef)
		if attempt == 0 {
			copiedID = p.ID
			title := "Local edit"
			if _, err := db.UpdateProp(t.Context(), dest.Key, p.ID, PropPatch{Title: &title}); err != nil {
				t.Fatal(err)
			}
			// Repair links left by a copy made before existing turns were remapped.
			wave2SQL(t, db, `UPDATE prop_archives SET memory_id=?,owner_ref=? WHERE id=?`, old.MemoryID, old.OwnerRef, p.ID)
		} else if p.ID != copiedID || p.Title != "Local edit" {
			t.Fatalf("repeat copy replaced the local archive: %+v", p)
		}
	}
	unrelated, unrelatedTurn := wave2PropFixture(t, db, "chat:repeat-unrelated", 33)
	detailSave(t, db, memory.SourceOf(unrelated.Key, unrelatedTurn), `{"memories":[{"id":"m1","kind":"fact","body":"Unrelated memory"}]}`)
	result, err := db.ChatOperation("copy", s.Key, unrelated.Key, false)
	if err != nil || result.ExistingTurns != 1 {
		t.Fatalf("copy with unrelated memory: %+v %v", result, err)
	}
	_, list, err := db.ListProps(t.Context(), unrelated.Key, true)
	if err != nil || len(list) != 1 || !list[0].Secret || list[0].MemoryID != "" || list[0].OwnerRef != "" {
		t.Fatalf("unmatched links must leave a protected archive: %+v %v", list, err)
	}
}

func TestWave2PropsBranchAndNameReplay(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	if err := db.SetPropsEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	parent, pturn := wave2PropFixture(t, db, "chat:parent", 7)
	child, cturn := wave2PropFixture(t, db, "chat:child", 40)
	src := memory.SourceOf(parent.Key, pturn)
	job, items := detailSave(t, db, src, wave2PropOutput)
	child.BranchOf = [2]string{parent.Key, pturn.Responses[0].Key}
	wire, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{cturn.ID: {Own: memory.WholeSourceOf(child.Key, cturn).Key(), Source: string(wire)}})
	detailSaveSession(t, db, child)
	parentDraft := wave2PropDraft(parent, pturn, job, "assistant", "rune")
	childDraft := parentDraft
	childDraft.ChatID, childDraft.TurnID, childDraft.RowKey, childDraft.Inherited = child.Key, cturn.ID, cturn.Responses[0].Key, true
	keep, merge := items.Names[0].ID, items.Names[1].ID
	parentProp := wave2MakeProp(t, db, parentDraft, "Parent label", items.Memories[1].ID, merge, false)
	childProp := wave2MakeProp(t, db, childDraft, "Child label", items.Memories[1].ID, merge, false)
	stale := wave2MakeProp(t, db, parentDraft, "Old label", "", merge, false)
	wave2SQL(t, db, `UPDATE prop_archives SET content_hash=? WHERE id=?`, sourceHash("obsolete"), stale.ID)
	preview, err := db.PreviewMergeNames(parent.Key, keep, merge)
	if err != nil || preview.Counts["other_sessions"].Count == nil || *preview.Counts["other_sessions"].Count != 1 {
		t.Fatalf("prop owner missing from preview: %+v %v", preview, err)
	}
	wave2SetPropsEnabled(t, db, false)
	if _, err := db.MergeNames(parent.Key, keep, merge); err != nil {
		t.Fatal(err)
	}
	wave2SetPropsEnabled(t, db, true)
	for _, p := range []Prop{parentProp, childProp} {
		if got := wave2OpenProp(t, db, p.Locator.ChatID, p.ID, SourceAvailable, "😀글"); got.Prop.OwnerRef != keep {
			t.Fatalf("merge owner: %+v", got.Prop)
		}
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='prop_archives' AND origin_ref=? AND after_ref=?`, 3, merge, keep)
	if got := wave2OpenProp(t, db, parent.Key, stale.ID, SourceUnverified, ""); got.Prop.OwnerRef != keep {
		t.Fatalf("merge stale owner: %+v", got.Prop)
	}
	var op int64
	if err := db.sql.QueryRow(`SELECT id FROM name_merges WHERE session_key=? AND undone_at IS NULL`, parent.Key).Scan(&op); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UnmergeNames(parent.Key, op); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Prop{parentProp, childProp} {
		if got := wave2OpenProp(t, db, p.Locator.ChatID, p.ID, SourceAvailable, "😀글"); got.Prop.OwnerRef != merge {
			t.Fatalf("unmerge owner: %+v", got.Prop)
		}
	}
	if got := wave2OpenProp(t, db, parent.Key, stale.ID, SourceUnverified, ""); got.Prop.OwnerRef != merge {
		t.Fatalf("unmerge stale owner: %+v", got.Prop)
	}
	wave2SQL(t, db, `CREATE TRIGGER wave2_fail_child_prop BEFORE INSERT ON prop_archives FOR EACH ROW
		BEGIN IF NEW.session_key='chat:child' AND NEW.title='Old label' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='injected branch failure'; END IF; END`)
	if _, err := db.ChatOperation("delete", parent.Key, "", false); err == nil || !strings.Contains(err.Error(), "injected branch failure") {
		t.Fatalf("expected injected branch error, got %v", err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=?`, 2, parent.Key)
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=?`, 1, child.Key)
	wave2Count(t, db, `SELECT COUNT(*) FROM gen_jobs WHERE session_key=?`, 0, child.Key)
	wave2OpenProp(t, db, child.Key, childProp.ID, SourceAvailable, "😀글")
	wave2SQL(t, db, `DROP TRIGGER wave2_fail_child_prop`)
	if _, err := db.ChatOperation("delete", parent.Key, "", false); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=?`, 0, parent.Key)
	_, childList, err := db.ListProps(ctx, child.Key, true)
	if err != nil || len(childList) != 3 {
		t.Fatalf("child archive: %+v %v", childList, err)
	}
	local := wave2OpenProp(t, db, child.Key, childProp.ID, SourceAvailable, "😀글")
	if local.Prop.Locator.SourceSession != child.Key || local.Prop.Locator.Inherited || local.Prop.MemoryID == childProp.MemoryID || local.Prop.OwnerRef == childProp.OwnerRef {
		t.Fatalf("child binding not materialized: %+v", local.Prop)
	}
	for _, title := range []string{"Parent label", "Old label"} {
		idx := slices.IndexFunc(childList, func(p PropListItem) bool { return p.Title == title })
		if idx < 0 || !childList[idx].Locator.Inherited || childList[idx].Locator.ChatID != child.Key || childList[idx].Status == SourceAvailable {
			t.Fatalf("inherited prop was not scoped: %+v", childList)
		}
		wave2OpenProp(t, db, child.Key, childList[idx].ID, childList[idx].Status, "")
	}
	if _, err := db.OpenProp(ctx, child.Key, parentProp.ID, true); !errors.Is(err, ErrPropNotFound) {
		t.Fatalf("parent ID visible from child: %v", err)
	}
}

func TestWave2PropsV20AdditiveStartup(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	check := func(db *DB) {
		t.Helper()
		wave2Count(t, db, `SELECT schema_version FROM ac2_schema_meta WHERE id=1`, 20)
		wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives`, 0)
		if enabled, err := db.PropsEnabled(ctx); enabled || err != nil {
			t.Fatalf("default %t %v", enabled, err)
		}
	}
	check(db)
	wave2SQL(t, db, `INSERT INTO settings(name,value) VALUES ('wave2_fixture','unchanged')`)
	var stamp string
	if err := db.sql.QueryRow(`SELECT CAST(migrated_at AS CHAR) FROM ac2_schema_meta WHERE id=1`).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	wave2SQL(t, db, `DROP TABLE prop_archives`)
	for range 2 {
		reopened, err := Open(dbDSNForTest(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reopened.Close() })
		check(reopened)
		wave2Count(t, reopened, `SELECT COUNT(*) FROM settings WHERE name='wave2_fixture' AND value='unchanged'`, 1)
		wave2Count(t, reopened, `SELECT COUNT(*) FROM ac2_schema_meta WHERE id=1 AND migrated_at=?`, 1, stamp)
		var unused sql.NullInt64
		if err := reopened.sql.QueryRow(`SELECT migrated_from FROM ac2_schema_meta WHERE id=1`).Scan(&unused); err != nil || unused.Valid {
			t.Fatalf("fresh v20 changed provenance: %+v %v", unused, err)
		}
	}
}
