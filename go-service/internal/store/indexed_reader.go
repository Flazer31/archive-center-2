package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// LTMReader reads a chat's story scope. The default scene lane is public.
// Secret lane reads are for internal selection; protection still governs delivery.
type LTMReader struct {
	db         *DB
	session    string
	visibility string
}

func (d *DB) LTMReader(session string, visibility string) LTMReader {
	if visibility != "secret" {
		visibility = "public"
	}
	return LTMReader{db: d, session: session, visibility: visibility}
}

type SceneSegment struct {
	Visibility                         string
	SegmentID                          int64
	StartJob, EndJob                   int64
	StartTurn, EndTurn                 int
	DateFrom, DateTo                   string
	TopicKey, TitleMemoryID, SourceRev string
}

// CandidateMemoryQuery matches the union of words, references, kinds and scene
// topics. Words and references use the canonical search index's normalization.
type CandidateMemoryQuery struct {
	Words, Refs, Kinds, TopicKeys []string
}

// EvidenceSlice is internal evidence, including protected records. Run the
// ordinary awareness evaluation before rendering or passing it to a provider.
type EvidenceSlice struct {
	Known     memory.Known
	UserMarks map[string]EvidenceUserMark
}

type EvidenceUserMark struct {
	Edited, Deleted bool
	Hold            string
}

type ltmQuery struct {
	ctx context.Context
	tx  *sql.Tx
}

func (q ltmQuery) Query(query string, args ...any) (*sql.Rows, error) {
	return q.tx.QueryContext(q.ctx, query, args...)
}

type indexedScope struct {
	jobs        []int64
	turn        map[int64]int
	dates       map[int64]string
	sessions    []string
	first       int64
	pending     memory.Source
	coordinates map[indexedSourceTurn]bool
}

type indexedSourceTurn struct {
	session string
	turn    int
}

func readIndexedScope(db querier, scope []memory.ScopedTurn) (indexedScope, error) {
	p := indexedScope{turn: map[int64]int{}, dates: map[int64]string{}, coordinates: map[indexedSourceTurn]bool{}}
	ids, sources, err := turnJobsOn(db, scope)
	if err != nil {
		return p, err
	}
	sessions := map[string]bool{}
	for i, t := range scope {
		if t.Off {
			continue
		}
		for _, s := range []string{t.Source.Session, t.OwnSource().Session} {
			if s != "" && !sessions[s] {
				p.sessions = append(p.sessions, s)
				sessions[s] = true
			}
		}
		job, src := ids[i], sources[i]
		p.coordinates[indexedSourceTurn{src.Session, src.Turn}] = true
		if t.Source.Readable() {
			p.pending = memory.Source{}
			if job == 0 {
				p.pending = src
			}
		}
		if job == 0 {
			continue
		}
		if i == 0 {
			p.first = job
		}
		p.jobs = append(p.jobs, job)
		p.turn[job], p.dates[job] = i+1, memory.DateText(src.Dates)
	}
	slices.Sort(p.sessions)
	return p, nil
}

func (p indexedScope) hydrate(db knownRows, scope []memory.ScopedTurn, ids []int64, aliasRefs ...string) (memory.Known, error) {
	turns, dates, err := db.jobDates(p.jobs, p.turn, p.dates, p.first)
	if err != nil {
		return memory.Known{}, err
	}
	made := make(map[int]string, len(turns))
	for job, turn := range turns {
		made[turn-1] = dates[job]
	}
	sc := sceneClockFromJobs(scope, 0, made)
	var pending body.Day
	if !sc.day.IsZero() {
		pending = body.DayOf(memory.DayText(sc.day))
	} else if day := body.DayOf(memory.DateText(p.pending.Dates)); day.Known() && day.Axis != "calendar" {
		pending = day
	}
	return db.hydrateKnown(p.jobs, turns, dates, pending, false, ids, aliasRefs...)
}

// LoadSceneSegments validates the projection and reads one lane in story order.
func (r LTMReader) LoadSceneSegments(ctx context.Context, scope []memory.ScopedTurn) ([]SceneSegment, error) {
	return againOnConflict(func() ([]SceneSegment, error) {
		tx, err := r.db.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		q := ltmQuery{ctx, tx}
		p, err := readIndexedScope(q, scope)
		if err != nil {
			return nil, err
		}
		if err := ensureSceneIndex(ctx, tx, r.session, scope, p); err != nil {
			return nil, err
		}
		var out []SceneSegment
		query := `SELECT visibility, segment_id, start_job, end_job, start_turn, end_turn, date_from, date_to, topic_key, title_memory_id, source_rev
			FROM scene_index WHERE session_key=?`
		args := []any{r.session}
		if r.visibility != "" {
			query += " AND visibility=?"
			args = append(args, r.visibility)
		}
		err = eachOn(q, query+" ORDER BY start_turn, segment_id, visibility", args, func(row *sql.Rows) error {
			var s SceneSegment
			if err := row.Scan(&s.Visibility, &s.SegmentID, &s.StartJob, &s.EndJob, &s.StartTurn, &s.EndTurn, &s.DateFrom, &s.DateTo, &s.TopicKey, &s.TitleMemoryID, &s.SourceRev); err != nil {
				return err
			}
			out = append(out, s)
			return nil
		})
		if err != nil {
			return nil, err
		}
		return out, tx.Commit()
	})
}

// FindCandidateMemoryIDs returns internal IDs without decoding memory detail.
// The IDs, including lexical hits, must pass evidence and delivery evaluation.
func (r LTMReader) FindCandidateMemoryIDs(ctx context.Context, scope []memory.ScopedTurn, query CandidateMemoryQuery) ([]string, error) {
	return againOnConflict(func() ([]string, error) {
		tx, err := r.db.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: len(query.TopicKeys) == 0})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		q := ltmQuery{ctx, tx}
		p, err := readIndexedScope(q, scope)
		if err != nil || len(p.jobs) == 0 {
			return nil, err
		}
		if len(query.TopicKeys) != 0 {
			if err := ensureSceneIndex(ctx, tx, r.session, scope, p); err != nil {
				return nil, err
			}
		}
		ids, err := r.candidateIDs(q, p, query)
		if err != nil {
			return nil, err
		}
		return ids, tx.Commit()
	})
}

func ltmStrings(values []string, visit func(string, []any) error) error {
	for part := range slices.Chunk(values, min(inBatch, sqlInBatch)) {
		args := make([]any, len(part))
		for i, v := range part {
			args[i] = v
		}
		if err := visit("("+strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")+")", args); err != nil {
			return err
		}
	}
	return nil
}

func (r LTMReader) candidateIDs(db querier, p indexedScope, query CandidateMemoryQuery) ([]string, error) {
	hits := map[int64]bool{}
	scanID := func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		hits[id] = true
		return nil
	}
	matches := map[int64]bool{}
	for _, search := range []struct {
		table, col string
		values     []string
	}{{"search_words", "word", query.Words}, {"search_refs", "ref", query.Refs}} {
		err := ltmStrings(p.sessions, func(sessions string, owners []any) error {
			return ltmStrings(search.values, func(in string, args []any) error {
				return eachOn(db, `SELECT DISTINCT job_id,item FROM `+search.table+` WHERE session_key IN `+sessions+` AND `+search.col+` IN `+in,
					append(slices.Clone(owners), args...), func(rows *sql.Rows) error {
						var job int64
						var item string
						if err := rows.Scan(&job, &item); err != nil {
							return err
						}
						if id := ltmMemoryID(item); id != 0 && p.turn[job] != 0 {
							matches[id] = true
						}
						return nil
					})
			})
		})
		if err != nil {
			return nil, err
		}
	}
	var matched []int64
	for id := range matches {
		matched = append(matched, id)
	}
	if len(matched) != 0 {
		err := inJobChunks(matched, func(in string, args []any) error {
			return eachOn(db, `SELECT id,job_id FROM memories WHERE id IN `+in, args, func(rows *sql.Rows) error {
				var id, job int64
				if err := rows.Scan(&id, &job); err != nil {
					return err
				}
				if p.turn[job] != 0 {
					hits[id] = true
				}
				return nil
			})
		})
		if err != nil {
			return nil, err
		}
	}
	err := ltmStrings(query.Kinds, func(in string, kinds []any) error {
		return inJobChunks(p.jobs, func(jobIn string, jobs []any) error {
			return eachOn(db, `SELECT id FROM memories WHERE job_id IN `+jobIn+` AND kind IN `+in, append(slices.Clone(jobs), kinds...), scanID)
		})
	})
	if err != nil {
		return nil, err
	}
	err = ltmStrings(query.TopicKeys, func(in string, args []any) error {
		return eachOn(db, `SELECT DISTINCT s.source_id FROM scene_index i JOIN ltm_sources s
			ON s.session_key=i.session_key AND s.projection_kind='scene_index' AND s.projection_id=i.segment_id AND s.source_slot=i.visibility
			WHERE i.session_key=? AND i.visibility=? AND s.source_kind='memory' AND i.topic_key IN `+in,
			append([]any{r.session, r.visibility}, args...), scanID)
	})
	if err != nil {
		return nil, err
	}
	var ids []int64
	for id := range hits {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, fmt.Sprintf("M%d", id))
	}
	return out, nil
}

func ltmMemoryID(ref string) int64 {
	base, _, _ := strings.Cut(ref, ".")
	id, _ := detailID(base, 'M')
	return id
}

type evidenceIndex struct {
	job     map[int64]int64
	members map[int64][]int64
	edges   map[int64][]int64
	// A retired basis is matched to protected facts at its original turn.
	retired    map[int64][]int
	boundaryAt map[int][]int64
	aliases    map[string]bool
}

func (g *evidenceIndex) edge(from, to int64, reverse bool) {
	if from == 0 || to == 0 || from == to {
		return
	}
	g.edges[from] = append(g.edges[from], to)
	if reverse {
		g.edges[to] = append(g.edges[to], from)
	}
}

func evidenceIndexOn(db querier, p indexedScope) (*evidenceIndex, error) {
	g := &evidenceIndex{job: map[int64]int64{}, members: map[int64][]int64{}, edges: map[int64][]int64{}, retired: map[int64][]int{}, boundaryAt: map[int][]int64{}, aliases: map[string]bool{}}
	addRef := func(id int64, field, ref string) {
		if _, valid := detailID(ref, 'N'); valid {
			g.aliases[ref] = true
			return
		}
		switch field {
		case "at", "was", "effect_was", "effect":
			g.edge(id, ltmMemoryID(ref), true)
		default:
			g.edge(id, ltmMemoryID(ref), false)
		}
	}
	err := inJobChunks(p.jobs, func(in string, args []any) error {
		if err := eachOn(db, `SELECT id,job_id FROM memories WHERE job_id IN `+in, args, func(row *sql.Rows) error {
			var id, job int64
			if err := row.Scan(&id, &job); err != nil {
				return err
			}
			g.job[id] = job
			g.members[job] = append(g.members[job], id)
			return nil
		}); err != nil {
			return err
		}
		if err := eachOn(db, `SELECT item,field,ref FROM search_refs WHERE job_id IN `+in+` AND (ref LIKE 'M%' OR ref LIKE 'N%')`, args, func(row *sql.Rows) error {
			var item, field, ref string
			if err := row.Scan(&item, &field, &ref); err != nil {
				return err
			}
			addRef(ltmMemoryID(item), field, ref)
			return nil
		}); err != nil {
			return err
		}
		// Pre-index rows have no read_words marker. Build just their edges
		// from canonical detail while streaming; never retain their bodies here.
		if err := eachOn(db, `SELECT id,detail FROM memories WHERE job_id IN `+in+` AND read_words IS NULL`, args, func(row *sql.Rows) error {
			var id int64
			var raw []byte
			if err := row.Scan(&id, &raw); err != nil {
				return err
			}
			var m memory.Memory
			if err := json.Unmarshal(raw, &m); err != nil {
				return fmt.Errorf("memory %d detail: %w", id, err)
			}
			for _, ref := range memory.MemoryRefs(m) {
				addRef(id, ref.Field, ref.Value)
			}
			return nil
		}); err != nil {
			return err
		}
		if err := eachOn(db, `SELECT from_ref,to_ref FROM links WHERE job_id IN `+in, args, func(row *sql.Rows) error {
			var from, to string
			if err := row.Scan(&from, &to); err != nil {
				return err
			}
			g.edge(ltmMemoryID(from), ltmMemoryID(to), true)
			return nil
		}); err != nil {
			return err
		}
		return eachOn(db, `SELECT job_id,target,kind,ref FROM awareness WHERE job_id IN `+in, args, func(row *sql.Rows) error {
			var job int64
			var target, kind, ref string
			if err := row.Scan(&job, &target, &kind, &ref); err != nil {
				return err
			}
			id := ltmMemoryID(strings.TrimPrefix(target, retiredBasisPrefix))
			switch kind {
			case retiredBasisKind:
				g.retired[id] = append(g.retired[id], p.turn[job])
			case "unaware", "hide_from":
				g.boundaryAt[p.turn[job]] = append(g.boundaryAt[p.turn[job]], id)
			}
			g.edge(id, ltmMemoryID(ref), false)
			return nil
		})
	})
	return g, err
}

func (g *evidenceIndex) aliasRefs() []string {
	out := make([]string, 0, len(g.aliases))
	for id := range g.aliases {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (g *evidenceIndex) closure(seeds []int64, visited ...*[]int64) []int64 {
	var queue []int64
	seen := map[int64]bool{}
	enqueue := func(ids []int64) {
		for _, id := range ids {
			if id != 0 && !seen[id] {
				seen[id] = true
				queue = append(queue, id)
			}
		}
	}
	enqueue(seeds)
	expandedJobs := map[int64]bool{}
	out := []int64{}
	for i := 0; i < len(queue); i++ {
		id := queue[i]
		if len(visited) != 0 {
			*visited[0] = append(*visited[0], id)
		}
		job := g.job[id]
		if job != 0 {
			out = append(out, id)
			// Protection uses same-job objects, quote siblings and obligations.
			if !expandedJobs[job] {
				expandedJobs[job] = true
				enqueue(g.members[job])
			}
		}
		// Retired IDs can still route awareness to a surviving record.
		for _, turn := range g.retired[id] {
			enqueue(g.boundaryAt[turn])
		}
		enqueue(g.edges[id])
	}
	return out
}

// HydrateEvidenceClosure uses a batched metadata pass and an in-memory graph
// walk so the SQL round trips do not depend on dependency depth.
func (r LTMReader) HydrateEvidenceClosure(ctx context.Context, scope []memory.ScopedTurn, seedIDs []string) (EvidenceSlice, error) {
	tx, err := r.db.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return EvidenceSlice{}, err
	}
	defer tx.Rollback()
	q := ltmQuery{ctx, tx}
	p, err := readIndexedScope(q, scope)
	if err != nil || len(p.jobs) == 0 || len(seedIDs) == 0 {
		return EvidenceSlice{}, err
	}
	g, err := evidenceIndexOn(q, p)
	if err != nil {
		return EvidenceSlice{}, err
	}
	seeds := make([]int64, 0, len(seedIDs))
	for _, id := range seedIDs {
		seeds = append(seeds, ltmMemoryID(id))
	}
	var reached []int64
	ids := g.closure(seeds, &reached)
	k, err := p.hydrate(knownRows{q}, scope, ids, g.aliasRefs()...)
	if err != nil {
		return EvidenceSlice{}, err
	}
	out := EvidenceSlice{Known: k, UserMarks: map[string]EvidenceUserMark{}}
	err = inJobChunks(reached, func(in string, args []any) error {
		return eachOn(q, `SELECT session_key,turn_id,memory_id,edited,deleted,hold FROM memory_user_marks WHERE memory_id IN `+in, args, func(rows *sql.Rows) error {
			var source indexedSourceTurn
			var id int64
			var mark EvidenceUserMark
			if err := rows.Scan(&source.session, &source.turn, &id, &mark.Edited, &mark.Deleted, &mark.Hold); err != nil {
				return err
			}
			if g.job[id] != 0 || p.coordinates[source] && mark.Deleted {
				out.UserMarks[fmt.Sprintf("M%d", id)] = mark
			}
			return nil
		})
	})
	if err != nil {
		return EvidenceSlice{}, err
	}
	return out, tx.Commit()
}
