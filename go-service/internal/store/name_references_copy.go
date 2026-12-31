package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// A copied later job can use an alias created in an unpaired earlier turn.
// Carry only connected user-alias metadata and its origins, never that turn's
// memories or model-declared identities. This matches hydrateUserAliases.
func copyNameDependencies(tx *sql.Tx, destination string, jobs map[int64]int64, sourceJobs []int64, ids map[string]string, rowIDs map[string]int64, rowsByTable map[string][]chatRow, needed map[string]bool, journal, operations []chatRow, allowed map[string]bool) ([]chatRow, []chatRow, error) {
	seenNames, seenEdges, seenOps := map[string]bool{}, map[int64]bool{}, map[int64]bool{}
	for _, op := range operations {
		seenOps[rowInt(op["id"])] = true
	}
	for {
		todo := []string{}
		for name := range needed {
			if strings.HasPrefix(name, "N") && !seenNames[name] {
				todo = append(todo, name)
				seenNames[name] = true
			}
		}
		if len(todo) == 0 {
			break
		}
		for start := 0; start < len(todo); start += 250 {
			part := todo[start:min(start+250, len(todo))]
			in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ")"
			args := []any{destination}
			for i := 0; i < 2; i++ {
				for _, name := range part {
					args = append(args, name)
				}
			}
			where := `how='user_alias' AND session_key<>? AND (name_ref IN ` + in + ` OR same_as IN ` + in + `)`
			if allowed != nil {
				var sessions []string
				for session := range allowed {
					sessions = append(sessions, session)
				}
				sort.Strings(sessions)
				allowedIn := "(" + placeholders(len(sessions)) + ")"
				where += ` AND EXISTS(SELECT 1 FROM names a WHERE CONCAT('N',a.id)=name_relations.name_ref AND a.session_key IN ` + allowedIn + `) AND EXISTS(SELECT 1 FROM names b WHERE CONCAT('N',b.id)=name_relations.same_as AND b.session_key IN ` + allowedIn + `)`
				for i := 0; i < 2; i++ {
					for _, session := range sessions {
						args = append(args, session)
					}
				}
			}
			edges, err := chatRows(tx, "name_relations", where+` ORDER BY id`, args...)
			if err != nil {
				return nil, nil, err
			}
			for _, edge := range edges {
				old := rowInt(edge["id"])
				if seenEdges[old] {
					continue
				}
				seenEdges[old] = true
				needed[rowString(edge["name_ref"])], needed[rowString(edge["same_as"])] = true, true
				ops, err := chatRows(tx, "name_merges", `relation_id=?`, old)
				if err != nil {
					return nil, nil, err
				}
				for _, op := range ops {
					if !seenOps[rowInt(op["id"])] {
						operations = append(operations, op)
						seenOps[rowInt(op["id"])] = true
					}
				}
				if ids[fmt.Sprintf("R%d", old)] != "" {
					continue
				}
				history, err := chatRows(tx, "name_ref_changes", `row_table='name_relations' AND row_id=? ORDER BY id`, old)
				if err != nil {
					return nil, nil, err
				}
				for _, entry := range history {
					for _, col := range []string{"origin_ref", "before_ref", "after_ref"} {
						if v := rowString(entry[col]); strings.HasPrefix(v, "N") {
							needed[v] = true
						}
					}
				}
				if jobs[rowInt(edge["job_id"])] == 0 {
					journal = append(journal, history...)
				}
				edge["job_id"], edge["session_key"] = jobs[sourceJobs[0]], destination
				edge["q"] = ""
				id, err := insertChatRow(tx, "name_relations", edge, "id")
				if err != nil {
					return nil, nil, err
				}
				ids[fmt.Sprintf("R%d", old)], rowIDs[fmt.Sprintf("name_relations/%d", old)] = fmt.Sprintf("R%d", id), id
				edge["id"] = id
				rowsByTable["name_relations"] = append(rowsByTable["name_relations"], edge)
			}
		}
	}
	return journal, operations, nil
}

// Chat copies issue new operation IDs and real row PKs, just as they issue new
// memory/name IDs. They never let a destination undo a source operation.
func copyNameReferenceRecords(tx *sql.Tx, destination string, jobs map[int64]int64, sourceJobs []int64, rowIDs map[string]int64, r *resolver, journal, operations []chatRow) error {
	ops := map[int64]int64{}
	for _, source := range operations {
		row := chatRow{}
		for k, v := range source {
			row[k] = v
		}
		old := rowInt(row["id"])
		oldRel := rowInt(row["relation_id"])
		row["session_key"] = destination
		job := jobs[rowInt(row["job_id"])]
		if job == 0 {
			job = jobs[sourceJobs[0]]
		}
		row["job_id"] = job
		row["keep_ref"], row["merge_ref"] = r.ref(rowString(row["keep_ref"])), r.ref(rowString(row["merge_ref"]))
		rel := rowIDs[fmt.Sprintf("name_relations/%d", oldRel)]
		if rel == 0 && row["undone_at"] == nil {
			relations, err := chatRows(tx, "name_relations", `id=?`, oldRel)
			if err != nil {
				return err
			}
			if len(relations) > 0 {
				edge := relations[0]
				edge["session_key"], edge["job_id"] = destination, job
				edge["q"] = ""
				edge["name_ref"], edge["same_as"] = r.ref(rowString(edge["name_ref"])), r.ref(rowString(edge["same_as"]))
				rel, err = insertChatRow(tx, "name_relations", edge, "id")
				if err != nil {
					return err
				}
			}
		}
		row["relation_id"] = rel
		id, err := insertChatRow(tx, "name_merges", row, "id")
		if err != nil {
			return err
		}
		ops[old] = id
	}
	for _, source := range journal {
		table := rowString(source["row_table"])
		row := rowIDs[table+"/"+rowString(source["row_id"])]
		if row == 0 {
			continue
		} // a deleted row is not recreated by copying its history
		job := jobs[rowInt(source["job_id"])]
		if job == 0 {
			job = jobs[sourceJobs[0]]
		}
		if err := recordNameRef(tx, ops[rowInt(source["merge_id"])], destination, job, table, row, rowString(source["path"]), r.ref(rowString(source["origin_ref"])), r.ref(rowString(source["before_ref"])), r.ref(rowString(source["after_ref"]))); err != nil {
			return err
		}
	}
	for old, id := range ops {
		if _, err := tx.Exec(`UPDATE name_ref_changes SET merge_id=? WHERE session_key=? AND merge_id=?`, id, destination, old); err != nil {
			return err
		}
	}
	return nil
}

// A repeat copy can add or rebind a prop while reusing the destination's jobs
// and merge operations. Reattach its history to those existing operations.
func copyExistingPropNameReferences(tx *sql.Tx, owner, destination string, rowIDs map[string]int64, r *resolver) error {
	mappedRef := func(ref string) (string, error) {
		if mapped := r.ids[ref]; mapped != "" {
			return mapped, nil
		}
		mapped, err := existingPropReference(tx, destination, ref)
		if err == nil && mapped != "" {
			r.ids[ref] = mapped
		}
		return mapped, err
	}
	for key, destID := range rowIDs {
		sourceID, prop := strings.CutPrefix(key, "prop_archives/")
		if !prop {
			continue
		}
		journal, err := chatRows(tx, "name_ref_changes", `session_key=? AND row_table='prop_archives' AND row_id=?
			AND NOT EXISTS (SELECT 1 FROM name_ref_changes newer WHERE newer.row_table='prop_archives'
				AND newer.row_id=name_ref_changes.row_id AND newer.merge_id=name_ref_changes.merge_id
				AND newer.id>name_ref_changes.id) ORDER BY id`, owner, sourceID)
		if err != nil {
			return err
		}
		for _, row := range journal {
			var refs [3]string
			for i, column := range []string{"origin_ref", "before_ref", "after_ref"} {
				refs[i], err = mappedRef(rowString(row[column]))
				if err != nil {
					return err
				}
			}
			if refs[0] == "" || refs[1] == "" || refs[2] == "" {
				continue
			}
			var merge int64
			if sourceMerge := rowInt(row["merge_id"]); sourceMerge != 0 {
				ops, err := chatRows(tx, "name_merges", `id=?`, sourceMerge)
				if err != nil {
					return err
				}
				if len(ops) == 0 {
					continue
				}
				keep, err := mappedRef(rowString(ops[0]["keep_ref"]))
				if err != nil {
					return err
				}
				from, err := mappedRef(rowString(ops[0]["merge_ref"]))
				if err != nil {
					return err
				}
				err = tx.QueryRow(`SELECT id FROM name_merges WHERE session_key=? AND keep_ref=? AND merge_ref=?
					AND created_at=? AND undone_at IS NULL ORDER BY id LIMIT 1`, destination, keep, from, ops[0]["created_at"]).Scan(&merge)
				if err == sql.ErrNoRows {
					continue
				}
				if err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO name_ref_changes (merge_id,session_key,job_id,row_table,row_id,path,origin_ref,before_ref,after_ref)
				SELECT ?,p.session_key,p.job_id,'prop_archives',p.id,?,?,?,? FROM prop_archives p
				WHERE p.session_key=? AND p.id=? AND NOT EXISTS (
					SELECT 1 FROM name_ref_changes c WHERE c.row_table='prop_archives' AND c.row_id=p.id AND c.merge_id=?
				)`, merge, row["path"], refs[0], refs[1], refs[2], destination, destID, merge); err != nil {
				return err
			}
		}
	}
	return nil
}

func remapNameReferenceRecords(tx *sql.Tx, key string, r *resolver) error {
	for _, spec := range []struct {
		table string
		cols  []string
	}{{"name_merges", []string{"keep_ref", "merge_ref"}}, {"name_ref_changes", []string{"origin_ref", "before_ref", "after_ref"}}} {
		var after int64
		for {
			rows, err := chatRows(tx, spec.table, `session_key=? AND id>? ORDER BY id LIMIT 100`, key, after)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				break
			}
			for _, row := range rows {
				after = rowInt(row["id"])
				sets := []string{}
				args := []any{}
				for _, col := range spec.cols {
					sets = append(sets, col+"=?")
					args = append(args, r.ref(rowString(row[col])))
				}
				args = append(args, after)
				if _, err := tx.Exec(`UPDATE `+spec.table+` SET `+strings.Join(sets, ",")+` WHERE id=?`, args...); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// A materialized child owns its existing edits and body settings. Their
// reference coordinates must follow the new copies of the parent IDs.
func remapChatMarksAndSettings(tx *sql.Tx, key string, r *resolver) error {
	marks, err := chatRows(tx, "memory_user_marks", `session_key=?`, key)
	if err != nil {
		return err
	}
	for _, row := range marks {
		raw := rowString(row["origin"])
		var m memory.Memory
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return err
		}
		beforeKey, err := originKeyOn(tx, m)
		if err != nil {
			return err
		}
		m = r.memory(m)
		m.ID = mapStoredReference(r, m.ID)
		manual := manualAwarenessOf(raw)
		for i := range manual {
			manual[i].Who = mapStoredReference(r, manual[i].Who)
		}
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		origin, err := withManualAwareness(string(b), manual)
		if err != nil {
			return err
		}
		originHash := rowString(row["origin_key"])
		if originHash == "" || originHash == beforeKey {
			originHash, err = originKeyOn(tx, m)
			if err != nil {
				return err
			}
		}
		id := mapStoredReference(r, "M"+rowString(row["memory_id"]))
		if _, err := tx.Exec(`UPDATE memory_user_marks SET memory_id=?, origin=?, origin_key=? WHERE memory_id=? AND session_key=?`, strings.TrimPrefix(id, "M"), origin, originHash, row["memory_id"], key); err != nil {
			return err
		}
	}
	return lifecycleRegistry().each(func(e Extension) error {
		if e.copyNameReferences == nil {
			return nil
		}
		return e.copyNameReferences(tx, key, r)
	})
}
