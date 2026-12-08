package store

import (
	"database/sql"
	"fmt"
	"strconv"

	"archivecenter2/goservice/internal/memory"
)

// generationIdentities reads earlier, visible jobs in the save transaction.
// Reused names keep their original owning job; they are not revision rows.
func generationIdentities(tx *sql.Tx, j Job) ([]memory.KnownName, map[string]bool, error) {
	session, found, err := loadSessionOn(tx, j.Session)
	if err != nil {
		return nil, nil, err
	}
	var jobs []int64
	if found {
		for _, turn := range memory.ScopeOf(session) {
			if turn.Source.Session == j.Session && turn.OwnSource().Turn >= j.Turn {
				continue
			}
			lookup := func(src memory.Source) (int64, error) {
				var id int64
				err := tx.QueryRow(`SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=? AND state='done'`, src.Session, src.Turn, src.Key()).Scan(&id)
				if err == sql.ErrNoRows {
					return 0, nil
				}
				return id, err
			}
			id, err := lookup(turn.Source)
			if err == nil && id == 0 && turn.Inherited {
				id, err = lookup(turn.OwnSource())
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
	names := []memory.KnownName{}
	persistent := map[string]bool{}
	if len(jobs) == 0 {
		return names, persistent, nil
	}
	in, args := inJobs(jobs)
	err = eachOn(tx, `SELECT id,name,type,q FROM names WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
		var id int64
		var n memory.KnownName
		if err := rows.Scan(&id, &n.Name, &n.Type, &n.Q); err != nil {
			return err
		}
		n.ID = fmt.Sprintf("N%d", id)
		names = append(names, n)
		persistent[n.ID] = true
		return nil
	})
	if err == nil {
		err = eachOn(tx, `SELECT id FROM memories WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			persistent[fmt.Sprintf("M%d", id)] = true
			return nil
		})
	}
	return names, persistent, err
}

// Reserve exact quotes before unique-name reuse with compatible evidence.
func matchingEntity(e memory.Entity, names []memory.KnownName, claims revisionClaims) int64 {
	return matchEntity(e, names, claims, false)
}

func matchEntity(e memory.Entity, names []memory.KnownName, claims revisionClaims, exactOnly bool) int64 {
	var candidates, exact []int64
	var candidateQ string
	for _, n := range names {
		id, err := strconv.ParseInt(n.ID[1:], 10, 64)
		if err != nil || n.Name != e.Name || n.Type != e.Type || claims[fmt.Sprintf("names/%d", id)] {
			continue
		}
		if n.Q == e.Q {
			exact = append(exact, id)
		}
		candidates = append(candidates, id)
		candidateQ = n.Q
	}
	if len(exact) == 1 {
		return exact[0]
	}
	if !exactOnly && len(candidates) == 1 && (e.Q == "" || candidateQ == "" || candidateQ == e.Q) {
		return candidates[0]
	}
	return 0
}
