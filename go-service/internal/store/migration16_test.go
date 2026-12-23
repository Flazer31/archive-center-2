package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"github.com/go-sql-driver/mysql"
)

func TestMigration15VectorsResume16(t *testing.T) {
	migration15Fixture16(t, false)
}

func TestMigration15LegacyVectorColumn16(t *testing.T) {
	migration15Fixture16(t, true)
}

func migration15Fixture16(t *testing.T, vectorColumn bool) {
	db := testDB(t)
	hash := TextHash("unchanged embedding document")
	want := []float32{.25, -.75, 1}
	if e := db.SaveEmbeddings("fixture-model", []string{hash}, [][]float32{want}); e != nil {
		t.Fatal(e)
	}
	if vectorColumn {
		if _, err := db.sql.Exec("ALTER TABLE embedding_vectors_3 MODIFY COLUMN `vector` VECTOR(3)"); err != nil {
			var my *mysql.MySQLError
			if errors.As(err, &my) && my.Number == 1064 {
				t.Skip("server does not support legacy VECTOR columns")
			}
			t.Fatal(err)
		}
	}
	s := lifecycle.Restore("chat:legacy", []*lifecycle.Turn{detailFixtureTurn(1, "source"), detailFixtureTurn(2, "unchanged vector source")}, nil)
	detailSaveSession(t, db, s)
	src := memory.SourceOf(s.Key, s.ActiveTurns()[0])
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"original","q":"original quote"},{"id":"m2","kind":"fact","body":"deleted","q":"delete quote"}]}`
	job, e := db.JobFor(src)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.SaveGeneration(job, Generation{Response: raw, Output: parse(t, raw)}); e != nil {
		t.Fatal(e)
	}
	items, e := db.ItemsOf([]int64{job.ID})
	if e != nil {
		t.Fatal(e)
	}
	_, vectorItems := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[1]), `{"memories":[{"id":"m1","kind":"fact","body":"unchanged embedding document"}]}`)
	vectorID := vectorItems.Memories[0].ID
	if e = db.SetDocHashes(map[string]string{vectorID: hash}); e != nil {
		t.Fatal(e)
	}
	// Write the same mirrors 1.5 wrote, before a mark journal existed.
	if _, e = db.sql.Exec(`UPDATE memories SET body='legacy edit',detail=JSON_SET(detail,'$.body','legacy edit'),hold='pin' WHERE id=?`, items.Memories[0].ID[1:]); e != nil {
		t.Fatal(e)
	}
	if _, e = db.sql.Exec(`DELETE FROM memories WHERE id=?`, items.Memories[1].ID[1:]); e != nil {
		t.Fatal(e)
	}
	// Return the fixture to the legacy schema, keeping real 1.5 tables/data.
	legacyV20Fixture(t, db)
	for _, q := range []string{`DROP TABLE ac2_schema`, `DROP TABLE memory_user_marks`, `DROP TABLE memory_revisions`, `ALTER TABLE gen_jobs DROP COLUMN parent_job`, `ALTER TABLE memories DROP COLUMN origin_job`, `ALTER TABLE scenes DROP COLUMN detail, DROP COLUMN origin_job`} {
		if _, e := db.sql.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	dsn := dbDSNForTest(t)
	// Interrupt the backup after earlier tables have been copied. The whole
	// data backup and its marker must roll back, then a normal open resumes.
	for _, q := range []string{
		`CREATE TABLE ac16bak_embedding_vectors_3 LIKE embedding_vectors_3`,
		`CREATE TRIGGER interrupt16 BEFORE INSERT ON ac16bak_embedding_vectors_3 FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='fixture interruption'`,
	} {
		if _, e := db.sql.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	if opened, e := legacy16ThenV20(dsn); e == nil {
		opened.Close()
		t.Fatal("interruption did not fail migration")
	}
	var backed bool
	if e := db.sql.QueryRow(`SELECT backup_done FROM ac2_schema WHERE version=16`).Scan(&backed); e != nil || backed {
		t.Fatal("partial backup marked complete", e)
	}
	if n := count(t, db, "ac16bak_embedding_vectors_3"); n != 0 {
		t.Fatal("partial vector backup committed", n)
	}
	if _, e := db.sql.Exec(`DROP TRIGGER interrupt16`); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 3; i++ {
		migrated, e := legacy16ThenV20(dsn)
		if e != nil {
			t.Fatal(e)
		}
		counts, e := migrated.MigrationVectorCounts()
		if e != nil {
			t.Fatal(e)
		}
		if counts != (MigrationVectors{1, 1, 1, 1}) {
			t.Fatal("reuse counts", counts)
		}
		got, found, e := migrated.Embedding("fixture-model", hash)
		if e != nil || !found || !reflect.DeepEqual(got, want) {
			t.Fatal("vector changed", got, e)
		}
		var linked string
		if e = migrated.sql.QueryRow(`SELECT doc_hash FROM memories WHERE id=?`, vectorID[1:]).Scan(&linked); e != nil || linked != hash {
			t.Fatal("original memory/vector binding changed", e)
		}
		var copies int
		if e = migrated.sql.QueryRow(`SELECT COUNT(*) FROM ac16bak_embedding_vectors_3`).Scan(&copies); e != nil || copies != 1 {
			t.Fatal("backup changed", copies, e)
		}
		if i == 0 {
			if _, e = migrated.sql.Exec(`UPDATE ac2_schema SET complete=FALSE WHERE version=16`); e != nil {
				t.Fatal(e)
			}
		}
		migrated.Close()
	}
	if count(t, db, "memory_user_marks") != 2 {
		t.Fatal("legacy user changes were not recovered")
	}
	if e = db.RemakeGeneration(src); e != nil {
		t.Fatal(e)
	}
	_, kept := detailSave(t, db, src, raw)
	if len(kept.Memories) != 1 || kept.Memories[0].Body != "legacy edit" {
		t.Fatal("migrated edit/delete lost on remake", len(kept.Memories))
	}
	// Width changes cannot delete or mutate existing cache rows.
	if e := db.SaveEmbeddings("fixture-model", []string{hash}, [][]float32{{1, 2}}); e == nil {
		t.Fatal("width mismatch accepted")
	}
	got, _, e := db.Embedding("fixture-model", hash)
	if e != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("width change lost original", got, e)
	}
}

// legacyRaw15 is a 1.5 database: real tables and data (a vector, and rows
// raw observations of about 2 KB each) returned to the 1.5 schema, the raw
// observation indexes 1.6 adds dropped. It returns the database's complete DSN.
func legacyRaw15(t *testing.T, rows int) (*DB, string) {
	t.Helper()
	db := testDB(t)
	if e := db.SaveEmbeddings("fixture-model", []string{TextHash("raw fixture")}, [][]float32{{.5, .25, -1}}); e != nil {
		t.Fatal(e)
	}
	if _, e := db.sql.Exec(`INSERT INTO raw_observations (received_at, receive_seq, hook, chat_id, chat_id2, event)
		SELECT NOW(6), seq, 'fixture', CONCAT('chat-', seq MOD 7), IF(seq MOD 5=0, 'chat-other', NULL), CONCAT('{"n":', seq, ',"text":"', REPEAT('a', 2000), '"}')
		FROM seq_1_to_` + fmt.Sprint(rows)); e != nil {
		t.Fatal(e)
	}
	legacyV20Fixture(t, db)
	for _, q := range []string{`DROP TABLE ac2_schema`, `DROP TABLE memory_user_marks`, `DROP TABLE memory_revisions`, `ALTER TABLE gen_jobs DROP COLUMN parent_job`, `ALTER TABLE memories DROP COLUMN origin_job`, `ALTER TABLE scenes DROP COLUMN detail, DROP COLUMN origin_job`,
		`ALTER TABLE raw_observations DROP INDEX by_chat_received, DROP INDEX by_chat2_received, DROP INDEX by_bare_hook`} {
		if _, e := db.sql.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	return db, dbDSNForTest(t)
}

func rawChecksum(t *testing.T, db *DB) string {
	t.Helper()
	var sum string
	if e := db.sql.QueryRow(`SELECT CONCAT(COUNT(*), ':', COALESCE(SUM(CRC32(CONCAT_WS('|', id, received_at, receive_seq, hook, chat_id, chat_id2, event))), 0)) FROM raw_observations`).Scan(&sum); e != nil {
		t.Fatal(e)
	}
	return sum
}

func tableExists(t *testing.T, db *DB, name string) bool {
	t.Helper()
	var n int
	if e := db.sql.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?`, name).Scan(&n); e != nil {
		t.Fatal(e)
	}
	return n > 0
}

// The 1.6 backup leaves raw_observations as it is and uncopied (its rows
// never change, and a copy would keep the dropped replies the scrub clears),
// copies the other tables on the server, and builds no raw index before
// Open returns.
func TestMigration15LeavesRawObservationsUncopied16(t *testing.T) {
	const rows = 3000
	db, dsn := legacyRaw15(t, rows)
	before := rawChecksum(t, db)
	if !strings.HasPrefix(before, fmt.Sprint(rows)+":") {
		t.Fatal("fixture rows", before)
	}
	start := time.Now()
	migrated, e := legacy16ThenV20(dsn)
	elapsed := time.Since(start)
	if e != nil {
		t.Fatal(e)
	}
	defer migrated.Close()
	t.Logf("legacy 1.5 Open: %d raw_observations rows (~2 KB each), %d ms", rows, elapsed.Milliseconds())
	if after := rawChecksum(t, db); after != before {
		t.Fatal("raw observations changed", before, after)
	}
	if tableExists(t, db, "ac16bak_raw_observations") {
		t.Fatal("raw observations copied into the 1.6 backup")
	}
	var backed, complete bool
	if e := db.sql.QueryRow(`SELECT backup_done, complete FROM ac2_schema WHERE version=16`).Scan(&backed, &complete); e != nil || !backed || !complete {
		t.Fatal("migration not marked", backed, complete, e)
	}
	for _, table := range []string{"embedding_vectors_3", "embedding_models"} {
		if n, b := count(t, db, table), count(t, db, "ac16bak_"+table); n == 0 || n != b {
			t.Fatal("backup of", table, n, b)
		}
	}
	var indexes int
	if e := db.sql.QueryRow(`SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='raw_observations' AND index_name IN ('by_chat_received','by_chat2_received','by_bare_hook')`).Scan(&indexes); e != nil || indexes != 0 {
		t.Fatal("raw observation indexes built before Open returned", indexes, e)
	}
}

// A 1.6.1 start killed during the backup (issue #6) leaves version 16 with
// neither marker set and empty backup tables, an empty raw observation copy
// among them. The next Open fills the backup, leaves the raw copy empty and
// raw_observations unchanged, and completes the migration.
func TestMigration15RecoversAfterKilled161Backup16(t *testing.T) {
	db, dsn := legacyRaw15(t, 100)
	before := rawChecksum(t, db)
	for _, q := range []string{
		`CREATE TABLE ac2_schema (version INT PRIMARY KEY, backup_done BOOL NOT NULL DEFAULT FALSE, complete BOOL NOT NULL DEFAULT FALSE)`,
		`INSERT INTO ac2_schema(version, backup_done, complete) VALUES (16, FALSE, FALSE)`,
		`CREATE TABLE ac16bak_raw_observations LIKE raw_observations`,
		`CREATE TABLE ac16bak_embedding_vectors_3 LIKE embedding_vectors_3`,
	} {
		if _, e := db.sql.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	migrated, e := legacy16ThenV20(dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer migrated.Close()
	var backed, complete bool
	if e := db.sql.QueryRow(`SELECT backup_done, complete FROM ac2_schema WHERE version=16`).Scan(&backed, &complete); e != nil || !backed || !complete {
		t.Fatal("migration not marked", backed, complete, e)
	}
	if after := rawChecksum(t, db); after != before {
		t.Fatal("raw observations changed", before, after)
	}
	if n := count(t, db, "ac16bak_raw_observations"); n != 0 {
		t.Fatal("raw observations copied into the leftover backup table", n)
	}
	if n, b := count(t, db, "embedding_vectors_3"), count(t, db, "ac16bak_embedding_vectors_3"); n == 0 || n != b {
		t.Fatal("backup of embedding_vectors_3", n, b)
	}
}

// The migration runs without the DSN's read and write timeouts: here the
// schema lock is held longer than they allow, and Open still migrates.
func TestMigration15IgnoresShortDSNTimeouts16(t *testing.T) {
	db, dsn := legacyRaw15(t, 10)
	holder, e := db.sql.Conn(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer holder.Close()
	var locked int
	if e := holder.QueryRowContext(context.Background(), `SELECT GET_LOCK(CONCAT(DATABASE(),':ac2-schema'),0)`).Scan(&locked); e != nil || locked != 1 {
		t.Fatal("fixture lock", locked, e)
	}
	const hold = 2500 * time.Millisecond
	go func() {
		time.Sleep(hold)
		holder.ExecContext(context.Background(), `DO RELEASE_LOCK(CONCAT(DATABASE(),':ac2-schema'))`)
	}()
	cfg, e := mysql.ParseDSN(dsn)
	if e != nil {
		t.Fatal(e)
	}
	cfg.ReadTimeout, cfg.WriteTimeout = time.Second, time.Second
	start := time.Now()
	migrated, e := legacy16ThenV20(cfg.FormatDSN())
	if e != nil {
		t.Fatal("migration failed under short DSN timeouts:", e)
	}
	defer migrated.Close()
	if time.Since(start) < hold-200*time.Millisecond {
		t.Fatal("Open did not wait for the schema lock")
	}
	var complete bool
	if e := db.sql.QueryRow(`SELECT complete FROM ac2_schema WHERE version=16`).Scan(&complete); e != nil || !complete {
		t.Fatal("migration not complete", e)
	}
}

// These historical 1.5 fixtures exercise the actual 1.6 backup and marks
// owners first. The v20 entry point consumes the resulting 1.6 database;
// opening v20 must never create or fill an ac16bak table itself.
func legacy16ThenV20(dsn string) (*DB, error) {
	cfg, err := connConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ReadTimeout, cfg.WriteTimeout = 0, 0
	raw, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	version, _, _, err := schemaVersion(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	if version != SchemaVersionV20 {
		unlock, err := prepare16(raw)
		if err != nil {
			return nil, err
		}
		err = finish16(raw)
		unlock()
		if err != nil {
			return nil, err
		}
	}
	return Open(dsn)
}
