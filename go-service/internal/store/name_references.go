package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

func memoryReferenceSlots(m *memory.Memory, visit func(string, *string)) {
	memory.ReferenceSlots(m, visit)
}

// mapStoredReference also handles retired coordinates, which have a distinct
// namespace but still refer to a persistent record.
func mapStoredReference(r *resolver, ref string) string {
	if inner, ok := strings.CutPrefix(ref, retiredBasisPrefix); ok {
		return retiredBasisPrefix + r.ref(canonicalRecordID(inner))
	}
	if id := canonicalRecordID(ref); id != ref {
		if _, mapped := r.ids[id]; mapped {
			ref = id
		}
	}
	return r.ref(ref)
}

type refOrigin struct{ origin, after string }

func referenceOrigins(tx *sql.Tx, table string, row int64) (map[string]refOrigin, error) {
	out := map[string]refOrigin{}
	rows, err := tx.Query(`SELECT c.path,c.origin_ref,c.after_ref FROM name_ref_changes c WHERE c.row_table=? AND c.row_id=? AND NOT EXISTS (SELECT 1 FROM name_ref_changes n WHERE n.row_table=c.row_table AND n.row_id=c.row_id AND n.path=c.path AND n.id>c.id)`, table, row)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		var v refOrigin
		if err := rows.Scan(&path, &v.origin, &v.after); err != nil {
			return nil, err
		}
		out[path] = v
	}
	return out, rows.Err()
}

// referenceOriginsPage reads referenceOrigins for one page of rows at once.
func referenceOriginsPage(tx *sql.Tx, table string, ids []int64) (map[int64]map[string]refOrigin, error) {
	out := make(map[int64]map[string]refOrigin, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{table}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := tx.Query(`SELECT c.row_id,c.path,c.origin_ref,c.after_ref FROM name_ref_changes c WHERE c.row_table=? AND c.row_id IN (?`+strings.Repeat(",?", len(ids)-1)+`) AND NOT EXISTS (SELECT 1 FROM name_ref_changes n WHERE n.row_table=c.row_table AND n.row_id=c.row_id AND n.path=c.path AND n.id>c.id)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var path string
		var v refOrigin
		if err := rows.Scan(&id, &path, &v.origin, &v.after); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]refOrigin{}
		}
		out[id][path] = v
	}
	return out, rows.Err()
}

// Bounded replay: a global pass never builds one query over every user alias
// and never locks rows that reference none of them. Candidates are found by
// plain (non-locking) reads; only candidate PKs are then locked, in ascending
// order, a bounded batch at a time, and replayed against the live rows.
const (
	replayTableRefs  = 200 // aliases per IN (...) candidate filter
	replayScanPage   = 100 // rows per non-locking candidate page
	replayLockBatch  = 100 // PKs per FOR UPDATE batch (also the batch query's LIMIT)
	replayJournalIDs = 100
)

func chunkStrings(xs []string, n int) [][]string {
	var out [][]string
	for len(xs) > 0 {
		k := min(n, len(xs))
		out = append(out, xs[:k])
		xs = xs[k:]
	}
	return out
}

func chunkIDs(xs []int64, n int) [][]int64 {
	var out [][]int64
	for len(xs) > 0 {
		k := min(n, len(xs))
		out = append(out, xs[:k])
		xs = xs[k:]
	}
	return out
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return "?" + strings.Repeat(",?", n-1)
}

func idArgs(ids []int64) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

func sortedIDs(set map[int64]bool) []int64 {
	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// readIDs runs a non-locking keyset page query whose single column is a PK
// and adds every returned id to set. The query takes the cursor as its first
// argument and returns at most limit rows in ascending order.
func readIDs(tx *sql.Tx, set map[int64]bool, limit int, query string, args ...any) error {
	var after int64
	for {
		rows, err := tx.Query(query, append([]any{after}, args...)...)
		if err != nil {
			return err
		}
		n := 0
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			set[id] = true
			after = id
			n++
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if n < limit {
			return nil
		}
	}
}

// journaledRows adds the rows of table that already carry a replay journal.
func journaledRows(tx *sql.Tx, table string, set map[int64]bool) error {
	return readIDs(tx, set, replayJournalIDs, `SELECT DISTINCT row_id FROM name_ref_changes WHERE row_id>? AND row_table=? ORDER BY row_id LIMIT `+fmt.Sprint(replayJournalIDs), table)
}

// memoryHoldsAlias reports whether a typed reference slot holds an alias key:
// the only unjournaled values the user resolver can rewrite.
func memoryHoldsAlias(m *memory.Memory, r *resolver) bool {
	found := false
	memoryReferenceSlots(m, func(_ string, p *string) {
		ref := strings.TrimPrefix(*p, retiredBasisPrefix)
		if _, ok := r.ids[canonicalRecordID(ref)]; ok {
			found = true
		}
	})
	return found
}

// memoryReplayCandidates finds, without locking, the memories a global
// replay may change: every journaled row, plus every row whose typed slots
// hold an alias key. It reads memories once, one page at a time, whatever
// the number of aliases.
func memoryReplayCandidates(tx *sql.Tx, r *resolver) ([]int64, error) {
	set := map[int64]bool{}
	if err := journaledRows(tx, "memories", set); err != nil {
		return nil, err
	}
	if len(r.ids) == 0 {
		return sortedIDs(set), nil
	}
	var after int64
	for {
		rows, err := tx.Query(`SELECT id,detail FROM memories WHERE id>? ORDER BY id LIMIT `+fmt.Sprint(replayScanPage), after)
		if err != nil {
			return nil, err
		}
		type row struct {
			id     int64
			detail sql.NullString
		}
		page := make([]row, 0, replayScanPage)
		for rows.Next() {
			var v row
			if err := rows.Scan(&v.id, &v.detail); err != nil {
				rows.Close()
				return nil, err
			}
			page = append(page, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		for _, v := range page {
			after = v.id
			if set[v.id] || !v.detail.Valid {
				continue
			}
			var m memory.Memory
			if json.Unmarshal([]byte(v.detail.String), &m) != nil {
				continue // unreadable JSON matches no alias (JSON_CONTAINS gave NULL)
			}
			if memoryHoldsAlias(&m, r) {
				set[v.id] = true
			}
		}
		if len(page) < replayScanPage {
			return sortedIDs(set), nil
		}
	}
}

// tableReplayCandidates finds, without locking, the rows of a reference
// table a global replay may change: journaled rows, plus rows whose
// reference columns hold an alias key.
func tableReplayCandidates(tx *sql.Tx, table string, refCols, aliases []string) ([]int64, error) {
	set := map[int64]bool{}
	if err := journaledRows(tx, table, set); err != nil {
		return nil, err
	}
	for _, chunk := range chunkStrings(aliases, replayTableRefs) {
		in := `IN (` + placeholders(len(chunk)) + `)`
		conds := make([]string, len(refCols))
		var args []any
		for i, col := range refCols {
			conds[i] = col + ` ` + in
			for _, from := range chunk {
				args = append(args, from)
			}
		}
		if err := readIDs(tx, set, replayScanPage, `SELECT id FROM `+table+` WHERE id>? AND (`+strings.Join(conds, " OR ")+`) ORDER BY id LIMIT `+fmt.Sprint(replayScanPage), args...); err != nil {
			return nil, err
		}
	}
	return sortedIDs(set), nil
}

func recordNameRef(tx *sql.Tx, op int64, session string, job int64, table string, row int64, path, origin, before, after string) error {
	_, err := tx.Exec(`INSERT INTO name_ref_changes (merge_id,session_key,job_id,row_table,row_id,path,origin_ref,before_ref,after_ref) VALUES (?,?,?,?,?,?,?,?,?)`, op, session, job, table, row, path, origin, before, after)
	return err
}

// The actual user relations are authoritative, including old rename aliases.
// A revoked merge deletes only its own relation, so existing readers need no
// second state predicate and model disguise relations never enter this map.
func userNameResolver(tx *sql.Tx) (*resolver, error) {
	aliases := map[string]string{}
	rows, err := tx.Query(`SELECT r.name_ref,COALESCE((SELECT c.origin_ref FROM name_ref_changes c WHERE c.row_table='name_relations' AND c.row_id=r.id AND c.path='same_as' ORDER BY c.id DESC LIMIT 1),r.same_as) FROM name_relations r WHERE r.how='user_alias' ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			rows.Close()
			return nil, err
		}
		aliases[a] = b
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	r := &resolver{ids: map[string]string{}}
	for a := range aliases {
		r.ids[a] = canonicalAlias(aliases, a)
	}
	return r, nil
}

func referenceValue(tx *sql.Tx, r *resolver, origins map[string]refOrigin, opFor func(string) int64, session string, job int64, table string, row int64, path, current string, reset bool) (string, error) {
	origin := current
	if old, ok := origins[path]; ok && !reset && old.after == current {
		origin = old.origin
	}
	after := mapStoredReference(r, origin)
	if after != current || reset {
		if err := recordNameRef(tx, opFor(origin), session, job, table, row, path, origin, current, after); err != nil {
			return "", err
		}
	}
	return after, nil
}

// rebaseReferenceLists preserves a surviving list member's complete journal
// when an edit compacts or reorders the list. Removed members lose their
// slots; new members receive fresh origins through the ordinary patch path.
func rebaseReferenceLists(tx *sql.Tx, row int64, before, after *memory.Memory, patch MemoryPatch, origins map[string]refOrigin) (map[string]bool, error) {
	type slot struct{ path, value string }
	group := func(path string) string {
		if i := strings.LastIndexByte(path, '.'); i >= 0 {
			if _, err := strconv.Atoi(path[i+1:]); err == nil {
				return path[:i]
			}
		}
		return path
	}
	collect := func(m *memory.Memory) map[string][]slot {
		out := map[string][]slot{}
		memoryReferenceSlots(m, func(path string, p *string) {
			if patchSuppliesRef(patch, path) {
				g := group(path)
				out[g] = append(out[g], slot{path, *p})
			}
		})
		return out
	}
	old, next := collect(before), collect(after)
	preserved := map[string]bool{}
	for g, prior := range old {
		later := next[g]
		// Scalar replacements use the ordinary reset rule. An about can
		// change between its single and compound forms.
		if len(prior) == 1 && prior[0].path == g && len(later) == 1 && later[0].path == g {
			continue
		}
		moves := map[string]string{}
		used := map[string]bool{}
		for _, s := range later {
			for _, p := range prior {
				if p.value == s.value && !used[p.path] {
					moves[p.path], used[p.path], preserved[s.path] = s.path, true, true
					break
				}
			}
		}
		for _, p := range prior {
			if _, ok := origins[p.path]; !ok {
				continue
			}
			if _, keep := moves[p.path]; keep {
				if _, err := tx.Exec(`UPDATE name_ref_changes SET path=CONCAT('rebase:',path) WHERE row_table='memories' AND row_id=? AND path=?`, row, p.path); err != nil {
					return nil, err
				}
			} else if _, err := tx.Exec(`DELETE FROM name_ref_changes WHERE row_table='memories' AND row_id=? AND path=?`, row, p.path); err != nil {
				return nil, err
			}
			delete(origins, p.path)
		}
		for from, to := range moves {
			if _, err := tx.Exec(`UPDATE name_ref_changes SET path=? WHERE row_table='memories' AND row_id=? AND path=?`, to, row, "rebase:"+from); err != nil {
				return nil, err
			}
		}
	}
	return preserved, nil
}

func memoryNamesOn(q querier, session string, ms ...memory.Memory) (map[string]string, error) {
	var refs []string
	for _, m := range ms {
		memoryReferenceSlots(&m, func(_ string, ref *string) { refs = append(refs, *ref) })
	}
	return scopedDocumentNamesOn(q, session, refs)
}
func referenceNameTypeEqual(a, b string) bool {
	return normalizeTypeKey(a) == normalizeTypeKey(b) || (memory.PersonType(a) && memory.PersonType(b))
}

// writeMemoryMirrors is shared by generation-compatible edits and name replay.
// Awareness and semantic links have independent provenance and are left alone.
func writeMemoryMirrors(tx *sql.Tx, session string, job, id int64, m memory.Memory) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE memories SET body=?,about=?,mode=?,status=?,owner=?,scene=?,detail=? WHERE id=?`, m.Body, m.About, fitRunes(m.Mode, 500), fitRunes(m.Status, 500), fitRunes(m.Owner, 500), fitRunes(m.Scene, 500), string(b), id); err != nil {
		return err
	}
	for _, table := range []string{"memory_was"} {
		if _, err = tx.Exec(`DELETE FROM `+table+` WHERE memory_id=?`, id); err != nil {
			return err
		}
	}
	active, err := activeMemoryJob(tx, job)
	if err != nil {
		return err
	}
	for i, w := range m.Was {
		if !active {
			break
		}
		if _, err = tx.Exec(`INSERT INTO memory_was (memory_id,ord,target) VALUES (?,?,?)`, id, i, w); err != nil {
			return err
		}
	}
	item := fmt.Sprintf("M%d", id)
	for _, q := range []string{`DELETE FROM search_words WHERE session_key=? AND job_id=? AND item=? AND field<>'mention'`, `DELETE FROM search_refs WHERE session_key=? AND job_id=? AND item=?`} {
		if _, err = tx.Exec(q, session, job, item); err != nil {
			return err
		}
	}
	return indexMemory(tx, session, job, item, m)
}

// Page by real PK. At most one page of bodies is retained; affected sessions
// and jobs are metadata only. job=0 replays journaled references globally.
func applyNameReferences(tx *sql.Tx, job, op int64, r *resolver) ([]string, error) {
	return applyNameReferencesBatch(tx, job, opOnly(op), r)
}

func opOnly(op int64) func(string) int64 { return func(string) int64 { return op } }

// applyNameReferencesBatch is one replay pass whose journal rows are recorded
// under opFor(origin): a bulk merge attributes each rewritten slot to the
// merge of its original reference, so each merge stays undoable alone.
func applyNameReferencesBatch(tx *sql.Tx, job int64, opFor func(string) int64, r *resolver) ([]string, error) {
	// Generation already reported unresolved temporary references once.
	probe := *r
	probe.notes = nil
	r = &probe
	changed := map[string]bool{}
	// Only a journaled row or a row holding an alias key can change: a
	// user resolver maps exactly its alias keys and nothing else.
	aliases := make([]string, 0, len(r.ids))
	for from := range r.ids {
		aliases = append(aliases, from)
	}
	sort.Strings(aliases)
	replayed := map[int64]bool{}
	type memoryRow struct {
		id, job      int64
		session, raw string
	}
	readMemories := func(query string, args ...any) ([]memoryRow, error) {
		rows, err := tx.Query(query, args...)
		if err != nil {
			return nil, err
		}
		page := []memoryRow{}
		for rows.Next() {
			var v memoryRow
			if err := rows.Scan(&v.id, &v.session, &v.job, &v.raw); err != nil {
				rows.Close()
				return nil, err
			}
			page = append(page, v)
		}
		err = rows.Err()
		rows.Close()
		return page, err
	}
	// replayMemoryPage rewrites one locked page against the live resolver.
	// A row whose slots no longer hold an alias writes nothing.
	replayMemoryPage := func(page []memoryRow) error {
		var ids []int64
		for _, v := range page {
			if !replayed[v.id] {
				ids = append(ids, v.id)
			}
		}
		pageOrigins, err := referenceOriginsPage(tx, "memories", ids)
		if err != nil {
			return err
		}
		for _, v := range page {
			if replayed[v.id] {
				continue
			}
			replayed[v.id] = true
			var before memory.Memory
			if err = json.Unmarshal([]byte(v.raw), &before); err != nil {
				return err
			}
			// JSON round trip gives independently owned nested lists/pointers.
			var m memory.Memory
			if err = json.Unmarshal([]byte(v.raw), &m); err != nil {
				return err
			}
			origins := pageOrigins[v.id]
			var refErr error
			memoryReferenceSlots(&m, func(path string, p *string) {
				if refErr != nil {
					return
				}
				*p, refErr = referenceValue(tx, r, origins, opFor, v.session, v.job, "memories", v.id, path, *p, false)
			})
			if refErr != nil {
				return refErr
			}
			if reflect.DeepEqual(before, m) {
				continue
			}
			names, err := memoryNamesOn(tx, v.session, before, m)
			if err != nil {
				return err
			}
			if memory.DocText(memory.KnownMemory{Memory: before}, names) != memory.DocText(memory.KnownMemory{Memory: m}, names) {
				if err = unlinkVectors(tx, v.job); err != nil {
					return err
				}
				changed[v.session] = true
			}
			if err = writeMemoryMirrors(tx, v.session, v.job, v.id, m); err != nil {
				return err
			}
		}
		return nil
	}
	if job != 0 {
		var after int64
		for {
			page, err := readMemories(`SELECT id,session_key,job_id,detail FROM memories WHERE id>? AND job_id=? ORDER BY id LIMIT 100 FOR UPDATE`, after, job)
			if err != nil {
				return nil, err
			}
			if len(page) == 0 {
				break
			}
			after = page[len(page)-1].id
			if err := replayMemoryPage(page); err != nil {
				return nil, err
			}
		}
	} else {
		// Global replay (hotfix 1.8.3): find candidates without locks, then
		// lock only those rows by PK in ascending batches and replay under
		// the lock. A scanned row that references no alias is never locked.
		candidates, err := memoryReplayCandidates(tx, r)
		if err != nil {
			return nil, err
		}
		for _, batch := range chunkIDs(candidates, replayLockBatch) {
			page, err := readMemories(`SELECT id,session_key,job_id,detail FROM memories WHERE id IN (`+placeholders(len(batch))+`) ORDER BY id LIMIT `+fmt.Sprint(replayLockBatch)+` FOR UPDATE`, idArgs(batch)...)
			if err != nil {
				return nil, err
			}
			if err := replayMemoryPage(page); err != nil {
				return nil, err
			}
		}
	}
	mentionJobs := map[int64]string{}
	for _, spec := range []struct {
		table string
		cols  []string
	}{
		{"name_relations", []string{"name_ref", "same_as", "how"}}, {"mentions", []string{"target"}},
		{"awareness", []string{"target", "who", "from_who", "ref"}}, {"links", []string{"from_ref", "to_ref"}},
	} {
		replayedRows := map[int64]bool{}
		type tableRow struct {
			id, job int64
			session string
			vals    []string
		}
		// readTable reads one locked page; a manual relation is the
		// operation's edge, not a materialized use.
		readTable := func(filter, limit string, args ...any) ([]tableRow, error) {
			where := filter
			if spec.table == "name_relations" {
				where += ` AND id NOT IN (SELECT relation_id FROM name_merges)`
			}
			rows, err := tx.Query(`SELECT id,session_key,job_id,`+strings.Join(spec.cols, ",")+` FROM `+spec.table+` WHERE `+where+` ORDER BY id`+limit+` FOR UPDATE`, args...)
			if err != nil {
				return nil, err
			}
			page := []tableRow{}
			for rows.Next() {
				v := tableRow{vals: make([]string, len(spec.cols))}
				scan := []any{&v.id, &v.session, &v.job}
				for i := range v.vals {
					scan = append(scan, &v.vals[i])
				}
				if err := rows.Scan(scan...); err != nil {
					rows.Close()
					return nil, err
				}
				page = append(page, v)
			}
			err = rows.Err()
			rows.Close()
			return page, err
		}
		replayTablePage := func(page []tableRow) error {
			var ids []int64
			for _, v := range page {
				if !replayedRows[v.id] {
					ids = append(ids, v.id)
				}
			}
			pageOrigins, err := referenceOriginsPage(tx, spec.table, ids)
			if err != nil {
				return err
			}
			for _, v := range page {
				if replayedRows[v.id] {
					continue
				}
				replayedRows[v.id] = true
				origins := pageOrigins[v.id]
				for i, col := range spec.cols {
					if col == "how" || (spec.table == "name_relations" && col == "name_ref" && v.vals[2] == "user_alias") {
						continue
					}
					next, err := referenceValue(tx, r, origins, opFor, v.session, v.job, spec.table, v.id, col, v.vals[i], false)
					if err != nil {
						return err
					}
					if next == v.vals[i] {
						continue
					}
					if _, err = tx.Exec(`UPDATE `+spec.table+` SET `+col+`=? WHERE id=?`, next, v.id); err != nil {
						return err
					}
					if spec.table == "mentions" {
						mentionJobs[v.job] = v.session
					}
				}
			}
			return nil
		}
		if job != 0 {
			var after int64
			for {
				page, err := readTable(`id>? AND job_id=?`, ` LIMIT 100`, after, job)
				if err != nil {
					return nil, err
				}
				if len(page) == 0 {
					break
				}
				after = page[len(page)-1].id
				if err := replayTablePage(page); err != nil {
					return nil, err
				}
			}
			continue
		}
		var refCols []string
		for _, col := range spec.cols {
			if col != "how" {
				refCols = append(refCols, col)
			}
		}
		candidates, err := tableReplayCandidates(tx, spec.table, refCols, aliases)
		if err != nil {
			return nil, err
		}
		for _, batch := range chunkIDs(candidates, replayLockBatch) {
			page, err := readTable(`id IN (`+placeholders(len(batch))+`)`, "", idArgs(batch)...)
			if err != nil {
				return nil, err
			}
			if err := replayTablePage(page); err != nil {
				return nil, err
			}
		}
	}
	// Mention word rows have no PK; rebuild their derived index from its owner.
	for j, session := range mentionJobs {
		if _, err := tx.Exec(`DELETE FROM search_words WHERE job_id=? AND field='mention'`, j); err != nil {
			return nil, err
		}
		var cursor int64
		for {
			rows, err := tx.Query(`SELECT id,target,q FROM mentions WHERE job_id=? AND id>? ORDER BY id LIMIT 100`, j, cursor)
			if err != nil {
				return nil, err
			}
			type mentionRow struct {
				id        int64
				target, q string
			}
			page := []mentionRow{}
			for rows.Next() {
				var v mentionRow
				if err := rows.Scan(&v.id, &v.target, &v.q); err != nil {
					rows.Close()
					return nil, err
				}
				page = append(page, v)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return nil, err
			}
			if len(page) == 0 {
				break
			}
			for _, v := range page {
				cursor = v.id
				if err := indexMention(tx, session, j, v.target, v.q); err != nil {
					return nil, err
				}
			}
		}
	}
	if err := replayBodyReferences(tx, job, opFor, r); err != nil {
		return nil, err
	}
	out := []string{}
	for s := range changed {
		out = append(out, s)
	}
	return out, nil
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
