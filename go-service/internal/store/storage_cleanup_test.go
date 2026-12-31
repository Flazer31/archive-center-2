package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestLegacyBackupIdentifier(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"ac16bak_fixture", true}, {"ac16bak_2026_Ab", true}, {"ac16bak_", false},
		{"AC16BAK_fixture", false}, {"ac16bak_bad-name", false}, {"ac16bak_f\n", false},
		{"ac16bak_x`", false}, {"db.ac16bak_f", false}, {"ac16bak_f; DROP TABLE names", false},
	} {
		if got := legacyBackupIdentifier.MatchString(tc.name); got != tc.want {
			t.Errorf("%q: valid %t, want %t", tc.name, got, tc.want)
		}
	}
}

type cleanupFixture struct {
	driver.Connector
	driver.Conn
	tx              bool
	committed       bool
	drops           int
	cleared         []int64
	jobs            []int64
	ineligible      int64
	batchSizes      []int
	batchStart      int
	resetStatements []string
}

func (f *cleanupFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *cleanupFixture) Close() error                                 { return nil }
func (f *cleanupFixture) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if f.tx {
		return nil, errors.New("nested transaction")
	}
	f.tx = true
	f.batchStart = len(f.cleared)
	return f, nil
}
func (f *cleanupFixture) Commit() error {
	f.tx = false
	f.committed = true
	f.batchSizes = append(f.batchSizes, len(f.cleared)-f.batchStart)
	return nil
}
func (f *cleanupFixture) Rollback() error { f.tx = false; return nil }

func (f *cleanupFixture) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case q == `SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE()`:
		return &cleanupRows{column: "table_name", values: []driver.Value{"ac16bak_fixture", "embedding_vectors_4", "body_events"}}, nil
	case strings.Contains(q, "information_schema.tables") && strings.Contains(q, "table_schema=DATABASE()") && strings.Contains(q, "BASE TABLE"):
		return &cleanupRows{column: "table_name", values: []driver.Value{"ac16bak_a", "ac16bak_bad-name", "ac16bak_b", "ac16bak_c", "names"}}, nil
	case f.tx && strings.Contains(q, completedRequestFilter) && strings.Contains(q, "ORDER BY j.job_id LIMIT ?") &&
		strings.Contains(q, "ORDER BY batch.job_id FOR UPDATE") && len(args) == 2:
		after, limit := args[0].Value.(int64), args[1].Value.(int64)
		jobs := f.jobs
		if jobs == nil {
			jobs = []int64{7}
		}
		rows := &cleanupRows{column: "job_id", withEligible: true, ineligible: f.ineligible}
		for _, id := range jobs {
			if id > after && int64(len(rows.values)) < limit {
				rows.values = append(rows.values, id)
			}
		}
		return rows, nil
	}
	return nil, errors.New("unexpected cleanup query: " + q)
}

func (f *cleanupFixture) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if f.tx && strings.HasPrefix(q, "DELETE FROM ") {
		f.resetStatements = append(f.resetStatements, q)
		return driver.RowsAffected(0), nil
	}
	if !f.tx && strings.HasPrefix(q, "DROP TABLE ") {
		f.drops++
		switch q {
		case "DROP TABLE `ac16bak_a`", "DROP TABLE `ac16bak_c`":
			return driver.RowsAffected(0), nil
		case "DROP TABLE `ac16bak_b`":
			return nil, errors.New("fixture DDL failure")
		}
	}
	if f.tx && strings.Contains(q, "UPDATE gen_jobs j JOIN gen_job_payloads") &&
		strings.Contains(q, "SET p.request=NULL, j.request_sha256=NULL WHERE j.job_id=? AND j.state='done'") && len(args) == 1 {
		f.cleared = append(f.cleared, args[0].Value.(int64))
		return driver.RowsAffected(2), nil
	}
	return nil, errors.New("unexpected cleanup statement: " + q)
}

type cleanupRows struct {
	column       string
	values       []driver.Value
	withEligible bool
	ineligible   int64
}

func (r *cleanupRows) Columns() []string {
	if r.withEligible {
		return []string{r.column, "eligible"}
	}
	return []string{r.column}
}
func (r *cleanupRows) Close() error { return nil }
func (r *cleanupRows) Next(out []driver.Value) error {
	if len(r.values) == 0 {
		return io.EOF
	}
	out[0], r.values = r.values[0], r.values[1:]
	if r.withEligible {
		out[1] = out[0] != r.ineligible
	}
	return nil
}

func TestCleanupStoragePartialDDLAndAtomicRequest(t *testing.T) {
	fixture := &cleanupFixture{}
	conn := sql.OpenDB(fixture)
	defer conn.Close()
	db := &DB{sql: conn}
	got, err := db.CleanupStorage(context.Background(), StorageCleanup{LegacyBackups: true, CompletedRequests: true})
	if err != nil {
		t.Fatal(err)
	}
	if fixture.drops != 3 || len(got.Backups) != 3 || !got.Backups[0].Dropped ||
		got.Backups[1].Dropped || got.Backups[1].Error == "" || !got.Backups[2].Dropped {
		t.Fatalf("DDL outcomes: %+v", got.Backups)
	}
	if !fixture.committed || len(fixture.cleared) != 1 || fixture.cleared[0] != 7 ||
		got.CompletedRequestsCleared != 1 || got.CompletedRequestsError != "" {
		t.Fatalf("request update: %+v, jobs %v, committed %t", got, fixture.cleared, fixture.committed)
	}
}

func TestCompletedRequestCleanupBatches(t *testing.T) {
	fixture := &cleanupFixture{}
	for i := range completedRequestBatchSize + 3 {
		fixture.jobs = append(fixture.jobs, int64(i+1)*2)
	}
	// The last candidate in batch one was cleared before the locking read.
	fixture.ineligible = fixture.jobs[completedRequestBatchSize-1]
	want := slices.Delete(slices.Clone(fixture.jobs), completedRequestBatchSize-1, completedRequestBatchSize)
	conn := sql.OpenDB(fixture)
	defer conn.Close()
	db := &DB{sql: conn}
	got, err := db.CleanupStorage(context.Background(), StorageCleanup{CompletedRequests: true})
	if err != nil || got.CompletedRequestsError != "" || got.CompletedRequestsCleared != len(want) {
		t.Fatalf("cleanup %+v: %v", got, err)
	}
	if !slices.Equal(fixture.batchSizes, []int{completedRequestBatchSize - 1, 3}) || !slices.Equal(fixture.cleared, want) {
		t.Fatalf("committed batch sizes %v, cleared %d jobs in expected order: %t",
			fixture.batchSizes, len(fixture.cleared), slices.Equal(fixture.cleared, want))
	}
}

func TestStorageCleanupMariaDB(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const request = "fixture request"
	v20Exec(t, db, `CREATE TABLE ac16bak_fixture(id INT PRIMARY KEY)`,
		"CREATE TABLE `ac16bak_other-invalid`(id INT PRIMARY KEY)",
		`INSERT INTO gen_jobs(job_id,session_key,turn_id,source_key,source,state,created_at,request_sha256) VALUES
			(1,'chat:storage',1,'done','{}','done',NOW(),SHA2('fixture request',256)),
			(2,'chat:storage',2,'requested','{}','requested',NOW(),SHA2('fixture request',256)),
			(3,'chat:storage',3,'running','{}','running',NOW(),SHA2('fixture request',256)),
			(4,'chat:storage',4,'received','{}','received',NOW(),SHA2('fixture request',256))`,
		`INSERT INTO gen_job_payloads(job_id,request,response,read_items) VALUES
			(1,'fixture request','fixture response','fixture known'),(2,'fixture request','x','x'),
			(3,'fixture request','x','x'),(4,'fixture request','x','x')`)
	if _, _, found, err := db.SameRequestAnswer("chat:storage", 1, request, 2); err != nil || !found {
		t.Fatalf("fixture reuse: found %t, err %v", found, err)
	}
	before, err := db.InspectStorage(ctx)
	if err != nil || before.CompletedRequests != 1 || before.CompletedRequestBytes != int64(len(request)) ||
		len(before.LegacyBackupTables) != 1 || before.LegacyBackupTables[0] != "ac16bak_fixture" {
		t.Fatalf("inspection %+v: %v", before, err)
	}
	result, err := db.CleanupStorage(ctx, StorageCleanup{LegacyBackups: true, CompletedRequests: true})
	if err != nil || result.CompletedRequestsCleared != 1 || len(result.Backups) != 1 || !result.Backups[0].Dropped {
		t.Fatalf("cleanup %+v: %v", result, err)
	}
	if _, _, found, err := db.SameRequestAnswer("chat:storage", 1, request, 2); err != nil || found {
		t.Fatalf("stale reuse: found %t, err %v", found, err)
	}
	for id := 1; id <= 4; id++ {
		var req, digest, response, known sql.NullString
		err := db.sql.QueryRow(`SELECT p.request,j.request_sha256,p.response,p.read_items FROM gen_jobs j
			JOIN gen_job_payloads p USING(job_id) WHERE j.job_id=?`, id).Scan(&req, &digest, &response, &known)
		if err != nil || !response.Valid || !known.Valid {
			t.Fatalf("payload %d lost: %v", id, err)
		}
		if id == 1 && (req.Valid || digest.Valid || response.String != "fixture response" || known.String != "fixture known") ||
			id != 1 && (req.String != request || !digest.Valid) {
			t.Fatalf("incorrect payload %d: %v %v %v %v", id, req, digest, response, known)
		}
	}
	if _, err := db.sql.Exec("DROP TABLE `ac16bak_other-invalid`"); err != nil {
		t.Fatalf("invalid identifier table was removed: %v", err)
	}
}

func TestStorageCleanupIsSeparateFromReset(t *testing.T) {
	fixture := &cleanupFixture{}
	conn := sql.OpenDB(fixture)
	defer conn.Close()
	db := &DB{sql: conn}
	if err := db.ResetData(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"DELETE FROM `body_events`", "DELETE FROM `body_settings`", "DELETE FROM `scene_index`", "DELETE FROM `ltm_sources`", "DELETE FROM `ltm_projection_meta`",
		"DELETE FROM `prop_archives`", "DELETE FROM `chat_spoiler_roles`", "DELETE FROM `embedding_vectors_4`"}
	n := len(fixture.resetStatements)
	if !fixture.committed || n < len(want) || !slices.Equal(fixture.resetStatements[n-len(want):], want) {
		t.Fatalf("reset transaction: %t, %v", fixture.committed, fixture.resetStatements)
	}
	for _, q := range fixture.resetStatements {
		if strings.Contains(q, "ac16bak_") || strings.Contains(q, "gen_job_payloads") {
			t.Fatalf("reset ran manual cleanup statement %q", q)
		}
	}
}
