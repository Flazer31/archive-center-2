package store

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"regexp"
	"strings"
)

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
		// raw_observations is not copied: the 1.6 schema never changes its
		// rows, it is the largest table (issue #1), and a permanent copy
		// would keep the dropped replies the raw observation scrub and
		// pruning clear from it.
		if n != "ac2_schema" && n != "raw_observations" && !backupName.MatchString(n) {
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
	// roll back while the schema lock is still held, then release it
	failTx := func(e error) (func(), error) { _ = tx.Rollback(); return fail(e) }
	log.Printf("[시작] DB 1.6 이전 백업: 테이블 %d개", len(tables))
	// The server copies each table (same column types, VECTOR included) in
	// this one transaction; the marker commits with the copies.
	for _, n := range tables {
		if _, err = tx.Exec("INSERT INTO " + quote16("ac16bak_"+n) + " SELECT * FROM " + quote16(n)); err != nil {
			return failTx(err)
		}
	}

	if _, err = tx.Exec(`UPDATE ac2_schema SET backup_done=TRUE WHERE version=16`); err != nil {
		return failTx(err)
	}
	if err = tx.Commit(); err != nil {
		return failTx(err)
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

func quote16(n string) string { return "\x60" + strings.ReplaceAll(n, "\x60", "\x60\x60") + "\x60" }
