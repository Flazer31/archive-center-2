package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// Marks bind to the original item, before the first user mutation. Neither host
// row identity, generation request identity nor embedding document keys change.
func markMemory(tx *sql.Tx, chat string, id int64, origin memory.Memory, column string, value any) error {
	key, e := originKeyOn(tx, origin)
	if e != nil {
		return e
	}
	b, e := json.Marshal(origin)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(`INSERT IGNORE INTO memory_user_marks(memory_id,session_key,origin,origin_key,turn_id) SELECT m.id,m.session_key,?,?,g.turn_id FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE m.id=? AND m.session_key=?`, string(b), key, id, chat); e != nil {
		return e
	}
	if _, e = tx.Exec(`UPDATE memory_user_marks SET `+column+`=? WHERE memory_id=?`, value, id); e != nil {
		return e
	}
	_, e = tx.Exec(`INSERT INTO memory_revisions(job_id,parent_job,operation) SELECT m.job_id,g.parent_job,? FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE m.id=?`, column, id)
	return e
}

// originKey uses source evidence, never output array position or temporary ID.
// Ambiguous evidence is not rebound; the anchored item keeps its existing ID.
func originKey(m memory.Memory) string {
	q := m.Q
	if q == "" {
		q = m.Body
	}
	b, _ := json.Marshal([]string{m.Kind, m.About, m.Owner, m.Slot, q})
	return TextHash(string(b))
}

type carryItem struct {
	id       int64
	preserve bool
	deleted  bool
}

func originKeyOn(tx *sql.Tx, m memory.Memory) (string, error) {
	for _, p := range []*string{&m.About, &m.Owner} {
		if !strings.HasPrefix(*p, "N") {
			continue
		}
		var name string
		err := tx.QueryRow(`SELECT name FROM names WHERE id=?`, strings.TrimPrefix(*p, "N")).Scan(&name)
		if err == nil {
			*p = name
		} else if err != sql.ErrNoRows {
			return "", err
		}
	}
	return originKey(m), nil
}

func revisionParent(tx *sql.Tx, job int64) (sql.NullInt64, error) {
	var parent sql.NullInt64
	err := tx.QueryRow(`SELECT parent_job FROM gen_jobs WHERE job_id=?`, job).Scan(&parent)
	for err == nil && parent.Valid {
		var state string
		var previous sql.NullInt64
		err = tx.QueryRow(`SELECT state,parent_job FROM gen_jobs WHERE job_id=?`, parent.Int64).Scan(&state, &previous)
		if err != nil || state == "done" || !previous.Valid {
			break
		}
		parent = previous
	}
	return parent, err
}

// carryRevision keeps the original IDs and cognition timestamps of anchored
// records. Later-turn references continue to point at those IDs, unchanged.
func carryRevision(tx *sql.Tx, j Job) (map[string]carryItem, error) {
	parent, e := revisionParent(tx, j.ID)
	if e != nil {
		return nil, e
	}
	out := map[string]carryItem{}
	if !parent.Valid {
		return out, nil
	}
	names := map[string]string{}
	nr, e := tx.Query(`SELECT id,name FROM names WHERE session_key=?`, j.Session)
	if e != nil {
		return nil, e
	}
	for nr.Next() {
		var id int64
		var name string
		if e = nr.Scan(&id, &name); e != nil {
			break
		}
		names[fmt.Sprintf("N%d", id)] = name
	}
	if e == nil {
		e = nr.Err()
	}
	nr.Close()
	if e != nil {
		return nil, e
	}
	rows, e := tx.Query(`SELECT m.id,COALESCE(u.origin,m.detail),COALESCE(u.edited,FALSE),COALESCE(u.origin_key,'') FROM memories m LEFT JOIN memory_user_marks u ON u.memory_id=m.id WHERE m.job_id=? AND
	 (u.memory_id IS NOT NULL OR m.hold<>'' OR EXISTS(SELECT 1 FROM search_refs r WHERE r.job_id<>m.job_id AND (r.ref=CONCAT('M',m.id) OR r.ref LIKE CONCAT('M',m.id,'.%')))
	 OR EXISTS(SELECT 1 FROM awareness a WHERE a.job_id<>m.job_id AND (a.target=CONCAT('M',m.id) OR a.target LIKE CONCAT('M',m.id,'.%') OR a.ref=CONCAT('M',m.id) OR a.ref LIKE CONCAT('M',m.id,'.%')))
	 OR EXISTS(SELECT 1 FROM mentions x WHERE x.job_id<>m.job_id AND (x.target=CONCAT('M',m.id) OR x.target LIKE CONCAT('M',m.id,'.%')))
	 OR EXISTS(SELECT 1 FROM links l WHERE l.from_ref=CONCAT('M',m.id) OR l.from_ref LIKE CONCAT('M',m.id,'.%') OR l.to_ref=CONCAT('M',m.id) OR l.to_ref LIKE CONCAT('M',m.id,'.%')))`, parent.Int64)
	if e != nil {
		return nil, e
	}
	var ids []int64
	included := map[int64]bool{}
	duplicates := map[string]bool{}
	add := func(id int64, raw string, preserve bool, key string) error {
		if included[id] {
			return nil
		}
		included[id] = true
		var m memory.Memory
		if e := json.Unmarshal([]byte(raw), &m); e != nil {
			return e
		}
		if key == "" || key == originKey(m) {
			if name, ok := names[m.About]; ok {
				m.About = name
			}
			if name, ok := names[m.Owner]; ok {
				m.Owner = name
			}
			key = originKey(m)
		}
		if _, ok := out[key]; ok {
			duplicates[key] = true
		}
		out[key] = carryItem{id: id, preserve: preserve}
		return nil
	}
	for rows.Next() {
		var id int64
		var raw string
		var edited bool
		var key string
		if e = rows.Scan(&id, &raw, &edited, &key); e != nil {
			break
		}
		ids = append(ids, id)
		if e = add(id, raw, edited, key); e != nil {
			break
		}
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return nil, e
	}
	// Retain each anchor's same-revision evidence closure as well. In particular,
	// a pinned view must not lose the event or condition named by its basis.
	for at := 0; at < len(ids); at++ {
		rows, e := tx.Query(`SELECT DISTINCT m.id,COALESCE(u.origin,m.detail),COALESCE(u.edited,FALSE),COALESCE(u.origin_key,'')
	 FROM search_refs r JOIN memories m ON (r.ref=CONCAT('M',m.id) OR r.ref LIKE CONCAT('M',m.id,'.%'))
	 LEFT JOIN memory_user_marks u ON u.memory_id=m.id WHERE r.job_id=? AND r.item=? AND m.job_id=?`, parent.Int64, fmt.Sprintf("M%d", ids[at]), parent.Int64)
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			var id int64
			var raw string
			var edited bool
			var key string
			if e = rows.Scan(&id, &raw, &edited, &key); e != nil {
				break
			}
			if included[id] {
				continue
			}
			ids = append(ids, id)
			if e = add(id, raw, edited, key); e != nil {
				break
			}
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return nil, e
		}
	}
	// Tombstones have no memory row but retain the origin binding through all
	// remakes of this logical turn.
	rows, e = tx.Query(`SELECT u.memory_id,u.origin,u.origin_key FROM memory_user_marks u WHERE u.session_key=? AND u.turn_id=? AND u.deleted=TRUE`, j.Session, j.Turn)
	if e != nil {
		return nil, e
	}
	for rows.Next() {
		var id int64
		var raw string
		var key string
		if e = rows.Scan(&id, &raw, &key); e != nil {
			break
		}
		if e = add(id, raw, true, key); e != nil {
			break
		}
		var m memory.Memory
		if e = json.Unmarshal([]byte(raw), &m); e != nil {
			break
		}
		if key == "" || key == originKey(m) {
			if name, ok := names[m.About]; ok {
				m.About = name
			}
			if name, ok := names[m.Owner]; ok {
				m.Owner = name
			}
			key = originKey(m)
		}
		it := out[key]
		it.deleted = true
		out[key] = it
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return nil, e
	}
	for key := range duplicates {
		if !out[key].deleted {
			delete(out, key)
		}
	}
	for _, id := range ids {
		if _, e = tx.Exec(`UPDATE memories SET origin_job=COALESCE(origin_job,job_id),job_id=? WHERE id=?`, j.ID, id); e != nil {
			return nil, e
		}
		for _, table := range []string{"search_words", "search_refs"} {
			if _, e = tx.Exec(`UPDATE `+table+` SET job_id=? WHERE job_id=? AND item=?`, j.ID, parent.Int64, fmt.Sprintf("M%d", id)); e != nil {
				return nil, e
			}
		}
		if _, e = tx.Exec(`UPDATE awareness SET job_id=? WHERE job_id=? AND (target=? OR target LIKE ?)`, j.ID, parent.Int64, fmt.Sprintf("M%d", id), fmt.Sprintf("M%d.%%", id)); e != nil {
			return nil, e
		}
	}
	// Keep identity and scene endpoints used by the retained records. Their
	// stable IDs also preserve references from later turns.
	e = carryDependencies(tx, j, parent.Int64)
	return out, e
}

// Bindings retain an opaque identity when the original quotation is discarded.
// The new provenance storage follows the existing source-purge contract.
func scrubMarks16(tx *sql.Tx, job int64, kept func(string) bool) error {
	rows, err := tx.Query(`SELECT u.memory_id,u.origin FROM memory_user_marks u JOIN gen_jobs g ON g.session_key=u.session_key AND g.turn_id=u.turn_id WHERE g.job_id=?`, job)
	if err != nil {
		return err
	}
	type item struct {
		id     int64
		origin string
	}
	var items []item
	for rows.Next() {
		var it item
		if err = rows.Scan(&it.id, &it.origin); err != nil {
			break
		}
		items = append(items, it)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for _, it := range items {
		var v any
		if json.Unmarshal([]byte(it.origin), &v) != nil || !dropQuotes(v, kept) {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE memory_user_marks SET origin=? WHERE memory_id=?`, string(b), it.id); err != nil {
			return err
		}
	}
	return nil
}
