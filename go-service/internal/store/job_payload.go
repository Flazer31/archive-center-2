package store

import "database/sql"

// A payload belongs to exactly one job. Creating and changing it uses the same
// transaction as the job state, and deleting the job cascades to its payload.
func ensureJobPayload(tx *sql.Tx, job int64) error {
	_, err := tx.Exec(`INSERT INTO gen_job_payloads(job_id) SELECT job_id FROM gen_jobs WHERE job_id=? ON DUPLICATE KEY UPDATE job_id=VALUES(job_id)`, job)
	return err
}

func (d *DB) updateJobPayload(job Job, query string, args ...any) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = ensureJobPayload(tx, job.ID); err != nil {
		return err
	}
	if _, err = tx.Exec(query, args...); err != nil {
		return err
	}
	if err = d.scrubLateJob(tx, job); err != nil {
		return err
	}
	return tx.Commit()
}

func copyJobPayload(tx *sql.Tx, old, copied int64) error {
	_, err := tx.Exec(`INSERT INTO gen_job_payloads(job_id,request,read_items,response,unread_answers,notes)
		SELECT ?,request,read_items,response,unread_answers,notes FROM gen_job_payloads WHERE job_id=?`, copied, old)
	return err
}
