package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

const schemaVersion = 16

// prepare16 serializes opens, then makes a consistent in-database backup before
// changing any legacy table. The completion marker commits with the data copy;
// an interrupted copy is rolled back and the same empty backup tables reused.
func prepare16(db *sql.DB) (func(), error) {
	c, err := db.Conn(context.Background())
	if err != nil {
		return nil, err
	}
	unlock := func() {
		c.ExecContext(context.Background(), `DO RELEASE_LOCK(CONCAT(DATABASE(),':ac2-schema'))`)
		c.Close()
	}
	var locked int
	if err = c.QueryRowContext(context.Background(), `SELECT GET_LOCK(CONCAT(DATABASE(),':ac2-schema'),60)`).Scan(&locked); err != nil || locked != 1 {
		c.Close()
		return nil, fmt.Errorf("schema migration lock unavailable")
	}
	fail := func(e error) (func(), error) { unlock(); return nil, e }
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS ac2_schema (version INT PRIMARY KEY, backup_done BOOL NOT NULL DEFAULT FALSE, complete BOOL NOT NULL DEFAULT FALSE)`); err != nil {
		return fail(err)
	}
	if _, err = db.Exec(`INSERT IGNORE INTO ac2_schema(version) VALUES (16)`); err != nil {
		return fail(err)
	}
	var backed bool
	if err = db.QueryRow(`SELECT backup_done FROM ac2_schema WHERE version=16`).Scan(&backed); err != nil {
		return fail(err)
	}
	if backed {
		return unlock, nil
	}
	rows, err := db.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE() AND table_type='BASE TABLE' ORDER BY table_name`)
	if err != nil {
		return fail(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return fail(err)
		}
		if n != "ac2_schema" && !backupName.MatchString(n) {
			tables = append(tables, n)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fail(err)
	}
	for _, n := range tables {
		if _, err = db.Exec("CREATE TABLE IF NOT EXISTS " + quote16("ac16bak_"+n) + " LIKE " + quote16(n)); err != nil {
			return fail(err)
		}
	}
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	reader, err := db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fail(err)
	}
	defer reader.Rollback()
	for _, n := range tables {
		if err = copyBackup16(reader, tx, n); err != nil {
			return fail(err)
		}
	}

	if _, err = tx.Exec(`UPDATE ac2_schema SET backup_done=TRUE WHERE version=16`); err != nil {
		return fail(err)
	}
	if err = tx.Commit(); err != nil {
		return fail(err)
	}
	return unlock, nil
}

var backupName = regexp.MustCompile(`^ac16bak_`)

var schema16 = []string{
	`ALTER TABLE gen_jobs ADD COLUMN IF NOT EXISTS parent_job BIGINT NULL`,
	`ALTER TABLE memories ADD COLUMN IF NOT EXISTS origin_job BIGINT NULL`,
	`CREATE TABLE IF NOT EXISTS memory_user_marks (memory_id BIGINT PRIMARY KEY, session_key VARCHAR(191) NOT NULL, origin LONGTEXT NOT NULL, origin_key CHAR(64) NOT NULL, turn_id INT NOT NULL, edited BOOL NOT NULL DEFAULT FALSE, deleted BOOL NOT NULL DEFAULT FALSE, hold VARCHAR(8) NOT NULL DEFAULT '', KEY by_session(session_key)) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`CREATE TABLE IF NOT EXISTS memory_revisions (write_seq BIGINT AUTO_INCREMENT PRIMARY KEY, job_id BIGINT NOT NULL, parent_job BIGINT NULL, operation VARCHAR(16) NOT NULL, KEY by_job(job_id)) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
	`ALTER TABLE scenes ADD COLUMN IF NOT EXISTS detail LONGTEXT NULL`,
	`ALTER TABLE scenes ADD COLUMN IF NOT EXISTS origin_job BIGINT NULL`,
}

func finish16(db *sql.DB) error {
	var complete bool
	if err := db.QueryRow(`SELECT complete FROM ac2_schema WHERE version=16`).Scan(&complete); err != nil {
		return err
	}
	if complete {
		return nil
	}
	for _, q := range schema16 {
		if _, e := db.Exec(q); e != nil {
			return fmt.Errorf("schema 1.6: %w", e)
		}
	}
	if err := migrateMarks16(db); err != nil {
		return fmt.Errorf("schema 1.6 user bindings: %w", err)
	}
	_, err := db.Exec(`UPDATE ac2_schema SET complete=TRUE WHERE version=16`)
	return err
}

// MigrationVectors separates backup inventory, compatible cache entries and
// actual active-memory reuse. A cache entry alone is not a reused memory.
type MigrationVectors struct{ Original, Compatible, Reused, ManualRebuild int }

func (d *DB) MigrationVectorCounts() (MigrationVectors, error) {
	var out MigrationVectors
	rows, e := d.sql.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE()`)
	if e != nil {
		return out, e
	}
	var tables []string
	backups := map[string]bool{}
	for rows.Next() {
		var n string
		if e = rows.Scan(&n); e != nil {
			rows.Close()
			return out, e
		}
		if vector16.MatchString(n) {
			tables = append(tables, n)
		}
		if strings.HasPrefix(n, "ac16bak_") && vector16.MatchString(strings.TrimPrefix(n, "ac16bak_")) {
			backups[strings.TrimPrefix(n, "ac16bak_")] = true
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	live, e := d.liveMemoryHashes16()
	if e != nil {
		return out, e
	}
	covered := map[string]bool{}
	for _, n := range tables {
		var dim, total int
		fmt.Sscanf(n, "embedding_vectors_%d", &dim)
		if backups[n] {
			if e = d.sql.QueryRow("SELECT COUNT(*) FROM " + quote16("ac16bak_"+n)).Scan(&total); e != nil {
				return out, e
			}
		}
		compatible := fmt.Sprintf("SELECT v.text_hash FROM %s v JOIN embedding_models em ON em.model=v.model AND em.dim=%d WHERE OCTET_LENGTH(v.`vector`)=%d AND v.text_hash REGEXP '^[0-9a-f]{64}$'", quote16(n), dim, dim*4)
		e = d.each(compatible, nil, func(rows *sql.Rows) error {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			out.Compatible++
			covered[h] = true
			if live[h] > 0 {
				out.Reused++
			}
			return nil
		})
		if e != nil {
			return out, e
		}
		out.Original += total
	}
	for n := range backups {
		found := false
		for _, table := range tables {
			found = found || n == table
		}
		if !found {
			var total int
			if e = d.sql.QueryRow("SELECT COUNT(*) FROM " + quote16("ac16bak_"+n)).Scan(&total); e != nil {
				return out, e
			}
			out.Original += total
		}
	}
	for h, n := range live {
		if !covered[h] {
			out.ManualRebuild += n
		}
	}
	return out, nil
}

// liveMemoryHashes16 counts the doc hashes of the memories the chats read now:
// the done job of each active turn's current source, as jobsForSources selects
// it. Superseded rerolls and retired remakes keep their own source keys and are
// excluded. A job of a chat with no stored session falls back to "not remade".
func (d *DB) liveMemoryHashes16() (map[string]int, error) {
	var sessions []string
	if err := d.each(`SELECT DISTINCT session_key FROM gen_jobs WHERE state='done'`, nil, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		sessions = append(sessions, s)
		return nil
	}); err != nil {
		return nil, err
	}
	var jobs []int64
	var unknown []any
	for _, key := range sessions {
		s, ok, err := d.LoadSession(key)
		if err != nil {
			return nil, err
		}
		if !ok {
			unknown = append(unknown, key)
			continue
		}
		var sources []memory.Source
		for _, t := range s.ActiveTurns() {
			sources = append(sources, memory.SourceOf(s.Key, t))
		}
		ids, err := d.jobsForSources(sources)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if id != 0 {
				jobs = append(jobs, id)
			}
		}
	}
	out := map[string]int{}
	add := func(rows *sql.Rows) error {
		var h string
		if err := rows.Scan(&h); err != nil {
			return err
		}
		out[h]++
		return nil
	}
	for start := 0; start < len(jobs); start += 500 {
		in, args := inJobs(jobs[start:min(start+500, len(jobs))])
		if err := d.each(`SELECT COALESCE(doc_hash,'') FROM memories WHERE job_id IN `+in, args, add); err != nil {
			return nil, err
		}
	}
	for start := 0; start < len(unknown); start += 500 {
		part := unknown[start:min(start+500, len(unknown))]
		in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ")"
		if err := d.each(`SELECT COALESCE(m.doc_hash,'') FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE g.state='done' AND g.source_key NOT LIKE 'remade:%' AND g.session_key IN `+in, part, add); err != nil {
			return nil, err
		}
	}
	return out, nil
}

var vector16 = regexp.MustCompile(`^embedding_vectors_[0-9]+$`)

func quote16(n string) string { return "\x60" + strings.ReplaceAll(n, "\x60", "\x60\x60") + "\x60" }
func copyBackup16(reader, writer *sql.Tx, n string) error {
	rows, err := reader.Query("SELECT * FROM " + quote16(n))
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	valuesSQL := make([]string, len(cols))
	for i, col := range cols {
		valuesSQL[i] = "?"
		// Legacy VECTOR columns validate raw float32 bytes. Match the
		// binary transport used by SaveEmbeddings, independent of charset.
		if vector16.MatchString(n) && col == "vector" {
			valuesSQL[i] = "CAST(? AS BINARY)"
		}
	}
	query := "INSERT INTO " + quote16("ac16bak_"+n) + " VALUES (" + strings.Join(valuesSQL, ",") + ")"
	stmt, err := writer.Prepare(query)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for rows.Next() {
		values := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		if err = rows.Scan(dest...); err != nil {
			return err
		}
		if _, err = stmt.Exec(values...); err != nil {
			return err
		}
	}
	return rows.Err()
}
