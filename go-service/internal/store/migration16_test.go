package store

import (
	"errors"
	"os"
	"reflect"
	"testing"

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
	for _, q := range []string{`DROP TABLE ac2_schema`, `DROP TABLE memory_user_marks`, `DROP TABLE memory_revisions`, `ALTER TABLE gen_jobs DROP COLUMN parent_job`, `ALTER TABLE memories DROP COLUMN origin_job`, `ALTER TABLE scenes DROP COLUMN detail, DROP COLUMN origin_job`} {
		if _, e := db.sql.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	var name string
	if e := db.sql.QueryRow(`SELECT DATABASE()`).Scan(&name); e != nil {
		t.Fatal(e)
	}
	dsn := os.Getenv("AC2_TEST_MARIADB_DSN") + name + "?parseTime=true"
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
	if opened, e := Open(dsn); e == nil {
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
		migrated, e := Open(dsn)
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
