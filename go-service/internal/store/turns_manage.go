package store

import (
	"database/sql"
	"encoding/json"
	"time"

	"archivecenter2/goservice/internal/memory"
)

// RemakeGeneration retires the source's job and grants the same turn a new
// job. Source text and revision identity stay intact. The retired job and
// its unbound rows remain history, outside CurrentJobs; anchored IDs carry
// forward when the new revision is applied. The new job uses the usual
// generation, received-answer recovery and retry path. The grant is the
// user's own from then on, also of a turn the cold start had asked for.
func (d *DB) RemakeGeneration(src memory.Source) error { return d.remake(src, grantRemake) }

// RemakeColdStart is RemakeGeneration asked by the cold start, for a turn
// whose calls are used up.
func (d *DB) RemakeColdStart(src memory.Source) error { return d.remake(src, grantColdStart) }

func (d *DB) remake(src memory.Source, origin string) error {
	defer d.invalidateKnown() // after the commit
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var old int64
	err = tx.QueryRow(`SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=? FOR UPDATE`, src.Session, src.Turn, src.Key()).Scan(&old)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		if _, err = tx.Exec(`UPDATE gen_jobs SET source_key=CONCAT('remade:',job_id) WHERE job_id=?`, old); err != nil {
			return err
		}
	}
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO gen_jobs (session_key,turn_id,source_key,source,state,created_at,parent_job) VALUES (?,?,?,?,'requested',?,?)`, src.Session, src.Turn, src.Key(), string(b), time.Now().UTC(), nullableParent(old)); err != nil {
		return err
	}
	if err = putGrant(tx, src.Session, src, origin); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO memory_revisions(job_id,parent_job,operation) SELECT job_id,parent_job,'retract' FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=?`, src.Session, src.Turn, src.Key()); err != nil {
		return err
	}
	if err := scrubLTMJob(tx, old, nil); err != nil {
		return err
	}
	return tx.Commit()
}

// SourceJobState reads without creating a job (unlike JobFor).
func (d *DB) SourceJobState(src memory.Source) (string, error) {
	var state string
	err := d.sql.QueryRow(`SELECT state FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=?`, src.Session, src.Turn, src.Key()).Scan(&state)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return state, err
}

func nullableParent(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}
