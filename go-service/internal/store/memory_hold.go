package store

import (
	"database/sql"
	"errors"
	"strconv"
)

// C18 pin and suppress: a
// flag on a memory row. An edit keeps it (the row stays); a remade turn
// carries the original bindings to its new revision; a copy carries the column.
//   - pin: delivered first, without Select, ranking or scene contrast, within
//     its own lane's ceiling (secret or general); a value a later record
//     replaced, or a memory of the turns the request holds, is not delivered
//   - mute: never delivered
const (
	HoldPin  = "pin"
	HoldMute = "mute"
)

// ErrBadHold is a hold other than pin, mute or "" (none).
var ErrBadHold = errors.New("bad_hold")

// holdsOf reads the flags of the jobs' memories: id (M<n>) -> pin | mute.
func (d *DB) holdsOf(jobs []int64) (map[string]string, error) {
	out := map[string]string{}
	if len(jobs) == 0 {
		return out, nil
	}
	err := inJobChunks(jobs, func(in string, args []any) error {
		return d.each(`SELECT id, hold FROM memories WHERE hold<>'' AND job_id IN `+in, args, func(rows *sql.Rows) error {
			var n int64
			var h string
			if err := rows.Scan(&n, &h); err != nil {
				return err
			}
			out["M"+strconv.FormatInt(n, 10)] = h
			return nil
		})
	})
	return out, err
}

// SetMemoryHold sets a memory's flag ("" clears it); the chat's own memories
// only (ownMemory). It reports whether the flag changed.
func (d *DB) SetMemoryHold(chatKey, id, hold string) (bool, error) {
	if hold != "" && hold != HoldPin && hold != HoldMute {
		return false, ErrBadHold
	}
	return againOnConflict(func() (bool, error) { return d.setMemoryHold(chatKey, id, hold) })
}

func (d *DB) setMemoryHold(chatKey, id, hold string) (bool, error) {
	defer d.invalidateKnown() // after the commit
	hint, err := d.memoryJobHint(chatKey, id)
	if err != nil {
		return false, err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// on the job the record is current on (M-28, C-SRC)
	n, _, m, err := ownActiveMemory(tx, chatKey, id, hint)
	if err != nil {
		return false, err
	}
	// a hold set to what it is changes nothing: no mark is made, so the
	// memory is not anchored to its turn by a no-op (M-68)
	var current string
	if err := tx.QueryRow(`SELECT hold FROM memories WHERE id=?`, n).Scan(&current); err != nil {
		return false, err
	}
	if current == hold {
		return false, tx.Commit()
	}
	if err := markMemory(tx, chatKey, n, m, "hold", hold); err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE memories SET hold=? WHERE id=? AND hold<>?`, hold, n, hold)
	if err != nil {
		return false, err
	}
	changed, _ := res.RowsAffected()
	if hold == "" {
		if err := dropEmptyMark(tx, n); err != nil {
			return false, err
		}
	}
	return changed > 0, tx.Commit()
}

// dropEmptyMark removes a memory's mark once nothing the user did is left in
// it (M-68): not edited, not deleted, no hold, no awareness op of the memory
// screen. A released pin was otherwise still an anchor, and the memory was
// carried through every remake instead of retiring with its turn.
func dropEmptyMark(tx *sql.Tx, n int64) error {
	var origin string
	var edited, deleted bool
	var hold string
	err := tx.QueryRow(`SELECT origin, edited, deleted, hold FROM memory_user_marks WHERE memory_id=? FOR UPDATE`, n).Scan(&origin, &edited, &deleted, &hold)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if edited || deleted || hold != "" || len(manualAwarenessOf(origin)) > 0 {
		return nil
	}
	_, err = tx.Exec(`DELETE FROM memory_user_marks WHERE memory_id=?`, n)
	return err
}
