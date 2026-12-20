package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"slices"

	"archivecenter2/goservice/internal/memory"
)

// ScopeRevisionMark covers both the source chats and branch-owned fallbacks.
// Count plus high-water ID observes inserts and removals, including
// awareness-row removals that do not regenerate the underlying memory.
// User edits and holds also append a revision to the affected job.
func (d *DB) ScopeRevisionMark(ctx context.Context, scope []memory.ScopedTurn) (string, error) {
	h := sha256.New()
	seen := map[string]bool{}
	var sessions []string
	for _, turn := range scope {
		if turn.Off {
			continue
		}
		own := turn.OwnSource()
		sourceKey, ownKey := turn.Source.Key(), ""
		if turn.Inherited {
			ownKey = own.Key()
		}
		fmt.Fprintf(h, "%q %q %t %t\n", sourceKey, ownKey, turn.Confirmed, turn.Past)
		for _, session := range []string{turn.Source.Session, own.Session} {
			if session != "" && !seen[session] {
				seen[session] = true
				sessions = append(sessions, session)
			}
		}
	}
	slices.Sort(sessions)
	if len(sessions) == 0 {
		return fmt.Sprintf("%x", h.Sum(nil)), nil
	}
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	for _, session := range sessions {
		var revisions, memories, marks, awareness string
		err := tx.QueryRowContext(ctx, `SELECT
			(SELECT CONCAT(COUNT(*),':',COALESCE(MAX(r.write_seq),0))
			 FROM gen_jobs g JOIN memory_revisions r ON g.job_id=r.job_id WHERE g.session_key=?),
			(SELECT CONCAT(COUNT(*),':',COALESCE(MAX(id),0)) FROM memories WHERE session_key=?),
			(SELECT CONCAT(COUNT(*),':',BIT_XOR(CRC32(CONCAT_WS(':',memory_id,origin_key,edited,deleted,hold))))
			 FROM memory_user_marks WHERE session_key=?),
			(SELECT CONCAT(COUNT(*),':',COALESCE(MAX(id),0)) FROM awareness WHERE session_key=?)`,
			session, session, session, session).Scan(&revisions, &memories, &marks, &awareness)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %s %s %s %s\n", session, revisions, memories, marks, awareness)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// BodySettingsRevisionMark includes every settings owner, including aliases
// merged into a tracked person, and body facts in the current chat and
// its readable scope. Manual facts and scan profiles can change on their own.
func (d *DB) BodySettingsRevisionMark(ctx context.Context, chatKey string, scope []memory.ScopedTurn) (string, error) {
	seen := make(map[string]bool)
	var args []any
	add := func(key string) {
		if key != "" && !seen[key] {
			seen[key] = true
			args = append(args, key)
		}
	}
	add(chatKey)
	for _, turn := range scope {
		if !turn.Off {
			add(turn.Source.Session)
			add(turn.OwnSource().Session)
		}
	}
	h := sha256.New()
	if len(args) == 0 {
		return fmt.Sprintf("%x", h.Sum(nil)), nil
	}
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT session_key, who, SHA2(spec, 256) FROM body_settings
		WHERE session_key IN (`+placeholders(len(args))+`) ORDER BY session_key, who`, args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var session, who, spec string
		if err := rows.Scan(&session, &who, &spec); err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %q %q\n", session, who, spec)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	events, err := tx.QueryContext(ctx, `SELECT session_key, id, job_id, pos, kind, who, day_text, SHA2(detail, 256), COALESCE(SHA2(result, 256),'')
		FROM body_events WHERE session_key IN (`+placeholders(len(args))+`) ORDER BY session_key, job_id, pos, id`, args...)
	if err != nil {
		return "", err
	}
	defer events.Close()
	for events.Next() {
		var id, job, pos int64
		var session, kind, who, day, detail, result string
		if err := events.Scan(&session, &id, &job, &pos, &kind, &who, &day, &detail, &result); err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %d %d %d %q %q %q %q %q\n", session, id, job, pos, kind, who, day, detail, result)
	}
	if err := events.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
