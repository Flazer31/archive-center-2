package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
	"github.com/go-sql-driver/mysql"
)

func hotfixExec(t *testing.T, db *DB, query string, args ...any) int64 {
	t.Helper()
	res, err := db.sql.Exec(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func hotfixCount(t *testing.T, db *DB, table string, want int) {
	t.Helper()
	var got int
	if err := db.sql.QueryRow("SELECT COUNT(*) FROM " + quote16(table)).Scan(&got); err != nil || got != want {
		t.Fatalf("%s rows = %d, want %d, error %v", table, got, want, err)
	}
}

func TestJobDatesEmptyScopedDateUsesRecordedBody(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:scoped-date", "An event on 1423/05/15")
	j, _ := u2Save(t, db, s, 0, `{"memories":[{"kind":"event","body":"An event"}]}`)
	hotfixExec(t, db, `UPDATE logical_turns SET dates=? WHERE session_key=?`, `{"clock":"1423/06/01"}`, s.Key)
	for _, tc := range []struct {
		name  string
		scope map[int64]string
		want  string
	}{
		{"unscoped", nil, "clock = 1423/06/01"},
		{"explicit empty date", map[int64]string{j.ID: ""}, "body = 1423/05/15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dates, err := db.jobDates([]int64{j.ID}, nil, tc.scope, j.ID)
			if err != nil || dates[j.ID] != tc.want {
				t.Fatalf("job date = %q, want %q, error %v", dates[j.ID], tc.want, err)
			}
		})
	}
}

type forgetBatchMeter struct {
	sqlBackend
	batches     []int
	afterDelete func()
}

func (m *forgetBatchMeter) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	result, err := m.sqlBackend.ExecContext(ctx, query, args...)
	if err == nil && strings.HasPrefix(query, "DELETE FROM embedding_vectors_") {
		m.batches = append(m.batches, len(args)-1)
		if m.afterDelete != nil {
			m.afterDelete()
		}
	}
	return result, err
}

func TestForgetVectorsContextBatchesAndKeepsOtherSpaces(t *testing.T) {
	db := testDB(t)
	const target, other = "space:forget-target", "space:forget-other"
	hashes, vectors := make([]string, 502), make([][]float32, 502)
	for i := range hashes {
		hashes[i], vectors[i] = TextHash(fmt.Sprint(i)), []float32{1, 0}
	}
	for _, space := range []string{target, other} {
		if err := db.SaveEmbeddings(space, hashes, vectors); err != nil {
			t.Fatal(err)
		}
	}
	meter := &forgetBatchMeter{sqlBackend: db.sql}
	db.sql = meter
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	meter.afterDelete = cancel
	if err := db.ForgetVectorsContext(ctx, target, hashes[:501]); !errors.Is(err, context.Canceled) || !slices.Equal(meter.batches, []int{250}) {
		t.Fatalf("cancelled deletes = %v, error %v", meter.batches, err)
	}
	if have, err := db.HaveEmbeddings(target, hashes); err != nil || len(have) != 252 {
		t.Fatalf("vectors after cancellation = %d, error %v", len(have), err)
	}
	meter.afterDelete, meter.batches = nil, nil
	if err := db.ForgetVectorsContext(context.Background(), target, hashes[:501]); err != nil || !slices.Equal(meter.batches, []int{250, 250, 1}) {
		t.Fatalf("retry deletes = %v, error %v", meter.batches, err)
	}
	if have, err := db.HaveEmbeddings(target, hashes); err != nil || len(have) != 1 || !have[hashes[501]] {
		t.Fatalf("target vectors = %v, error %v", have, err)
	}
	if have, err := db.HaveEmbeddings(other, hashes); err != nil || len(have) != len(hashes) {
		t.Fatalf("other vectors = %d, error %v", len(have), err)
	}
}

func TestResetRollbackAfterExtensionFailure(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:reset-rollback", "one")
	j, _ := u2Save(t, db, s, 0, `{"memories":[{"id":"m1","kind":"fact","body":"preserve me"}]}`)
	hotfixExec(t, db, "INSERT INTO body_events (session_key,job_id,pos,kind,who,detail) VALUES (?,?,0,'profile','N1','{}')", s.Key, j.ID)
	hotfixExec(t, db, "INSERT INTO body_settings VALUES (?,'','{}')", s.Key)
	if err := db.SaveEmbeddings("reset-fixture", []string{TextHash("keep vector")}, [][]float32{{1, 0, 0}}); err != nil {
		t.Fatal(err)
	}
	hotfixExec(t, db, "CREATE TRIGGER fail_reset BEFORE DELETE ON body_settings FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='synthetic extension delete failure'")
	db.sql.SetMaxOpenConns(1)
	held, err := db.sql.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = db.ResetData(ctx)
	held.Close()
	if err == nil || !strings.Contains(err.Error(), "synthetic extension delete failure") {
		t.Fatalf("reset returned %v", err)
	}
	for _, table := range []string{"logical_turns", "gen_jobs", "memories", "body_events", "body_settings", "embedding_models", "embedding_vectors_3"} {
		hotfixCount(t, db, table, 1)
	}
	hotfixExec(t, db, "DROP TRIGGER fail_reset")
	if err := db.ResetData(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"logical_turns", "gen_jobs", "memories", "body_events", "body_settings", "embedding_models", "embedding_vectors_3"} {
		hotfixCount(t, db, table, 0)
	}
}

func TestResetEmptyDSNAndSnapshot(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:empty-dsn", "one")
	hotfixExec(t, db, "CREATE TABLE ac16bak_reset_fixture (id INT)")
	hotfixExec(t, db, "INSERT INTO ac16bak_reset_fixture VALUES (1)")
	hotfixExec(t, db, "INSERT INTO settings (name,value) VALUES ('reset-fixture','keep')")
	hotfixExec(t, db, "CREATE TABLE IF NOT EXISTS ac2_schema (version INT PRIMARY KEY, backup_done BOOL, complete BOOL)")
	hotfixExec(t, db, "INSERT INTO ac2_schema (version,backup_done,complete) VALUES (16,TRUE,TRUE)")

	snapshot, err := db.OpenSnapshot(context.Background(), s.Key, Through(s.ActiveTurns()[0].ID))
	if err != nil {
		t.Fatal(err)
	}
	resetErr := snapshot.db.ResetData(context.Background())
	if err := snapshot.Close(); err != nil {
		t.Fatal(err)
	}
	if resetErr == nil || resetErr.Error() != "snapshot is read only" {
		t.Fatalf("snapshot reset returned %v", resetErr)
	}
	hotfixCount(t, db, "logical_turns", 1)
	fallback := &DB{sql: db.sql}
	if err := fallback.ResetData(context.Background()); err != nil {
		t.Fatal(err)
	}
	hotfixCount(t, db, "logical_turns", 0)
	hotfixCount(t, db, "ac16bak_reset_fixture", 1)
	var version int
	if err := db.sql.QueryRow("SELECT schema_version FROM ac2_schema_meta WHERE id=1").Scan(&version); err != nil || version != 20 {
		t.Fatalf("current schema version = %d, %v", version, err)
	}
	if err := db.sql.QueryRow("SELECT version FROM ac2_schema WHERE version=16 AND backup_done AND complete").Scan(&version); err != nil || version != 16 {
		t.Fatalf("legacy schema version = %d, %v", version, err)
	}
	var value string
	if err := db.sql.QueryRow("SELECT value FROM settings WHERE name='reset-fixture'").Scan(&value); err != nil || value != "keep" {
		t.Fatalf("preserved settings value = %q, %v", value, err)
	}
}

// CheckSmallJobChunks lets the external test exercise embed.Documents with
// the same DB and batch sizes as the private row and day readers.
func CheckSmallJobChunks(t *testing.T, documents func(*DB, []int64) (map[string]string, error)) {
	t.Helper()
	db := testDB(t)
	s, made := sqlCacheChat(t, db, "chat:hotfix-chunks")
	var sources []memory.Source
	for _, turn := range memory.Own(s) {
		sources = append(sources, turn.Source)
	}
	jobs, err := db.CurrentJobs(sources)
	if err != nil || len(jobs) != 5 || slices.IsSorted(jobs) {
		t.Fatalf("fixture jobs = %v, %v", jobs, err)
	}
	sources[0].Dates = map[string]string{"scope": "2026/01/01"}
	hotfixExec(t, db, `UPDATE logical_turns SET dates='{"observed":"2026/01/02"}' WHERE session_key=? AND turn_id=?`, s.Key, sources[1].Turn)
	hotfixExec(t, db, `UPDATE gen_jobs SET source=JSON_SET(source,'$.dates',JSON_OBJECT('body','2026/01/03')),story_date='2026/02/03' WHERE job_id=?`, jobs[2])
	hotfixExec(t, db, "UPDATE gen_jobs SET story_date='2026/01/04' WHERE job_id=?", jobs[3])
	at := map[int64]int{}
	for _, job := range jobs {
		at[job] = 1
	}
	for _, job := range []int64{jobs[1], jobs[4]} {
		hotfixExec(t, db, "INSERT INTO body_events (session_key,job_id,pos,kind,who,detail,episode_id) VALUES (?,?,0,'pregnancy_confirmed',?,'{}',?)",
			s.Key, job, made[0].Names[1].ID, fmt.Sprint(job))
	}
	read := func() []any {
		t.Helper()
		_, unscopedDates, err := db.jobDates(jobs, nil, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"observed = 2026/01/02", "body = 2026/01/03", "story = 2026/01/04"} {
			job := jobs[i+1]
			if got := unscopedDates[job]; got != want {
				t.Fatalf("unscoped job %d date = %q, want %q", job, got, want)
			}
		}
		turns, scopedDates, err := db.jobDates(jobs, nil, map[int64]string{jobs[0]: memory.DateText(sources[0].Dates)}, jobs[0])
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"scope = 2026/01/01", "date = 2026/01/01", "body = 2026/01/03", "story = 2026/01/04"} {
			if got := scopedDates[jobs[i]]; got != want {
				t.Fatalf("scoped job %d date = %q, want %q", jobs[i], got, want)
			}
		}
		known, err := db.KnownOf(jobs)
		if err != nil {
			t.Fatal(err)
		}
		scoped, err := db.KnownFor(sources)
		if err != nil {
			t.Fatal(err)
		}
		tied, err := db.knownOfAt(jobs, at, nil, 0, body.Day{})
		if err != nil || len(tied.BodyBoundaries) != 2 || tied.BodyBoundaries[0].Job != jobs[4] {
			t.Fatalf("same-turn boundaries = %+v, error=%v", tied.BodyBoundaries, err)
		}
		docs, err := documents(db, jobs)
		if err != nil || len(docs) == 0 {
			t.Fatalf("documents = %v, %v", docs, err)
		}
		delivery, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: made[0].Memories[0].Body, Chars: 8000, Secret: 4000})
		if err != nil || delivery.Block == "" {
			t.Fatalf("delivery = %q, %v", delivery.Block, err)
		}
		read := sqlCacheReads(t, db, s, made[0].Memories[0].ID)
		return []any{turns, unscopedDates, scopedDates, known, scoped, docs, read["sources"], read["items"], tied.BodyBoundaries, delivery.Block, delivery.RetainedBlock}
	}
	before := largeBatch
	defer func() { largeBatch = before }()
	largeBatch = sqlInBatch
	want := read()
	largeBatch = 2
	got := read()
	for i, name := range []string{"job turns", "unscoped job dates", "scoped job dates", "KnownOf", "KnownFor", "document hashes", "JobSources", "ItemsOf", "body-event order", "delivery", "retained delivery"} {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("%s differs with two jobs per chunk", name)
		}
	}
}

func TestHydrateUserAliasesMatchesWithoutConcatJoin(t *testing.T) {
	db := testDB(t)
	branch := u2Session(t, db, "chat:branch", "branch")
	parent := u2Session(t, db, "chat:parent", "parent")
	past := u2Session(t, db, "chat:past", "past")
	outside := u2Session(t, db, "chat:outside", "outside")
	const output = `{"memories":[{"id":"m1","kind":"fact","body":"scope fixture"}]}`
	b, _ := u2Save(t, db, branch, 0, output)
	p, _ := u2Save(t, db, parent, 0, output)
	a, _ := u2Save(t, db, past, 0, output)
	x, _ := u2Save(t, db, outside, 0, output)
	name := func(job Job, value string) string {
		return fmt.Sprintf("N%d", hotfixExec(t, db, "INSERT INTO names (job_id,session_key,name,type,q) VALUES (?,?,?,'person','')", job.ID, job.Session, value))
	}
	attached, inherited, root, foreign := name(a, "Attached"), name(p, "Parent"), name(b, "Branch"), name(x, "Outside")
	edge := func(from, to string) string {
		return fmt.Sprintf("R%d", hotfixExec(t, db, "INSERT INTO name_relations (job_id,session_key,name_ref,same_as,how,q) VALUES (0,?,?,?,'user_alias','')", b.Session, from, to))
	}
	first := edge(inherited, attached)
	edge(root, foreign)
	second := edge(root, inherited)
	edge(root, "N999999999")
	cfg, err := mysql.ParseDSN(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.InterpolateParams = true
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	meter := &traceReadMeter{}
	pool := sql.OpenDB(traceMeterConnector{Connector: connector, meter: meter})
	defer pool.Close()
	k := memory.Known{Names: []memory.KnownName{{ID: root}}}
	// The branch's own job, its parent's job and its attached past form the
	// read scope. Even an explicit reference cannot admit an outside chat.
	rows := knownRows{queryWithContext{context.Background(), pool}}
	if err := rows.hydrateUserAliases(&k, []int64{b.ID, p.ID, a.ID}, []string{foreign}); err != nil {
		t.Fatal(err)
	}
	wantNames := []memory.KnownName{{ID: root},
		memory.KnownName{ID: attached, Name: "Attached", Type: "person"},
		memory.KnownName{ID: inherited, Name: "Parent", Type: "person"}}
	if !reflect.DeepEqual(k.Names, wantNames) {
		t.Fatalf("names = %+v", k.Names)
	}
	want := []memory.KnownRelation{{ID: first, Name: inherited, SameAs: attached, How: "alias"}, {ID: second, Name: root, SameAs: inherited, How: "alias"}}
	if !reflect.DeepEqual(k.Relations, want) {
		t.Fatalf("aliases = %+v, want %+v", k.Relations, want)
	}
	if len(meter.queries) != 3 || strings.Contains(strings.Join(meter.queries, "\n"), "CONCAT") {
		t.Fatalf("alias SQL = %v", meter.queries)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := (knownRows{queryWithContext{ctx, pool}}).hydrateUserAliases(&k, []int64{b.ID}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled alias hydration returned %v", err)
	}
}
