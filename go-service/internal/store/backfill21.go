package store

import (
	"context"
	"database/sql"
	"time"

	"archivecenter2/goservice/internal/memory"
)

// SourceJobs reads every job of a chat by the source it reads: its state, how
// far its calls went and the notes kept with it (none once done). The answer
// comes only with an unreadable job, which may read now. It creates no job
// (unlike JobFor); a job retired by a remake is under no source of a turn.
func (d *DB) SourceJobs(session string) (map[string]Job, error) {
	out := map[string]Job{}
	err := d.each(`SELECT j.job_id, j.turn_id, j.source_key, j.state, j.attempts, j.next_at, COALESCE(p.notes,''), IF(j.state='unreadable',COALESCE(p.response,''),'')
		FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id AND j.state<>'done' WHERE j.session_key=?`, []any{session}, func(rows *sql.Rows) error {
		j := Job{Session: session}
		var next sql.NullTime
		if err := rows.Scan(&j.ID, &j.Turn, &j.SourceKey, &j.State, &j.Attempts, &next, &j.Notes, &j.Response); err != nil {
			return err
		}
		if next.Valid {
			j.NextAt = next.Time
		}
		out[j.SourceKey] = j
		return nil
	})
	return out, err
}

// Who asked for a turn (gen_grants.origin). A grant stored before the column
// was there has none: its asker is not known, so it is kept as the user's.
const (
	grantColdStart = "coldstart" // the cold start; its cancel drops these alone
	grantRemake    = "remake"    // the user, to make the turn again
	grantRetry     = "hud"       // the user, to retry the turn by itself
)

// putGrant asks for a turn's text as it is now. A turn asked for again gets
// its new asker, but the cold start takes no grant over: one the user asked
// for, or whose asker is not known, stays as it is.
func putGrant(tx *sql.Tx, session string, src memory.Source, origin string) error {
	return putGrantContext(context.Background(), tx, session, src, origin)
}

func putGrantContext(ctx context.Context, tx *sql.Tx, session string, src memory.Source, origin string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO gen_grants (session_key, turn_id, source_key, created_at, origin) VALUES (?,?,?,?,?)
		ON DUPLICATE KEY UPDATE source_key=VALUES(source_key), created_at=VALUES(created_at), origin=IF(VALUES(origin)=?, origin, VALUES(origin))`,
		session, src.Turn, src.Key(), time.Now().UTC(), origin, grantColdStart)
	return err
}

// GrantColdStart records the turns of a chat the cold start asks for: all of
// them or none.
func (d *DB) GrantColdStart(session string, srcs []memory.Source) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, src := range srcs {
		if err := putGrant(tx, session, src, grantColdStart); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DropColdStartGrants drops the turns of a chat the cold start asked for,
// except those keep holds back, all in one transaction, and answers how many.
// The grants are locked while they are judged, so one the user asks for
// meanwhile is not dropped by its earlier asker.
func (d *DB) DropColdStartGrants(session string, keep func(turn int) bool) (int, error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var drop []int
	if err := eachOn(tx, `SELECT turn_id FROM gen_grants WHERE session_key=? AND origin=? FOR UPDATE`, []any{session, grantColdStart}, func(rows *sql.Rows) error {
		var turn int
		if err := rows.Scan(&turn); err != nil {
			return err
		}
		if !keep(turn) {
			drop = append(drop, turn)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	for _, turn := range drop {
		if _, err := tx.Exec(`DELETE FROM gen_grants WHERE session_key=? AND turn_id=?`, session, turn); err != nil {
			return 0, err
		}
	}
	return len(drop), tx.Commit()
}
