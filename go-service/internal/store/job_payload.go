package store

import (
	"database/sql"
	"strings"
)

// A payload belongs to exactly one job. Creating and changing it uses the same
// transaction as the job state, and deleting the job cascades to its payload.
func ensureJobPayload(tx *sql.Tx, job int64) error {
	_, err := tx.Exec(`INSERT INTO gen_job_payloads(job_id) SELECT job_id FROM gen_jobs WHERE job_id=? ON DUPLICATE KEY UPDATE job_id=VALUES(job_id)`, job)
	return err
}

// updateJobPayload runs an update that gives the job this model; its usage
// is added to what the job's earlier calls used.
func (d *DB) updateJobPayload(job Job, model, query string, args ...any) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = ensureJobPayload(tx, job.ID); err != nil {
		return err
	}
	was, err := jobModel(tx, job.ID)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(query, args...); err != nil {
		return err
	}
	if err = markMixedModel(tx, job.ID, was, model); err != nil {
		return err
	}
	if err = d.scrubLateJob(tx, job); err != nil {
		return err
	}
	return tx.Commit()
}

// jobModel is the model of the job's last call; "" = none yet, or no such job.
func jobModel(tx *sql.Tx, job int64) (string, error) {
	var model string
	err := tx.QueryRow(`SELECT model FROM gen_jobs WHERE job_id=? FOR UPDATE`, job).Scan(&model)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return model, err
}

// markMixedModel notes that the job's usage is of more than one model (2.2):
// it was made by another one than the one just written, whose name alone the
// row keeps. A row the update did not touch still has its old name and stays.
func markMixedModel(tx *sql.Tx, job int64, was, model string) error {
	was, model = strings.TrimSpace(was), strings.TrimSpace(model)
	if was == "" || model == "" || strings.EqualFold(was, model) {
		return nil
	}
	_, err := tx.Exec(`UPDATE gen_jobs SET cache_model_mixed=1 WHERE job_id=? AND TRIM(model)=?`, job, model)
	return err
}

func copyJobPayload(tx *sql.Tx, old, copied int64) error {
	_, err := tx.Exec(`INSERT INTO gen_job_payloads(job_id,request,read_items,response,unread_answers,notes)
		SELECT ?,request,read_items,response,unread_answers,notes FROM gen_job_payloads WHERE job_id=?`, copied, old)
	return err
}
