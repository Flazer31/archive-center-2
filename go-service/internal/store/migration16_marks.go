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
func migrateMarks16(db *sql.DB, extraOnly ...bool) error {
	var after int64
	query := `SELECT job_id,session_key,turn_id,response FROM gen_jobs WHERE job_id>? AND state='done' AND response IS NOT NULL AND response<>''`
	if len(extraOnly) > 0 && extraOnly[0] {
		query += ` AND EXISTS(SELECT 1 FROM gen_items i WHERE i.job_id=gen_jobs.job_id AND i.arr='memories' AND i.temp_id REGEXP '^(bd|cl)[0-9]+$')`
	}
	query += ` ORDER BY job_id LIMIT 1`
	for {
		var job int64
		var chat, raw string
		var turn int
		err := db.QueryRow(query, after).Scan(&job, &chat, &turn, &raw)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		after = job
		if strings.HasPrefix(raw, removedMark) {
			continue
		}
		out, notes := memory.Parse(raw)
		if memory.Unreadable(notes) {
			continue
		}
		if err = migrateJobMarks16(db, job, chat, turn, out, extraOnly...); err != nil {
			return err
		}
	}
}

func migrateJobMarks16(db *sql.DB, job int64, chat string, turn int, out memory.Output, extraOnly ...bool) error {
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
	issuedTemp := map[int]string{}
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
			issuedTemp[pos] = temp
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	folded, _ := memory.Fold(out, memory.Known{})
	foldCount := map[string]int{}
	for _, m := range folded.Memories {
		foldCount[m.ID]++
	}
	for temp, n := range seen {
		if n > 1 {
			ids[temp] = ""
		}
	}
	effects := map[string]int{}
	for _, m := range folded.Memories {
		effects[m.ID] = len(m.Effects)
	}
	r := resolver{ids: ids, effects: effects}
	for pos, id := range issued {
		if pos < 0 {
			continue
		}
		extra := pos >= len(out.Memories)
		if !extra && len(extraOnly) != 0 && extraOnly[0] {
			continue
		}
		n, e := strconv.ParseInt(strings.TrimPrefix(id, "M"), 10, 64)
		if e != nil {
			continue
		}
		var candidate memory.Memory
		if extra {
			temp := issuedTemp[pos]
			if !(strings.HasPrefix(temp, "bd") || strings.HasPrefix(temp, "cl")) || seen[temp] != 1 || foldCount[temp] > 1 {
				continue
			}
			for _, m := range folded.Memories[len(out.Memories):] {
				if m.ID == temp {
					candidate = m
					break
				}
			}
			// A standing obligation in the original KNOWN may have made
			// Fold skip an earlier closed entry. The issued cl<n> then
			// identifies the later raw closed entry exactly, even if Fold
			// without that historical KNOWN would use a different carrier.
			if candidate.ID == "" && foldCount[temp] == 0 && strings.HasPrefix(temp, "cl") {
				index, err := strconv.Atoi(strings.TrimPrefix(temp, "cl"))
				if err == nil && index > 0 && index <= len(out.Closed) {
					closed := out.Closed[index-1]
					body := closed.How
					if body == "" {
						body = closed.Q
					}
					if closed.Ref != "" && closed.Status != "" && body != "" {
						candidate = memory.Memory{ID: temp, Kind: "event", Body: body, Q: closed.Q,
							Effects: []memory.Effect{{About: closed.Ref, Status: closed.Status}}}
					}
				}
			}
			if candidate.ID == "" {
				continue
			}
		} else {
			candidate = out.Memories[pos]
		}
		origin := r.memory(candidate)
		origin.ID = id
		origin.EnsureEffectUIDs()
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
			current.EnsureEffectUIDs()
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
