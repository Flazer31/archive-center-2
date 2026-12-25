package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"archivecenter2/goservice/internal/ingest"
)

// Stages of a queued observation scrub (pending_observation_scrubs.stage).
const (
	scrubStageChat      = 0 // the chat's own observations
	scrubStageBareFind  = 1 // is the text in a bare row (input, afterRequest) at all
	scrubStageElsewhere = 2 // does another chat's observation hold it
	scrubStageBare      = 3 // clear it from the bare rows
)

// Marks added to the stored stage, so a restart still knows them: the column
// holds mark + stage. A row without one is a dropped body whose displays and
// records are not queued yet (every row a 2.0.0 backend queued).
const (
	scrubMarkQueued  = 10 // a dropped body, its displays and records are queued
	scrubMarkDisplay = 20 // such a display or record itself: cleared by its exact text only
	scrubMarkUnit    = 10
)

// DefaultScrubChunk is how many observations one step of a queued scrub
// looks at: each statement stays far below the connection's read timeout.
const DefaultScrubChunk = 100

// enqueueObservationScrub queues the clearing of one dropped text from a
// chat's raw observations, with the texts the chat held when it was dropped
// (what scrubObservations is given as current).
func enqueueObservationScrub(tx *sql.Tx, chat, text string, held map[string]bool) error {
	return (&heldSnapshot{held: held}).enqueue(tx, chat, text)
}

// heldSnapshot is the texts a chat holds as its queued scrubs keep them. They
// are written out once for all the texts one save drops; held is not changed
// in between.
type heldSnapshot struct {
	held map[string]bool
	list string // held as a JSON list, "" until the first text is queued
}

func (h *heldSnapshot) json() (string, error) {
	if h.list == "" {
		list := make([]string, 0, len(h.held))
		for t := range h.held {
			list = append(list, t)
		}
		sort.Strings(list)
		b, err := json.Marshal(list)
		if err != nil {
			return "", err
		}
		h.list = string(b)
	}
	return h.list, nil
}

// enqueue is enqueueObservationScrub for one more dropped text: each has its
// own row, with its own ceiling of observations and its own retries.
func (h *heldSnapshot) enqueue(tx *sql.Tx, chat, text string) error {
	held, err := h.json()
	if err != nil {
		return err
	}
	var maxID int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM raw_observations`).Scan(&maxID); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO pending_observation_scrubs (chat_id, dropped_text, held_json, max_obs_id, next_try_at, last_error, created_at)
		VALUES (?,?,?,?,UTC_TIMESTAMP(6),'',UTC_TIMESTAMP(6))`, chat, text, held, maxID)
	return err
}

// scrubBackoff is the wait after a queued scrub failed for the attempts-th
// time: 5 s, doubling, at most 5 minutes.
func scrubBackoff(attempts int) time.Duration {
	const first, most = 5 * time.Second, 5 * time.Minute
	if attempts < 1 {
		return first
	}
	d := first
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= most {
			return most
		}
	}
	return d
}

type pendingScrub struct {
	id       int64
	chat     string
	text     string
	held     map[string]bool
	mark     int // 0, scrubMarkQueued or scrubMarkDisplay
	stage    int
	cursor   int64
	maxID    int64
	attempts int

	// what the chat's displays of several blocks say about the text, read
	// before the first change and, for the records a held display uses,
	// again after a restart (not stored)
	scan      *ingest.BlockScan
	scanned   int64 // the last observation read for it
	blocksOut bool
	current   map[string]bool // held, with the records a held display uses
}

// readBlocks reads the next n observations of the chat for the displays and
// records of a text of several blocks; done says all were read, and gone are
// the ones found to be the text's.
func (p *pendingScrub) readBlocks(ctx context.Context, tx *sql.Tx, n int) (gone []string, done bool, err error) {
	if p.scan == nil {
		if p.mark != scrubMarkDisplay {
			p.scan = ingest.NewBlockScan(p.text, p.held)
		}
		if p.scan == nil {
			p.current, p.blocksOut = p.held, true
			return nil, true, nil
		}
	}
	ids, err := chatWindow(ctx, tx, p.chat, p.scanned, p.maxID, n)
	if err != nil {
		return nil, false, err
	}
	if len(ids) > 0 {
		if err := scanBlocks(ctx, tx, ids, p.maxID, p.chat, p.text, p.scan); err != nil {
			return nil, false, err
		}
		p.scanned = ids[len(ids)-1]
		return nil, false, nil
	}
	gone, needed := p.scan.Result()
	p.current = withNeeded(p.held, needed)
	p.scan, p.blocksOut = nil, true
	return gone, true, nil
}

// queueBlocks queues the displays and records a dropped body was restored
// from, each as a text of its own with this scrub's held texts and ceiling,
// and marks this scrub, so they are queued once. They get the row's own due
// time, before the texts dropped after it: another text's scrub reads which
// displays are left. It is committed before anything of this scrub is
// cleared: a restart then finds them queued, though a record cleared since
// can no longer show what they are.
func (p *pendingScrub) queueBlocks(ctx context.Context, tx *sql.Tx, gone []string) error {
	for _, stored := range gone {
		if _, err := tx.ExecContext(ctx, `INSERT INTO pending_observation_scrubs (chat_id, dropped_text, held_json, stage, max_obs_id, next_try_at, last_error, created_at)
			SELECT chat_id, ?, held_json, ?, max_obs_id, next_try_at, '', UTC_TIMESTAMP(6) FROM pending_observation_scrubs WHERE id=?`, stored, scrubMarkDisplay+scrubStageChat, p.id); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE pending_observation_scrubs SET stage=? WHERE id=?`, scrubMarkQueued+p.stage, p.id)
	return err
}

// copies are the stored texts this scrub clears, those in held left out.
func (p *pendingScrub) copies(held map[string]bool) storedCopy {
	if p.mark == scrubMarkDisplay {
		return copyOfDisplay(p.text, held)
	}
	return copyOfBody(p.text, held)
}

// ProcessPendingObservationScrubs works on the oldest queued scrub that is
// due, chunkLimit observations a step (DefaultScrubChunk when < 1), each step
// in its own short transaction that also records how far it got, until that
// scrub is done. processed is 1 when it was finished; more says another
// scrub is due now. A failed step puts the scrub off (scrubBackoff) with its
// error kept, and is returned.
func (d *DB) ProcessPendingObservationScrubs(ctx context.Context, chunkLimit int) (processed int, more bool, err error) {
	if chunkLimit < 1 {
		chunkLimit = DefaultScrubChunk
	}
	p, found, err := d.duePendingScrub(ctx)
	if err != nil && p != nil {
		err = errors.Join(err, d.putOffScrub(ctx, p, err))
		_, more, _ := d.duePendingScrub(ctx)
		return 0, more, err
	}
	if err != nil || !found {
		return 0, false, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, true, err
		}
		done, err := d.scrubStep(ctx, p, chunkLimit)
		if err != nil {
			if ctx.Err() == nil {
				err = errors.Join(err, d.putOffScrub(ctx, p, err))
			}
			_, more, _ := d.duePendingScrub(ctx)
			return 0, more, err
		}
		if done {
			break
		}
	}
	_, more, err = d.duePendingScrub(ctx)
	return 1, more, err
}

func (d *DB) duePendingScrub(ctx context.Context) (*pendingScrub, bool, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT id, chat_id, dropped_text, held_json, stage, last_obs_id, max_obs_id, attempts
		FROM pending_observation_scrubs WHERE next_try_at <= UTC_TIMESTAMP(6) ORDER BY next_try_at, id LIMIT 1`)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, false, rows.Err()
	}
	var p pendingScrub
	var held string
	if err := rows.Scan(&p.id, &p.chat, &p.text, &held, &p.stage, &p.cursor, &p.maxID, &p.attempts); err != nil {
		return nil, false, err
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	p.mark, p.stage = p.stage/scrubMarkUnit*scrubMarkUnit, p.stage%scrubMarkUnit
	var list []string
	if err := json.Unmarshal([]byte(held), &list); err != nil {
		// the scrub is put off like a failed step, never left blocking
		return &p, true, fmt.Errorf("pending scrub %d: held texts: %w", p.id, err)
	}
	p.held = make(map[string]bool, len(list))
	for _, t := range list {
		p.held[t] = true
	}
	return &p, true, nil
}

// putOffScrub records a failed step: one more attempt, tried again after
// scrubBackoff.
func (d *DB) putOffScrub(ctx context.Context, p *pendingScrub, failure error) error {
	p.attempts++
	wait := scrubBackoff(p.attempts)
	msg := failure.Error()
	if len(msg) > 1000 {
		msg = strings.ToValidUTF8(msg[:1000], "")
	}
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `UPDATE pending_observation_scrubs SET attempts=?, next_try_at=UTC_TIMESTAMP(6) + INTERVAL ? MICROSECOND, last_error=? WHERE id=?`,
		p.attempts, wait.Microseconds(), msg, p.id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// scrubStep does one chunk of a queued scrub and records where it got to;
// done says the scrub was finished (and its row deleted).
func (d *DB) scrubStep(ctx context.Context, p *pendingScrub, n int) (done bool, err error) {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// A reset can explicitly clear the queue. Deleting or moving a chat
	// retains its pending obligations until they finish.
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pending_observation_scrubs WHERE id=?)`, p.id).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return true, nil
	}
	if !p.blocksOut {
		gone, read, err := p.readBlocks(ctx, tx, n)
		if err != nil || !read {
			return false, err
		}
		if p.mark == 0 {
			// a step of its own: the first change comes after this commit
			if err := p.queueBlocks(ctx, tx, gone); err != nil {
				return false, err
			}
			if err := tx.Commit(); err != nil {
				return false, err
			}
			p.mark = scrubMarkQueued
			return false, nil
		}
	}
	match, needle := storedTextMatch("event", p.text)
	stage, cursor := p.stage, p.cursor
	finish := false
	switch stage {
	case scrubStageChat:
		ids, err := chatWindow(ctx, tx, p.chat, cursor, p.maxID, n)
		if err != nil {
			return false, err
		}
		if len(ids) == 0 {
			stage, cursor = scrubStageBareFind, 0
			break
		}
		if err := rewriteMatching(ctx, tx, ids, p.maxID, match, needle, func(body string) (string, bool, error) {
			return scrubChatEvent(body, p.chat, p.copies(p.current))
		}); err != nil {
			return false, err
		}
		cursor = ids[len(ids)-1]
	case scrubStageBareFind, scrubStageBare:
		ids, err := boundedIDWindow(ctx, tx, p.maxID, `SELECT id FROM raw_observations WHERE hook IN ('input','afterRequest') AND chat_id IS NULL AND chat_id2 IS NULL AND id>? ORDER BY id LIMIT ?`, cursor, n)
		if err != nil {
			return false, err
		}
		if len(ids) == 0 {
			// no bare row holds the text, or every one was cleared
			finish = true
			break
		}
		if stage == scrubStageBareFind {
			hit, err := matchingIDs(ctx, tx, ids, p.maxID, match, needle, "")
			if err != nil {
				return false, err
			}
			if len(hit) > 0 {
				stage, cursor = scrubStageElsewhere, 0
				break
			}
		} else if err := rewriteMatching(ctx, tx, ids, p.maxID, match, needle, func(body string) (string, bool, error) {
			return scrubBareEvent(body, p.copies(p.held))
		}); err != nil {
			return false, err
		}
		cursor = ids[len(ids)-1]
	case scrubStageElsewhere:
		// which chat a bare row came from is not known: a text another chat's
		// observations also hold stays in them (as scrubObservations)
		ids, err := boundedIDWindow(ctx, tx, p.maxID, `SELECT id FROM raw_observations WHERE id>? ORDER BY id LIMIT ?`, cursor, n)
		if err != nil {
			return false, err
		}
		if len(ids) == 0 {
			stage, cursor = scrubStageBare, 0
			break
		}
		hit, err := matchingIDs(ctx, tx, ids, p.maxID, match, needle, ` AND ((chat_id IS NOT NULL AND chat_id<>?) OR (chat_id2 IS NOT NULL AND chat_id2<>?))`, p.chat, p.chat)
		if err != nil {
			return false, err
		}
		if len(hit) > 0 {
			finish = true
			break
		}
		cursor = ids[len(ids)-1]
	default:
		finish = true
	}
	if finish {
		if _, err := tx.ExecContext(ctx, `DELETE FROM pending_observation_scrubs WHERE id=?`, p.id); err != nil {
			return false, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE pending_observation_scrubs SET stage=?, last_obs_id=? WHERE id=?`, p.mark+stage, cursor, p.id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	p.stage, p.cursor = stage, cursor
	return finish, nil
}

// chatWindow is the next n ids of a chat's observations (chat_id or
// chat_id2) after cursor, read from the two chat indexes alone.
func chatWindow(ctx context.Context, tx *sql.Tx, chat string, cursor, maxID int64, n int) ([]int64, error) {
	a, err := boundedIDWindow(ctx, tx, maxID, `SELECT id FROM raw_observations WHERE chat_id=? AND id>? ORDER BY id LIMIT ?`, chat, cursor, n)
	if err != nil {
		return nil, err
	}
	b, err := boundedIDWindow(ctx, tx, maxID, `SELECT id FROM raw_observations WHERE chat_id2=? AND id>? ORDER BY id LIMIT ?`, chat, cursor, n)
	if err != nil {
		return nil, err
	}
	return mergeIDs(a, b, n), nil
}

// mergeIDs is the first n of two ascending id lists together, once each.
func mergeIDs(a, b []int64, n int) []int64 {
	out := make([]int64, 0, len(a)+len(b))
	i, j := 0, 0
	for len(out) < n && (i < len(a) || j < len(b)) {
		var v int64
		switch {
		case j >= len(b) || (i < len(a) && a[i] < b[j]):
			v, i = a[i], i+1
		case i >= len(a) || b[j] < a[i]:
			v, j = b[j], j+1
		default: // equal
			v, i, j = a[i], i+1, j+1
		}
		out = append(out, v)
	}
	return out
}

func idWindow(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// matchingIDs are the ids among ids whose event holds the text (match,
// needle) and that meet extra, in order; the events stay in the server.
func matchingIDs(ctx context.Context, tx *sql.Tx, ids []int64, maxID int64, match, needle, extra string, extraArgs ...any) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ids)+1+len(extraArgs))
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, needle)
	args = append(args, extraArgs...)
	q := `SELECT id FROM raw_observations WHERE id IN (?` + strings.Repeat(",?", len(ids)-1) + `) AND ` + match + extra + ` ORDER BY id`
	return boundedIDWindow(ctx, tx, maxID, q, args...)
}

// rewriteMatching rewrites, one event at a time, each observation among ids
// holding the text that rewrite changes.
func rewriteMatching(ctx context.Context, tx *sql.Tx, ids []int64, maxID int64, match, needle string, rewrite func(string) (string, bool, error)) error {
	hit, err := matchingIDs(ctx, tx, ids, maxID, match, needle, "")
	if err != nil {
		return err
	}
	for _, id := range hit {
		var body string
		bound, boundArgs := observationBound(maxID)
		args := append([]any{id}, boundArgs...)
		if err := tx.QueryRowContext(ctx, `SELECT event FROM raw_observations WHERE id=?`+bound, args...).Scan(&body); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		out, did, err := rewrite(body)
		if err != nil {
			return err
		}
		if !did {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE raw_observations SET event=? WHERE id=?`+bound, append([]any{out, id}, boundArgs...)...); err != nil {
			return err
		}
	}
	return nil
}

// observationBound leaves legacy queue entries (maxID == 0) unbounded.
func observationBound(maxID int64) (string, []any) {
	if maxID > 0 {
		return " AND id<=?", []any{maxID}
	}
	return "", nil
}

// boundedIDWindow inserts the observation ceiling before ORDER BY and LIMIT.
func boundedIDWindow(ctx context.Context, tx *sql.Tx, maxID int64, q string, args ...any) ([]int64, error) {
	bound, values := observationBound(maxID)
	if len(values) > 0 {
		at := strings.Index(q, " ORDER BY")
		insert := len(args)
		if strings.Contains(q, " LIMIT") {
			insert--
		}
		bounded := append([]any(nil), args[:insert]...)
		bounded = append(bounded, values...)
		args = append(bounded, args[insert:]...)
		q = q[:at] + bound + q[at:]
	}
	return idWindow(ctx, tx, q, args...)
}
