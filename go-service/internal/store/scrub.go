package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func marshalRawJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// scrubDropped removes the bodies a reroll or an edit dropped from the
// chat's raw observations and from its generation jobs, so no copy of an
// earlier reply stays. A text the chat still holds anywhere (an input, a
// current reply, an identical line elsewhere) is never removed. In an
// observation only the text goes (its length and fingerprint stay, so the
// plugin is asked to resend a text it needs); in a job source the
// response's data becomes empty, and that job's copies go too (scrubJob:
// 1.4, user "앞으로 생기는 것만 지우기"). A text another chat still uses (a
// branch reading this chat's turn, a chat holding the same row, an
// attached past) is left in the jobs: they read it.
//
// With queue set (the backend: SetAsyncObservationScrub) the observations
// are not searched here: each text is queued (pending_observation_scrubs)
// in the same transaction and ProcessPendingObservationScrubs clears it in
// small steps, so a save never waits on scanning every observation. The job
// sources, which memory generation reads, are still cleared here.
func scrubDropped(tx *sql.Tx, s *lifecycle.Session, dropped map[string][]string, queue bool) error {
	if len(dropped) == 0 {
		return nil
	}
	held := s.Held()
	// the turn of each row (a row keeps its turn when its key is upgraded)
	turnOf := map[string]int{}
	for _, tn := range s.Turns {
		for _, m := range tn.Members {
			turnOf[m.Key] = tn.ID
		}
		for _, r := range tn.Responses {
			turnOf[r.Key] = tn.ID
		}
	}
	gone := map[string]map[int]bool{} // text -> the turns of the rows it was dropped from
	for key, texts := range dropped {
		for _, t := range texts {
			if t != "" && !held[t] {
				if gone[t] == nil {
					gone[t] = map[int]bool{}
				}
				if id, ok := turnOf[key]; ok {
					gone[t][id] = true
				}
			}
		}
	}
	plainHeld := map[string]bool{}
	for t := range held {
		plainHeld[memory.PlainText(t)] = true
	}
	// a chat without id shares its observations' chat id ("") with other
	// such chats: only its job sources are cleared
	chat, ok := strings.CutPrefix(s.Key, "chat:")
	queued := heldSnapshot{held: held} // written out once for all the texts
	for t, turns := range gone {
		if ok && queue {
			if err := queued.enqueue(tx, chat, t); err != nil {
				return err
			}
		} else if ok {
			if err := scrubObservations(tx, chat, t, held); err != nil {
				return err
			}
		}
		// by text, not row key: a source written before the row got its chat
		// id names it by its old key
		// a text the chat holds rewritten with markup only reads the same:
		// its job's request is the new revision's too (SameRequestAnswer)
		if plainHeld[memory.PlainText(t)] {
			continue
		}
		if err := scrubDeliveryTexts(tx, s.Key, t, heldTexts(held)); err != nil {
			return err
		}
		if used, err := usedElsewhere(tx, s.Key, t); err != nil {
			return err
		} else if used {
			continue
		}
		if err := scrubSources(tx, s.Key, turns, t, heldTexts(held)); err != nil {
			return err
		}
	}
	return nil
}

// Delivery snapshots are owned by the chat that received them. Scrub the
// retired text in both projections, leaving other chats' snapshots intact.
func scrubDeliveryTexts(tx *sql.Tx, session, text string, keep []string) error {
	type snapshot struct {
		id                    int64
		summary, block, trace string
	}
	var snapshots []snapshot
	if err := eachOn(tx, `SELECT d.id,d.summary,x.block,x.trace FROM delivery_traces d JOIN delivery_trace_details x ON x.trace_id=d.id WHERE d.session_key=? FOR UPDATE`, []any{session}, func(r *sql.Rows) error {
		var s snapshot
		if err := r.Scan(&s.id, &s.summary, &s.block, &s.trace); err != nil {
			return err
		}
		snapshots = append(snapshots, s)
		return nil
	}); err != nil {
		return err
	}
	plain := memory.PlainText(text)
	replace := func(value string) string {
		value = strings.ReplaceAll(value, text, "")
		if plain != "" && plain != text {
			value = strings.ReplaceAll(value, plain, "")
		}
		return value
	}
	for _, s := range snapshots {
		var retiredQuotes []string
		keepQuote := func(q string) bool {
			if !strings.Contains(text, q) && !strings.Contains(plain, q) {
				return true
			}
			for _, held := range keep {
				if strings.Contains(held, q) {
					return true
				}
			}
			retiredQuotes = append(retiredQuotes, q)
			return false
		}
		summary, err := scrubDeliveryJSON(s.summary, replace, keepQuote)
		if err != nil {
			return err
		}
		trace, err := scrubDeliveryJSON(s.trace, replace, keepQuote)
		if err != nil {
			return err
		}
		block := replace(s.block)
		sort.Slice(retiredQuotes, func(i, j int) bool { return len(retiredQuotes[i]) > len(retiredQuotes[j]) })
		for _, q := range retiredQuotes {
			block = strings.ReplaceAll(block, q, "")
		}
		if block != s.block {
			// The old physical indices no longer certify the scrubbed block.
			if _, err := tx.Exec(`UPDATE delivery_traces SET summary=JSON_REMOVE(?, '$.line_map', '$.line_stats') WHERE id=?`, summary, s.id); err != nil {
				return err
			}
		} else if summary != s.summary {
			if _, err := tx.Exec(`UPDATE delivery_traces SET summary=? WHERE id=?`, summary, s.id); err != nil {
				return err
			}
		}
		if block != s.block || trace != s.trace {
			if _, err := tx.Exec(`UPDATE delivery_trace_details SET block=?,trace=? WHERE trace_id=?`, block, trace, s.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func scrubDeliveryJSON(raw string, replace func(string) string, keepQuote func(string) bool) (string, error) {
	var value any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return "", err
	}
	changed := dropQuotes(value, keepQuote)
	var visit func(any) any
	visit = func(v any) any {
		switch x := v.(type) {
		case string:
			next := replace(x)
			changed = changed || next != x
			return next
		case []any:
			for i, item := range x {
				x[i] = visit(item)
			}
		case map[string]any:
			for k, item := range x {
				switch k {
				// Structured provenance identifies the original records,
				// even when scrubbed prose no longer names them.
				case "id", "ids", "secret_ids", "memory_ids", "repeated_delivered_ids",
					"basic_ids", "wide_ids", "asked_ids", "decision_asked_ids", "ai_asked_ids",
					"reused_ids", "capped_ids", "stale_ids", "model_rejected_ids", "only_ids", "final_ids",
					"missing_scene_id_memories", "unmarked_scene_memory_ids", "prioritized_ids",
					"logical_id", "person_ref", "ref", "was", "at", "scene", "parent", "locator",
					"block", "lane", "kind", "result", "candidate_outcomes",
					"digest", "scope_digest", "prioritized_scenes":
					continue
				}
				x[k] = visit(item)
			}
		}
		return v
	}
	visit(value)
	if !changed {
		return raw, nil
	}
	b, err := json.Marshal(value)
	return string(b), err
}

// fragment is the longest run of a text that stored JSON writes the same
// whatever wrote it (the plugin's JSON.stringify, Go's encoder): no quote,
// backslash, <, >, &, control character or line/paragraph separator.
func fragment(text string) string {
	best, start := "", -1
	cut := func(end int) {
		if start >= 0 && end-start > len(best) {
			best = text[start:end]
		}
		start = -1
	}
	for i, r := range text {
		if r == '"' || r == '\\' || r == '<' || r == '>' || r == '&' || r == ' ' || r == ' ' || unicode.IsControl(r) {
			cut(i)
			continue
		}
		if start < 0 {
			start = i
		}
	}
	cut(len(text))
	return best
}

type foundRow struct {
	id   int64
	body string
}

func findRows(tx *sql.Tx, q string, args ...any) ([]foundRow, error) {
	rows, err := tx.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []foundRow
	for rows.Next() {
		var f foundRow
		if err := rows.Scan(&f.id, &f.body); err != nil {
			return nil, err
		}
		all = append(all, f)
	}
	return all, rows.Err()
}

// scrubObservations removes a dropped body from the raw observations: as one
// run (scrubObservationText), and, when it was put together from several
// translation blocks or restored from a Yumi record, the displays and
// records it was restored from (ingest.BlockScan), each by its exact stored
// text (copyOfDisplay).
func scrubObservations(tx *sql.Tx, chat, text string, current map[string]bool) error {
	scan := ingest.NewBlockScan(text, current)
	if scan == nil {
		return scrubObservationText(tx, chat, text, copyOfBody(text, current))
	}
	ctx := context.Background()
	for cursor := int64(0); ; {
		ids, err := chatWindow(ctx, tx, chat, cursor, 0, DefaultScrubChunk)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			break
		}
		if err := scanBlocks(ctx, tx, ids, 0, chat, text, scan); err != nil {
			return err
		}
		cursor = ids[len(ids)-1]
	}
	gone, needed := scan.Result()
	if err := scrubObservationText(tx, chat, text, copyOfBody(text, withNeeded(current, needed))); err != nil {
		return err
	}
	for _, stored := range gone {
		if err := scrubObservationText(tx, chat, stored, copyOfDisplay(stored, current)); err != nil {
			return err
		}
	}
	return nil
}

// storedCopy says whether a whole stored text value is one a scrub clears.
type storedCopy func(stored string) bool

// copyOfBody are the copies of a dropped body: the body itself and what
// shows it with none of the held texts (lifecycle.ShowsDropped).
func copyOfBody(text string, held map[string]bool) storedCopy {
	return func(stored string) bool { return lifecycle.ShowsDropped(stored, text, held) }
}

// copyOfDisplay are the copies of a display or record a dropped body was
// restored from: that text alone, never one containing it. A longer display
// can start with the same blocks and show a reply the chat still holds.
func copyOfDisplay(text string, held map[string]bool) storedCopy {
	return func(stored string) bool { return stored == text && !held[stored] }
}

// blockEventMatch is the condition an observation meets that can hold a
// display or record of a text of several blocks. A record is often encoded
// ("z:"), so no text of it can be searched: any event with a Yumi marker or
// record counts. GigaTrans blocks hold their originals as they are, and the
// text's longest plain run (storedTextMatch) lies within one of them.
func blockEventMatch(text string) (string, string) {
	match, needle := storedTextMatch("event", text)
	return `(INSTR(event, 'yumi-tr:v1:')>0 OR INSTR(event, '` + ingest.YumiRecordPrefix + `')>0 OR (` + match + ` AND INSTR(LOWER(event), 'gigatrans')>0))`, needle
}

// scanBlocks reads the displays and records of a chat's observations among
// ids, one event at a time.
func scanBlocks(ctx context.Context, tx *sql.Tx, ids []int64, maxID int64, chat, text string, scan *ingest.BlockScan) error {
	match, needle := blockEventMatch(text)
	hit, err := matchingIDs(ctx, tx, ids, maxID, match, needle, "")
	if err != nil {
		return err
	}
	for _, id := range hit {
		var body string
		if err := tx.QueryRowContext(ctx, `SELECT event FROM raw_observations WHERE id=?`, id).Scan(&body); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		scan.Event(json.RawMessage(body), chat)
	}
	return nil
}

// withNeeded is held with the records a held display uses, so these count
// as held texts and stay.
func withNeeded(held map[string]bool, needed []string) map[string]bool {
	if len(needed) == 0 {
		return held
	}
	out := make(map[string]bool, len(held)+len(needed))
	for t := range held {
		out[t] = true
	}
	for _, t := range needed {
		out[t] = true
	}
	return out
}

// scrubObservationText clears the copies of one text from the chat's
// observations and from the ones without a chat.
func scrubObservationText(tx *sql.Tx, chat, text string, isCopy storedCopy) error {
	match, needle := storedTextMatch("event", text)
	all, err := findRows(tx, `SELECT id, event FROM raw_observations WHERE (chat_id=? OR chat_id2=?) AND `+match, chat, chat, needle)
	if err != nil {
		return err
	}
	// the input and afterRequest hooks carry one text and no chat (1.4: the
	// earlier reply stayed in them): only that text field is cleared, when it
	// shows the dropped body. Which chat such a row came from is not known, so
	// a text another chat's observations also hold is left
	bare, err := findRows(tx, `SELECT id, event FROM raw_observations WHERE chat_id IS NULL AND chat_id2 IS NULL AND hook IN ('input','afterRequest') AND `+match, needle)
	if err != nil {
		return err
	}
	if len(bare) > 0 {
		var elsewhere int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM raw_observations WHERE ((chat_id IS NOT NULL AND chat_id<>?) OR (chat_id2 IS NOT NULL AND chat_id2<>?)) AND `+match, chat, chat, needle).Scan(&elsewhere); err != nil {
			return err
		}
		if elsewhere > 0 {
			bare = nil
		}
	}
	for _, f := range bare {
		b, did, err := scrubBareEvent(f.body, isCopy)
		if err != nil {
			return err
		}
		if !did {
			continue
		}
		if _, err := tx.Exec(`UPDATE raw_observations SET event=? WHERE id=?`, b, f.id); err != nil {
			return err
		}
	}
	for _, f := range all {
		b, did, err := scrubChatEvent(f.body, chat, isCopy)
		if err != nil {
			return err
		}
		if !did {
			continue
		}
		if _, err := tx.Exec(`UPDATE raw_observations SET event=? WHERE id=?`, b, f.id); err != nil {
			return err
		}
	}
	return nil
}

// scrubBareEvent clears a dropped text's copy from the text field of an
// observation without chat (input, afterRequest); it says whether it did.
func scrubBareEvent(body string, isCopy storedCopy) (string, bool, error) {
	var ev map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &ev) != nil {
		return body, false, nil
	}
	out, did, err := dropText(ev["content"], isCopy)
	if err != nil || !did {
		return body, false, err
	}
	ev["content"] = out
	b, err := marshalRawJSON(ev)
	if err != nil {
		return body, false, err
	}
	return string(b), true, nil
}

// scrubChatEvent clears a dropped text's copies from the chat's own parts of
// an observation (stored, event and re-read chat); it says whether it did.
func scrubChatEvent(body, chat string, isCopy storedCopy) (string, bool, error) {
	var ev map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &ev) != nil {
		return body, false, nil
	}
	changed := false
	for _, part := range []string{"stored_chat", "event_chat", "reread_chat"} {
		raw, ok := ev[part]
		if !ok {
			continue
		}
		out, did, err := scrubChat(raw, chat, isCopy)
		if err != nil {
			return body, false, err
		}
		if did {
			ev[part], changed = out, true
		}
	}
	if !changed {
		return body, false, nil
	}
	b, err := marshalRawJSON(ev)
	if err != nil {
		return body, false, err
	}
	return string(b), true, nil
}

// dropText removes the text of one stored text field when it is a copy of
// the dropped text; the field's other entries (length, fingerprint) stay.
func dropText(raw json.RawMessage, isCopy storedCopy) (json.RawMessage, bool, error) {
	var field map[string]json.RawMessage
	if json.Unmarshal(raw, &field) != nil {
		return raw, false, nil
	}
	var stored *string
	json.Unmarshal(field["text"], &stored)
	if stored == nil || !isCopy(*stored) {
		return raw, false, nil
	}
	delete(field, "text")
	b, err := marshalRawJSON(field)
	return b, err == nil, err
}

// scrubChat removes a dropped text's copies from one chat of an event: the
// rows' texts and the script state records (translations kept beside the rows).
func scrubChat(raw json.RawMessage, chat string, isCopy storedCopy) (json.RawMessage, bool, error) {
	var c map[string]json.RawMessage
	if json.Unmarshal(raw, &c) != nil {
		return raw, false, nil
	}
	var id *string
	json.Unmarshal(c["chat_id"], &id)
	own := ""
	if id != nil {
		own = *id
	}
	if own != chat {
		return raw, false, nil
	}
	changed := false
	var rows []map[string]json.RawMessage
	if json.Unmarshal(c["rows"], &rows) == nil {
		rowsChanged := false
		for _, r := range rows {
			out, did, err := dropText(r["data"], isCopy)
			if err != nil {
				return raw, false, err
			}
			if did {
				r["data"], rowsChanged = out, true
			}
		}
		if rowsChanged {
			b, err := marshalRawJSON(rows)
			if err != nil {
				return raw, false, err
			}
			c["rows"], changed = b, true
		}
	}
	var vars map[string]json.RawMessage
	if json.Unmarshal(c["scriptstate"], &vars) == nil {
		varsChanged := false
		for k, v := range vars {
			out, did, err := dropText(v, isCopy)
			if err != nil {
				return raw, false, err
			}
			if did {
				vars[k], varsChanged = out, true
			}
		}
		if varsChanged {
			b, err := marshalRawJSON(vars)
			if err != nil {
				return raw, false, err
			}
			c["scriptstate"], changed = b, true
		}
	}
	if !changed {
		return raw, false, nil
	}
	out, err := marshalRawJSON(c)
	return out, err == nil, err
}

func scrubSources(tx *sql.Tx, sessionKey string, turns map[int]bool, text string, keep []string) error {
	// a job that read the same text with other markup (an earlier revision
	// of a row only restyled, kept then for the request it shares) read it
	// too: the jobs of the rows' turns are looked at as well as the jobs
	// whose source holds the text (a source keeps the key it was read with)
	plain := memory.PlainText(text)
	plainPart := fragment(plain)
	raw := fragment(text)
	var rawJSON string
	if plainPart == "" || raw == "" {
		// JobFor stores the source with json.Marshal. The exact JSON string
		// also distinguishes two different images that share an HTML tag.
		encoded, _ := json.Marshal(text)
		raw = string(encoded)
		// A source previously scrubbed can use literal HTML characters.
		unescaped, _ := marshalRawJSON(text)
		rawJSON = string(unescaped)
	}
	q := `SELECT job_id, source FROM gen_jobs WHERE session_key=? AND (INSTR(source, ?)>0`
	args := []any{sessionKey, raw}
	if rawJSON != "" && rawJSON != raw {
		q += ` OR INSTR(source, ?)>0`
		args = append(args, rawJSON)
	}
	if plainPart != "" && plainPart != raw {
		q += ` OR INSTR(source, ?)>0`
		args = append(args, plainPart)
	}
	for id := range turns {
		q += ` OR turn_id=?`
		args = append(args, id)
	}
	all, err := findRows(tx, q+`)`, args...)
	if err != nil {
		return err
	}
	for _, f := range all {
		var src memory.Source
		if json.Unmarshal([]byte(f.body), &src) != nil {
			continue
		}
		// a restyled text another chat still uses keeps its job
		shared := false
		for _, r := range src.Responses {
			if r.Data != "" && r.Data != text && memory.PlainText(r.Data) == plain {
				if used, err := usedElsewhere(tx, sessionKey, r.Data); err != nil {
					return err
				} else if used {
					shared = true
				}
			}
		}
		if shared {
			continue
		}
		changed := false
		for i, r := range src.Responses {
			if r.Data != "" && (r.Data == text || memory.PlainText(r.Data) == plain) {
				src.Responses[i].Data, changed = "", true
			}
		}
		if !changed {
			continue
		}
		b, err := marshalRawJSON(src)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE gen_jobs SET source=? WHERE job_id=?`, string(b), f.id); err != nil {
			return err
		}
		if err := scrubJob(tx, f.id, keep); err != nil {
			return err
		}
	}
	return nil
}

// usedElsewhere says another chat still uses a text: a row of its own, the
// recorded parent source a branch reads, or a past attached to it.
func usedElsewhere(tx *sql.Tx, sessionKey, text string) (bool, error) {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM revisions WHERE session_key<>? AND data=?`, sessionKey, text).Scan(&n); err != nil || n > 0 {
		return n > 0, err
	}
	for _, src := range []struct{ table, column string }{
		{"branch_copies", "source"}, {"session_past", "source"}, {"session_past", "own_source"},
	} {
		match, needle := storedTextMatch(src.column, text)
		q := "SELECT " + src.column + " FROM " + src.table + " WHERE session_key<>? AND " + match
		stored, err := findTexts(tx, q, sessionKey, needle)
		if err != nil {
			return false, err
		}
		for _, r := range stored {
			if sourceHolds(r, text) {
				return true, nil
			}
		}
	}
	return false, nil
}

// Observations may use either JSON encoder. When every character is subject
// to escaping, search the decoded strings. Such text contains no LIKE
// wildcards or '='. An unreadable source is searched as text, as in sourceHolds.
func storedTextMatch(column, text string) (string, string) {
	if part := fragment(text); part != "" {
		return "INSTR(" + column + ", ?)>0", part
	}
	doc := "IF(JSON_VALID(" + column + "), " + column + ", JSON_QUOTE(" + column + "))"
	return "JSON_SEARCH(" + doc + ", 'one', ?, '=') IS NOT NULL", "%" + text + "%"
}

// sourceHolds says a stored source (JSON) has the text as a row's data; an
// unreadable one counts when it holds the text at all.
func sourceHolds(stored, text string) bool {
	var src memory.Source
	if json.Unmarshal([]byte(stored), &src) != nil {
		return strings.Contains(stored, text)
	}
	for _, m := range src.Members {
		if m.Data == text {
			return true
		}
	}
	for _, r := range src.Responses {
		if r.Data == text {
			return true
		}
	}
	return false
}

// heldTexts are the texts a chat holds, as stored and as read (markup out).
func heldTexts(held map[string]bool) []string {
	var out []string
	for t := range held {
		out = append(out, t, memory.PlainText(t))
	}
	return out
}

// quoteTables hold a job's quotes (q) of the turn it read.
var quoteTables = []string{"names", "name_relations", "memories", "mentions", "awareness", "scene_marks", "links"}

// scrubJob clears what a job of a dropped reply holds of it: its request
// and answer keep only their length and fingerprint, and each quote (q) no
// text in keep (what the chat holds, as stored and as read) contains is
// emptied, in the columns, in a memory's stored item and in the search words
// made from it. Such a job read a turn no chat has any more.
func scrubJob(tx *sql.Tx, job int64, keep []string) error {
	var request, response sql.NullString
	if err := tx.QueryRow(`SELECT request, response FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id WHERE j.job_id=?`, job).Scan(&request, &response); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id SET request=?, response=?, read_items=NULL, notes=NULL, request_sha256=NULL WHERE j.job_id=?`, removedText(request), removedText(response), job); err != nil {
		return err
	}
	// answers kept unreadable before a later one was stored
	var unread sql.NullString
	if err := tx.QueryRow(`SELECT unread_answers FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id WHERE j.job_id=?`, job).Scan(&unread); err != nil {
		return err
	}
	if unread.Valid && unread.String != "" {
		var answers []string
		if json.Unmarshal([]byte(unread.String), &answers) == nil {
			for i, a := range answers {
				answers[i] = removedString(a)
			}
			b, err := marshalRawJSON(answers)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE gen_job_payloads SET unread_answers=? WHERE job_id=?`, string(b), job); err != nil {
				return err
			}
		}
	}
	kept := func(q string) bool {
		for _, t := range keep {
			if strings.Contains(t, q) {
				return true
			}
		}
		return false
	}
	for _, table := range quoteTables {
		quotes, err := findTexts(tx, `SELECT DISTINCT q FROM `+table+` WHERE job_id=? AND q<>''`, job)
		if err != nil {
			return err
		}
		for _, q := range quotes {
			if kept(q) {
				continue
			}
			if _, err := tx.Exec(`UPDATE `+table+` SET q='' WHERE job_id=? AND q=?`, job, q); err != nil {
				return err
			}
		}
	}
	return scrubJobIndex(tx, job, kept)
}

// scrubJobIndex brings a memory's stored item and the quote search words in
// line with the quotes left: every quote in a memory's stored item (its own,
// and those under it, as who knows) goes as the columns' did, an emptied
// memory quote leaves its words, and each mentioned target's words are made
// again from the quotes left.
func scrubJobIndex(tx *sql.Tx, job int64, kept func(string) bool) error {
	rows, err := tx.Query(`SELECT id, q, detail FROM memories WHERE job_id=?`, job)
	if err != nil {
		return err
	}
	type item struct {
		id        int64
		q, detail string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.q, &it.detail); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	rows.Close()
	for _, it := range items {
		var v any
		if json.Unmarshal([]byte(it.detail), &v) == nil && dropQuotes(v, kept) {
			b, err := marshalRawJSON(v)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE memories SET detail=? WHERE id=?`, string(b), it.id); err != nil {
				return err
			}
		}
		if it.q == "" {
			if _, err := tx.Exec(`DELETE FROM search_words WHERE job_id=? AND item=? AND field='q'`, job, "M"+strconv.FormatInt(it.id, 10)); err != nil {
				return err
			}
		}
	}
	if err := lifecycleRegistry().each(func(e Extension) error {
		if e.scrubJob == nil {
			return nil
		}
		return e.scrubJob(tx, job, kept)
	}); err != nil {
		return err
	}
	targets, err := findTexts(tx, `SELECT DISTINCT target FROM mentions WHERE job_id=?`, job)
	if err != nil {
		return err
	}
	for _, target := range targets {
		var session string
		if err := tx.QueryRow(`SELECT session_key FROM mentions WHERE job_id=? AND target=? LIMIT 1`, job, target).Scan(&session); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM search_words WHERE job_id=? AND item=? AND field='mention'`, job, target); err != nil {
			return err
		}
		quotes, err := findTexts(tx, `SELECT q FROM mentions WHERE job_id=? AND target=? AND q<>''`, job, target)
		if err != nil {
			return err
		}
		for _, q := range quotes {
			if err := indexMention(tx, session, job, target, q); err != nil {
				return err
			}
		}
	}
	return scrubMarks16(tx, job, kept)
}

// dropQuotes empties every "q" in a stored item that kept does not keep,
// however deep; it says whether one went.
func dropQuotes(v any, kept func(string) bool) bool {
	changed := false
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if q, ok := e.(string); ok && k == "q" && q != "" && !kept(q) {
				x[k], changed = "", true
				continue
			}
			if dropQuotes(e, kept) {
				changed = true
			}
		}
	case []any:
		for _, e := range x {
			if dropQuotes(e, kept) {
				changed = true
			}
		}
	}
	return changed
}

// removedText is what stays of a dropped reply's job's request or answer.
func removedText(s sql.NullString) any {
	if !s.Valid {
		return s
	}
	return removedString(s.String)
}

// removedString is what stays of one such text: its length and fingerprint
// ("" and an already removed text stay as they are).
func removedString(s string) string {
	if s == "" || strings.HasPrefix(s, removedMark) {
		return s
	}
	p := textPrint(s)
	return fmt.Sprintf("%s%d chars, %s)", removedMark, p.Len, p.H)
}

const removedMark = "(removed with the dropped reply: "

// droppedSource says a job's stored source lost a text it read: a reroll or
// an edit dropped it (scrubDropped empties it; a source a job read is never
// otherwise blank).
func droppedSource(src memory.Source) bool {
	for _, r := range src.Responses {
		if r.Data == "" {
			return true
		}
	}
	return false
}

// scrubLateJob runs under the job write transaction after any completion
// path has stored its payload. A reroll can have cleared the source while
// the provider was still returning its answer.
func (d *DB) scrubLateJob(tx *sql.Tx, job Job) error {
	var raw, session string
	err := tx.QueryRow(`SELECT source,session_key FROM gen_jobs WHERE job_id=? FOR UPDATE`, job.ID).Scan(&raw, &session)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	var src memory.Source
	if err := json.Unmarshal([]byte(raw), &src); err != nil {
		return err
	}
	if !droppedSource(src) {
		return nil
	}
	keep, err := heldBy(tx, session)
	if err != nil {
		return err
	}
	if err := scrubJob(tx, job.ID, keep); err != nil {
		return err
	}
	// An in-flight host call can leave another bare observation after the
	// original reroll scrub's observation ceiling. Use the same durable
	// obligation (or synchronous scrub) for the dropped coordinates.
	chat, ok := strings.CutPrefix(session, "chat:")
	if !ok {
		return nil
	}
	held := map[string]bool{}
	for _, text := range keep {
		held[text] = true
	}
	dropped := map[string]bool{}
	for _, prior := range job.readSource.Responses {
		if prior.Data == "" || held[prior.Data] || held[memory.PlainText(prior.Data)] {
			continue
		}
		for _, current := range src.Responses {
			if prior.Key == current.Key && prior.Seq == current.Seq && current.Data == "" {
				dropped[prior.Data] = true
			}
		}
	}
	queued := heldSnapshot{held: held} // written out once for all the texts
	for text := range dropped {
		if d.asyncObservationScrub {
			if err := queued.enqueue(tx, chat, text); err != nil {
				return err
			}
		} else if err := scrubObservations(tx, chat, text, held); err != nil {
			return err
		}
	}
	return nil
}

// heldBy are the texts a stored chat holds (its rows and their revisions),
// as stored and as read: what a late answer for a dropped reply may keep.
func heldBy(tx *sql.Tx, sessionKey string) ([]string, error) {
	var out []string
	for _, q := range []string{`SELECT data FROM turn_members WHERE session_key=?`, `SELECT data FROM revisions WHERE session_key=?`} {
		texts, err := findTexts(tx, q, sessionKey)
		if err != nil {
			return nil, err
		}
		for _, t := range texts {
			out = append(out, t, memory.PlainText(t))
		}
	}
	return out, nil
}

func findTexts(tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
