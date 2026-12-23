package store

import (
	"database/sql"
	"fmt"

	"archivecenter2/goservice/internal/memory"
)

// identityScope is the job's chat read scope, loaded once per save.
func identityScope(tx *sql.Tx, j Job) ([]memory.ScopedTurn, bool, error) {
	session, found, err := loadSessionOn(tx, j.Session)
	if err != nil || !found {
		return nil, false, err
	}
	return memory.ScopeOf(session), true, nil
}

// generationIdentities reads earlier, visible jobs in the save transaction.
// Reused names keep their original owning job; they are not revision rows.
// persistent lists the IDs visible to this job (strictly earlier turns and
// inherited past); the names are returned with their user_alias canonical IDs
// so a renamed or merged surface and its keeper are one candidate.
func generationIdentities(tx *sql.Tx, j Job, scope []memory.ScopedTurn, found bool) ([]memory.KnownName, map[string]bool, error) {
	var jobs []int64
	var err error
	if found {
		for _, turn := range scope {
			// Strictly causal: neither the chat's own nor a branch-inherited
			// turn at or after this one is read; an attached past always is.
			if !turn.Past && turn.OwnSource().Turn >= j.Turn {
				continue
			}
			id, err := doneJobOf(tx, turn.Source)
			if err == nil && id == 0 && turn.Inherited {
				id, err = doneJobOf(tx, turn.OwnSource())
			}
			if err != nil {
				return nil, nil, err
			}
			if id != 0 {
				jobs = append(jobs, id)
			}
		}
	} else {
		// Jobs can also be saved before a lifecycle session has been persisted.
		err = eachOn(tx, `SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id<? AND state='done' ORDER BY turn_id`, []any{j.Session, j.Turn}, func(rows *sql.Rows) error {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			jobs = append(jobs, id)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	names, err := jobNames(tx, jobs)
	persistent := map[string]bool{}
	if err != nil || len(jobs) == 0 {
		return names, persistent, err
	}
	for _, n := range names {
		persistent[n.ID] = true
	}
	in, args := inJobs(jobs)
	err = eachOn(tx, `SELECT id FROM memories WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		persistent[fmt.Sprintf("M%d", id)] = true
		return nil
	})
	if err == nil {
		err = canonicalNames(tx, names, persistent)
	}
	return names, persistent, err
}

func doneJobOf(tx *sql.Tx, src memory.Source) (int64, error) {
	var id int64
	err := tx.QueryRow(`SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=? AND state='done'`, src.Session, src.Turn, src.Key()).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

func jobNames(tx *sql.Tx, jobs []int64) ([]memory.KnownName, error) {
	names := []memory.KnownName{}
	if len(jobs) == 0 {
		return names, nil
	}
	in, args := inJobs(jobs)
	err := eachOn(tx, `SELECT id,name,type,q FROM names WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
		var id int64
		var n memory.KnownName
		if err := rows.Scan(&id, &n.Name, &n.Type, &n.Q); err != nil {
			return err
		}
		n.ID = fmt.Sprintf("N%d", id)
		names = append(names, n)
		return nil
	})
	return names, err
}

// revisionName rebinds a remake-owned name row (of this job or its parent) by
// the shared comparison key; quoted also requires the same evidence. A name
// with no comparison key (blank) still rebinds by its exact stored spelling.
func revisionName(tx *sql.Tx, j Job, claims revisionClaims, e memory.Entity, quoted bool) (int64, error) {
	key, kind := normalizeNameKey(e.Name), normalizeTypeKey(e.Type)
	if key == "" {
		if quoted {
			return revisionRow(tx, j, claims, "names", `name=? AND type=? AND q=?`, e.Name, e.Type, e.Q)
		}
		return revisionRow(tx, j, claims, "names", `name=? AND type=?`, e.Name, e.Type)
	}
	parent, err := revisionParent(tx, j.ID)
	if err != nil || !parent.Valid {
		return 0, err
	}
	var id int64
	err = eachOn(tx, `SELECT id,name,type,q FROM names WHERE job_id IN (?,?) ORDER BY id`, []any{parent.Int64, j.ID}, func(rows *sql.Rows) error {
		var candidate int64
		var name, typ, q string
		if err := rows.Scan(&candidate, &name, &typ, &q); err != nil {
			return err
		}
		if id == 0 && !claims[fmt.Sprintf("names/%d", candidate)] && normalizeNameKey(name) == key && normalizeTypeKey(typ) == kind && (!quoted || q == e.Q) {
			id = candidate
		}
		return nil
	})
	if err != nil || id == 0 {
		return 0, err
	}
	claims.claim("names", id)
	_, err = tx.Exec(`UPDATE names SET job_id=? WHERE id=?`, j.ID, id)
	return id, err
}

// Reserve exact quotes before unique-name reuse with compatible evidence.
func matchingEntity(e memory.Entity, names []memory.KnownName, claims revisionClaims) int64 {
	return matchEntity(e, names, claims, false)
}

// matchEntity compares by the shared key (Hangul NFC, collapsed whitespace,
// case-sensitive name; case-insensitive type) over distinct canonical IDs.
// A unique exact quote wins. Otherwise an ordinary typed declaration reuses
// the one remaining candidate whatever its quote (the quote disambiguates
// only); an identity declaration (same_as/how) or an untyped name still
// needs compatible evidence. Two or more candidates are never collapsed.
func matchEntity(e memory.Entity, names []memory.KnownName, claims revisionClaims, exactOnly bool) int64 {
	key, kind := normalizeNameKey(e.Name), normalizeTypeKey(e.Type)
	if key == "" {
		return 0
	}
	var candidates, exact []int64
	compatible := map[int64]bool{}
	seen, seenExact := map[int64]bool{}, map[int64]bool{}
	for _, n := range names {
		id, ok := detailID(n.ID, 'N')
		if !ok || claims[fmt.Sprintf("names/%d", id)] || normalizeNameKey(n.Name) != key || normalizeTypeKey(n.Type) != kind {
			continue
		}
		if e.Q != "" && n.Q == e.Q && !seenExact[id] {
			seenExact[id] = true
			exact = append(exact, id)
		}
		if !seen[id] {
			seen[id] = true
			candidates = append(candidates, id)
		}
		// a canonical name is compatible when any of its surfaces is
		if e.Q == "" || n.Q == "" || n.Q == e.Q {
			compatible[id] = true
		}
	}
	if len(exact) == 1 {
		return exact[0]
	}
	if exactOnly || len(candidates) != 1 {
		return 0
	}
	if e.SameAs == "" && e.How == "" && kind != "" {
		return candidates[0]
	}
	if compatible[candidates[0]] {
		return candidates[0]
	}
	return 0
}
