package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// bodyEventRefs are the name ids a stored body event's detail uses.
func bodyEventRefs(detail string) []string {
	var e memory.BodyEvent
	json.Unmarshal([]byte(detail), &e)
	var refs []string
	memory.BodyReferenceSlots(&e, func(_ string, p *string) {
		if *p != "" {
			refs = append(refs, *p)
		}
	})
	return refs
}

// remapBodyEvent maps a copied body event's name ids to the copy's.
func remapBodyEvent(detail string, r *resolver) string {
	var e memory.BodyEvent
	if json.Unmarshal([]byte(detail), &e) != nil {
		return detail
	}
	memory.BodyReferenceSlots(&e, func(_ string, p *string) { *p = mapStoredReference(r, *p) })
	b, _ := json.Marshal(e)
	return string(b)
}

// copyBodyOwned copies what the user set on the body screen of chat from to
// chat to: the facts recorded there, the model seed (kept when to has one)
// and each person's settings (kept when to has them), with the copy's
// person ids. On a move a fact or setting of a person no copied turn names
// is left out: its person goes with the source.
func copyBodyOwned(tx *sql.Tx, from, to string, r *resolver, move bool) error {
	if r == nil {
		r = &resolver{ids: map[string]string{}}
	}
	// Previously copied names retain person_uid. Reuse their established
	// destination IDs on a repeat, including a copy with zero new turns.
	if err := eachOn(tx, `SELECT a.id,MIN(b.id) FROM names a JOIN names b ON b.person_uid=a.person_uid WHERE a.session_key=? AND b.session_key=? AND a.person_uid<>'' GROUP BY a.id`, []any{from, to}, func(rows *sql.Rows) error {
		var old, next int64
		if err := rows.Scan(&old, &next); err != nil {
			return err
		}
		key := fmt.Sprintf("N%d", old)
		if r.ids[key] == "" {
			r.ids[key] = fmt.Sprintf("N%d", next)
		}
		return nil
	}); err != nil {
		return err
	}
	mapped := func(who string) (string, bool) {
		if v, ok := r.ids[who]; ok && v != "" {
			return v, true
		}
		if _, persistent := detailID(who, 'N'); persistent {
			return who, false
		}
		return who, !move
	}
	facts, err := chatRows(tx, "body_events", `session_key=? AND job_id=0 ORDER BY id`, from)
	if err != nil {
		return err
	}
	for _, row := range facts {
		who, ok := mapped(rowString(row["who"]))
		if !ok {
			continue
		}
		unmapped := false
		for _, ref := range bodyEventRefs(rowString(row["detail"])) {
			if _, persistent := detailID(ref, 'N'); persistent && r.ids[ref] == "" {
				unmapped = true
				break
			}
		}
		if unmapped {
			continue
		}
		row["session_key"], row["who"] = to, who
		row["detail"] = remapBodyEvent(rowString(row["detail"]), r)
		// Repeating a partial copy must not create another copy of the same
		// user event when the destination already has it.
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM body_events WHERE session_key=? AND job_id=0 AND who=? AND kind=? AND detail=? AND day_text=?)`, to, who, row["kind"], row["detail"], row["day_text"]).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := insertChatRow(tx, "body_events", row, "id"); err != nil {
			return err
		}
	}
	settings, err := chatRows(tx, "body_settings", `session_key=?`, from)
	if err != nil {
		return err
	}
	for _, row := range settings {
		who := rowString(row["who"])
		if who != "" {
			var ok bool
			if who, ok = mapped(who); !ok {
				continue
			}
		}
		if _, err := tx.Exec(`INSERT IGNORE INTO body_settings (session_key, who, spec) VALUES (?,?,?)`, to, who, rowString(row["spec"])); err != nil {
			return err
		}
	}
	return nil
}

func copyBodyOwnedNameRefs(tx *sql.Tx, owner string, needed map[string]bool) error {
	facts, err := chatRows(tx, "body_events", `session_key=? AND job_id=0`, owner)
	if err != nil {
		return err
	}
	for _, fact := range facts {
		for _, ref := range bodyEventRefs(rowString(fact["detail"])) {
			if strings.HasPrefix(ref, "N") {
				needed[ref] = true
			}
		}
	}
	settings, err := findTexts(tx, `SELECT who FROM body_settings WHERE session_key=? AND who<>''`, owner)
	if err != nil {
		return err
	}
	for _, who := range settings {
		if strings.HasPrefix(who, "N") {
			needed[who] = true
		}
	}
	return nil
}

// Body event references participate in the same merge journal. A global
// replay first finds candidates without locks, then locks only their PKs.
func replayBodyReferences(tx *sql.Tx, job int64, opFor func(string) int64, r *resolver) error {
	set := map[int64]bool{}
	if job == 0 {
		if err := journaledRows(tx, "body_events", set); err != nil {
			return err
		}
	}
	var after int64
	for {
		where := "id>?"
		args := []any{after}
		if job != 0 {
			where += " AND job_id=?"
			args = append(args, job)
		}
		rows, err := chatRows(tx, "body_events", where+" ORDER BY id LIMIT 100", args...)
		if err != nil {
			return err
		}
		for _, row := range rows {
			after = rowInt(row["id"])
			var e memory.BodyEvent
			if err := json.Unmarshal([]byte(rowString(row["detail"])), &e); err != nil {
				return err
			}
			memory.BodyReferenceSlots(&e, func(_ string, p *string) {
				if _, ok := r.ids[*p]; ok {
					set[after] = true
				}
			})
		}
		if len(rows) < 100 {
			break
		}
	}
	for _, batch := range chunkIDs(sortedIDs(set), replayLockBatch) {
		rows, err := chatRows(tx, "body_events", "id IN ("+placeholders(len(batch))+") ORDER BY id LIMIT 100 FOR UPDATE", idArgs(batch)...)
		if err != nil {
			return err
		}
		origins, err := referenceOriginsPage(tx, "body_events", batch)
		if err != nil {
			return err
		}
		for _, row := range rows {
			id := rowInt(row["id"])
			var e memory.BodyEvent
			if err := json.Unmarshal([]byte(rowString(row["detail"])), &e); err != nil {
				return err
			}
			changed := false
			var refErr error
			memory.BodyReferenceSlots(&e, func(path string, p *string) {
				if refErr != nil {
					return
				}
				var next string
				next, refErr = referenceValue(tx, r, origins[id], opFor, rowString(row["session_key"]), rowInt(row["job_id"]), "body_events", id, path, *p, false)
				changed = changed || next != *p
				*p = next
			})
			if refErr != nil {
				return refErr
			}
			if changed {
				b, err := json.Marshal(e)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE body_events SET who=?, detail=? WHERE id=?`, e.Who, string(b), id); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func remapBodySettings(tx *sql.Tx, key string, r *resolver) error {
	for old, next := range r.ids {
		if !strings.HasPrefix(old, "N") || old == next || next == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT IGNORE INTO body_settings (session_key,who,spec) SELECT session_key,?,spec FROM body_settings WHERE session_key=? AND who=?`, next, key, old); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM body_settings WHERE session_key=? AND who=?`, key, old); err != nil {
			return err
		}
	}
	return nil
}

func previewBodyReferenceJobs(d *DB, ref string, scope map[referenceJob]bool) error {
	var after int64
	for {
		count := 0
		err := d.each("SELECT id,session_key,job_id,detail FROM body_events WHERE id>? ORDER BY id LIMIT 100", []any{after}, func(rows *sql.Rows) error {
			var item referenceJob
			var raw string
			if err := rows.Scan(&after, &item.session, &item.job, &raw); err != nil {
				return err
			}
			count++
			var e memory.BodyEvent
			if err := json.Unmarshal([]byte(raw), &e); err != nil {
				return err
			}
			memory.BodyReferenceSlots(&e, func(_ string, p *string) {
				if *p == ref {
					scope[item] = true
				}
			})
			return nil
		})
		if err != nil || count < 100 {
			return err
		}
	}
}

func scrubBodyJob(tx *sql.Tx, job int64, kept func(string) bool) error {
	// Body events retain the same source evidence as memories, including
	// the quotes on nested knowledge entries.
	events, err := findRows(tx, `SELECT id, detail FROM body_events WHERE job_id=?`, job)
	if err != nil {
		return err
	}
	for _, event := range events {
		var v any
		if err := json.Unmarshal([]byte(event.body), &v); err != nil {
			return err
		}
		if dropQuotes(v, kept) {
			b, err := marshalRawJSON(v)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE body_events SET detail=? WHERE id=?`, string(b), event.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeBodyRevision(ctx context.Context, tx *sql.Tx, h hash.Hash, args []any) error {
	rows, err := tx.QueryContext(ctx, `SELECT session_key, who, SHA2(spec, 256) FROM body_settings
		WHERE session_key IN (`+placeholders(len(args))+`) ORDER BY session_key, who`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var session, who, spec string
		if err := rows.Scan(&session, &who, &spec); err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %q %q\n", session, who, spec)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	events, err := tx.QueryContext(ctx, `SELECT session_key, id, job_id, pos, kind, who, day_text, SHA2(detail, 256), COALESCE(SHA2(result, 256),'')
		FROM body_events WHERE session_key IN (`+placeholders(len(args))+`) ORDER BY session_key, job_id, pos, id`, args...)
	if err != nil {
		return err
	}
	defer events.Close()
	for events.Next() {
		var id, job, pos int64
		var session, kind, who, day, detail, result string
		if err := events.Scan(&session, &id, &job, &pos, &kind, &who, &day, &detail, &result); err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %d %d %d %q %q %q %q %q\n", session, id, job, pos, kind, who, day, detail, result)
	}
	if err := events.Err(); err != nil {
		return err
	}
	return nil
}
