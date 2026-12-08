package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// Legacy databases have no user-operation journal. Recover bindings from the
// saved model answer and its issued IDs, without replaying any provider call.
// Jobs whose original answer was already scrubbed stay untouched.
func migrateMarks16(db *sql.DB) error {
	var after int64
	for {
		var job int64
		var chat, raw string
		var turn int
		err := db.QueryRow(`SELECT job_id,session_key,turn_id,response FROM gen_jobs WHERE job_id>? AND state='done' AND response IS NOT NULL AND response<>'' ORDER BY job_id LIMIT 1`, after).Scan(&job, &chat, &turn, &raw)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		after = job
		out, notes := memory.Parse(raw)
		if memory.Unreadable(notes) {
			continue
		}
		if err = migrateJobMarks16(db, job, chat, turn, out); err != nil {
			return err
		}
	}
}

func migrateJobMarks16(db *sql.DB, job int64, chat string, turn int, out memory.Output) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT arr,pos,temp_id,item_id FROM gen_items WHERE job_id=?`, job)
	if err != nil {
		return err
	}
	ids := map[string]string{}
	seen := map[string]int{}
	issued := map[int]string{}
	for rows.Next() {
		var arr, temp, id string
		var pos int
		if err = rows.Scan(&arr, &pos, &temp, &id); err != nil {
			break
		}
		if temp != "" {
			seen[temp]++
			ids[temp] = id
		}
		if arr == "memories" {
			issued[pos] = id
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for temp, n := range seen {
		if n > 1 {
			ids[temp] = ""
		}
	}
	effects := map[string]int{}
	for _, m := range out.Memories {
		effects[m.ID] = len(m.Effects)
	}
	r := resolver{ids: ids, effects: effects}
	for pos, id := range issued {
		if pos < 0 || pos >= len(out.Memories) {
			continue
		}
		n, e := strconv.ParseInt(strings.TrimPrefix(id, "M"), 10, 64)
		if e != nil {
			continue
		}
		origin := r.memory(out.Memories[pos])
		origin.ID = id
		var detail, hold string
		err = tx.QueryRow(`SELECT detail,hold FROM memories WHERE id=?`, n).Scan(&detail, &hold)
		deleted := err == sql.ErrNoRows
		if err != nil && !deleted {
			return err
		}
		edited := false
		if !deleted {
			var current memory.Memory
			if err = json.Unmarshal([]byte(detail), &current); err != nil {
				return err
			}
			before, _ := json.Marshal(origin)
			after, _ := json.Marshal(current)
			edited = !bytes.Equal(before, after)
		}
		if !edited && !deleted && hold == "" {
			continue
		}
		b, err := json.Marshal(origin)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT IGNORE INTO memory_user_marks(memory_id,session_key,origin,origin_key,turn_id,edited,deleted,hold) VALUES (?,?,?,?,?,?,?,?)`, n, chat, string(b), originKey(origin), turn, edited, deleted, hold); err != nil {
			return err
		}
	}
	return tx.Commit()
}
