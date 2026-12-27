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

	"archivecenter2/goservice/internal/memory"
	"github.com/go-sql-driver/mysql"
)

func v20Exec(t *testing.T, db *DB, statements ...string) {
	t.Helper()
	for _, q := range statements {
		if _, err := db.sql.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func assertV20SessionIndexes(t *testing.T, db *DB) {
	t.Helper()
	for _, table := range []string{"name_relations", "scenes", "scene_marks"} {
		var columns string
		err := db.sql.QueryRow(`SELECT COALESCE(GROUP_CONCAT(column_name ORDER BY seq_in_index), '')
			FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name=? AND index_name='by_session'`, table).Scan(&columns)
		if err != nil || columns != "session_key" {
			t.Fatalf("%s.by_session = %q: %v", table, columns, err)
		}
	}
}

func TestV20BootstrapsMissingTablesAndSessionIndexes(t *testing.T) {
	db := testDB(t)
	assertV20SessionIndexes(t, db)
	const stamp = "2024-01-02 03:04:05.123456"
	v20Exec(t, db,
		`UPDATE ac2_schema_meta SET migrated_at='`+stamp+`' WHERE id=1`,
		`INSERT INTO scenes(session_key,job_id,detail) VALUES ('chat:retained',1,'preserved')`,
		`DROP TABLE memory_revisions, gen_grants, gen_items`,
		`ALTER TABLE name_relations DROP INDEX by_session`,
		`ALTER TABLE scenes DROP INDEX by_session`,
		`ALTER TABLE scene_marks DROP INDEX by_session`,
	)
	for i := 0; i < 2; i++ {
		if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err != nil {
			t.Fatal(err)
		}
		assertV20SessionIndexes(t, db)
		for _, table := range []string{"memory_revisions", "gen_grants", "gen_items"} {
			if got := count(t, db, table); got != 0 {
				t.Fatalf("recreated %s has %d rows", table, got)
			}
		}
		var byItem bool
		if err := db.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='gen_items' AND index_name='by_item' AND column_name='item_id')`).Scan(&byItem); err != nil || !byItem {
			t.Fatalf("recreated gen_items.by_item index = %t: %v", byItem, err)
		}
		var detail string
		if err := db.sql.QueryRow(`SELECT detail FROM scenes WHERE session_key='chat:retained'`).Scan(&detail); err != nil || detail != "preserved" {
			t.Fatalf("existing scene detail = %q: %v", detail, err)
		}
		var gotStamp string
		if err := db.sql.QueryRow(`SELECT DATE_FORMAT(migrated_at,'%Y-%m-%d %H:%i:%s.%f') FROM ac2_schema_meta WHERE id=1 AND schema_version=20 AND migrated_from IS NULL`).Scan(&gotStamp); err != nil || gotStamp != stamp {
			t.Fatalf("v20 stamp = %q, want %q: %v", gotStamp, stamp, err)
		}
	}
}

// Build a 1.11-shaped database from a production-written fixture. The
// canonical rows and exact provider payload remain the same; only legacy
// mirrors, payload placement, and schema metadata are reversed.
func legacyV20Fixture(t *testing.T, db *DB) {
	t.Helper()
	var tables []string
	if err := db.each(`SELECT table_name FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name REGEXP '^embedding_vectors_[0-9]+$' AND column_name='space_key'`, nil, func(r *sql.Rows) error {
		var table string
		if err := r.Scan(&table); err != nil {
			return err
		}
		tables = append(tables, table)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		v20Exec(t, db,
			`ALTER TABLE `+table+` ADD COLUMN model VARCHAR(191) NOT NULL DEFAULT ''`,
			`UPDATE `+table+` v JOIN embedding_models em ON em.space_key=v.space_key SET v.model=em.model`,
			`ALTER TABLE `+table+` DROP PRIMARY KEY,DROP COLUMN space_key,ADD PRIMARY KEY(model,text_hash)`)
	}
	v20Exec(t, db,
		`DROP TABLE ac2_schema_meta`,
		`CREATE TABLE ac2_schema(version INT PRIMARY KEY,backup_done BOOL NOT NULL, complete BOOL NOT NULL)`,
		`INSERT INTO ac2_schema VALUES(16,TRUE,TRUE)`,
		`ALTER TABLE gen_jobs ADD COLUMN request LONGTEXT NULL, ADD COLUMN read_items LONGTEXT NULL, ADD COLUMN response LONGTEXT NULL, ADD COLUMN unread_answers LONGTEXT NULL, ADD COLUMN notes LONGTEXT NULL, ADD KEY by_turn(session_key,turn_id)`,
		`UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id SET j.request=p.request,j.read_items=p.read_items,j.response=p.response,j.unread_answers=p.unread_answers,j.notes=p.notes`,
		`DROP TABLE gen_job_payloads`,
		`ALTER TABLE gen_jobs DROP COLUMN request_sha256, DROP COLUMN prompt_tokens, DROP COLUMN output_tokens, DROP COLUMN cache_read_tokens, DROP COLUMN cache_write_tokens, DROP COLUMN cache_model_mixed`,
		`ALTER TABLE pending_observation_scrubs ADD COLUMN bare_done BOOL NOT NULL DEFAULT FALSE`,
		`ALTER TABLE memories ADD COLUMN imp DOUBLE NULL,ADD COLUMN slot VARCHAR(500) NOT NULL DEFAULT '',ADD COLUMN aspect VARCHAR(500) NOT NULL DEFAULT ''`,
		`UPDATE memories SET imp=JSON_VALUE(detail,'$.imp'),slot=COALESCE(JSON_VALUE(detail,'$.slot'),''),aspect=COALESCE(JSON_VALUE(detail,'$.aspect'),'')`,
		`CREATE TABLE effects (memory_id BIGINT NOT NULL,k INT NOT NULL,about VARCHAR(500) NOT NULL,slot VARCHAR(500) NOT NULL,before_value LONGTEXT NOT NULL,value LONGTEXT NOT NULL,delta VARCHAR(191) NOT NULL,was TEXT NOT NULL,status VARCHAR(500) NOT NULL,PRIMARY KEY(memory_id,k))`,
		`INSERT INTO effects SELECT memory_id,k,about,slot,before_value,value,LEFT(delta,191),was,status FROM `+canonicalEffectsSQL+` e`,
		`ALTER TABLE memories DROP COLUMN logical_id,DROP COLUMN revision_seq,DROP COLUMN doc_revision`,
		`DROP TABLE memory_embedding_links`,
		`ALTER TABLE names DROP COLUMN person_uid`,
		`ALTER TABLE body_events DROP COLUMN episode_id`,
		`ALTER TABLE delivery_traces ADD COLUMN block LONGTEXT NOT NULL,ADD COLUMN trace LONGTEXT NOT NULL`,
		`UPDATE delivery_traces d JOIN delivery_trace_details x ON x.trace_id=d.id SET d.block=x.block,d.trace=x.trace, d.summary=JSON_REMOVE(d.summary,'$.candidate_outcomes')`,
		`DROP TABLE delivery_trace_details`,
		`ALTER TABLE delivery_traces DROP COLUMN row_total`,
		`ALTER TABLE embedding_models DROP PRIMARY KEY, ADD PRIMARY KEY(model), DROP INDEX by_model, DROP COLUMN space_key,DROP COLUMN IF EXISTS provider,DROP COLUMN IF EXISTS deployment,DROP COLUMN IF EXISTS preprocess,DROP COLUMN IF EXISTS doc_version`,
		`ALTER TABLE names MODIFY name VARCHAR(500) NOT NULL`,
		`ALTER TABLE name_relations MODIFY same_as VARCHAR(500) NOT NULL`,
		`ALTER TABLE memories MODIFY about VARCHAR(500) NOT NULL DEFAULT ''`,
		`ALTER TABLE memory_was MODIFY target VARCHAR(500) NOT NULL`,
		`ALTER TABLE mentions MODIFY target VARCHAR(500) NOT NULL`,
		`ALTER TABLE awareness MODIFY target VARCHAR(500) NOT NULL, MODIFY who VARCHAR(500) NOT NULL, MODIFY from_who VARCHAR(500) NOT NULL DEFAULT '', MODIFY ref VARCHAR(500) NOT NULL DEFAULT '', MODIFY via VARCHAR(500) NOT NULL DEFAULT '', MODIFY extent VARCHAR(500) NOT NULL DEFAULT ''`,
		`ALTER TABLE links MODIFY from_ref VARCHAR(500) NOT NULL, MODIFY to_ref VARCHAR(500) NOT NULL`,
		`ALTER TABLE body_events MODIFY who VARCHAR(500) NOT NULL`,
		`ALTER TABLE name_ref_changes MODIFY origin_ref VARCHAR(500) NOT NULL, MODIFY before_ref VARCHAR(500) NOT NULL, MODIFY after_ref VARCHAR(500) NOT NULL`,
		`CREATE TABLE ac16bak_fixture(id INT PRIMARY KEY,marker TEXT NOT NULL)`,
		`INSERT INTO ac16bak_fixture VALUES(1,'retained')`,
	)
}

func TestV20FreshOneTimeSchema(t *testing.T) {
	db := testDB(t)
	check := func(d *DB) time.Time {
		t.Helper()
		var version int
		var from sql.NullInt64
		var stamp time.Time
		if err := d.sql.QueryRow(`SELECT schema_version,migrated_from,migrated_at FROM ac2_schema_meta WHERE id=1`).Scan(&version, &from, &stamp); err != nil || version != 20 || from.Valid {
			t.Fatalf("fresh version=%d from=%v: %v", version, from, err)
		}
		for _, q := range []string{
			`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='effects'`,
			`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='pending_observation_scrubs' AND column_name='bare_done'`,
			`SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='gen_jobs' AND index_name='by_turn'`,
		} {
			var n int
			if err := d.sql.QueryRow(q).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%s: %d %v", q, n, err)
			}
		}
		return stamp
	}
	before := check(db)
	again, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if !check(again).Equal(before) {
		t.Fatal("fresh schema stamped again")
	}
}

func TestV20ReclaimsLegacyPayloadPages(t *testing.T) {
	db := testDB(t)
	var variable, filePerTable string
	if err := db.sql.QueryRow("SHOW VARIABLES LIKE 'innodb_file_per_table'").Scan(&variable, &filePerTable); err != nil {
		t.Fatal(err)
	}
	if filePerTable != "ON" {
		t.Log("shared tablespace active; physical space reclamation is not asserted")
	}
	legacyV20Fixture(t, db)
	const rows, payloadBytes = 16, 256 << 10
	for i := 1; i <= rows; i++ {
		if _, err := db.sql.Exec(`INSERT INTO gen_jobs(session_key,turn_id,source_key,source,state,created_at,request) VALUES ('space-test',?,'source','{}','requested',UTC_TIMESTAMP(6),REPEAT('x',?))`, i, payloadBytes); err != nil {
			t.Fatal(err)
		}
		if _, err := db.sql.Exec(`INSERT INTO delivery_traces(session_key,at,summary,block,trace) VALUES ('space-test',UTC_TIMESTAMP(6),'{}',REPEAT('y',?),'[]')`, payloadBytes); err != nil {
			t.Fatal(err)
		}
	}
	type tableSpace struct{ data, free int64 }
	space := func(table string) tableSpace {
		t.Helper()
		v20Exec(t, db, `ANALYZE TABLE `+table)
		var s tableSpace
		if err := db.sql.QueryRow(`SELECT DATA_LENGTH,DATA_FREE FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?`, table).Scan(&s.data, &s.free); err != nil {
			t.Fatal(err)
		}
		return s
	}
	pairs := []struct{ parent, child, id, foreignID, payload string }{
		{"gen_jobs", "gen_job_payloads", "job_id", "job_id", "request"},
		{"delivery_traces", "delivery_trace_details", "id", "trace_id", "block"},
	}
	before := make(map[string]tableSpace)
	for _, pair := range pairs {
		before[pair.parent] = space(pair.parent)
		if filePerTable == "ON" && before[pair.parent].data < rows*payloadBytes {
			t.Fatalf("%s legacy fixture is too small: %+v", pair.parent, before[pair.parent])
		}
	}
	if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, pair := range pairs {
		old, parent, child := before[pair.parent], space(pair.parent), space(pair.child)
		t.Logf("%s DATA_LENGTH+DATA_FREE: %d+%d -> %d+%d bytes; %s: %d+%d bytes", pair.parent, old.data, old.free, parent.data, parent.free, pair.child, child.data, child.free)
		if filePerTable == "ON" && (parent.data*4 >= child.data || (parent.data+parent.free)*4 >= old.data+old.free) {
			t.Fatalf("%s still occupies legacy payload space", pair.parent)
		}
		var n, bytes int64
		if err := db.sql.QueryRow(`SELECT COUNT(*),SUM(OCTET_LENGTH(c.`+pair.payload+`)) FROM `+pair.child+` c JOIN `+pair.parent+` p ON p.`+pair.id+`=c.`+pair.foreignID).Scan(&n, &bytes); err != nil || n != rows || bytes != rows*payloadBytes {
			t.Fatalf("%s migrated payloads: %d rows, %d bytes: %v", pair.child, n, bytes, err)
		}
		// An orphan update must still be rejected by the foreign key.
		_, err := db.sql.Exec(`UPDATE ` + pair.child + ` SET ` + pair.foreignID + `=-1 LIMIT 1`)
		var fkErr *mysql.MySQLError
		if !errors.As(err, &fkErr) || fkErr.Number != 1452 {
			t.Fatalf("%s orphan update: %v", pair.child, err)
		}
		v20Exec(t, db, `DELETE FROM `+pair.parent+` WHERE `+pair.id+`=1`)
		if got := count(t, db, pair.child); got != rows-1 {
			t.Fatalf("%s cascade left %d rows", pair.child, got)
		}
	}
}

func TestR2V20FreshMigratedSchemaParity(t *testing.T) {
	db := testDB(t)
	columns := func() []string {
		t.Helper()
		var out []string
		err := db.each(`SELECT CONCAT(table_name,'.',column_name,':',column_type,':',is_nullable,':',COALESCE(column_default,'<NULL>'),':',extra)
			FROM information_schema.columns WHERE table_schema=DATABASE()
			AND table_name IN ('embedding_models','memories','awareness','names','gen_jobs','gen_job_payloads','delivery_traces','delivery_trace_details')
			ORDER BY table_name,column_name`, nil, func(r *sql.Rows) error {
			var col string
			if err := r.Scan(&col); err != nil {
				return err
			}
			out = append(out, col)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		err = db.each(`SELECT CONCAT(table_name,'.',index_name,':',seq_in_index,':',column_name,':',non_unique,':',COALESCE(sub_part,0))
			FROM information_schema.statistics WHERE table_schema=DATABASE()
			AND table_name IN ('embedding_models','memories','awareness','names','gen_jobs','gen_job_payloads','delivery_traces','delivery_trace_details')
			ORDER BY table_name,index_name,seq_in_index`, nil, func(r *sql.Rows) error {
			var index string
			if err := r.Scan(&index); err != nil {
				return err
			}
			out = append(out, index)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	fresh := columns()
	assertV20SessionIndexes(t, db)
	legacyV20Fixture(t, db)
	v20Exec(t, db,
		`ALTER TABLE embedding_models ADD COLUMN provider VARCHAR(191) NOT NULL DEFAULT '', ADD COLUMN deployment VARCHAR(191) NOT NULL DEFAULT '', ADD COLUMN preprocess VARCHAR(191) NOT NULL DEFAULT '', ADD COLUMN doc_version VARCHAR(64) NOT NULL DEFAULT ''`,
		`ALTER TABLE name_relations DROP INDEX by_session`,
		`ALTER TABLE scenes DROP INDEX by_session`,
		`ALTER TABLE scene_marks DROP INDEX by_session`,
	)
	if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := columns(); !reflect.DeepEqual(fresh, got) {
		t.Fatalf("fresh columns: %v\nmigrated: %v", fresh, got)
	}
	assertV20SessionIndexes(t, db)
}

func TestR2V20FinishesBackedUp16(t *testing.T) {
	db := testDB(t)
	legacyV20Fixture(t, db)
	v20Exec(t, db, `UPDATE ac2_schema SET complete=FALSE WHERE version=16`)
	if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	var complete bool
	var version, from int
	if err := db.sql.QueryRow(`SELECT complete FROM ac2_schema WHERE version=16`).Scan(&complete); err != nil || !complete {
		t.Fatalf("1.6 complete=%t: %v", complete, err)
	}
	if err := db.sql.QueryRow(`SELECT schema_version,migrated_from FROM ac2_schema_meta WHERE id=1`).Scan(&version, &from); err != nil || version != 20 || from != 16 {
		t.Fatalf("v20 marker=%d from=%d: %v", version, from, err)
	}
}

func TestR2V20CleansObsoleteEmbeddingColumns(t *testing.T) {
	db := testDB(t)
	v20Exec(t, db, `ALTER TABLE embedding_models ADD COLUMN provider VARCHAR(191) NOT NULL DEFAULT '', ADD COLUMN deployment VARCHAR(191) NOT NULL DEFAULT '', ADD COLUMN preprocess VARCHAR(191) NOT NULL DEFAULT '', ADD COLUMN doc_version VARCHAR(64) NOT NULL DEFAULT ''`)
	if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='embedding_models'`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("embedding columns=%d: %v", n, err)
	}
}

func TestR2RejectsMissingAc2Schema(t *testing.T) {
	db := testDB(t)
	legacyV20Fixture(t, db)
	v20Exec(t, db, `DROP TABLE ac2_schema`)
	err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{})
	if err == nil || err.Error() != "legacy schema table ac2_schema missing; upgrade through 1.11 first" {
		t.Fatalf("migration error: %v", err)
	}
	var marked bool
	if err := db.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='ac2_schema_meta')`).Scan(&marked); err != nil || marked {
		t.Fatalf("schema stamped despite failure: %t %v", marked, err)
	}
}

func TestR2V20RejectsIncompletePre16(t *testing.T) {
	db := testDB(t)
	legacyV20Fixture(t, db)
	v20Exec(t, db, `UPDATE ac2_schema SET version=15,complete=FALSE`)
	if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err == nil {
		t.Fatal("incomplete pre-1.6 schema was accepted")
	}
	var marked bool
	if err := db.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='ac2_schema_meta')`).Scan(&marked); err != nil || marked {
		t.Fatalf("schema stamped despite failure: %t %v", marked, err)
	}
	v20Exec(t, db, `UPDATE ac2_schema SET version=16,backup_done=FALSE,complete=FALSE`)
	if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err == nil {
		t.Fatal("incomplete 1.6 backup was accepted")
	}
}

func TestV20GuardMigrationPayloadAndBackup(t *testing.T) {
	db := testDB(t)
	src := memory.Source{Session: "chat:legacy-v20", Turn: 1}
	j, err := db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	request := "exact request 🙂\n"
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"not judged"},{"id":"m2","kind":"fact","body":"zero","imp":0}]}`
	if _, err := db.SaveGeneration(j, Generation{Model: "actual", Request: request, ReadItems: "seen", Response: raw, Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	legacyV20Fixture(t, db)
	v20Exec(t, db, `INSERT INTO pending_observation_scrubs(chat_id,dropped_text,held_json,stage,last_obs_id,max_obs_id,bare_done,attempts,next_try_at,last_error,created_at) VALUES ('chat:legacy-v20','gone','["held"]',3,17,45,TRUE,4,NOW(),'retry',NOW())`)
	var backupTable, backupDDL string
	if err := db.sql.QueryRow(`SHOW CREATE TABLE ac16bak_fixture`).Scan(&backupTable, &backupDDL); err != nil {
		t.Fatal(err)
	}
	dsn := dbDSNForTest(t)
	for _, opts := range []OpenOptions{{LegacyHandoffPending: true}, {BlockLegacyMigration: true}} {
		if opened, err := OpenWithOptions(dsn, opts); err != ErrLegacyMigrationPending {
			if opened != nil {
				opened.Close()
			}
			t.Fatalf("guard: %v", err)
		}
		var saved string
		if err := db.sql.QueryRow(`SELECT request FROM gen_jobs WHERE job_id=?`, j.ID).Scan(&saved); err != nil || saved != request {
			t.Fatalf("legacy payload mutated: %q %v", saved, err)
		}
	}
	migrated, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	model, answer, found, err := migrated.SameRequestAnswer(src.Session, src.Turn, request, j.ID+1)
	if err != nil || !found || model != "actual" || answer != raw {
		t.Fatalf("reuse %s %s %t %v", model, answer, found, err)
	}
	if _, _, found, err = migrated.SameRequestAnswer(src.Session, src.Turn, request+" ", j.ID+1); err != nil || found {
		t.Fatalf("byte difference reused: %t %v", found, err)
	}
	items, err := migrated.ItemsOf([]int64{j.ID})
	if err != nil || len(items.Memories) != 2 || items.Memories[0].Imp != nil || items.Memories[1].Imp == nil || *items.Memories[1].Imp != 0 {
		t.Fatalf("importance: %+v %v", items.Memories, err)
	}
	var marker string
	if err := migrated.sql.QueryRow(`SELECT marker FROM ac16bak_fixture WHERE id=1`).Scan(&marker); err != nil || marker != "retained" {
		t.Fatalf("backup: %q %v", marker, err)
	}
	var afterDDL string
	if err := migrated.sql.QueryRow(`SHOW CREATE TABLE ac16bak_fixture`).Scan(&backupTable, &afterDDL); err != nil || afterDDL != backupDDL {
		t.Fatalf("backup structure changed: %v", err)
	}
	var stage, cursor, maximum, attempts int
	var held string
	if err := migrated.sql.QueryRow(`SELECT stage,last_obs_id,max_obs_id,held_json,attempts FROM pending_observation_scrubs`).Scan(&stage, &cursor, &maximum, &held, &attempts); err != nil || stage != 3 || cursor != 17 || maximum != 45 || held != `["held"]` || attempts != 4 {
		t.Fatalf("scrub cursor: %d %d %d %q %d %v", stage, cursor, maximum, held, attempts, err)
	}
	var plan string
	if err := migrated.sql.QueryRow(`EXPLAIN FORMAT=JSON SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id=?`, src.Session, src.Turn).Scan(&plan); err != nil || !strings.Contains(plan, "one_job_per_source") {
		t.Fatalf("EXPLAIN %s: %v", plan, err)
	}
	t.Logf("EXPLAIN %s", plan)
	var before, after time.Time
	if err := migrated.sql.QueryRow(`SELECT migrated_at FROM ac2_schema_meta`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	again, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if err := again.sql.QueryRow(`SELECT migrated_at FROM ac2_schema_meta`).Scan(&after); err != nil || !before.Equal(after) {
		t.Fatalf("repeated conversion %v %v %v", before, after, err)
	}
}

func TestV20InterruptedConverterResumesAfterPayloadMove(t *testing.T) {
	db := testDB(t)
	j, err := db.JobFor(memory.Source{Session: "chat:interrupted", Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"keep this"}]}`
	if _, err := db.SaveGeneration(j, Generation{Model: "actual", Request: "request", Response: raw, Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	legacyV20Fixture(t, db)
	v20Exec(t, db, `CREATE TRIGGER v20_interrupt BEFORE UPDATE ON memories FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='interrupt conversion'`)
	dsn := dbDSNForTest(t)
	if opened, err := Open(dsn); err == nil {
		opened.Close()
		t.Fatal("interruption was not detected")
	}
	var version int
	if err := db.sql.QueryRow(`SELECT schema_version FROM ac2_schema_meta`).Scan(&version); err != nil || version != 0 {
		t.Fatalf("incomplete migration stamp: %d %v", version, err)
	}
	var saved string
	if err := db.sql.QueryRow(`SELECT response FROM gen_job_payloads WHERE job_id=?`, j.ID).Scan(&saved); err != nil || saved != raw {
		t.Fatalf("partial payload: %q %v", saved, err)
	}
	if _, err := OpenWithOptions(dsn, OpenOptions{BlockLegacyMigration: true}); err != ErrLegacyMigrationPending {
		t.Fatalf("guard during partial migration: %v", err)
	}
	v20Exec(t, db, `DROP TRIGGER v20_interrupt`)
	converted, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer converted.Close()
	if err := converted.sql.QueryRow(`SELECT schema_version FROM ac2_schema_meta`).Scan(&version); err != nil || version != 20 {
		t.Fatalf("resume stamp: %d %v", version, err)
	}
	model, response, found, err := converted.SameRequestAnswer("chat:interrupted", 1, "request", j.ID+1)
	if err != nil || !found || model != "actual" || response != raw {
		t.Fatalf("resumed payload: %s %s %t %v", model, response, found, err)
	}
}

func TestV20TokenNullZeroAndRetry(t *testing.T) {
	db := testDB(t)
	j, err := db.JobFor(memory.Source{Session: "chat:tokens", Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	check := func(prompt, output sql.NullInt64) {
		t.Helper()
		var p, o sql.NullInt64
		if err := db.sql.QueryRow(`SELECT prompt_tokens,output_tokens FROM gen_jobs WHERE job_id=?`, j.ID).Scan(&p, &o); err != nil || p != prompt || o != output {
			t.Fatalf("usage %v %v want %v %v: %v", p, o, prompt, output, err)
		}
	}
	check(sql.NullInt64{}, sql.NullInt64{})
	zero, seven, three := 0, 7, 3
	j.PromptTokenDelta = &seven
	if err := db.FailJob(j, "m", "r", "", "retry", time.Now()); err != nil {
		t.Fatal(err)
	}
	check(sql.NullInt64{Int64: 7, Valid: true}, sql.NullInt64{})
	j.PromptTokenDelta, j.OutputTokenDelta = &three, &zero
	if err := db.KeepResponse(j, "m", "r", "", "{}"); err != nil {
		t.Fatal(err)
	}
	check(sql.NullInt64{Int64: 10, Valid: true}, sql.NullInt64{Valid: true})
}

// 2.2 B3: the prompt-cache counts add up over a job's calls and tell zero
// from not reported, by each of the four writes of a job's usage.
func TestJobCacheTokensStored(t *testing.T) {
	db := testDB(t)
	j, err := db.JobFor(memory.Source{Session: "chat:cachetokens", Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	set := func(read, write *int) { j.CacheReadTokenDelta, j.CacheWriteTokenDelta = read, write }
	check := func(step string, read, write sql.NullInt64) {
		t.Helper()
		var r, w, prompt sql.NullInt64
		if err := db.sql.QueryRow(`SELECT cache_read_tokens,cache_write_tokens,prompt_tokens FROM gen_jobs WHERE job_id=?`, j.ID).Scan(&r, &w, &prompt); err != nil || r != read || w != write || prompt.Valid {
			t.Fatalf("%s: read %v write %v prompt %v, want %v %v: %v", step, r, w, prompt, read, write, err)
		}
	}
	n := func(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: true} }
	zero, five, seven := 0, 5, 7
	check("new", sql.NullInt64{}, sql.NullInt64{})
	set(&zero, nil)
	if err := db.FailJob(j, "m", "r", "", "retry", time.Now()); err != nil {
		t.Fatal(err)
	}
	check("failed", n(0), sql.NullInt64{})
	set(&five, &seven)
	if err := db.KeepUnreadable(j, "m", "r", "", "broken", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	check("unreadable", n(5), n(7))
	if err := db.KeepResponse(j, "m", "r", "", "{}"); err != nil {
		t.Fatal(err)
	}
	check("received", n(10), n(14))
	set(nil, &zero)
	if _, err := db.SaveGeneration(j, Generation{Model: "m", Request: "r", Response: "{}"}); err != nil {
		t.Fatal(err)
	}
	check("done", n(10), n(14))
}

// A 2.0 or 2.1 database, whose jobs lack the counts (or, after an
// interrupted upgrade, one of them), opens and gets them; its jobs keep what
// they have and read as not reported.
func TestJobCacheTokensUpgradeExistingV20(t *testing.T) {
	old := testDB(t)
	j, err := old.JobFor(memory.Source{Session: "chat:upgrade", Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	seven := 7
	j.PromptTokenDelta = &seven
	if err := old.KeepResponse(j, "m", "r", "", "{}"); err != nil {
		t.Fatal(err)
	}
	for _, drop := range []string{
		`ALTER TABLE gen_jobs DROP COLUMN cache_read_tokens, DROP COLUMN cache_write_tokens, DROP COLUMN cache_model_mixed`,
		`ALTER TABLE gen_jobs DROP COLUMN cache_write_tokens`,
		`ALTER TABLE gen_jobs DROP COLUMN cache_model_mixed`,
		`DO 0`, // opened again as it is
	} {
		v20Exec(t, old, drop)
		db, err := Open(dbDSNForTest(t))
		if err != nil {
			t.Fatalf("%s: %v", drop, err)
		}
		var version, mixed int
		var prompt, read, write sql.NullInt64
		err = db.sql.QueryRow(`SELECT schema_version,prompt_tokens,cache_read_tokens,cache_write_tokens,cache_model_mixed FROM gen_jobs, ac2_schema_meta WHERE job_id=?`, j.ID).Scan(&version, &prompt, &read, &write, &mixed)
		db.Close()
		if err != nil || version != SchemaVersionV20 || prompt.Int64 != 7 || read.Valid || write.Valid || mixed != 0 {
			t.Fatalf("%s: version %d prompt %v cache %v %v mixed %d: %v", drop, version, prompt, read, write, mixed, err)
		}
	}
}

// 2.2 rc3: a job whose calls were made by two models keeps the last one's
// name and tells that its counts are of both, by each of the four writes.
func TestJobOfTwoModelsTellsItsCountsAreMixed(t *testing.T) {
	db := testDB(t)
	n := 5
	fail := func(j Job, model string) error { return db.FailJob(j, model, "r", "", "retry", time.Now()) }
	unreadable := func(j Job, model string) error {
		return db.KeepUnreadable(j, model, "r", "", "broken", nil, time.Now())
	}
	receive := func(j Job, model string) error { return db.KeepResponse(j, model, "r", "", "{}") }
	save := func(j Job, model string) error {
		_, err := db.SaveGeneration(j, Generation{Model: model, Request: "r", Response: "{}"})
		return err
	}
	type step struct {
		write func(Job, string) error
		model string
	}
	for i, tc := range []struct {
		name  string
		steps []step
		model string
		mixed bool
	}{
		{"one model", []step{{fail, "A"}, {unreadable, "A"}, {receive, "A"}, {save, "A"}}, "A", false},
		{"one model by another case", []step{{fail, "A"}, {save, " a "}}, "a", false},
		{"received from another", []step{{fail, "A"}, {receive, "B"}, {save, "B"}}, "B", true},
		{"unreadable from another", []step{{fail, "A"}, {unreadable, "B"}}, "B", true},
		{"failed with another", []step{{unreadable, "A"}, {fail, "B"}}, "B", true},
		{"stored from another", []step{{unreadable, "A"}, {save, "B"}}, "B", true},
		{"back to the first", []step{{fail, "A"}, {fail, "B"}, {save, "A"}}, "A", true},
		// a failure told after the answer came changes nothing of the job
		{"a late failure", []step{{receive, "A"}, {fail, "B"}}, "A", false},
	} {
		session := fmt.Sprintf("chat:models%d", i)
		j, err := db.JobFor(memory.Source{Session: session, Turn: 1})
		if err != nil {
			t.Fatal(err)
		}
		j.CacheReadTokenDelta, j.CacheWriteTokenDelta = &n, &n
		for _, s := range tc.steps {
			if err := s.write(j, s.model); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
		}
		use, err := db.CriticCacheUse(session)
		if err != nil || use.Jobs != 1 || use.DistinctModels != 1 || use.SingleModel != tc.model || use.HasMixedModel != tc.mixed {
			t.Fatalf("%s: %+v %v", tc.name, use, err)
		}
	}
}

func TestV20LegacyBackupSurvivesReset(t *testing.T) {
	db := testDB(t)
	v20Exec(t, db, `CREATE TABLE ac16bak_fixture(id INT PRIMARY KEY)`, `INSERT INTO ac16bak_fixture VALUES(1)`)
	if err := db.ResetData(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "ac16bak_fixture"); n != 1 {
		t.Fatalf("backup rows=%d", n)
	}
}

func TestV20FoldExtraMarks(t *testing.T) {
	db := testDB(t)
	src := memory.Source{Session: "chat:fold-legacy", Turn: 1}
	job, err := db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"ordinary"}],"boundaries":[{"what":"first secret","whose":"N1","hide_from":["N2"]},{"what":"second secret","whose":"N1","hide_from":["N2"]}],"closed":[{"ref":"M900","status":"completed","how":"finished a promise"}]}`
	parsed := parse(t, raw)
	folded, _ := memory.Fold(parsed, memory.Known{})
	if len(folded.Memories) != len(parsed.Memories)+3 {
		t.Fatalf("fixture did not produce Fold extras: %+v", folded)
	}
	if _, err := db.SaveGeneration(job, Generation{Response: raw, Output: folded}); err != nil {
		t.Fatal(err)
	}
	ids, err := db.ItemIDs(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	edited, deleted, held := ids["memories/1"], ids["memories/2"], ids["memories/3"]
	if _, err := db.sql.Exec(`UPDATE memories SET body='edited secret',detail=JSON_SET(detail,'$.body','edited secret') WHERE id=?`, edited[1:]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`DELETE FROM memories WHERE id=?`, deleted[1:]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`UPDATE memories SET hold='pin' WHERE id=?`, held[1:]); err != nil {
		t.Fatal(err)
	}
	legacyV20Fixture(t, db)
	converted, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer converted.Close()
	for _, want := range []struct {
		id, body, hold  string
		edited, deleted bool
	}{
		{edited, "first secret", "", true, false},
		{deleted, "second secret", "", false, true},
		{held, "finished a promise", "pin", false, false},
	} {
		var body, hold string
		var e, d bool
		if err := converted.sql.QueryRow(`SELECT JSON_VALUE(origin,'$.body'),hold,edited,deleted FROM memory_user_marks WHERE memory_id=?`, want.id[1:]).Scan(&body, &hold, &e, &d); err != nil || body != want.body || hold != want.hold || e != want.edited || d != want.deleted {
			t.Fatalf("mark %s: %q %q %t %t %v", want.id, body, hold, e, d, err)
		}
	}
}

func TestV20FoldExtraClosureWithHistoricalStanding(t *testing.T) {
	db := testDB(t)
	j, err := db.JobFor(memory.Source{Session: "chat:fold-standing", Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"ordinary"}],"closed":[{"ref":"M900","status":"fulfilled","how":"standing duty"},{"ref":"M901","status":"fulfilled","how":"one-time promise"}]}`
	out := parse(t, raw)
	known := memory.Known{Memories: []memory.KnownMemory{{ID: "M900", Memory: memory.Memory{Kind: "fact", Mode: "의무", Standing: true}}}}
	folded, _ := memory.Fold(out, known)
	if len(folded.Memories) != 2 || folded.Memories[1].ID != "cl2" {
		t.Fatalf("unexpected folded carrier: %+v", folded)
	}
	if _, err := db.SaveGeneration(j, Generation{Response: raw, Output: folded}); err != nil {
		t.Fatal(err)
	}
	ids, err := db.ItemIDs(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := ids["memories/1"]
	if _, err := db.sql.Exec(`UPDATE memories SET hold='pin',body='edited one-time promise',detail=JSON_SET(detail,'$.body','edited one-time promise') WHERE id=?`, id[1:]); err != nil {
		t.Fatal(err)
	}
	legacyV20Fixture(t, db)
	converted, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer converted.Close()
	var origin, hold string
	var edited bool
	if err := converted.sql.QueryRow(`SELECT JSON_VALUE(origin,'$.body'),hold,edited FROM memory_user_marks WHERE memory_id=?`, id[1:]).Scan(&origin, &hold, &edited); err != nil || origin != "one-time promise" || hold != "pin" || !edited {
		t.Fatalf("historical Fold mark: %q %q %t %v", origin, hold, edited, err)
	}
}

func TestV20FoldDuplicateAndScrubbedResponseStayUnbound(t *testing.T) {
	db := testDB(t)
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"ordinary"}],"boundaries":[{"what":"first secret","whose":"N1"},{"what":"second secret","whose":"N1"}]}`
	var jobs []int64
	for turn := 1; turn <= 2; turn++ {
		j, err := db.JobFor(memory.Source{Session: "chat:fold-unbound", Turn: turn})
		if err != nil {
			t.Fatal(err)
		}
		out, _ := memory.Fold(parse(t, raw), memory.Known{})
		if _, err := db.SaveGeneration(j, Generation{Response: raw, Output: out}); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, j.ID)
		if _, err := db.sql.Exec(`UPDATE memories SET hold='pin' WHERE job_id=?`, j.ID); err != nil {
			t.Fatal(err)
		}
	}
	legacyV20Fixture(t, db)
	if _, err := db.sql.Exec(`UPDATE gen_items SET temp_id='bd1' WHERE job_id=? AND arr='memories' AND pos=2`, jobs[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`UPDATE gen_jobs SET response=? WHERE job_id=?`, removedString(raw), jobs[1]); err != nil {
		t.Fatal(err)
	}
	converted, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer converted.Close()
	if n := count(t, converted, "memory_user_marks"); n != 0 {
		t.Fatalf("ambiguous or scrubbed response rebound %d marks", n)
	}
}

func TestV20CopiedPayloadIsIndependentlyScrubbed(t *testing.T) {
	db := testDB(t)
	parent := u2Session(t, db, "chat:payload-parent", "same input")
	child := u2Session(t, db, "chat:payload-child", "same input")
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"source memory","q":"source quote"}]}`
	j, _ := u2Save(t, db, parent, 0, raw)
	if _, err := db.ChatOperation("copy", parent.Key, child.Key, false); err != nil {
		t.Fatal(err)
	}
	ids, err := db.CurrentJobs([]memory.Source{turnSource(child, 0)})
	if err != nil || len(ids) != 1 || ids[0] == j.ID {
		t.Fatalf("copy jobs %v %v", ids, err)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := scrubJob(tx, j.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var p, c string
	if err := db.sql.QueryRow(`SELECT response FROM gen_job_payloads WHERE job_id=?`, j.ID).Scan(&p); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRow(`SELECT response FROM gen_job_payloads WHERE job_id=?`, ids[0]).Scan(&c); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p, removedMark) || c != raw {
		t.Fatalf("scrub payload ownership parent=%q child=%q", p, c)
	}
	if _, err := db.ChatOperation("delete", parent.Key, "", false); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM gen_job_payloads`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("payload count=%d %v", count, err)
	}
}

func TestV20PregnancyEpisodeDisclosureIsIndependent(t *testing.T) {
	db := testDB(t)
	var sources []memory.Source
	save := func(turn int, raw string) Items {
		t.Helper()
		src := memory.Source{Session: "chat:pregnancy-v20", Turn: turn}
		sources = append(sources, src)
		j, err := db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.SaveGeneration(j, Generation{Response: raw, Output: parse(t, raw)}); err != nil {
			t.Fatal(err)
		}
		it, err := db.ItemsOf([]int64{j.ID})
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	first := save(1, `{"entities":[{"id":"n1","name":"Ada","type":"person"},{"id":"n2","name":"Bob","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Ada is pregnant"}],"body_events":[{"kind":"pregnancy_confirmed","who":"n1","hide_from":{"who":"n2"}}]}`)
	who, viewer := first.Names[0].ID, first.Names[1].ID
	save(2, `{"memories":[{"id":"m1","kind":"fact","body":"time passes"}],"body_events":[{"kind":"pregnancy_ended","who":"`+who+`","outcome":"loss"}]}`)
	second := save(3, `{"memories":[{"id":"m1","kind":"fact","about":"`+who+`","body":"Ada is pregnant again"}],"body_events":[{"kind":"pregnancy_confirmed","who":"`+who+`","visibility":"public"}]}`)
	k, err := db.KnownFor(sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.BodyBoundaries) != 2 || k.BodyBoundaries[0].EpisodeID == "" || k.BodyBoundaries[0].EpisodeID == k.BodyBoundaries[1].EpisodeID {
		t.Fatalf("episode identities: %+v", k.BodyBoundaries)
	}
	book := NewAwarenessBook(k)
	if got := book.PersonKnowsRecord(viewer, first.Memories[0].ID, AwarenessPlacement{}); got.Status != HiddenOrUnaware {
		t.Fatalf("later disclosure cleared old pregnancy: %+v", got)
	}
	if got := book.PersonKnowsRecord(viewer, second.Memories[0].ID, AwarenessPlacement{}); got.Status == HiddenOrUnaware {
		t.Fatalf("public second pregnancy hidden: %+v", got)
	}
}

func TestV20CanonicalReferencesWithSameLongPrefix(t *testing.T) {
	db := testDB(t)
	prefix := strings.Repeat("가", 500)
	a, b := prefix+"A", prefix+"B"
	src := memory.Source{Session: "chat:wide-refs", Turn: 1}
	j, err := db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"one","about":"` + a + `","knows":[{"who":"` + a + `","ref":"` + b + `","part":"` + b + `"}],"hide_from":{"who":"` + b + `"}},{"ref":"` + a + `","q":"first reference"},{"ref":"` + b + `","q":"second reference"}],"links":[{"from":"` + a + `","to":"` + b + `","rel":"related"}],"body_events":[{"kind":"profile","who":"` + a + `","sex":"female"}]}`
	if _, err := db.SaveGeneration(j, Generation{Response: raw, Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	it, err := db.ItemsOf([]int64{j.ID})
	if err != nil || len(it.Memories) != 1 || it.Memories[0].About != a || len(it.Awareness) != 2 || it.Awareness[0].Who != a || it.Awareness[0].Ref != b || it.Awareness[0].Part != b || it.Awareness[1].Who != b || len(it.Links) != 1 || it.Links[0].From != a || it.Links[0].To != b {
		t.Fatalf("long references were merged/truncated: %+v %v", it, err)
	}
	if len(it.Mentions) != 2 || it.Mentions[0].Target != a || it.Mentions[1].Target != b {
		t.Fatalf("canonical mentions: %+v", it.Mentions)
	}
	var who string
	if err := db.sql.QueryRow(`SELECT JSON_VALUE(detail,'$.who') FROM body_events WHERE job_id=?`, j.ID).Scan(&who); err != nil || who != a {
		t.Fatalf("body detail: %q %v", who, err)
	}
}
