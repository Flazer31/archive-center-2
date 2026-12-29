package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
)

var legacyBackupIdentifier = regexp.MustCompile(`^ac16bak_[A-Za-z0-9_]+$`)

const storageCleanupNotice = "Clearing completed requests disables SameRequestAnswer reuse for those jobs. Physical disk reclamation depends on InnoDB file-per-table and table rebuilding or defragmentation."

type StorageInspection struct {
	LegacyBackupTables    []string `json:"legacy_backup_tables"`
	CompletedRequests     int      `json:"completed_requests"`
	CompletedRequestBytes int64    `json:"completed_request_bytes"`
	Notice                string   `json:"notice"`
}

type BackupDropOutcome struct {
	Table   string `json:"table"`
	Dropped bool   `json:"dropped"`
	Error   string `json:"error,omitempty"`
}

type StorageCleanup struct {
	LegacyBackups     bool `json:"legacy_backups"`
	CompletedRequests bool `json:"completed_requests"`
}

type StorageCleanupResult struct {
	Backups                  []BackupDropOutcome `json:"backups"`
	CompletedRequestsCleared int                 `json:"completed_requests_cleared"`
	CompletedRequestsError   string              `json:"completed_requests_error,omitempty"`
	Notice                   string              `json:"notice"`
}

func (d *DB) legacyBackupTables(ctx context.Context) ([]string, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema=DATABASE() AND table_type='BASE TABLE' ORDER BY BINARY table_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := []string{}
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		if legacyBackupIdentifier.MatchString(table) {
			tables = append(tables, table)
		}
	}
	return tables, rows.Err()
}

const completedRequestFilter = `j.state='done' AND (p.request IS NOT NULL OR j.request_sha256 IS NOT NULL)`
const completedRequestRows = ` FROM gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id
	WHERE ` + completedRequestFilter

const completedRequestBatchSize = 500

func (d *DB) InspectStorage(ctx context.Context) (StorageInspection, error) {
	out := StorageInspection{Notice: storageCleanupNotice}
	tables, err := d.legacyBackupTables(ctx)
	if err != nil {
		return out, err
	}
	out.LegacyBackupTables = tables
	rows, err := d.sql.QueryContext(ctx, `SELECT COUNT(*), COALESCE(SUM(OCTET_LENGTH(p.request)),0)`+completedRequestRows)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	if rows.Next() {
		err = rows.Scan(&out.CompletedRequests, &out.CompletedRequestBytes)
		if err != nil {
			return out, err
		}
	}
	return out, rows.Err()
}

func (d *DB) CleanupStorage(ctx context.Context, choice StorageCleanup) (StorageCleanupResult, error) {
	out := StorageCleanupResult{Backups: []BackupDropOutcome{}, Notice: storageCleanupNotice}
	if choice.LegacyBackups {
		tables, err := d.legacyBackupTables(ctx)
		if err != nil {
			return out, err
		}
		conn, err := d.sql.Conn(ctx)
		if err != nil {
			return out, err
		}
		for _, table := range tables {
			_, err := conn.ExecContext(ctx, "DROP TABLE "+quote16(table))
			item := BackupDropOutcome{Table: table, Dropped: err == nil}
			if err != nil {
				item.Error = err.Error()
			}
			out.Backups = append(out.Backups, item)
		}
		conn.Close()
	}
	if choice.CompletedRequests {
		count, err := d.clearCompletedRequests(ctx)
		out.CompletedRequestsCleared = count
		if err != nil {
			out.CompletedRequestsError = err.Error()
		}
	}
	return out, nil
}

func (d *DB) clearCompletedRequests(ctx context.Context) (int, error) {
	var after int64
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		count, next, err := d.clearCompletedRequestBatch(ctx, after)
		if err != nil {
			return total, err
		}
		total += count
		if next == 0 {
			return total, nil
		}
		after = next
	}
}

func (d *DB) clearCompletedRequestBatch(ctx context.Context, after int64) (int, int64, error) {
	// Materialize candidate IDs in a nonlocking read before locking their
	// rows by primary key. A locking scan can lock rows it later filters out.
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT batch.job_id, COALESCE(p.job_id IS NOT NULL AND `+completedRequestFilter+`, FALSE)
		FROM (
			SELECT j.job_id FROM gen_jobs j FORCE INDEX (PRIMARY)
			STRAIGHT_JOIN gen_job_payloads p ON p.job_id=j.job_id
			WHERE j.job_id>? AND `+completedRequestFilter+` ORDER BY j.job_id LIMIT ?
		) batch
		LEFT JOIN gen_jobs j ON j.job_id=batch.job_id
		LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id
		ORDER BY batch.job_id FOR UPDATE`, after, completedRequestBatchSize)
	if err != nil {
		return 0, 0, err
	}
	var jobs []int64
	var last int64
	selected := 0
	for rows.Next() {
		var eligible bool
		if err := rows.Scan(&last, &eligible); err != nil {
			rows.Close()
			return 0, 0, err
		}
		selected++
		if eligible {
			jobs = append(jobs, last)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, job := range jobs {
		_, err := tx.ExecContext(ctx, `UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id
			SET p.request=NULL, j.request_sha256=NULL WHERE j.job_id=? AND j.state='done'`, job)
		if err != nil {
			return 0, 0, fmt.Errorf("clear completed request %d: %w", job, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	// Advance past every candidate, including jobs changed by another cleanup.
	if selected < completedRequestBatchSize {
		last = 0
	}
	return len(jobs), last, nil
}
