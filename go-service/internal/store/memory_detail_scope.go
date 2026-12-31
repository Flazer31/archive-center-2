package store

import (
	"database/sql"
	"encoding/json"
	"strings"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// detailTurn projects one local logical turn, then uses the same Own and
// turnJobs rules as the list/delivery readers. No parent session is loaded:
// branch_copies is the source the child actually recorded, even after rerolls.
func (d *DB) detailTurn(chat string, id int) (memory.ScopedTurn, int, error) {
	t := &lifecycle.Turn{ID: id}
	var dates sql.NullString
	err := d.sql.QueryRow(`SELECT greeting, confirmed, inactive, off, dates FROM logical_turns WHERE session_key=? AND turn_id=?`, chat, id).
		Scan(&t.Greeting, &t.Confirmed, &t.Inactive, &t.Off, &dates)
	if err == sql.ErrNoRows {
		return memory.ScopedTurn{}, 0, ErrMemoryNotFound
	}
	if err != nil {
		return memory.ScopedTurn{}, 0, err
	}
	if t.Greeting || t.Inactive {
		return memory.ScopedTurn{}, 0, ErrMemoryNotFound
	}
	if dates.Valid {
		if err = json.Unmarshal([]byte(dates.String), &t.Dates); err != nil {
			return memory.ScopedTurn{}, 0, err
		}
	}
	err = d.each(`SELECT member_key, data, state FROM turn_members WHERE session_key=? AND turn_id=? ORDER BY ord`, []any{chat, id}, func(rows *sql.Rows) error {
		m := &lifecycle.Member{}
		var st string
		if err := rows.Scan(&m.Key, &m.Data, &st); err != nil {
			return err
		}
		decodeMemberState(m, st)
		t.Members = append(t.Members, m)
		return nil
	})
	if err != nil {
		return memory.ScopedTurn{}, 0, err
	}
	restoreLegacyMemberOff(t)
	// Only the newest revision is needed by SourceOf/WholeSourceOf. Older
	// revisions and other turns' bodies never cross this read boundary.
	err = d.each(`SELECT r.row_key, r.state, r.generation_id, r.off, v.seq, v.data, v.generation_id
		FROM response_rows r LEFT JOIN revisions v ON v.session_key=r.session_key AND v.row_key=r.row_key
		AND v.seq=(SELECT MAX(x.seq) FROM revisions x WHERE x.session_key=r.session_key AND x.row_key=r.row_key)
		WHERE r.session_key=? AND r.turn_id=? ORDER BY r.ord`, []any{chat, id}, func(rows *sql.Rows) error {
		r := &lifecycle.ResponseRow{}
		var seq sql.NullInt64
		var data, gen sql.NullString
		if err := rows.Scan(&r.Key, &r.State, &r.Gen, &r.Off, &seq, &data, &gen); err != nil {
			return err
		}
		if seq.Valid {
			r.Revisions = []lifecycle.Revision{{Seq: int(seq.Int64), Data: data.String, GenerationID: gen.String}}
		}
		t.Responses = append(t.Responses, r)
		return nil
	})
	if err != nil {
		return memory.ScopedTurn{}, 0, err
	}
	s := lifecycle.Restore(chat, []*lifecycle.Turn{t}, nil)
	err = d.sql.QueryRow(`SELECT parent_chat, parent_message, COALESCE(copies_chat,''), COALESCE(copies_message,'') FROM session_branch WHERE session_key=?`, chat).
		Scan(&s.BranchOf[0], &s.BranchOf[1], &s.CopiesOf[0], &s.CopiesOf[1])
	if err != nil && err != sql.ErrNoRows {
		return memory.ScopedTurn{}, 0, err
	}
	var c lifecycle.Copy
	err = d.sql.QueryRow(`SELECT own_key, source FROM branch_copies WHERE session_key=? AND turn_id=?`, chat, id).Scan(&c.Own, &c.Source)
	if err != nil && err != sql.ErrNoRows {
		return memory.ScopedTurn{}, 0, err
	}
	if err == nil {
		s.Copies = map[int]lifecycle.Copy{id: c}
	}
	var place int
	if err = d.sql.QueryRow(`SELECT COUNT(*) FROM logical_turns WHERE session_key=? AND NOT greeting AND NOT inactive AND turn_id<=?`, chat, id).Scan(&place); err != nil {
		return memory.ScopedTurn{}, 0, err
	}
	return memory.Own(s)[0], place, nil
}

type detailScope struct {
	db   *DB
	chat string
	jobs map[int64]*DetailLocator
}

func detailReferenceBase(ref string) (string, bool) {
	base, _, _ := strings.Cut(ref, ".")
	base = canonicalRecordID(base)
	return base, canonicalIDPattern.MatchString(base)
}

// retiredDetailSource uses the live remake lineage to verify that a former
// job belongs to a turn the chat can still read. It never loads retired text.
func (s *detailScope) retiredDetailSource(job int64) (*DetailLocator, error) {
	var session string
	var turn int
	err := s.db.sql.QueryRow(`SELECT session_key,turn_id FROM gen_jobs WHERE job_id=? AND source_key=CONCAT('remade:',job_id)`, job).Scan(&session, &turn)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for {
		var next int64
		err = s.db.sql.QueryRow(`SELECT job_id FROM gen_jobs WHERE session_key=? AND turn_id=? AND parent_job=? AND job_id>? ORDER BY job_id LIMIT 1`, session, turn, job, job).Scan(&next)
		if err == sql.ErrNoRows {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		loc, err := s.locate(next)
		if err != nil || loc != nil {
			return loc, err
		}
		job = next
	}
}

func (s *detailScope) unavailableReference(r DetailRelated, id string, job int64) (DetailRelated, error) {
	r.Status = "out_of_scope"
	loc, err := s.retiredDetailSource(job)
	if err != nil || loc == nil {
		return r, err
	}
	r.Status = "retired"
	if _, ok := detailID(id, 'M'); ok {
		r.Secret, err = s.followEvidence(id, loc.Turn, map[string]int{})
	} else {
		r.Secret, err = s.protected(id)
	}
	return r, err
}

// The detail flag reports whether any of the scoped provenance is protected.
// Walk reference and retirement metadata only; retired coordinates never
// grant access to a record body or to the source text that informed it.
func (s *detailScope) evidenceProtected(refs []detailRef, before int, root string) (bool, error) {
	seen := map[string]int{root: before}
	for _, ref := range refs {
		switch ref.field {
		case "about", "basis.from", "basis.ref":
			if secret, err := s.followEvidence(ref.id, before, seen); err != nil || secret {
				return secret, err
			}
		}
	}
	return false, nil
}

func (s *detailScope) followEvidence(ref string, before int, seen map[string]int) (bool, error) {
	id, ok := detailReferenceBase(ref)
	if !ok || seen[id] >= before {
		return false, nil
	}
	seen[id] = before
	if _, isMemory := detailID(id, 'M'); !isMemory {
		node, err := s.node(id)
		return node.Secret, err
	}
	var job int64
	err := s.db.sql.QueryRow(`SELECT job_id FROM memories WHERE id=?`, id[1:]).Scan(&job)
	if err == sql.ErrNoRows {
		err = s.db.sql.QueryRow(`SELECT job_id FROM gen_items WHERE item_id=? ORDER BY job_id DESC LIMIT 1`, id).Scan(&job)
		if err == sql.ErrNoRows {
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	loc, err := s.locate(job)
	if err != nil {
		return false, err
	}
	var refs []string
	readRef := func(rows *sql.Rows) error {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return err
		}
		refs = append(refs, ref)
		return nil
	}
	if loc == nil {
		loc, err = s.retiredDetailSource(job)
		if err != nil || loc == nil || loc.Turn > before {
			return false, err
		}
		err = s.db.each(`SELECT IF(kind=?, '', ref) FROM awareness WHERE job_id=? AND target=? AND kind IN (?,?)`,
			[]any{retiredBasisKind, loc.Job, retiredBasisPrefix + id, retiredBasisKind, retiredSourceKind}, readRef)
	} else {
		if loc.Turn > before {
			return false, nil
		}
		if protected, err := s.protected(id); err != nil || protected {
			return protected, err
		}
		err = s.db.each(`SELECT ref FROM search_refs WHERE job_id=? AND item=? AND field IN ('at','about','basis','basis_from')`, []any{job, id}, readRef)
	}
	if err != nil {
		return false, err
	}
	for _, source := range refs {
		if source == "" {
			return true, nil // text-free retired boundary marker
		}
		if protected, err := s.followEvidence(source, loc.Turn, seen); err != nil || protected {
			return protected, err
		}
	}
	return false, nil
}

// locate checks a job against the chat's existing read scope, reading bodies
// only for the candidate local turn. The cache holds small locators, not text.
func (s *detailScope) locate(job int64) (*DetailLocator, error) {
	if loc, ok := s.jobs[job]; ok {
		return loc, nil
	}
	var session, key string
	var turn int
	err := s.db.sql.QueryRow(`SELECT session_key, turn_id, source_key FROM gen_jobs WHERE job_id=?`, job).Scan(&session, &turn, &key)
	if err == sql.ErrNoRows {
		s.jobs[job] = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var locals []int
	if session == s.chat {
		locals = append(locals, turn)
	}
	err = s.db.each(`SELECT turn_id FROM branch_copies WHERE session_key=? AND JSON_UNQUOTE(JSON_EXTRACT(source,'$.session'))=? AND JSON_EXTRACT(source,'$.turn')=? ORDER BY turn_id`, []any{s.chat, session, turn}, func(rows *sql.Rows) error {
		var id int
		if err := rows.Scan(&id); err != nil {
			return err
		}
		locals = append(locals, id)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, id := range locals {
		t, place, err := s.db.detailTurn(s.chat, id)
		if err == ErrMemoryNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		if t.Off {
			continue
		}
		jobs, _, err := s.db.turnJobs(t)
		if err != nil {
			return nil, err
		}
		for _, j := range jobs {
			if j == job {
				loc := &DetailLocator{TurnID: id, Turn: place, SourceSession: session, SourceTurn: turn, SourceKey: key, Job: job, Inherited: session != s.chat}
				s.jobs[job] = loc
				return loc, nil
			}
		}
	}
	s.jobs[job] = nil
	return nil, nil
}
