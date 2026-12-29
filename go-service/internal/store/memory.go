package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// Job is one generation job: one turn read at one source. A job whose
// answer was received but not stored yet (state received) carries what was
// sent and the answer, so the answer is stored without calling the model
// again.
type Job struct {
	ID               int64
	Session          string
	Turn             int
	SourceKey        string
	State            string
	Attempts         int       // model calls started
	NextAt           time.Time // no new call before this (zero: no wait)
	Model            string
	Request          string
	ReadItems        string
	Response         string
	PromptTokenDelta *int
	OutputTokenDelta *int
	// what the provider's prompt cache gave and took; nil = not reported
	CacheReadTokenDelta  *int
	CacheWriteTokenDelta *int
	Notes                string        // the notes kept with the job (JSON), e.g. why its last call failed
	readSource           memory.Source // held only in the in-flight job, for late source scrubbing
}

// JobFor returns the active job of a source, creating it once; a resent or
// retried request reuses that job. An explicit RemakeGeneration retires it
// and gives the source a new active job.
func (d *DB) JobFor(src memory.Source) (Job, error) {
	return d.JobForContext(context.Background(), src)
}

func (d *DB) JobForContext(ctx context.Context, src memory.Source) (Job, error) {
	j, ok, err := d.ActiveJobContext(ctx, src)
	if err != nil || ok {
		return j, err
	}
	b, _ := json.Marshal(src)
	if _, err := d.sql.ExecContext(ctx, `INSERT IGNORE INTO gen_jobs (session_key, turn_id, source_key, source, state, created_at) VALUES (?,?,?,?,?,?)`,
		src.Session, src.Turn, j.SourceKey, string(b), "requested", time.Now().UTC()); err != nil {
		return Job{}, err
	}
	j, ok, err = d.ActiveJobContext(ctx, src)
	if err == nil && !ok {
		err = sql.ErrNoRows
	}
	return j, err
}

// ActiveJob reads the active job of a source without creating one (unlike
// JobFor): SELECT only. ok is false when the source has no job.
func (d *DB) ActiveJob(src memory.Source) (Job, bool, error) {
	return d.ActiveJobContext(context.Background(), src)
}

func (d *DB) ActiveJobContext(ctx context.Context, src memory.Source) (j Job, ok bool, err error) {
	key := src.Key()
	j = Job{Session: src.Session, Turn: src.Turn, SourceKey: key, readSource: src}
	var next sql.NullTime
	err = d.sql.QueryRowContext(ctx, `SELECT j.job_id, state, attempts, next_at, model, IF(state IN ('received','unreadable'),COALESCE(request,''),''), IF(state IN ('received','unreadable'),COALESCE(read_items,''),''), IF(state IN ('received','unreadable'),COALESCE(response,''),''), COALESCE(notes,'') FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id AND j.state<>'done' WHERE session_key=? AND turn_id=? AND source_key=?`,
		src.Session, src.Turn, key).Scan(&j.ID, &j.State, &j.Attempts, &next, &j.Model, &j.Request, &j.ReadItems, &j.Response, &j.Notes)
	if err == sql.ErrNoRows {
		return Job{Session: src.Session, Turn: src.Turn, SourceKey: key}, false, nil
	}
	if err != nil {
		return j, false, err
	}
	if next.Valid {
		j.NextAt = next.Time
	}
	if j.State != "received" && j.State != "unreadable" {
		j.Model, j.Request, j.ReadItems, j.Response = "", "", "", ""
	}
	return j, true, nil
}

// sourceWithBodyDate records the last explicit calendar date in this turn
// when no observed variable supplied one. It only enriches a job's source
// at its first memory save; SourceOf, logical turns and completed jobs are
// not backfilled.
// This is the recording date, not each recalled event's occurrence time.
func sourceWithBodyDate(src memory.Source) memory.Source {
	if len(src.Dates) != 0 {
		return src
	}
	if date := ExtractBodyAnchorDate(src); date != "" {
		src.Dates = map[string]string{"body": date}
	}
	return src
}

// KeepUnreadable records an answer in which no response object could be
// read: the answer is kept as received (also in unread_answers, which later
// answers never overwrite), and the job waits until retryAt to be read again
// or made again. A job already done is not touched.
func (d *DB) KeepUnreadable(j Job, model, request, readItems, response string, notes []string, retryAt time.Time) error {
	defer d.invalidateKnown() // a late answer's dropped text may be cleared with it
	n, _ := json.Marshal(notes)
	err := d.updateJobPayload(j, model, `UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id SET state='unreadable', model=?, request=?, read_items=?, response=?, notes=?, next_at=?, request_sha256=SHA2(?,256), prompt_tokens=IF(? IS NULL,prompt_tokens,COALESCE(prompt_tokens,0)+?), output_tokens=IF(? IS NULL,output_tokens,COALESCE(output_tokens,0)+?), cache_read_tokens=IF(? IS NULL,cache_read_tokens,COALESCE(cache_read_tokens,0)+?), cache_write_tokens=IF(? IS NULL,cache_write_tokens,COALESCE(cache_write_tokens,0)+?),
		unread_answers=JSON_ARRAY_APPEND(COALESCE(unread_answers,'[]'), '$', ?) WHERE j.job_id=? AND state<>'done'`,
		model, request, readItems, response, string(n), retryAt.UTC(), request, j.PromptTokenDelta, j.PromptTokenDelta, j.OutputTokenDelta, j.OutputTokenDelta, j.CacheReadTokenDelta, j.CacheReadTokenDelta, j.CacheWriteTokenDelta, j.CacheWriteTokenDelta, response, j.ID)
	return err
}

// StartAttempt counts a model call as it starts, so a call cut off by a
// stop still counts. A job already done is not touched.
func (d *DB) StartAttempt(j Job) error {
	return d.StartAttemptContext(context.Background(), j)
}

func (d *DB) StartAttemptContext(ctx context.Context, j Job) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE gen_jobs SET attempts=attempts+1, next_at=NULL WHERE job_id=? AND state<>'done'`, j.ID)
	return err
}

// UndoGenerationAttempts releases attempts from an interrupted run. A
// received answer and a job already saved are left for normal recovery.
func (d *DB) UndoGenerationAttemptsContext(ctx context.Context, job int64, before int) error {
	_, err := d.sql.ExecContext(ctx, `UPDATE gen_jobs SET attempts=? WHERE job_id=? AND attempts>? AND state NOT IN ('done','received')`,
		before, job, before)
	return err
}

// RearmFailedJobs gives the jobs that have no answer yet their model calls
// again (the critic was changed in the settings): their attempts and wait
// are reset. Done jobs and jobs holding an answer are not touched. It
// returns how many jobs were reset.
func (d *DB) RearmFailedJobs() (int64, error) {
	return d.RearmFailedJobsContext(context.Background())
}

func (d *DB) RearmFailedJobsContext(ctx context.Context) (int64, error) {
	res, err := d.sql.ExecContext(ctx, `UPDATE gen_jobs SET attempts=0, next_at=NULL WHERE state IN ('requested','failed','unreadable') AND attempts>0`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// KeepResponse records a received answer before it is stored, so a failed
// store is retried from it without calling the model again. A job already
// done is not touched.
func (d *DB) KeepResponse(j Job, model, request, readItems, response string) error {
	defer d.invalidateKnown() // as KeepUnreadable
	err := d.updateJobPayload(j, model, `UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id SET state='received', model=?, request=?, read_items=?, response=?, request_sha256=SHA2(?,256), prompt_tokens=IF(? IS NULL,prompt_tokens,COALESCE(prompt_tokens,0)+?), output_tokens=IF(? IS NULL,output_tokens,COALESCE(output_tokens,0)+?), cache_read_tokens=IF(? IS NULL,cache_read_tokens,COALESCE(cache_read_tokens,0)+?), cache_write_tokens=IF(? IS NULL,cache_write_tokens,COALESCE(cache_write_tokens,0)+?) WHERE j.job_id=? AND state<>'done'`,
		model, request, readItems, response, request, j.PromptTokenDelta, j.PromptTokenDelta, j.OutputTokenDelta, j.OutputTokenDelta, j.CacheReadTokenDelta, j.CacheReadTokenDelta, j.CacheWriteTokenDelta, j.CacheWriteTokenDelta, j.ID)
	return err
}

// SameRequestAnswer is the answer of an earlier done job of the same turn
// that sent exactly this request to the critic: a reply another plugin
// rewrote with markup only reads the same, so its job builds the same
// request (instructions, KNOWN, date and turn text all equal). A turn the
// user asked to make (a remake, or earlier history made on request: a
// grant) is made by the model, never from an earlier answer. model is the
// one that made the answer. found is false when there is none; the newest
// such job is taken.
func (d *DB) SameRequestAnswer(session string, turn int, request string, before int64) (model, response string, found bool, err error) {
	return d.SameRequestAnswerContext(context.Background(), session, turn, request, before)
}

func (d *DB) SameRequestAnswerContext(ctx context.Context, session string, turn int, request string, before int64) (model, response string, found bool, err error) {
	if request == "" {
		return "", "", false, nil
	}
	rows, err := d.sql.QueryContext(ctx, `SELECT COALESCE(model,''), COALESCE(request,''), COALESCE(response,'') FROM gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id
		WHERE session_key=? AND turn_id=? AND j.job_id<? AND request_sha256=SHA2(?,256) AND state='done' AND COALESCE(response,'')<>''
		AND NOT EXISTS (SELECT 1 FROM gen_grants g WHERE g.session_key=? AND g.turn_id=?) ORDER BY j.job_id DESC`, session, turn, before, request, session, turn)
	if err != nil {
		return "", "", false, err
	}
	defer rows.Close()
	for rows.Next() {
		var m, req, resp string
		if err := rows.Scan(&m, &req, &resp); err != nil {
			return "", "", false, err
		}
		// compared here, byte for byte (not by the column's collation)
		if req == request {
			return m, resp, true, nil
		}
	}
	return "", "", false, rows.Err()
}

// Generation is what a job sent and got back.
type Generation struct {
	Model     string
	Request   string // exact model input
	ReadItems string // stored items shown to the model
	Response  string // raw model output
	Output    memory.Output
	Notes     []string // parse diagnostics
}

// FailJob records a generation that did not finish (the provider failed):
// what was sent and why, and when the next call may start (the wait counts
// from the failure). The job stays open; a later run of the same source
// reuses it. A job already done, or one whose answer was received, is not
// touched.
func (d *DB) FailJob(j Job, model, request, readItems, reason string, retryAt time.Time) error {
	defer d.invalidateKnown() // as KeepUnreadable
	notes, _ := json.Marshal([]string{reason})
	err := d.updateJobPayload(j, model, `UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id SET state='failed', model=?, request=?, read_items=?, notes=?, next_at=?, request_sha256=SHA2(?,256), prompt_tokens=IF(? IS NULL,prompt_tokens,COALESCE(prompt_tokens,0)+?), output_tokens=IF(? IS NULL,output_tokens,COALESCE(output_tokens,0)+?), cache_read_tokens=IF(? IS NULL,cache_read_tokens,COALESCE(cache_read_tokens,0)+?), cache_write_tokens=IF(? IS NULL,cache_write_tokens,COALESCE(cache_write_tokens,0)+?) WHERE j.job_id=? AND state NOT IN ('done','received')`,
		model, request, readItems, string(notes), retryAt.UTC(), request, j.PromptTokenDelta, j.PromptTokenDelta, j.OutputTokenDelta, j.OutputTokenDelta, j.CacheReadTokenDelta, j.CacheReadTokenDelta, j.CacheWriteTokenDelta, j.CacheWriteTokenDelta, j.ID)
	return err
}

var tempID = regexp.MustCompile(`^[a-z]+\d+(\.\d+)?$`)

// mention reports a memory item that is not a new record: a re-mention or
// awareness update of a stored item (no id). An item without id that has
// content of its own (a kind or a body) is a new record and gets an id.
func mention(m memory.Memory) bool {
	return m.ID == "" && (m.Ref != "" || (m.Kind == "" && m.Body == ""))
}

// SaveGeneration stores a job's result in one transaction: every new item
// gets a persistent id, temporary ids inside the output are replaced, and
// every row carries the job. A job already done is left as it is (a resent
// result adds nothing). References that resolve to nothing are kept as
// written and noted, never attached to another item.
func (d *DB) SaveGeneration(j Job, g Generation) ([]string, error) {
	// two saves at once can deadlock (MariaDB 10.11 does where 11.8 does
	// not); the save is one transaction, rolled back whole, so it runs again
	return againOnConflict(func() ([]string, error) { return d.saveGeneration(j, g) })
}

func (d *DB) saveGeneration(j Job, g Generation) (notes []string, err error) {
	defer d.beginVectorWrite()() // a remake and renamed references unlink vectors
	defer d.invalidateKnown()    // after the commit
	tx, err := d.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var state, source string
	if err := tx.QueryRow(`SELECT state, source FROM gen_jobs WHERE job_id=? FOR UPDATE`, j.ID).Scan(&state, &source); err != nil {
		return nil, err
	}
	if state == "done" {
		return nil, nil
	}
	var src memory.Source
	_ = json.Unmarshal([]byte(source), &src)
	if len(src.Dates) == 0 {
		if dated := sourceWithBodyDate(src); len(dated.Dates) != 0 {
			b, _ := json.Marshal(dated)
			if _, err := tx.Exec(`UPDATE gen_jobs SET source=? WHERE job_id=?`, string(b), j.ID); err != nil {
				return nil, err
			}
		}
	}
	notes = append(notes, g.Notes...)
	ids := map[string]string{} // temporary id -> persistent id
	// a temporary id written twice cannot be resolved to either item
	seen := map[string]int{}
	countID := func(id string) {
		if id != "" {
			seen[id]++
		}
	}
	for _, e := range g.Output.Entities {
		countID(e.ID)
		countID(e.Relation)
	}
	for _, sc := range g.Output.Scenes {
		if sc.Ref == "" {
			countID(sc.ID)
		}
	}
	for _, m := range g.Output.Memories {
		countID(m.ID)
	}
	for _, l := range g.Output.Links {
		countID(l.ID)
	}
	setID := func(temp, persistent string) {
		if temp == "" {
			return
		}
		if seen[temp] > 1 {
			if _, done := ids[temp]; !done {
				notes = append(notes, "ambiguous temporary id "+temp+" (written more than once)")
			}
			ids[temp] = "" // marked: not resolvable
			return
		}
		ids[temp] = persistent
	}
	effects := map[string]int{} // temporary memory id -> number of effects
	insert := func(q string, args ...any) (int64, error) {
		res, err := tx.Exec(q, args...)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	out := g.Output
	// a relation the model states is the model's alias: a reserved value it
	// writes (user_alias, same_as) never gains the user's merge authority
	// (M-24)
	out.Entities = append([]memory.Entity(nil), out.Entities...)
	for i := range out.Entities {
		if how := modelRelationHow(out.Entities[i].How); how != out.Entities[i].How {
			notes = append(notes, fmt.Sprintf("entity %s: reserved relation %q read as %q", out.Entities[i].ID, out.Entities[i].How, how))
			out.Entities[i].How = how
		}
	}
	out.Memories = append([]memory.Memory(nil), out.Memories...)
	for i := range out.Memories {
		m := &out.Memories[i]
		m.EffectSeq = 0
		m.Effects = append([]memory.Effect(nil), m.Effects...)
		for k := range m.Effects {
			m.Effects[k].EffectUID = 0
		}
	}
	// a temporary id given to two new memories: both are kept, and an
	// awareness update of it keeps its concealment on both (M-02)
	notes = append(notes, memory.ProtectAmbiguousSiblings(&out)...)
	refs := outputIdentityReferences(out)
	priorNames, persistent, err := identitiesForOutput(tx, j, refs)
	if err != nil {
		return nil, err
	}
	if persistent == nil {
		persistent = map[string]bool{}
	}
	originKeys, err := revisionOriginKeys(tx, out)
	if err != nil {
		return nil, err
	}
	// each new item's issued id, by array and place (gen_items); nothing of
	// the save reads them, so they are written together once all are issued
	var issuedItems []any
	issued := func(arr string, pos int, temp, item string) {
		issuedItems = append(issuedItems, j.ID, arr, pos, temp, item)
		persistent[item] = true
	}

	// 1. names, identity relations, scenes, links and new memories get ids first
	claims := revisionClaims{}
	// Reserve exact matches from both pools before any name-only fallback.
	exact := make([]int64, len(out.Entities))
	for i, e := range out.Entities {
		if exact[i] = matchEntity(e, priorNames, claims, true); exact[i] != 0 {
			claims.claim("names", exact[i])
			continue
		}
		// Empty evidence cannot distinguish a remake-owned namesake from a
		// reused prior entity. Leave it for the prior-first fallback below.
		if e.Q == "" {
			continue
		}
		if exact[i], err = revisionName(tx, j, claims, e, true); err != nil {
			return nil, fmt.Errorf("name: %w", err)
		}
	}
	// Reuse prior identities before falling back to remake-owned namesakes.
	for i, e := range out.Entities {
		if exact[i] == 0 {
			exact[i] = matchingEntity(e, priorNames, claims)
			if exact[i] != 0 {
				claims.claim("names", exact[i])
			}
		}
	}
	var nameIDs []string
	for i, e := range out.Entities {
		id := exact[i]
		var err error
		if id == 0 {
			id, err = revisionName(tx, j, claims, e, false)
		}
		if err == nil && id == 0 {
			id, err = insert(`INSERT INTO names (session_key, job_id, name, type, q) VALUES (?,?,?,?,?)`, j.Session, j.ID, e.Name, fitRunes(e.Type, 500), e.Q)
		}
		if err == nil {
			claims.claim("names", id)
		}
		if err != nil {
			return nil, fmt.Errorf("name: %w", err)
		}
		if _, err := tx.Exec(`UPDATE names SET person_uid=CONCAT('P-',id) WHERE id=? AND person_uid=''`, id); err != nil {
			return nil, err
		}
		nameIDs = append(nameIDs, fmt.Sprintf("N%d", id))
		setID(e.ID, fmt.Sprintf("N%d", id))
		issued("entities", i, e.ID, nameIDs[i])
	}
	for i, sc := range out.Scenes {
		if sc.Change != "" {
			change, ok := memory.NormalizeSceneChange(sc.Change)
			if !ok {
				notes = append(notes, fmt.Sprintf("scene mark: invalid change %q was cleared", sc.Change))
			}
			sc.Change = change
			out.Scenes[i].Change = change
		}
		if sc.ID != "" && sc.Ref == "" {
			id, err := revisionRow(tx, j, claims, "scenes", `EXISTS(SELECT 1 FROM scene_marks sm WHERE sm.scene=CONCAT('S',scenes.id) AND sm.change_kind=? AND sm.q=?)`, sc.Change, sc.Q)
			if err == nil && id == 0 {
				id, err = insert(`INSERT INTO scenes (session_key, job_id) VALUES (?,?)`, j.Session, j.ID)
			}
			if err == nil {
				claims.claim("scenes", id)
			}
			if err != nil {
				return nil, fmt.Errorf("scene: %w", err)
			}
			setID(sc.ID, fmt.Sprintf("S%d", id))
			issued("scenes", i, sc.ID, fmt.Sprintf("S%d", id))
		}
	}
	originCounts := map[string]int{}
	for i, m := range out.Memories {
		if !mention(m) {
			originCounts[originKeys[i]]++
		}
	}
	var unmatched []unmatchedAwareness
	carried, err := carryRevision(tx, j, originCounts, out, originKeys, ids, &unmatched)
	if err != nil {
		return nil, err
	}
	// canon: the user's name merges, read once a carried record has manual
	// awareness ops to replay
	var canon *resolver
	retained := map[int]bool{}
	refreshed := map[int]bool{}
	suppressed := map[int]bool{}
	memIDs := make([]int64, len(out.Memories))
	// late: the user's awareness ops on carried records, replayed again once
	// bodies, effects and aliases are resolved (M-26)
	var late []lateManual
	var refreshedIDs []string // carried records whose awareness the remake writes again
	for i, m := range out.Memories {
		if mention(m) {
			continue // a re-mention or an awareness update of a stored item
		}
		if m.Kind != "" {
			kind, ok := memory.NormalizeMemoryKind(m.Kind)
			if !ok {
				m.InvalidKind = true
				out.Memories[i].InvalidKind = true
				notes = append(notes, fmt.Sprintf("memory: invalid kind %q was cleared", m.Kind))
			}
			m.Kind = kind
			out.Memories[i].Kind = kind
		}
		if old, ok := carried[originKeys[i]]; ok && old.deleted {
			suppressed[i] = true
			continue
		}
		if old, ok := carried[originKeys[i]]; ok && originCounts[originKeys[i]] == 1 {
			retained[i] = old.preserve
			refreshed[i] = !old.preserve
			memIDs[i] = old.id
			pid := fmt.Sprintf("M%d", old.id)
			setID(m.ID, pid)
			if seen[m.ID] == 1 {
				effects[m.ID] = len(m.Effects)
			}
			issued("memories", i, m.ID, pid)
			continue
		}
		id, err := insert(`INSERT INTO memories (session_key, job_id, kind, body, q, detail) VALUES (?,?,?,?,?,?)`, j.Session, j.ID, m.Kind, m.Body, m.Q, "{}")
		if err != nil {
			return nil, fmt.Errorf("memory: %w", err)
		}
		if _, err := tx.Exec(`UPDATE memories SET logical_id=CONCAT('M',id),origin_job=job_id WHERE id=?`, id); err != nil {
			return nil, err
		}
		memIDs[i] = id
		setID(m.ID, fmt.Sprintf("M%d", id))
		issued("memories", i, m.ID, fmt.Sprintf("M%d", id))
		if seen[m.ID] == 1 {
			effects[m.ID] = len(m.Effects)
		}
	}
	forbidden, err := forbiddenGenerationRefs(tx, j, refs, persistent)
	if err != nil {
		return nil, err
	}
	r := resolver{ids: ids, effects: effects, persistent: persistent, forbidden: forbidden, causal: true}
	for i, m := range out.Memories {
		if refreshed[i] || retained[i] {
			m.Effects = append([]memory.Effect(nil), m.Effects...)
			for k := range m.Effects {
				m.Effects[k].About = memory.MapAbout(m.Effects[k].About, r.ref)
			}
			m, err = stableRevisionEffects(tx, memIDs[i], m, m.ID, &r, retained[i])
			if err != nil {
				return nil, err
			}
			out.Memories[i] = m
		}
	}
	linkIDs := make([]int64, len(out.Links))
	for i, l := range out.Links {
		id, err := revisionRow(tx, j, claims, "links", `from_ref=? AND rel=? AND to_ref=? AND q=?`, r.ref(l.From), l.Rel, r.ref(l.To), l.Q)
		if err == nil && id == 0 {
			id, err = insert(`INSERT INTO links (session_key, job_id, from_ref, rel, to_ref, q) VALUES (?,?,?,?,?,?)`, j.Session, j.ID, "", fitRunes(l.Rel, 500), "", l.Q)
		}
		if err == nil {
			claims.claim("links", id)
		}
		if err != nil {
			return nil, fmt.Errorf("link: %w", err)
		}
		linkIDs[i] = id
		setID(l.ID, fmt.Sprintf("L%d", id))
		issued("links", i, l.ID, fmt.Sprintf("L%d", id))
	}
	relIDs := make([]string, len(out.Entities)) // the relation each entity states
	relRows := make([]int64, len(out.Entities))
	for i, e := range out.Entities {
		if e.SameAs == "" {
			continue
		}
		id, err := revisionRow(tx, j, claims, "name_relations", `name_ref=? AND same_as=? AND how=? AND q=?`, nameIDs[i], r.ref(e.SameAs), e.How, e.Q)
		if err == nil && id == 0 {
			id, err = insert(`INSERT INTO name_relations (session_key, job_id, name_ref, same_as, how, q) VALUES (?,?,?,?,?,?)`, j.Session, j.ID, nameIDs[i], "", fitRunes(e.How, 500), e.Q)
		}
		if err == nil {
			claims.claim("name_relations", id)
		}
		if err != nil {
			return nil, fmt.Errorf("relation: %w", err)
		}
		relIDs[i], relRows[i] = fmt.Sprintf("R%d", id), id
		setID(e.Relation, relIDs[i])
		issued("relations", i, e.Relation, relIDs[i])
	}
	if err := insertRows(tx, "gen_items (job_id, arr, pos, temp_id, item_id)", 5, issuedItems); err != nil {
		return nil, err
	}

	// 2. resolve references now that every new item has its id
	for i, e := range out.Entities {
		target := nameIDs[i]
		if e.SameAs != "" {
			if _, err := tx.Exec(`UPDATE name_relations SET same_as=? WHERE id=?`, r.ref(e.SameAs), relRows[i]); err != nil {
				return nil, err
			}
			target = relIDs[i] // knowledge of an identity is about the relation
		}
		if err := d.saveAwareness(tx, j, target, r.awareness(e.Awareness)); err != nil {
			return nil, err
		}
	}
	for i, m := range out.Memories {
		if suppressed[i] {
			continue
		}
		if m.ID == "" && m.Ref == "" && !mention(m) {
			notes = append(notes, "a memory without id was given a new id")
		}
		m = r.memory(m)
		m.EnsureEffectUIDs()
		if memIDs[i] == 0 {
			target := m.Ref
			if target == "" {
				notes = append(notes, "memory without id, ref or content skipped")
				continue
			}
			if m.Q != "" || isEmpty(m.Awareness) {
				if _, err := tx.Exec(`INSERT INTO mentions (session_key, job_id, target, q) VALUES (?,?,?,?)`, j.Session, j.ID, target, m.Q); err != nil {
					return nil, err
				}
				if err := indexMention(tx, j.Session, j.ID, target, m.Q); err != nil {
					return nil, err
				}
			}
			if err := d.saveAwareness(tx, j, target, m.Awareness); err != nil {
				return nil, err
			}
			continue
		}
		pid := fmt.Sprintf("M%d", memIDs[i])
		// the user's awareness ops on a carried record (1.10), resolved onto it
		var manual []AwarenessOp
		if (retained[i] || refreshed[i]) && len(carried[originKeys[i]].manual) > 0 {
			if canon == nil {
				if canon, err = userNameResolver(tx); err != nil {
					return nil, err
				}
			}
			manual = manualAwarenessOps(pid, carried[originKeys[i]].manual, canon)
			if len(manual) > 0 {
				late = append(late, lateManual{memIDs[i], pid, manual})
			}
		}
		if retained[i] {
			// an edited record keeps its content; one whose awareness the
			// user edited too has its awareness written again as this output
			// gives it (carryRevision left its own rows behind), the user's
			// ops replayed over it, and its stored detail following
			if len(manual) > 0 {
				if err := d.saveAwareness(tx, j, pid, m.Awareness); err != nil {
					return nil, err
				}
				if err := replayManualAwareness(tx, j.Session, j.ID, manual); err != nil {
					return nil, err
				}
				var detail string
				if err := tx.QueryRow(`SELECT detail FROM memories WHERE id=?`, memIDs[i]).Scan(&detail); err != nil {
					return nil, err
				}
				var kept memory.Memory
				if err := json.Unmarshal([]byte(detail), &kept); err != nil {
					return nil, err
				}
				kept.Awareness = cloneAwareness(m.Awareness)
				awarenessOnMemory(&kept, pid, manual)
				b, _ := json.Marshal(kept)
				if _, err := tx.Exec(`UPDATE memories SET detail=? WHERE id=?`, string(b), memIDs[i]); err != nil {
					return nil, err
				}
			}
			continue
		}
		m.ID = pid
		if refreshed[i] {
			refreshedIDs = append(refreshedIDs, pid)
			// the rows are this output's awareness; the detail reads as the
			// rows do once the user's ops are replayed
			made := cloneAwareness(m.Awareness)
			awarenessOnMemory(&m, pid, manual)
			if err := writeMemoryMirrors(tx, j.Session, j.ID, memIDs[i], m); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`UPDATE memories SET q=?,doc_hash='',doc_revision=doc_revision+1 WHERE id=?`, m.Q, memIDs[i]); err != nil {
				return nil, err
			}
			if err := d.saveAwareness(tx, j, pid, made); err != nil {
				return nil, err
			}
			if err := replayManualAwareness(tx, j.Session, j.ID, manual); err != nil {
				return nil, err
			}
			continue
		}
		detail, _ := json.Marshal(m)
		if _, err := tx.Exec(`UPDATE memories SET body=?, q=?, about=?, mode=?, status=?, owner=?, scene=?, detail=? WHERE id=?`,
			m.Body, m.Q, m.About, fitRunes(m.Mode, 500), fitRunes(m.Status, 500), fitRunes(m.Owner, 500), fitRunes(m.Scene, 500), string(detail), memIDs[i]); err != nil {
			return nil, err
		}
		if err := indexMemory(tx, j.Session, j.ID, pid, m); err != nil {
			return nil, err
		}
		var was []any
		for k, w := range m.Was {
			was = append(was, memIDs[i], k, w)
		}
		if err := insertRows(tx, "memory_was (memory_id, ord, target)", 3, was); err != nil {
			return nil, err
		}
		if err := d.saveAwareness(tx, j, pid, m.Awareness); err != nil {
			return nil, err
		}
	}
	for i, l := range out.Links {
		if _, err := tx.Exec(`UPDATE links SET from_ref=?, to_ref=? WHERE id=?`, r.ref(l.From), r.ref(l.To), linkIDs[i]); err != nil {
			return nil, err
		}
		if err := d.saveAwareness(tx, j, fmt.Sprintf("L%d", linkIDs[i]), r.awareness(l.Awareness)); err != nil {
			return nil, err
		}
	}
	if err := saveSceneMarks(tx, j, out.Scenes, &r); err != nil {
		return nil, err
	}
	// Resolve user aliases after storing temporary-ID resolution so the original
	// persistent references and their materialization commit together.
	for id := range r.ids {
		if canonicalIDPattern.MatchString(id) {
			canonical := canonicalRecordID(id)
			base, _, _ := strings.Cut(canonical, ".")
			if r.persistent[canonical] || r.persistent[base] {
				delete(r.ids, id)
			}
		}
	}
	if err := resolveUserAliases(tx, &r, out); err != nil {
		return nil, err
	}
	if _, err := applyNameReferences(tx, j.ID, 0, &r); err != nil {
		return nil, err
	}
	if len(unmatched) > 0 {
		if err := replayUnmatchedAwareness(tx, j, unmatched, memIDs); err != nil {
			return nil, err
		}
	}
	bodyNotes, err := saveBodyEvents(tx, j, g.Output.BodyEvents, &r)
	if err != nil {
		return nil, err
	}
	notes = append(notes, bodyNotes...)
	// the user's ops last (M-26): a removal replayed before the remake's
	// names were resolved to the user's merges missed the row the
	// resolution then wrote under the merged name
	if err := replayManualLast(tx, j, late); err != nil {
		return nil, err
	}
	if err := dedupeEffectAwareness(tx, j, refreshedIDs); err != nil {
		return nil, err
	}
	notes = append(notes, r.notes...)
	days := g.Output.ElapsedDays
	if days < 0 {
		days = 0
	}
	var storyDate any // NULL unless the critic read a date that exists
	if d := memory.StoryDateOf(g.Output.StoryDate); d != "" {
		storyDate = d
	}
	if err := ensureJobPayload(tx, j.ID); err != nil {
		return nil, err
	}
	was, err := jobModel(tx, j.ID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE gen_jobs j JOIN gen_job_payloads p ON p.job_id=j.job_id SET state='done', model=?, request=?, read_items=?, response=?, notes=?, done_at=?, elapsed_days=?, story_date=?, request_sha256=SHA2(?,256), prompt_tokens=IF(? IS NULL,prompt_tokens,COALESCE(prompt_tokens,0)+?), output_tokens=IF(? IS NULL,output_tokens,COALESCE(output_tokens,0)+?), cache_read_tokens=IF(? IS NULL,cache_read_tokens,COALESCE(cache_read_tokens,0)+?), cache_write_tokens=IF(? IS NULL,cache_write_tokens,COALESCE(cache_write_tokens,0)+?) WHERE j.job_id=?`,
		g.Model, g.Request, g.ReadItems, g.Response, strings.Join(notes, "\n"), time.Now().UTC(), int64(days), storyDate, g.Request, j.PromptTokenDelta, j.PromptTokenDelta, j.OutputTokenDelta, j.OutputTokenDelta, j.CacheReadTokenDelta, j.CacheReadTokenDelta, j.CacheWriteTokenDelta, j.CacheWriteTokenDelta, j.ID); err != nil {
		return nil, err
	}
	if err := markMixedModel(tx, j.ID, was, g.Model); err != nil {
		return nil, err
	}
	// an answer that comes after its reply was dropped (a reroll or an edit
	// while the call was under way) keeps no copy of it either (1.4)
	if err := d.scrubLateJob(tx, j); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO memory_revisions(job_id,parent_job,operation) SELECT job_id,parent_job,'apply' FROM gen_jobs WHERE job_id=?`, j.ID); err != nil {
		return nil, err
	}
	if err := invalidateLTM(tx, j.Session); err != nil {
		return nil, err
	}
	return notes, tx.Commit()
}

// ErrMemoryRetired: the memory stayed on a job a remake replaced and the
// remake's answer is stored without it. It is ErrMemoryNotFound to callers
// (the record is not current); an edit of it is refused instead of written
// where nothing reads it (M-28).
var ErrMemoryRetired = fmt.Errorf("memory_retired: %w", ErrMemoryNotFound)

// activeMemoryJob is the one rule (C-SRC) by which reading, editing, carrying
// and remaking tell whether a memory row on job is current: its job is the
// source's active job, or a job a remake retired whose successor has not
// stored its answer yet (an edit then marks the row and that save carries
// it). A row left on a retired job whose successor is stored was not
// carried: it is history. The jobs on the way are share-locked, so a save of
// the successor (which locks its job first) is ordered with the caller's
// write.
func activeMemoryJob(tx *sql.Tx, job int64) (bool, error) {
	var key, state string
	err := tx.QueryRow(`SELECT source_key, state FROM gen_jobs WHERE job_id=? LOCK IN SHARE MODE`, job).Scan(&key, &state)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for seen := map[int64]bool{job: true}; strings.HasPrefix(key, "remade:"); {
		var next int64
		err = tx.QueryRow(`SELECT job_id, source_key, state FROM gen_jobs WHERE parent_job=? ORDER BY job_id DESC LIMIT 1 LOCK IN SHARE MODE`, job).Scan(&next, &key, &state)
		if err == sql.ErrNoRows {
			return false, nil // retired with no successor (a copied history)
		}
		if err != nil {
			return false, err
		}
		if state == "done" || seen[next] {
			return false, nil
		}
		seen[next], job = true, next
	}
	return true, nil
}

// memoryJobHint reads the job before beginning the write transaction. A
// consistent read of memories inside the transaction before FOR UPDATE can
// fail with 1020 when indexing changes the row in the meantime.
func (d *DB) memoryJobHint(chatKey, id string) (int64, error) {
	n, ok := detailID(id, 'M')
	if !ok {
		return 0, ErrMemoryNotFound
	}
	var job int64
	err := d.sql.QueryRow(`SELECT job_id FROM memories WHERE id=? AND session_key=?`, n, chatKey).Scan(&job)
	if err == sql.ErrNoRows {
		return 0, ErrMemoryNotFound
	}
	return job, err
}

// ownActiveMemory locks the job before the memory (M-28), in save order.
func ownActiveMemory(tx *sql.Tx, chatKey, id string, job int64) (int64, int64, memory.Memory, error) {
	active, err := activeMemoryJob(tx, job)
	if err != nil {
		return 0, 0, memory.Memory{}, err
	}
	return ownMemoryOnJob(tx, chatKey, id, job, active)
}

// The hinted job is already locked. If a remake carried the memory since
// the hint was read, retry from outside the transaction in job-first order.
func ownMemoryOnJob(tx *sql.Tx, chatKey, id string, job int64, active bool) (int64, int64, memory.Memory, error) {
	n, locked, m, err := ownMemory(tx, chatKey, id)
	if err != nil {
		return 0, 0, m, err
	}
	if locked != job {
		return 0, 0, m, errMemoryJobChanged
	}
	if !active {
		return 0, 0, m, ErrMemoryRetired
	}
	return n, locked, m, nil
}

// dedupeEffectAwareness merges, on the job, the concealment rows of a
// refreshed record's effects that the carry kept and the remake wrote again
// (M-06): one row per (target, kind, person), the first kept. Repeated
// remakes add no stale row.
func dedupeEffectAwareness(tx *sql.Tx, j Job, ids []string) error {
	for _, pid := range ids {
		if _, err := tx.Exec(`DELETE a FROM awareness a JOIN awareness b ON b.job_id=a.job_id AND b.session_key=a.session_key AND b.target=a.target AND b.kind=a.kind AND BINARY b.who=BINARY a.who AND b.id<a.id
			WHERE a.job_id=? AND a.session_key=? AND a.target LIKE ? AND a.kind IN ('hide_from','unaware')`, j.ID, j.Session, pid+".%"); err != nil {
			return err
		}
	}
	return nil
}

// lateManual is a carried record's resolved manual awareness ops.
type lateManual struct {
	id  int64
	pid string
	ops []AwarenessOp
}

// replayManualLast replays the user's awareness ops of carried records after
// everything else the save writes (bodies, effects, alias and name
// resolution), on the rows and on the stored detail, in the order the user
// made them. Ops are idempotent: a row already as the op leaves it is left.
func replayManualLast(tx *sql.Tx, j Job, late []lateManual) error {
	for _, l := range late {
		if err := replayManualAwareness(tx, j.Session, j.ID, l.ops); err != nil {
			return err
		}
		var detail string
		if err := tx.QueryRow(`SELECT detail FROM memories WHERE id=?`, l.id).Scan(&detail); err != nil {
			return err
		}
		var m memory.Memory
		if err := json.Unmarshal([]byte(detail), &m); err != nil {
			return err
		}
		before := cloneAwareness(m.Awareness)
		awarenessOnMemory(&m, l.pid, l.ops)
		if slices.EqualFunc(before.Knows, m.Knows, func(a, b memory.Knows) bool { return a == b }) &&
			slices.Equal(before.Unaware, m.Unaware) && slices.Equal(before.HideFrom, m.HideFrom) && slices.Equal(before.AllowTo, m.AllowTo) {
			continue
		}
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE memories SET detail=? WHERE id=?`, string(b), l.id); err != nil {
			return err
		}
	}
	return nil
}

// modelRelationHow is how a model-stated identity relation is stored: the
// values only the user's merge writes (user_alias, and same_as written as a
// kind) are an ordinary alias, however they are cased or spaced (M-24).
// Every other value is kept as written.
func modelRelationHow(how string) string {
	switch strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(how)), "-", "_"), " ", "_") {
	case "user_alias", "useralias", "same_as", "sameas", "user_merge":
		return "alias"
	}
	return how
}

// cloneAwareness copies an awareness so its lists are not shared.
func cloneAwareness(a memory.Awareness) memory.Awareness {
	return memory.Awareness{Knows: slices.Clone(a.Knows), Unaware: slices.Clone(a.Unaware), HideFrom: slices.Clone(a.HideFrom), AllowTo: slices.Clone(a.AllowTo)}
}

func isEmpty(a memory.Awareness) bool {
	return len(a.Knows) == 0 && len(a.Unaware) == 0 && len(a.HideFrom) == 0 && len(a.AllowTo) == 0
}

func (d *DB) saveAwareness(tx *sql.Tx, j Job, target string, a memory.Awareness) error {
	// one target, one way of writing it: M01 is saved as M1 (M-54)
	target = canonicalRecordID(target)
	var rows []any
	add := func(kind, who string, k memory.Knows) {
		rows = append(rows, j.Session, j.ID, target, kind, who, k.Via, k.From, k.Extent, k.Part, k.Ref, k.Q)
	}
	for _, k := range a.Knows {
		add("knows", k.Who, k)
	}
	for kind, list := range map[string][]string{"unaware": a.Unaware, "hide_from": a.HideFrom, "allow_to": a.AllowTo} {
		for _, who := range list {
			add(kind, who, memory.Knows{})
		}
	}
	return insertRows(tx, "awareness (session_key, job_id, target, kind, who, via, from_who, extent, part, ref, q)", 11, rows)
}

// resolver replaces temporary ids written in this output with persistent
// ids first, then recognizes lowercase persistent IDs visible in this chat.
// Generation drops canonical references to known non-causal owners. Other
// resolvers rewrite existing records and preserve unrelated stored references.
type resolver struct {
	persistent map[string]bool   // persistent IDs visible in this chat
	forbidden  map[string]bool   // IDs owned by a future or out-of-scope lineage turn
	ids        map[string]string // "" for an ambiguous temporary id
	effects    map[string]int    // effects of each new memory
	notes      []string
	causal     bool
}

func jsonList(l []string) string {
	if l == nil {
		l = []string{}
	}
	b, _ := json.Marshal(l)
	return string(b)
}

func (r *resolver) isForbiddenLowercase(s string) bool {
	base, effect, dotted := strings.Cut(s, ".")
	upper := memory.PersistentCase(base)
	if upper == base {
		return false
	}
	if dotted {
		upper += "." + effect
		if upper[0] != 'M' || !canonicalIDPattern.MatchString(upper) {
			return false
		}
	}
	c := canonicalRecordID(upper)
	id, _, _ := strings.Cut(c, ".")
	return r.forbidden[c] || r.forbidden[id]
}

func (r *resolver) ref(s string) string {
	if s == "" {
		return s
	}
	if (r.causal || len(r.forbidden) > 0) && strings.ContainsRune("MNR", rune(s[0])) && canonicalIDPattern.MatchString(s) {
		c := canonicalRecordID(s)
		base, _, dotted := strings.Cut(c, ".")
		if !dotted || s[0] == 'M' {
			if r.forbidden[c] || r.forbidden[base] {
				r.notes = append(r.notes, "unresolved reference "+s)
				return ""
			}
			if r.causal && (r.persistent[c] || r.persistent[base]) {
				return c
			}
		}
	}
	if p, ok := r.ids[s]; ok {
		if p == "" {
			r.notes = append(r.notes, "unresolved reference "+s+" (ambiguous)")
			if r.isForbiddenLowercase(s) {
				return ""
			}
			return s
		}
		return p
	}
	if len(r.forbidden) > 0 {
		base, _, dotted := strings.Cut(s, ".")
		// A dotted reference to a local temporary memory is resolved below.
		if (!dotted || r.ids[base] == "") && r.isForbiddenLowercase(s) {
			r.notes = append(r.notes, "unresolved reference "+s)
			return ""
		}
	}
	// a persistent id written with leading zeros (M01) is the stored one
	// (M1) when this chat has it (M-54)
	if c := canonicalRecordID(s); c != s {
		base, _, _ := strings.Cut(c, ".")
		if r.persistent[c] || r.persistent[base] {
			return c
		}
	}
	// an effect of a new memory: m3.2 -> M41.2, only for an effect it has
	if i := strings.IndexByte(s, '.'); i > 0 {
		if p, ok := r.ids[s[:i]]; ok {
			if k, err := strconv.Atoi(s[i+1:]); err == nil && p != "" && k >= 1 && k <= r.effects[s[:i]] {
				return p + s[i:]
			}
			r.notes = append(r.notes, "unresolved reference "+s+" (no such effect)")
			if r.isForbiddenLowercase(s) {
				return ""
			}
			return s
		}
		base := memory.PersistentCase(s[:i])
		if base != s[:i] && strings.HasPrefix(base, "M") {
			if k, err := strconv.Atoi(s[i+1:]); err == nil && k >= 1 && (r.persistent[base] || r.persistent[base+s[i:]]) {
				return base + s[i:]
			}
		}
	}
	if upper := memory.PersistentCase(s); upper != s && r.persistent[upper] {
		return upper
	}
	if tempID.MatchString(s) {
		r.notes = append(r.notes, "unresolved reference "+s)
	}
	return s
}

const unresolvedSecret = "unresolved_secret"

func (r *resolver) list(in []string, concealment ...bool) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = r.ref(s)
		if s != "" && out[i] == "" && len(concealment) > 0 && concealment[0] {
			out[i] = unresolvedSecret
		}
	}
	if r.causal || len(r.forbidden) > 0 {
		out = removeEmptyRefs(out)
	}
	return out
}

func removeEmptyRefs(refs []string) []string {
	return slices.DeleteFunc(refs, func(ref string) bool { return ref == "" })
}

func (r *resolver) awareness(a memory.Awareness) memory.Awareness {
	out := memory.Awareness{Unaware: r.list(a.Unaware, true), HideFrom: r.list(a.HideFrom, true), AllowTo: r.list(a.AllowTo)}
	for _, k := range a.Knows {
		k.Who, k.From, k.Ref = r.ref(k.Who), r.ref(k.From), r.ref(k.Ref)
		if k.Who != "" || (!r.causal && len(r.forbidden) == 0) {
			out.Knows = append(out.Knows, k)
		}
	}
	return out
}

func (r *resolver) memory(m memory.Memory) memory.Memory {
	m.Time = memory.CleanDate(m.Time)
	m.To = slices.Clone(m.To)
	m.Was = slices.Clone(m.Was)
	m.SeenBy = slices.Clone(m.SeenBy)
	m.Unlike = slices.Clone(m.Unlike)
	if m.Roles != nil {
		ro := *m.Roles
		ro.Actor, ro.Target, ro.Object = slices.Clone(ro.Actor), slices.Clone(ro.Target), slices.Clone(ro.Object)
		ro.Place, ro.Speaker, ro.Listener = slices.Clone(ro.Place), slices.Clone(ro.Speaker), slices.Clone(ro.Listener)
		m.Roles = &ro
	}
	m.Effects = slices.Clone(m.Effects)
	for i := range m.Effects {
		m.Effects[i].Was = slices.Clone(m.Effects[i].Was)
	}
	if m.Basis != nil {
		b := *m.Basis
		m.Basis = &b
	}
	m.Awareness = cloneAwareness(m.Awareness)
	memoryReferenceSlots(&m, func(path string, p *string) {
		resolved := mapStoredReference(r, *p)
		if *p != "" && resolved == "" && (strings.HasPrefix(path, "unaware.") || strings.HasPrefix(path, "hide_from.")) {
			resolved = unresolvedSecret
		}
		*p = resolved
	})
	if r.causal || len(r.forbidden) > 0 {
		m.To, m.Was, m.SeenBy, m.Unlike = removeEmptyRefs(m.To), removeEmptyRefs(m.Was), removeEmptyRefs(m.SeenBy), removeEmptyRefs(m.Unlike)
		if ro := m.Roles; ro != nil {
			ro.Actor, ro.Target, ro.Object = removeEmptyRefs(ro.Actor), removeEmptyRefs(ro.Target), removeEmptyRefs(ro.Object)
			ro.Place, ro.Speaker, ro.Listener = removeEmptyRefs(ro.Place), removeEmptyRefs(ro.Speaker), removeEmptyRefs(ro.Listener)
		}
		for i := range m.Effects {
			m.Effects[i].Was = removeEmptyRefs(m.Effects[i].Was)
		}
		m.Unaware, m.HideFrom, m.AllowTo = removeEmptyRefs(m.Unaware), removeEmptyRefs(m.HideFrom), removeEmptyRefs(m.AllowTo)
		m.Knows = slices.DeleteFunc(m.Knows, func(k memory.Knows) bool { return k.Who == "" })
	}
	return m
}

// fitRunes fits a derived column without changing the full detail or response.
func fitRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}
