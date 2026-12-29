package store

import (
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"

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
func generationIdentities(tx *sql.Tx, j Job, scope []memory.ScopedTurn, found bool, requested ...identityReferences) ([]memory.KnownName, map[string]bool, error) {
	var jobs []int64
	var err error
	if found {
		visible := make([]memory.ScopedTurn, 0, len(scope))
		for _, turn := range scope {
			// Strictly causal: neither the chat's own nor a branch-inherited
			// turn at or after this one is read; an attached past always is.
			if turn.Past || turn.OwnSource().Turn < j.Turn {
				visible = append(visible, turn)
			}
		}
		ids, _, err := turnJobsOn(tx, visible)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range ids {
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
	var names []memory.KnownName
	if len(requested) == 0 || requested[0].matchNames {
		names, err = jobNames(tx, jobs)
	}
	persistent := map[string]bool{}
	if err != nil || len(jobs) == 0 {
		return names, persistent, err
	}
	for _, n := range names {
		persistent[n.ID] = true
	}
	if len(requested) != 0 {
		refs := requested[0]
		if !refs.matchNames {
			if err := visibleIdentityIDs(tx, jobs, "names", "N", refs.names, persistent); err != nil {
				return nil, nil, err
			}
		}
		if err := visibleIdentityIDs(tx, jobs, "memories", "M", refs.memories, persistent); err != nil {
			return nil, nil, err
		}
		if err := visibleIdentityIDs(tx, jobs, "name_relations", "R", refs.relations, persistent); err != nil {
			return nil, nil, err
		}
		if err := visibleRetiredIDs(tx, jobs, retiredIdentityTargets(refs.memories), persistent); err != nil {
			return nil, nil, err
		}
		return names, persistent, canonicalNames(tx, names, persistent)
	}
	err = inJobChunks(jobs, func(in string, args []any) error {
		return eachOn(tx, `SELECT id FROM memories WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			persistent[fmt.Sprintf("M%d", id)] = true
			return nil
		})
	})
	if err == nil {
		err = inJobChunks(jobs, func(in string, args []any) error {
			return eachOn(tx, `SELECT id FROM name_relations WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
				var id int64
				if err := rows.Scan(&id); err != nil {
					return err
				}
				persistent["R"+strconv.FormatInt(id, 10)] = true
				return nil
			})
		})
	}
	if err == nil {
		err = inJobChunks(jobs, func(in string, args []any) error {
			return eachOn(tx, `SELECT target FROM awareness WHERE job_id IN `+in+retiredIdentityKind, args, func(rows *sql.Rows) error {
				var target string
				if err := rows.Scan(&target); err != nil {
					return err
				}
				persistent[strings.TrimPrefix(target, retiredBasisPrefix)] = true
				return nil
			})
		})
	}
	if err == nil {
		err = canonicalNames(tx, names, persistent)
	}
	return names, persistent, err
}

const retiredIdentityKind = ` AND kind IN ('retired_basis','retired_source')`

func retiredIdentityTargets(ids []int64) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, retiredBasisPrefix+"M"+strconv.FormatInt(id, 10))
	}
	return out
}

// A prior active revision can expose a retired coordinate as evidence for
// awareness. It remains causally visible without reactivating its old text.
func visibleRetiredIDs(tx *sql.Tx, jobs []int64, targets []string, persistent map[string]bool) error {
	if len(targets) == 0 {
		return nil
	}
	visible := make(map[int64]bool, len(jobs))
	for _, job := range jobs {
		visible[job] = true
	}
	return ltmStrings(targets, func(in string, args []any) error {
		return eachOn(tx, `SELECT job_id,target FROM awareness WHERE target IN `+in+retiredIdentityKind, args, func(rows *sql.Rows) error {
			var job int64
			var target string
			if err := rows.Scan(&job, &target); err != nil {
				return err
			}
			if visible[job] {
				persistent[strings.TrimPrefix(target, retiredBasisPrefix)] = true
			}
			return nil
		})
	})
}

type identityReferences struct {
	matchNames      bool
	names, memories []int64
	relations       []int64
}

func outputIdentityReferences(out memory.Output) identityReferences {
	refs := identityReferences{matchNames: len(out.Entities) != 0}
	names, memories, relations := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	add := func(ref string) {
		ref = strings.TrimPrefix(ref, retiredBasisPrefix)
		base, _, _ := strings.Cut(ref, ".")
		base = canonicalRecordID(memory.PersistentCase(base))
		if id, ok := detailID(base, 'M'); ok && !memories[id] {
			memories[id] = true
			refs.memories = append(refs.memories, id)
		}
		if id, ok := detailID(base, 'N'); ok && !names[id] {
			names[id] = true
			refs.names = append(refs.names, id)
		}
		if id, ok := detailID(base, 'R'); ok && !relations[id] {
			relations[id] = true
			refs.relations = append(refs.relations, id)
		}
	}
	for _, m := range out.Memories {
		if m.Basis != nil {
			basis := *m.Basis
			m.Basis = &basis
		}
		m.Effects = slices.Clone(m.Effects)
		memoryReferenceSlots(&m, func(_ string, p *string) { add(*p) })
	}
	awareness := func(a memory.Awareness) {
		for _, group := range [][]string{a.Unaware, a.HideFrom, a.AllowTo} {
			for _, ref := range group {
				add(ref)
			}
		}
		for _, k := range a.Knows {
			add(k.Who)
			add(k.From)
			add(k.Ref)
		}
	}
	for _, e := range out.Entities {
		add(e.SameAs)
		awareness(e.Awareness)
	}
	for _, scene := range out.Scenes {
		add(scene.Ref)
		add(scene.ID)
	}
	for _, link := range out.Links {
		add(link.From)
		add(link.To)
		awareness(link.Awareness)
	}
	for _, event := range out.BodyEvents {
		memory.BodyReferenceSlots(&event, func(_ string, p *string) { add(strings.TrimSpace(*p)) })
	}
	return refs
}

func visibleIdentityIDs(tx *sql.Tx, jobs []int64, table, prefix string, ids []int64, persistent map[string]bool) error {
	if len(ids) == 0 {
		return nil
	}
	visible := make(map[int64]bool, len(jobs))
	for _, job := range jobs {
		visible[job] = true
	}
	return inJobChunks(ids, func(in string, args []any) error {
		return eachOn(tx, `SELECT id,job_id FROM `+table+` WHERE id IN `+in, args, func(rows *sql.Rows) error {
			var id, job int64
			if err := rows.Scan(&id, &job); err != nil {
				return err
			}
			if visible[job] {
				persistent[prefix+strconv.FormatInt(id, 10)] = true
			}
			return nil
		})
	})
}

// forbiddenGenerationRefs checks the owners of referenced IDs outside the
// visible scope. Missing rows and unrelated sessions have no causal order
// relative to this job.
func forbiddenGenerationRefs(tx *sql.Tx, j Job, refs identityReferences, persistent map[string]bool) (map[string]bool, error) {
	forbidden := map[string]bool{}
	foreign := map[string][]string{}
	for _, group := range []struct {
		table, prefix string
		ids           []int64
	}{
		{"memories", "M", refs.memories},
		{"names", "N", refs.names},
		{"name_relations", "R", refs.relations},
	} {
		var pending []int64
		for _, id := range group.ids {
			if !persistent[group.prefix+strconv.FormatInt(id, 10)] {
				pending = append(pending, id)
			}
		}
		if len(pending) == 0 {
			continue
		}
		err := inJobChunks(pending, func(in string, args []any) error {
			return eachOn(tx, `SELECT r.id,g.session_key,g.turn_id FROM `+group.table+
				` r JOIN gen_jobs g ON g.job_id=r.job_id WHERE r.id IN `+in, args, func(rows *sql.Rows) error {
				var id int64
				var session string
				var turn int
				if err := rows.Scan(&id, &session, &turn); err != nil {
					return err
				}
				ref := group.prefix + strconv.FormatInt(id, 10)
				if session != j.Session {
					foreign[session] = append(foreign[session], ref)
				} else if turn > j.Turn {
					forbidden[ref] = true
				}
				return nil
			})
		})
		if err != nil {
			return nil, err
		}
	}
	if err := forbidLineageRefs(tx, j.Session, foreign, forbidden); err != nil {
		return nil, err
	}
	return forbidden, nil
}

// Traverse ancestors and descendants independently so that sharing an
// ancestor does not place two siblings in each other's lineage.
func forbidLineageRefs(tx *sql.Tx, session string, foreign map[string][]string, forbidden map[string]bool) error {
	directions := []string{
		`SELECT parent_chat FROM session_branch WHERE session_key=?
			UNION SELECT copies_chat FROM session_branch WHERE session_key=?
			UNION SELECT from_chat FROM session_past WHERE session_key=?
			UNION SELECT source_chat FROM session_past WHERE session_key=?
			UNION SELECT own_chat FROM session_past WHERE session_key=?`,
		`SELECT session_key FROM session_branch WHERE parent_chat=? OR copies_chat=?
			UNION SELECT session_key FROM session_past WHERE from_chat=? OR source_chat=? OR own_chat=?`,
	}
	for _, query := range directions {
		seen := map[string]bool{session: true}
		queue := []string{session}
		for len(queue) > 0 && len(foreign) > 0 {
			key := queue[0]
			queue = queue[1:]
			err := eachOn(tx, query, []any{key, key, key, key, key}, func(rows *sql.Rows) error {
				var next sql.NullString
				if err := rows.Scan(&next); err != nil {
					return err
				}
				if next.String != "" && !seen[next.String] {
					seen[next.String] = true
					queue = append(queue, next.String)
					for _, ref := range foreign[next.String] {
						forbidden[ref] = true
					}
					delete(foreign, next.String)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func identitiesForOutput(tx *sql.Tx, j Job, refs identityReferences) ([]memory.KnownName, map[string]bool, error) {
	parent, err := revisionParent(tx, j.ID)
	if err != nil {
		return nil, nil, err
	}
	// Remakes can retain effect slots whose references are absent from
	// the answer, so keep the complete membership read for them.
	var reads []identityReferences
	if !parent.Valid {
		if !refs.matchNames && len(refs.names)+len(refs.memories)+len(refs.relations) == 0 {
			return nil, nil, nil
		}
		reads = append(reads, refs)
		scope, handled, err := identityScopeForOutput(tx, j, refs)
		if err != nil {
			return nil, nil, err
		}
		if handled {
			return generationIdentities(tx, j, scope, true, refs)
		}
	}
	scope, found, err := identityScope(tx, j)
	if err != nil {
		return nil, nil, err
	}
	return generationIdentities(tx, j, scope, found, reads...)
}

// identityScopeForOutput reads source text only for turns that could own a
// requested ID or a name surface. Branches and attached past still use their
// full canonical scope, including parent preference and branch fallback.
func identityScopeForOutput(tx *sql.Tx, j Job, refs identityReferences) ([]memory.ScopedTurn, bool, error) {
	var stored, past, branch bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM logical_turns WHERE session_key=?),
		EXISTS(SELECT 1 FROM session_past WHERE session_key=?),
		EXISTS(SELECT 1 FROM session_branch WHERE session_key=? AND copies_chat<>'')`,
		j.Session, j.Session, j.Session).Scan(&stored, &past, &branch)
	if err != nil || !stored || past || branch {
		return nil, false, err
	}
	turns := map[int64]bool{}
	scan := func(row *sql.Rows) error {
		var turn int64
		if err := row.Scan(&turn); err != nil {
			return err
		}
		turns[turn] = true
		return nil
	}
	const owner = ` m JOIN gen_jobs g ON g.job_id=m.job_id WHERE g.session_key=? AND g.turn_id<? AND g.state='done'`
	if refs.matchNames {
		if err := eachOn(tx, "SELECT DISTINCT g.turn_id FROM names"+owner, []any{j.Session, j.Turn}, scan); err != nil {
			return nil, false, err
		}
	} else if len(refs.names) > 0 {
		if err := inJobChunks(refs.names, func(in string, args []any) error {
			return eachOn(tx, "SELECT DISTINCT g.turn_id FROM names"+owner+" AND m.id IN "+in,
				append([]any{j.Session, j.Turn}, args...), scan)
		}); err != nil {
			return nil, false, err
		}
	}
	if len(refs.memories) > 0 {
		if err := inJobChunks(refs.memories, func(in string, args []any) error {
			return eachOn(tx, "SELECT DISTINCT g.turn_id FROM memories"+owner+" AND m.id IN "+in,
				append([]any{j.Session, j.Turn}, args...), scan)
		}); err != nil {
			return nil, false, err
		}
		if err := ltmStrings(retiredIdentityTargets(refs.memories), func(in string, args []any) error {
			return eachOn(tx, "SELECT DISTINCT g.turn_id FROM awareness"+owner+" AND m.target IN "+in+retiredIdentityKind,
				append([]any{j.Session, j.Turn}, args...), scan)
		}); err != nil {
			return nil, false, err
		}
	}
	if len(refs.relations) > 0 {
		if err := inJobChunks(refs.relations, func(in string, args []any) error {
			return eachOn(tx, "SELECT DISTINCT g.turn_id FROM name_relations"+owner+" AND m.id IN "+in,
				append([]any{j.Session, j.Turn}, args...), scan)
		}); err != nil {
			return nil, false, err
		}
	}
	if len(turns) == 0 {
		return nil, true, nil
	}
	if len(turns) > min(inBatch, sqlInBatch) {
		return nil, false, nil
	}
	ids := make([]int64, 0, len(turns))
	for turn := range turns {
		ids = append(ids, turn)
	}
	slices.Sort(ids)
	s, _, err := loadSession(tx, j.Session, nil, ids...)
	if err != nil {
		return nil, false, err
	}
	if s == nil {
		return nil, true, nil
	}
	return memory.ScopeOf(s), true, nil
}

func jobNames(tx *sql.Tx, jobs []int64) ([]memory.KnownName, error) {
	names := []memory.KnownName{}
	if len(jobs) == 0 {
		return names, nil
	}
	var ids []int64
	err := inJobChunks(jobs, func(in string, args []any) error {
		return eachOn(tx, `SELECT id,name,type,q FROM names WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var id int64
			var n memory.KnownName
			if err := rows.Scan(&id, &n.Name, &n.Type, &n.Q); err != nil {
				return err
			}
			n.ID = fmt.Sprintf("N%d", id)
			ids = append(ids, id)
			names = append(names, n)
			return nil
		})
	})
	if err != nil {
		return names, err
	}
	sortByID(ids, names)
	return names, nil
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
