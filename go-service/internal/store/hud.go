package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"archivecenter2/goservice/internal/memory"
)

// HUDSettings shares the existing backend settings table. It never changes
// generation, capture or delivery settings.
type HUDSettings struct {
	Enabled bool `json:"enabled"`
	Compact bool `json:"compact"`
	// the cache guard's warning on the HUD; a row saved without it means on
	CacheWarnings bool `json:"cache_warnings"`
}

func (d *DB) HUDSettings() (HUDSettings, error) {
	v := HUDSettings{Enabled: true, Compact: true, CacheWarnings: true}
	var raw string
	err := d.sql.QueryRow(`SELECT value FROM settings WHERE name='hud'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	err = json.Unmarshal([]byte(raw), &v)
	return v, err
}

func (d *DB) SetHUDSettings(v HUDSettings) error {
	b, _ := json.Marshal(v)
	_, err := d.sql.Exec(`INSERT INTO settings (name,value) VALUES ('hud',?) ON DUPLICATE KEY UPDATE value=VALUES(value)`, string(b))
	return err
}

// HUDJob reads only the current source's scalar diagnostics, never the model
// request, response or keys. No job is created by a HUD read.
type HUDJob struct {
	State                     string
	Attempts, Made            int
	NextAt, CreatedAt, DoneAt *time.Time
	Reason                    string
}

func (d *DB) HUDSource(t memory.ScopedTurn) (memory.Source, error) {
	_, src, err := d.turnJobs(t) // same inherited/own owner as delivery
	return src, err
}

func (d *DB) HUDJob(src memory.Source) (HUDJob, error) {
	var j HUDJob
	var next, created, done sql.NullTime
	var notes sql.NullString
	err := d.sql.QueryRow(`SELECT state, attempts, next_at, created_at, done_at, notes,
		(SELECT COUNT(*) FROM memories m WHERE m.job_id=j.job_id)
		FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id AND j.state IN ('failed','unreadable') WHERE session_key=? AND turn_id=? AND source_key=?`, src.Session, src.Turn, src.Key()).Scan(&j.State, &j.Attempts, &next, &created, &done, &notes, &j.Made)
	if errors.Is(err, sql.ErrNoRows) {
		return j, nil
	}
	if err != nil {
		return j, err
	}
	if next.Valid {
		j.NextAt = &next.Time
	}
	if created.Valid {
		j.CreatedAt = &created.Time
	}
	if done.Valid {
		j.DoneAt = &done.Time
	}
	if j.State == "failed" || j.State == "unreadable" {
		var list []string
		if json.Unmarshal([]byte(notes.String), &list) == nil && len(list) > 0 {
			j.Reason = list[0]
		}
	}
	return j, nil
}

// CriticCacheUse is what the memory calls of a chat told of the prompt cache.
type CriticCacheUse struct {
	Read, Write, Prompt int64
	ReadMissing         bool   // a job told no read count: Read is only the others'
	Output              *int64 // nil = no job told it
	Jobs                int64
	// How many models made those jobs (jobs that name none count as one
	// more), and the model's name when it was one named model.
	DistinctModels int
	SingleModel    string
	// One of the jobs changed its model between its calls: its counts are of
	// both, its name only the last one's.
	HasMixedModel bool
}

// CriticCacheUse adds up the chat's jobs whose provider reported a cache
// count; the prompt and output tokens are those same jobs'.
func (d *DB) CriticCacheUse(session string) (CriticCacheUse, error) {
	var u CriticCacheUse
	var output sql.NullInt64
	var model sql.NullString
	var unnamed int
	err := d.sql.QueryRow(`SELECT COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0), COALESCE(SUM(prompt_tokens),0), SUM(output_tokens), COUNT(*),
		COUNT(DISTINCT NULLIF(TRIM(model),'')), MAX(NULLIF(TRIM(model),'')), COALESCE(MAX(TRIM(model)=''),0), COALESCE(MAX(cache_model_mixed),0)<>0, COALESCE(MAX(cache_read_tokens IS NULL),0)<>0 FROM gen_jobs
		WHERE session_key=? AND (cache_read_tokens IS NOT NULL OR cache_write_tokens IS NOT NULL)`, session).
		Scan(&u.Read, &u.Write, &u.Prompt, &output, &u.Jobs, &u.DistinctModels, &model, &unnamed, &u.HasMixedModel, &u.ReadMissing)
	if output.Valid {
		u.Output = &output.Int64
	}
	u.DistinctModels += unnamed
	if u.DistinctModels == 1 {
		u.SingleModel = model.String
	}
	return u, err
}

// RearmHUDTurn is the turn-scoped form of RearmFailedJobs. The worker invokes
// it between runs, so it cannot reset the attempt of an in-flight call. The
// retry is the user's own asking: whoever asked for the turn before, a cancel
// of the cold start leaves it from here on.
func (d *DB) RearmHUDTurn(src memory.Source) error {
	return d.RearmHUDTurnContext(context.Background(), src)
}

func (d *DB) RearmHUDTurnContext(ctx context.Context, src memory.Source) error {
	_, err := againOnConflict(func() (struct{}, error) { return struct{}{}, d.rearmHUDTurn(ctx, src) })
	return err
}

func (d *DB) rearmHUDTurn(ctx context.Context, src memory.Source) error {
	defer d.invalidateKnown() // after the commit
	// a turn the chat has not gone on past is made only while it is asked
	// for, and a cancel may have taken that back before this retry
	var ask int
	if err := d.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM logical_turns t JOIN gen_jobs j ON j.session_key=t.session_key AND j.turn_id=t.turn_id
		WHERE t.session_key=? AND t.turn_id=? AND NOT t.confirmed AND NOT t.inactive AND NOT t.greeting AND NOT t.off
		AND j.source_key=? AND j.state<>'done'`, src.Session, src.Turn, src.Key()).Scan(&ask); err != nil {
		return err
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE gen_jobs SET attempts=0, next_at=NULL WHERE session_key=? AND turn_id=? AND source_key=? AND state IN ('requested','failed','unreadable') AND attempts>0`, src.Session, src.Turn, src.Key()); err != nil {
		return err
	}
	if ask > 0 {
		err = putGrantContext(ctx, tx, src.Session, src, grantRetry)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE gen_grants SET origin=? WHERE session_key=? AND turn_id=?`, grantRetry, src.Session, src.Turn)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

type HUDNotice struct {
	ID     int64  `json:"id"`
	Turn   int    `json:"turn"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

type HUDJobSource struct {
	Turn   int
	Source string
}

func (d *DB) HUDJobSources(jobs []int64) ([]HUDJobSource, error) {
	return d.HUDJobSourcesContext(context.Background(), jobs)
}

func (d *DB) HUDJobSourcesContext(ctx context.Context, jobs []int64) ([]HUDJobSource, error) {
	out := []HUDJobSource{}
	err := inJobChunks(jobs, func(in string, args []any) error {
		return eachOnContext(ctx, d.sql, `SELECT turn_id,source_key FROM gen_jobs WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
			var s HUDJobSource
			if err := rows.Scan(&s.Turn, &s.Source); err != nil {
				return err
			}
			out = append(out, s)
			return nil
		})
	})
	return out, err
}

// HUDVectors checks scalar/vector-cache evidence after a backend restart,
// without reading memory bodies or treating a saved job as an indexed job.
func (d *DB) HUDVectors(src memory.Source, model string) (ready, total int, err error) {
	hashes := []string{}
	query := `SELECT m.doc_hash FROM memories m JOIN gen_jobs j ON j.job_id=m.job_id WHERE j.session_key=? AND j.turn_id=? AND j.source_key=?`
	args := []any{src.Session, src.Turn, src.Key()}
	if strings.HasPrefix(model, "space:") {
		query = `SELECT COALESCE(l.doc_hash,'') FROM memories m JOIN gen_jobs j ON j.job_id=m.job_id
			LEFT JOIN memory_embedding_links l ON l.memory_id=m.id AND l.space_key=? AND l.doc_revision=m.doc_revision
			WHERE j.session_key=? AND j.turn_id=? AND j.source_key=?`
		args = append([]any{model}, args...)
	}
	err = d.each(query, args, func(rows *sql.Rows) error {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return err
		}
		hashes = append(hashes, hash)
		return nil
	})
	if err != nil {
		return
	}
	total = len(hashes)
	have, err := d.HaveEmbeddings(model, hashes)
	for _, hash := range hashes {
		if hash != "" && have[hash] {
			ready++
		}
	}
	return ready, total, err
}

func (d *DB) HUDNotices(session string) ([]HUDNotice, error) {
	out := []HUDNotice{}
	err := d.each(`SELECT id,turn_id,kind,detail FROM lifecycle_events WHERE session_key=? AND kind IN ('response_deleted','member_deleted','turn_deleted','response_replaced','response_new_generation','member_edited','response_revised','turn_off','reply_off') ORDER BY id DESC LIMIT 20`, []any{session}, func(rows *sql.Rows) error {
		var n HUDNotice
		if err := rows.Scan(&n.ID, &n.Turn, &n.Kind, &n.Detail); err != nil {
			return err
		}
		out = append(out, n)
		return nil
	})
	return out, err
}

// HUDFailedJob is a chat's generation that failed and is not done: the HUD
// tells it even when its turn is no longer among the latest two. All are
// read: the HUD filters them against the session, so a limit here could
// leave out one it would show. Notes give the first reason only.
type HUDFailedJob struct {
	Turn     int
	Source   string
	Attempts int
	NextAt   *time.Time
	Reason   string
}

func (d *DB) HUDFailedJobs(session string) ([]HUDFailedJob, error) {
	out := []HUDFailedJob{}
	err := d.each(`SELECT turn_id, source_key, attempts, next_at, notes FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id WHERE session_key=? AND state IN ('failed','unreadable') ORDER BY turn_id DESC`, []any{session}, func(rows *sql.Rows) error {
		var j HUDFailedJob
		var next sql.NullTime
		var notes sql.NullString
		if err := rows.Scan(&j.Turn, &j.Source, &j.Attempts, &next, &notes); err != nil {
			return err
		}
		if next.Valid {
			j.NextAt = &next.Time
		}
		var list []string
		if json.Unmarshal([]byte(notes.String), &list) == nil && len(list) > 0 {
			j.Reason = list[0]
		}
		out = append(out, j)
		return nil
	})
	return out, err
}
