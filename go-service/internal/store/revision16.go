package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// revisionClaims records the prior rows already rebound in one save, so that
// repeated identities in a turn (two people of the same name and type, two
// scenes opened by the same evidence) pair 1-to-1 with the earlier rows in
// their stored order instead of being re-inserted on every remake.
type revisionClaims map[string]bool

func (c revisionClaims) claim(table string, id int64) { c[fmt.Sprintf("%s/%d", table, id)] = true }

// Scenes have no name: their opening evidence and change kind are the identity
// available in output.
func revisionRow(tx *sql.Tx, j Job, claims revisionClaims, table, predicate string, args ...any) (int64, error) {
	parent, err := revisionParent(tx, j.ID)
	if err != nil || !parent.Valid {
		return 0, err
	}
	values := []any{parent.Int64, j.ID}
	values = append(values, args...)
	rows, err := tx.Query(`SELECT id FROM `+table+` WHERE job_id IN (?,?) AND `+predicate+` ORDER BY id`, values...)
	if err != nil {
		return 0, err
	}
	var id int64
	for rows.Next() {
		var candidate int64
		if err = rows.Scan(&candidate); err != nil {
			break
		}
		if !claims[fmt.Sprintf("%s/%d", table, candidate)] {
			id = candidate
			break
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil || id == 0 {
		return 0, err
	}
	claims.claim(table, id)
	_, err = tx.Exec(`UPDATE `+table+` SET job_id=? WHERE id=?`, j.ID, id)
	return id, err
}

func carryDependencies(tx *sql.Tx, j Job, parent int64) error {
	// Read the retained detail, including roles/effects/bases, before issuing writes.
	rows, err := tx.Query(`SELECT detail FROM memories WHERE job_id=?`, j.ID)
	if err != nil {
		return err
	}
	refs := map[string]bool{}
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			break
		}
		var m memory.Memory
		if err = json.Unmarshal([]byte(raw), &m); err != nil {
			break
		}
		for _, r := range memory.MemoryRefs(m) {
			refs[r.Value] = true
		}
		// The scene a retained memory sits in moves with it (with its marks).
		if m.Scene != "" {
			refs[m.Scene] = true
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for _, spec := range []struct{ table, prefix string }{{"names", "N"}, {"scenes", "S"}, {"links", "L"}, {"name_relations", "R"}} {
		rows, err := tx.Query(`SELECT id FROM `+spec.table+` WHERE job_id=?`, parent)
		if err != nil {
			return err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err = rows.Scan(&id); err != nil {
				break
			}
			ids = append(ids, id)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			ref := fmt.Sprintf("%s%d", spec.prefix, id)
			keep := refs[ref]
			var n int
			err = tx.QueryRow(`SELECT (EXISTS(SELECT 1 FROM search_refs WHERE job_id<>? AND ref=?) OR EXISTS(SELECT 1 FROM awareness WHERE job_id<>? AND (target=? OR who=? OR from_who=? OR ref=?)) OR EXISTS(SELECT 1 FROM mentions WHERE job_id<>? AND target=?))`, parent, ref, parent, ref, ref, ref, ref, parent, ref).Scan(&n)
			if err != nil {
				return err
			}
			keep = keep || n != 0
			if spec.table == "links" {
				err = tx.QueryRow(`SELECT COUNT(*) FROM links l WHERE l.id=? AND (EXISTS(SELECT 1 FROM memories m WHERE m.job_id=? AND (l.from_ref=CONCAT('M',m.id) OR l.from_ref LIKE CONCAT('M',m.id,'.%') OR l.to_ref=CONCAT('M',m.id) OR l.to_ref LIKE CONCAT('M',m.id,'.%'))))`, id, j.ID).Scan(&n)
				if err != nil {
					return err
				}
				keep = keep || n != 0
			}
			if !keep {
				continue
			}
			if _, err = tx.Exec(`UPDATE `+spec.table+` SET job_id=? WHERE id=?`, j.ID, id); err != nil {
				return err
			}
		}
	}
	// Dependencies of retained links and identity relations must remain visible too.
	for _, q := range []string{
		`UPDATE names n SET n.job_id=? WHERE n.job_id=? AND (EXISTS(SELECT 1 FROM links l WHERE l.job_id=? AND (l.from_ref=CONCAT('N',n.id) OR l.to_ref=CONCAT('N',n.id))) OR EXISTS(SELECT 1 FROM name_relations r WHERE r.job_id=? AND (r.name_ref=CONCAT('N',n.id) OR r.same_as=CONCAT('N',n.id))))`,
	} {
		if _, err = tx.Exec(q, j.ID, parent, j.ID, j.ID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`UPDATE scene_marks sm SET sm.job_id=? WHERE sm.job_id=? AND EXISTS(SELECT 1 FROM scenes s WHERE s.job_id=? AND sm.scene=CONCAT('S',s.id))`, j.ID, parent, j.ID); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE awareness a SET a.job_id=? WHERE a.job_id=? AND (EXISTS(SELECT 1 FROM names n WHERE n.job_id=? AND a.target=CONCAT('N',n.id)) OR EXISTS(SELECT 1 FROM name_relations r WHERE r.job_id=? AND a.target=CONCAT('R',r.id)) OR EXISTS(SELECT 1 FROM links l WHERE l.job_id=? AND a.target=CONCAT('L',l.id)))`, j.ID, parent, j.ID, j.ID, j.ID)
	return err
}

func sameEffectIdentity(a, b memory.Effect) bool {
	a.EffectUID, b.EffectUID = 0, 0
	a.How, b.How = "", ""
	return reflect.DeepEqual(a, b)
}

// Stable positional effect IDs are part of the persisted reference contract.
// When a carried memory has effect consumers, reserve its old slots. Match
// exact resolved facts; ambiguous or removed facts retain the old evidence.
func stableRevisionEffects(tx *sql.Tx, id int64, m memory.Memory, temp string, r *resolver, preserve bool) (memory.Memory, error) {
	var raw string
	if err := tx.QueryRow(`SELECT detail FROM memories WHERE id=?`, id).Scan(&raw); err != nil {
		return m, err
	}
	var old memory.Memory
	if err := json.Unmarshal([]byte(raw), &old); err != nil {
		return m, err
	}
	var n int
	pattern := fmt.Sprintf("M%d.%%", id)
	// a body event's knows.ref (stored in its detail) consumes a slot too
	// (M-66)
	bodyPattern := fmt.Sprintf(`%%"ref":"M%d.%%`, id)
	err := tx.QueryRow(`SELECT (EXISTS(SELECT 1 FROM search_refs WHERE ref LIKE ?) OR EXISTS(SELECT 1 FROM awareness WHERE target LIKE ? OR ref LIKE ?) OR EXISTS(SELECT 1 FROM mentions WHERE target LIKE ?) OR EXISTS(SELECT 1 FROM links WHERE from_ref LIKE ? OR to_ref LIKE ?) OR EXISTS(SELECT 1 FROM body_events WHERE detail LIKE ?))`, pattern, pattern, pattern, pattern, pattern, pattern, bodyPattern).Scan(&n)
	if err != nil {
		return m, err
	}
	old.EnsureEffectUIDs()
	fresh := m.Effects
	keepSlots := n != 0 || preserve
	var stable []memory.Effect
	if keepSlots {
		stable = append(stable, old.Effects...)
	}
	seq := old.EffectSeq
	claimed := map[int]bool{}
	// an effect is matched with its was read as stored (M-66): a temporary
	// was (m2, m2.1) is resolved first, so a reordered list ([A,B] -> [B,A])
	// finds each effect's old slot, and every reference to an effect, the
	// external ones (a body event's knows.ref) too, keeps reading it
	norm := resolver{ids: r.ids, effects: r.effects, persistent: r.persistent, forbidden: r.forbidden, causal: r.causal}
	for i, e := range fresh {
		e.EffectUID = 0
		cmp := e
		cmp.Was = norm.list(e.Was)
		slot := 0
		for k, prior := range old.Effects {
			uid := old.EffectSlot(k)
			if !claimed[uid] && (sameEffectIdentity(e, prior) || sameEffectIdentity(cmp, prior)) {
				slot = uid
				// A remake can supply closure evidence for an existing effect.
				// An omitted how leaves the stored evidence in place.
				if e.How == "" {
					e.How = prior.How
				}
				if keepSlots {
					stable[k].How = e.How
				}
				break
			}
		}
		if slot == 0 {
			if preserve {
				if temp != "" && r.ids[temp] != "" {
					r.ids[fmt.Sprintf("%s.%d", temp, i+1)] = ""
				}
				continue
			}
			seq++
			slot = seq
			e.EffectUID = slot
			stable = append(stable, e)
		} else if !keepSlots {
			e.EffectUID = slot
			stable = append(stable, e)
		}
		claimed[slot] = true
		if temp != "" && r.ids[temp] != "" {
			r.ids[fmt.Sprintf("%s.%d", temp, i+1)] = fmt.Sprintf("M%d.%d", id, slot)
		}
	}
	m.Effects = stable
	m.EffectSeq = seq
	return m, nil
}

func revisionOriginKeys(tx *sql.Tx, out memory.Output) ([]string, error) {
	names := map[string]string{}
	for _, e := range out.Entities {
		// A blank ID must never rename blank about/owner fields.
		if strings.TrimSpace(e.ID) != "" {
			names[e.ID] = e.Name
		}
	}
	keys := make([]string, len(out.Memories))
	for i, m := range out.Memories {
		// each subject of a composite about ("n1,n2") is read by its name
		m.About = aboutByName(m.About, names)
		if name, ok := names[m.Owner]; ok {
			m.Owner = name
		}
		key, err := originKeyOn(tx, m)
		if err != nil {
			return nil, err
		}
		keys[i] = key
	}
	return keys, nil
}
