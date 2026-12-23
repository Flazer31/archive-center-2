package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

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
	if d == nil || d.sql == nil {
		return fmt.Sprintf("%x", h.Sum(nil)), nil
	}
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Read the noncredential delivery settings in the same snapshot as the rows.
	rows, err := tx.QueryContext(ctx, `SELECT name, value FROM settings WHERE name IN (
 'body_chars','tendency_chars',
 'guide_level','guide_chars','guide_input','guide_ai_own','guide_ai_provider','guide_ai_model','guide_ai_url','guide_ai_reasoning',
 'prep_mode','prep_ai_own','prep_ai_provider','prep_ai_model','prep_ai_url','prep_ai_reasoning',
 'critic_provider','critic_model','critic_url','critic_reasoning','critic_known_chars',
 'embed_provider','embed_model','embed_url','embed_deployment',
 'decision_provider','decision_model','decision_url','decision_reasoning','request_concurrency',
 'critic_options','guide_ai_options','prep_ai_options','decision_options')
 OR name IN ('critic_prompt','publisher_prompt') ORDER BY name`)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			rows.Close()
			return "", err
		}
		if strings.HasSuffix(name, "_options") {
			value = publicOptionsMark(value)
		}
		fmt.Fprintf(h, "%q %q\n", name, value)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	for _, session := range sessions {
		var revisions, memories, marks, awareness, names, merges, relations string
		err := tx.QueryRowContext(ctx, `SELECT
			(SELECT CONCAT(COUNT(*),':',COALESCE(MAX(r.write_seq),0))
			 FROM gen_jobs g JOIN memory_revisions r ON g.job_id=r.job_id WHERE g.session_key=?),
			(SELECT CONCAT(COUNT(*),':',COALESCE(MAX(id),0)) FROM memories WHERE session_key=?),
			(SELECT CONCAT(COUNT(*),':',BIT_XOR(CRC32(CONCAT_WS(':',memory_id,origin_key,edited,deleted,hold))))
			 FROM memory_user_marks WHERE session_key=?),
			(SELECT CONCAT(COUNT(*),':',BIT_XOR(CRC32(CONCAT_WS(':',id,target,kind,who,via,from_who,extent,part,ref,q)))) FROM awareness WHERE session_key=?),
   (SELECT CONCAT(COUNT(*),':',BIT_XOR(CRC32(CONCAT_WS(':',id,name,type,q,person_uid)))) FROM names WHERE session_key=?),
   (SELECT CONCAT(COUNT(*),':',BIT_XOR(CRC32(CONCAT_WS(':',id,keep_ref,merge_ref,COALESCE(undone_at,''))))) FROM name_merges WHERE session_key=?),
   (SELECT CONCAT(COUNT(*),':',BIT_XOR(CRC32(CONCAT_WS(':',id,name_ref,same_as,how,q)))) FROM name_relations WHERE session_key=?)`,
			session, session, session, session, session, session, session).Scan(&revisions, &memories, &marks, &awareness, &names, &merges, &relations)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %s %s %s %s %s %s %s\n", session, revisions, memories, marks, awareness, names, merges, relations)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// Settings can contain arbitrary headers and body JSON. Credential fields
// are omitted from the replay identity while request options are retained.
func publicOptionsMark(raw string) string {
	var options map[string]any
	if json.Unmarshal([]byte(raw), &options) != nil {
		return ""
	}
	delete(options, "extra_headers_json")
	if body, ok := options["extra_body_json"].(string); ok {
		var data map[string]any
		if json.Unmarshal([]byte(body), &data) == nil {
			stripCredentialFields(data)
			options["extra_body_json"] = data
		} else {
			delete(options, "extra_body_json")
		}
	}
	out, _ := json.Marshal(options)
	return string(out)
}

func stripCredentialFields(value any) {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			switch strings.ToLower(key) {
			case "authorization", "api_key", "apikey", "key", "token", "access_token", "password", "secret", "client_secret", "x-api-key", "x-goog-api-key":
				delete(v, key)
			default:
				stripCredentialFields(item)
			}
		}
	case []any:
		for _, item := range v {
			stripCredentialFields(item)
		}
	}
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
