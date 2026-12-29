package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// CurrentJobs returns the done jobs whose source is the turn's current
// source: a turn rerolled or edited since has a new source, so its earlier
// job is not current (its rows stay as history).
func (d *DB) CurrentJobs(sources []memory.Source) ([]int64, error) {
	return d.CurrentJobsContext(context.Background(), sources)
}

func (d *DB) CurrentJobsContext(ctx context.Context, sources []memory.Source) ([]int64, error) {
	ids, err := jobsForSourcesOn(queryWithContext{ctx, d.sql}, sources)
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range ids {
		if id != 0 {
			out = append(out, id)
		}
	}
	return out, nil
}

// Keep source order (and missing places) while looking up all sources once.
func (d *DB) jobsForSources(sources []memory.Source) ([]int64, error) {
	return jobsForSourcesOn(d.sql, sources)
}

const sourceTupleBatch = 250

func jobsForSourcesOn(db querier, sources []memory.Source) ([]int64, error) {
	keys := make([]string, len(sources))
	byKey := map[string]int64{}
	size := min(inBatch, sourceTupleBatch)
	for start := 0; start < len(sources); start += size {
		end := min(start+size, len(sources))
		args := make([]any, 0, (end-start)*3)
		for i := start; i < end; i++ {
			s := sources[i]
			keys[i] = s.Key()
			args = append(args, s.Session, s.Turn, keys[i])
		}
		q := `SELECT job_id, source_key FROM gen_jobs WHERE state='done' AND (session_key,turn_id,source_key) IN (` + strings.TrimSuffix(strings.Repeat("(?,?,?),", end-start), ",") + ")"
		if err := eachOn(db, q, args, func(rows *sql.Rows) error {
			var id int64
			var key string
			if err := rows.Scan(&id, &key); err != nil {
				return err
			}
			byKey[key] = id
			return nil
		}); err != nil {
			return nil, fmt.Errorf("jobsForSources: %w", err)
		}
	}
	out := make([]int64, len(keys))
	for i, key := range keys {
		out[i] = byKey[key]
	}
	return out, nil
}

// SourceStates gives the generation state of each source that has a job, by
// source key. A turn's jobs for texts it no longer has are not among them.
func (d *DB) SourceStates(sources []memory.Source) (map[string]string, error) {
	out := map[string]string{}
	for start := 0; start < len(sources); start += sourceTupleBatch {
		end := min(start+sourceTupleBatch, len(sources))
		args := make([]any, 0, (end-start)*3)
		for _, s := range sources[start:end] {
			args = append(args, s.Session, s.Turn, s.Key())
		}
		q := `SELECT source_key, state FROM gen_jobs WHERE (session_key,turn_id,source_key) IN (` + strings.TrimSuffix(strings.Repeat("(?,?,?),", end-start), ",") + ")"
		if err := d.each(q, args, func(rows *sql.Rows) error {
			var key, state string
			if err := rows.Scan(&key, &state); err != nil {
				return err
			}
			out[key] = state
			return nil
		}); err != nil {
			return nil, fmt.Errorf("sourceStates: %w", err)
		}
	}
	return out, nil
}

// turnJobsBatch is turnJobs for every turn of a read scope in one lookup:
// the current jobs each turn reads (none: nil) and their source.
func (d *DB) turnJobsBatch(scope []memory.ScopedTurn) ([][]int64, []memory.Source, error) {
	ids, sources, err := turnJobsOn(d.sql, scope)
	if err != nil {
		return nil, nil, err
	}
	jobs := make([][]int64, len(ids))
	for i, id := range ids {
		if id != 0 {
			jobs[i] = []int64{id}
		}
	}
	return jobs, sources, nil
}

// turnJobsOn gives the job each turn of a read scope reads (0: none) and its
// source: the parent's memory of a branch's copy, else the branch's own.
func turnJobsOn(db querier, scope []memory.ScopedTurn) ([]int64, []memory.Source, error) {
	asked := make([]memory.Source, 0, len(scope)*2)
	at := make([]int, len(scope)) // where each turn's source is asked
	for i, t := range scope {
		at[i] = len(asked)
		asked = append(asked, t.Source)
		if t.Inherited {
			asked = append(asked, t.OwnSource())
		}
	}
	found, err := jobsForSourcesOn(db, asked)
	if err != nil {
		return nil, nil, err
	}
	ids, sources := make([]int64, len(scope)), make([]memory.Source, len(scope))
	for i, t := range scope {
		k := at[i]
		if t.Inherited && found[k] == 0 {
			k++
		}
		ids[i], sources[i] = found[k], asked[k]
	}
	return ids, sources, nil
}

// JobSources reads the source each job read.
func (d *DB) JobSources(jobs []int64) (map[int64]memory.Source, error) {
	return d.JobSourcesContext(context.Background(), jobs)
}

func (d *DB) JobSourcesContext(ctx context.Context, jobs []int64) (map[int64]memory.Source, error) {
	out := map[int64]memory.Source{}
	err := inJobChunksOf(jobs, min(largeBatch, inBatch, sourceReadBatch), func(in string, args []any) error {
		return eachOnContext(ctx, d.sql, `SELECT job_id, source FROM gen_jobs WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
			var j int64
			var src string
			if err := rows.Scan(&j, &src); err != nil {
				return err
			}
			var s memory.Source
			if err := json.Unmarshal([]byte(src), &s); err != nil {
				return fmt.Errorf("job %d source: %w", j, err)
			}
			out[j] = s
			return nil
		})
	})
	if err != nil {
		return out, fmt.Errorf("jobSources: %w", err)
	}
	return out, nil
}

// DoneKeys returns the source keys of the chat's done jobs.
func (d *DB) DoneKeys(session string) (map[string]bool, error) {
	return d.DoneKeysContext(context.Background(), session)
}

func (d *DB) DoneKeysContext(ctx context.Context, session string) (map[string]bool, error) {
	out := map[string]bool{}
	err := eachOnContext(ctx, d.sql, `SELECT source_key FROM gen_jobs WHERE session_key=? AND state='done'`, []any{session}, func(rows *sql.Rows) error {
		var k string
		if err := rows.Scan(&k); err != nil {
			return err
		}
		out[k] = true
		return nil
	})
	return out, err
}

// StoredMemory is a memory as stored, with its persistent id and job.
type StoredMemory struct {
	ID          string
	Job         int64
	LogicalID   string
	OriginJob   *int64
	RevisionSeq int
	DocRevision int64
	memory.Memory
	BodyWords []string
}

// Items are the stored rows of some jobs.
type Items struct {
	Names     []StoredName
	Relations []StoredRelation
	Memories  []StoredMemory
	Mentions  []StoredMention
	Awareness []StoredAwareness
	Links     []StoredLink
	Scenes    []StoredSceneMark
}

type StoredName struct {
	ID, Name, Type, Q string
	PersonUID         string
	Job               int64
}

type StoredRelation struct {
	ID, Name, SameAs, How, Q string
	Job                      int64
}

type StoredMention struct {
	Target, Q string
	Job       int64
}

type StoredAwareness struct {
	Target, Kind string
	Job          int64
	memory.Knows
}

func inJobs(jobs []int64) (string, []any) {
	if len(jobs) == 0 {
		return "(NULL)", nil
	}
	args := make([]any, len(jobs))
	for i, j := range jobs {
		args[i] = j
	}
	return "(" + strings.TrimSuffix(strings.Repeat("?,", len(jobs)), ",") + ")", args
}

// ItemsOf reads everything the given jobs stored, in insertion order.
func (d *DB) ItemsOf(jobs []int64) (Items, error) {
	return (knownRows{d.sql}).itemsOf(jobs, true, nil)
}

func (d *DB) itemsOf(jobs []int64, mentions bool) (Items, error) {
	return (knownRows{d.sql}).itemsOf(jobs, mentions, nil)
}

// knownRows shares the canonical row decoding and ordering between full and
// indexed readers. The latter use a single repeatable-read transaction.
type knownRows struct{ db querier }

func (d knownRows) each(q string, args []any, scan func(*sql.Rows) error) error {
	return eachOn(d.db, q, args, scan)
}

func (d knownRows) itemsOf(jobs []int64, mentions bool, selected []int64) (Items, error) {
	var it Items
	// Each table's row ids, to restore the insertion order when the jobs take
	// more than one statement. The rows given out without their own id are
	// read with it only then.
	chunkSize := min(largeBatch, inBatch)
	many := len(jobs) > chunkSize
	idColumn := ""
	if many {
		idColumn = ", id"
	}
	scanWithID := func(rows *sql.Rows, ids *[]int64, dest ...any) error {
		if !many {
			return rows.Scan(dest...)
		}
		var id int64
		if err := rows.Scan(append(dest, &id)...); err != nil {
			return err
		}
		*ids = append(*ids, id)
		return nil
	}

	var nameIDs []int64
	err := inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
		return d.each(`SELECT id, job_id, name, type, q, person_uid FROM names WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var n StoredName
			var id int64
			if err := rows.Scan(&id, &n.Job, &n.Name, &n.Type, &n.Q, &n.PersonUID); err != nil {
				return err
			}
			n.ID = fmt.Sprintf("N%d", id)
			nameIDs = append(nameIDs, id)
			it.Names = append(it.Names, n)
			return nil
		})
	})
	if err != nil {
		return it, fmt.Errorf("itemsOf(names): %w", err)
	}
	sortByID(nameIDs, it.Names)

	var relationIDs []int64
	err = inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
		return d.each(`SELECT id, job_id, name_ref, same_as, how, q FROM name_relations WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var r StoredRelation
			var id int64
			if err := rows.Scan(&id, &r.Job, &r.Name, &r.SameAs, &r.How, &r.Q); err != nil {
				return err
			}
			r.ID = fmt.Sprintf("R%d", id)
			relationIDs = append(relationIDs, id)
			it.Relations = append(it.Relations, r)
			return nil
		})
	})
	if err != nil {
		return it, fmt.Errorf("itemsOf(relations): %w", err)
	}
	sortByID(relationIDs, it.Relations)

	var memoryIDs []int64
	batch, column := jobs, "job_id"
	if selected != nil {
		batch, column = selected, "id"
	}
	err = inJobChunksOf(batch, chunkSize, func(in string, args []any) error {
		return d.each(`SELECT id, job_id, detail, read_words, logical_id, origin_job, revision_seq, doc_revision FROM memories WHERE `+column+` IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var m StoredMemory
			var id int64
			var detail string
			var words sql.NullString
			if err := rows.Scan(&id, &m.Job, &detail, &words, &m.LogicalID, &m.OriginJob, &m.RevisionSeq, &m.DocRevision); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(detail), &m.Memory); err != nil {
				return fmt.Errorf("memory %d detail: %w", id, err)
			}
			// A row stored before Parse read a missing kind from its fields
			// (1.11 J400 M663, a 의무 fact without "kind") reads as Parse reads
			// it now; the stored row is not changed.
			m.Mode = memory.NormalizeMemoryMode(m.Mode)
			m.Slot = memory.NormalizeMemorySlot(m.Slot)
			memory.InferMemoryKind(&m.Memory)
			if words.Valid {
				// A missing/old projection takes the original calculation path.
				_ = json.Unmarshal([]byte(words.String), &m.BodyWords)
			}
			if m.BodyWords == nil {
				m.BodyWords = memory.Words(m.Body)
			}
			m.ID = fmt.Sprintf("M%d", id)
			memoryIDs = append(memoryIDs, id)
			it.Memories = append(it.Memories, m)
			return nil
		})
	})
	if err != nil {
		return it, fmt.Errorf("itemsOf(memories): %w", err)
	}
	sortByID(memoryIDs, it.Memories)

	if mentions {
		var ids []int64
		err = inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
			return d.each(`SELECT job_id, target, q`+idColumn+` FROM mentions WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
				var m StoredMention
				if err := scanWithID(rows, &ids, &m.Job, &m.Target, &m.Q); err != nil {
					return err
				}
				it.Mentions = append(it.Mentions, m)
				return nil
			})
		})
		if err != nil {
			return it, fmt.Errorf("itemsOf(mentions): %w", err)
		}
		sortByID(ids, it.Mentions)
	}

	var awarenessIDs []int64
	err = inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
		return d.each(`SELECT job_id, target, kind, who, via, from_who, extent, part, ref, q`+idColumn+` FROM awareness WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var a StoredAwareness
			if err := scanWithID(rows, &awarenessIDs, &a.Job, &a.Target, &a.Kind, &a.Who, &a.Via, &a.From, &a.Extent, &a.Part, &a.Ref, &a.Q); err != nil {
				return err
			}
			it.Awareness = append(it.Awareness, a)
			return nil
		})
	})
	if err != nil {
		return it, fmt.Errorf("itemsOf(awareness): %w", err)
	}
	sortByID(awarenessIDs, it.Awareness)

	var linkIDs []int64
	err = inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
		return d.each(`SELECT id, job_id, from_ref, rel, to_ref, q FROM links WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var l StoredLink
			var id int64
			if err := rows.Scan(&id, &l.Job, &l.From, &l.Rel, &l.To, &l.Q); err != nil {
				return err
			}
			l.ID = fmt.Sprintf("L%d", id)
			linkIDs = append(linkIDs, id)
			it.Links = append(it.Links, l)
			return nil
		})
	})
	if err != nil {
		return it, fmt.Errorf("itemsOf(links): %w", err)
	}
	sortByID(linkIDs, it.Links)

	var markIDs []int64
	err = inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
		return d.each(`SELECT job_id, scene, change_kind, q`+idColumn+` FROM scene_marks WHERE job_id IN `+in+` ORDER BY id`, args, func(rows *sql.Rows) error {
			var sc StoredSceneMark
			if err := scanWithID(rows, &markIDs, &sc.Job, &sc.Ref, &sc.Change, &sc.Q); err != nil {
				return err
			}
			it.Scenes = append(it.Scenes, sc)
			return nil
		})
	})
	if err != nil {
		return it, fmt.Errorf("itemsOf(scenes): %w", err)
	}
	sortByID(markIDs, it.Scenes)
	return it, nil
}

// StoredSceneMark is a scene mark with the job that wrote it (its turn
// gives the story order, whatever order the jobs finished in).
type StoredSceneMark struct {
	Job int64
	memory.Scene
}

// StoredLink is a meaning link with the job that wrote it.
type StoredLink struct {
	Job int64
	memory.Link
}

// KnownOf gives the stored items of the given jobs as generation input, each
// with the turn its job read. An arbitrary job subset has no story origin,
// so only calendar dates are hydrated here; scoped readers also compute Day.
func (d *DB) KnownOf(jobs []int64) (memory.Known, error) {
	return d.KnownOfContext(context.Background(), jobs)
}

func (d *DB) KnownOfContext(ctx context.Context, jobs []int64) (memory.Known, error) {
	return d.knownOfAtContext(ctx, jobs, nil, nil, 0, body.Day{})
}

// knownOfAt is KnownOf with each job's turn given by at when at is set (a
// read scope's story order, where a branch's copied parent turns keep the
// parent's turn numbers).
func (d *DB) knownOfAt(jobs []int64, at map[int64]int, scopeDates map[int64]string, first int64, pendingDay body.Day) (memory.Known, error) {
	return d.knownOfAtContext(context.Background(), jobs, at, scopeDates, first, pendingDay)
}

func (d *DB) knownOfAtContext(ctx context.Context, jobs []int64, at map[int64]int, scopeDates map[int64]string, first int64, pendingDay body.Day) (memory.Known, error) {
	q := knownRows{queryWithContext{ctx, d.sql}}
	turn, date, err := q.jobDates(jobs, at, scopeDates, first)
	if err != nil {
		return memory.Known{}, err
	}
	return d.readKnownRows(q, jobs, turn, date, pendingDay, false)
}

// readKnownWithDates gives the stored items of the jobs with their turns and
// dates. Read again with nothing written in between, they come from the known
// cache (known_cache.go) where the handle keeps one; the epoch is noted
// before the first query, so what a write overtook is not kept.
func (d *DB) readKnownWithDates(jobs []int64, turn map[int64]int, date map[int64]string, pendingDay body.Day, mentions bool) (memory.Known, error) {
	return d.readKnownRows(knownRows{d.sql}, jobs, turn, date, pendingDay, mentions)
}

func (d *DB) readKnownRows(q knownRows, jobs []int64, turn map[int64]int, date map[int64]string, pendingDay body.Day, mentions bool) (memory.Known, error) {
	epoch, on := d.known.enabled()
	if !on {
		return q.hydrateKnown(jobs, turn, date, pendingDay, mentions, nil)
	}
	key := knownKeyOf(jobs, turn, date, pendingDay, mentions)
	if k, ok := d.known.get(key); ok {
		return k, nil
	}
	k, err := q.hydrateKnown(jobs, turn, date, pendingDay, mentions, nil)
	if err != nil {
		return k, err
	}
	d.known.put(key, epoch, k)
	return k, nil
}

func (d knownRows) hydrateKnown(jobs []int64, turn map[int64]int, date map[int64]string, pendingDay body.Day, mentions bool, selected []int64, additionalAliasRefs ...string) (memory.Known, error) {
	var k memory.Known
	it, err := d.itemsOf(jobs, mentions, selected)
	if err != nil {
		return k, err
	}
	k.Names = slices.Grow(k.Names, len(it.Names))
	k.Relations = slices.Grow(k.Relations, len(it.Relations))
	k.Memories = slices.Grow(k.Memories, len(it.Memories))
	k.Awareness = slices.Grow(k.Awareness, len(it.Awareness))
	k.Links = slices.Grow(k.Links, len(it.Links))
	k.Scenes = slices.Grow(k.Scenes, len(it.Scenes))
	for _, n := range it.Names {
		k.Names = append(k.Names, memory.KnownName{ID: n.ID, PersonUID: n.PersonUID, Name: n.Name, Type: n.Type, Q: n.Q, Turn: turn[n.Job]})
	}
	for _, r := range it.Relations {
		how := r.How
		if how == "user_alias" {
			how = "alias"
		}
		k.Relations = append(k.Relations, memory.KnownRelation{ID: r.ID, Name: r.Name, SameAs: r.SameAs, How: how, Q: r.Q, Turn: turn[r.Job]})
	}
	for _, m := range it.Memories {
		k.Memories = append(k.Memories, memory.KnownMemory{ID: m.ID, LogicalID: m.LogicalID, OriginJob: m.OriginJob, RevisionSeq: m.RevisionSeq, DocRevision: m.DocRevision, Turn: turn[m.Job], Job: m.Job, Date: date[m.Job], Memory: m.Memory, BodyWords: m.BodyWords})
	}
	for _, a := range it.Awareness {
		k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: a.Target, Kind: a.Kind, Turn: turn[a.Job], Knows: a.Knows})
	}
	for _, l := range it.Links {
		k.Links = append(k.Links, memory.KnownLink{ID: l.ID, From: l.From, Rel: l.Rel, To: l.To, Turn: turn[l.Job]})
	}
	// story order: by the turn each mark was written for, then as stored
	for _, sc := range it.Scenes {
		k.Scenes = append(k.Scenes, memory.KnownScene{ID: sc.Ref, Change: sc.Change, Turn: turn[sc.Job]})
	}
	sort.SliceStable(k.Scenes, func(i, j int) bool { return k.Scenes[i].Turn < k.Scenes[j].Turn })
	if err := d.hydrateUserAliases(&k, jobs, additionalAliasRefs); err != nil {
		return k, err
	}
	// Pregnancy audiences can protect views, obligations and pregnancy records.
	if len(jobs) > 0 && slices.ContainsFunc(k.Memories, func(m memory.KnownMemory) bool {
		return m.Kind == "view" || isObligation(&m) || pregnancyTopic(m.Body)
	}) {
		var now body.Day
		for _, job := range jobs {
			if day := turnSceneDay(date[job]); day.Known() {
				now = day
			}
		}
		// The pending turn only moves the story forward: an earlier date it
		// mentions never rewinds the day boundaries already reached.
		if pendingDay.Known() && (!now.Known() || (pendingDay.Same(now) && pendingDay.N >= now.N)) {
			now = pendingDay
		}
		type episodeEvent struct {
			id, job              int64
			who, episode, detail string
		}
		var events []episodeEvent
		chunkSize := min(largeBatch, inBatch)
		err := inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
			return d.each(`SELECT id,job_id,who,episode_id,detail FROM body_events WHERE kind IN ('pregnancy_confirmed','pregnancy_ended') AND job_id IN `+in+` ORDER BY job_id,pos,id`, args, func(rows *sql.Rows) error {
				var e episodeEvent
				if err := rows.Scan(&e.id, &e.job, &e.who, &e.episode, &e.detail); err != nil {
					return err
				}
				events = append(events, e)
				return nil
			})
		})
		if err != nil {
			return k, err
		}
		if len(events) == 0 {
			return k, nil
		}
		if len(jobs) > chunkSize {
			// one job's events come from one statement, in their order
			sort.SliceStable(events, func(i, j int) bool { return events[i].job < events[j].job })
		}
		merged, err := d.bodyPeople(jobs)
		if err != nil {
			return k, err
		}
		sort.SliceStable(events, func(i, j int) bool { return turn[events[i].job] < turn[events[j].job] })
		active := map[string][]int{}
		lastEnd := map[string]int{}
		// the episodes each person's ended pregnancies had: a later
		// pregnancy that names one again is still another episode, so its
		// disclosure never reaches the ended one (M-11)
		ended := map[string]map[string]bool{}
		for _, event := range events {
			b := memory.KnownBodyBoundary{Job: event.job, Who: canonicalBodyID(event.who, merged)}
			var e memory.BodyEvent
			if err := json.Unmarshal([]byte(event.detail), &e); err != nil {
				return k, err
			}
			// Match body.Record.current and Assess's date check, on the
			// one scene clock (M-41).
			day := body.EventDay(e.When, turnSceneDay(date[b.Job]))
			if e.Scope != "" || (day.Same(now) && day.N > now.N) {
				continue
			}
			if e.Kind == "pregnancy_ended" {
				for _, i := range active[b.Who] {
					k.BodyBoundaries[i].EpisodeEnd = turn[b.Job]
					if ended[b.Who] == nil {
						ended[b.Who] = map[string]bool{}
					}
					ended[b.Who][k.BodyBoundaries[i].EpisodeID] = true
				}
				delete(active, b.Who)
				lastEnd[b.Who] = turn[b.Job]
				continue
			}
			if previous := active[b.Who]; len(previous) > 0 {
				first := k.BodyBoundaries[previous[0]]
				b.EpisodeID, b.EpisodeStart, b.EpisodeAfter = first.EpisodeID, first.EpisodeStart, first.EpisodeAfter
			} else {
				b.EpisodeID, b.EpisodeStart, b.EpisodeAfter = event.episode, turn[b.Job], lastEnd[b.Who]
				if b.EpisodeID == "" {
					b.EpisodeID = fmt.Sprintf("E-%d", event.id)
				} else if ended[b.Who][b.EpisodeID] {
					b.EpisodeID = fmt.Sprintf("%s#E-%d", b.EpisodeID, event.id)
				}
			}
			if e.Visibility == "public" {
				b.Awareness = append(b.Awareness, memory.KnownAwareness{Kind: "public", Turn: turn[b.Job]})
			}
			target := pregnancyAwarenessTarget(b.Who, b.EpisodeID)
			add := func(kind string, k memory.Knows) {
				if k.Who != "" {
					b.Awareness = append(b.Awareness, memory.KnownAwareness{Target: target, Turn: turn[b.Job], Kind: kind, Knows: k})
				}
			}
			for _, k := range e.Knows {
				add("knows", k)
			}
			for _, who := range e.Unaware {
				add("unaware", memory.Knows{Who: who})
			}
			for _, who := range e.HideFrom {
				add("hide_from", memory.Knows{Who: who})
			}
			active[b.Who] = append(active[b.Who], len(k.BodyBoundaries))
			k.BodyBoundaries = append(k.BodyBoundaries, b)
		}
	}
	return k, nil
}

// jobDates gives each job's turn (its place in at when at is set) and its
// recorded date: the turn's story date as the turn holds it now (a date seen
// after the memory was made is read here, not made again), else, for a
// read scope (scopeDates set, jobs in story order, first the scope's first
// job), the Day counted from the scope's start. knownOfAt and the memory
// list (ChatMemories) read dates through it.
func (d *DB) jobDates(jobs []int64, at map[int64]int, scopeDates map[int64]string, first int64) (map[int64]int, map[int64]string, error) {
	return (knownRows{d.sql}).jobDates(jobs, at, scopeDates, first)
}

func (d knownRows) jobDates(jobs []int64, at map[int64]int, scopeDates map[int64]string, first int64) (map[int64]int, map[int64]string, error) {
	turn := map[int64]int{}
	// the story date of each job's turn as the turn holds it now (a date seen
	// after the memory was made is read here, not made again)
	date := map[int64]string{}
	deltas := map[int64]sql.NullInt64{}
	legacy := map[int64]bool{}
	critic := map[int64]string{}
	var missing []int64
	chunkSize := min(largeBatch, inBatch)
	err := inJobChunksOf(jobs, chunkSize, func(in string, args []any) error {
		return d.each(`SELECT g.job_id, g.turn_id, t.dates, g.elapsed_days, g.state, g.story_date FROM gen_jobs g LEFT JOIN logical_turns t ON t.session_key=g.session_key AND t.turn_id=g.turn_id WHERE g.job_id IN `+in, args, func(rows *sql.Rows) error {
			var j int64
			var t int
			var dates, state, criticDate sql.NullString
			var delta sql.NullInt64
			if err := rows.Scan(&j, &t, &dates, &delta, &state, &criticDate); err != nil {
				return err
			}
			deltas[j] = delta
			// made before 0.0.4: the days that passed in it are not known
			legacy[j] = !delta.Valid && state.String == "done"
			turn[j] = t
			if at != nil {
				turn[j] = at[j]
			}
			if scopeDates != nil {
				date[j] = scopeDates[j]
			} else if dates.Valid {
				var m map[string]string
				json.Unmarshal([]byte(dates.String), &m)
				date[j] = memory.DateText(m)
			}
			if date[j] == "" {
				missing = append(missing, j)
				if criticDate.String != "" {
					critic[j] = criticDate.String
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, nil, fmt.Errorf("jobDates: %w", err)
	}
	if len(missing) != 0 {
		err = inJobChunksOf(missing, min(chunkSize, sourceReadBatch), func(in string, args []any) error {
			return d.each(`SELECT job_id, JSON_UNQUOTE(JSON_EXTRACT(source, '$.dates.body')) FROM gen_jobs WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
				var j int64
				var bodyDate sql.NullString
				if err := rows.Scan(&j, &bodyDate); err != nil {
					return err
				}
				if bodyDate.String != "" {
					date[j] = memory.DateText(map[string]string{"body": bodyDate.String})
				}
				return nil
			})
		})
		if err != nil {
			return nil, nil, fmt.Errorf("jobDates: %w", err)
		}
		for _, j := range missing {
			if date[j] == "" && critic[j] != "" {
				date[j] = memory.DateText(map[string]string{"story": critic[j]})
			}
		}
	}
	if scopeDates != nil {
		// Scoped jobs are in canonical story order, including jobs with no
		// memory items. Only the scope's first source establishes Day 0; an
		// unmade first turn must not reset a later made turn's delta. Once a
		// turn made before 0.0.4 is in the
		// story, its unknown passage would make every later Day wrong, so no
		// Day is shown from there on (remaking those turns fills their
		// passage). Calendar dates are unaffected. A turn without a date
		// after one with a calendar date goes on from that date by the days
		// that passed since (a chat with year/month/day does not turn to Day
		// N where a turn shows no date); a turn made before 0.0.4 after it
		// leaves the passage unknown, and a turn holding different dates
		// names no one day to go on from.
		var day big.Int
		unknown := false
		var cal time.Time
		haveCal := false
		since := int64(0)
		for _, j := range jobs {
			delta := deltas[j]
			unknown = unknown || legacy[j]
			if legacy[j] {
				haveCal = false
			}
			if j != first && delta.Valid && delta.Int64 > 0 {
				day.Add(&day, big.NewInt(delta.Int64))
				// past the bound it stays just over it: no overflow, no date
				since = min(since+min(delta.Int64, maxCarriedDays+1), maxCarriedDays+1)
			}
			if date[j] != "" {
				cal, haveCal = turnCalendar(date[j])
				since = 0
				continue
			}
			if delta.Valid && haveCal && since <= maxCarriedDays {
				d := cal.AddDate(0, 0, int(since))
				date[j] = memory.DateText(map[string]string{"date": fmt.Sprintf("%d/%02d/%02d", d.Year(), int(d.Month()), d.Day())})
				continue
			}
			if delta.Valid && !unknown {
				date[j] = "Day " + day.String()
			}
		}
	}
	return turn, date, nil
}

// maxCarriedDays bounds the days a date is carried over (about 27,000
// years): beyond it no date is made.
const maxCarriedDays = 10_000_000

// turnCalendar is the one calendar day a turn's stored date names ("name =
// value; ..." as memory.DateText writes it; the forms a date variable may
// take, years of one to four digits). false when it names none or
// different days.
//
// It is memory.SceneClock, the one scene clock (M-41).
func turnCalendar(text string) (time.Time, bool) {
	return memory.SceneClock(text)
}

// turnSceneDay is the scene's day as body.Day on the clock delivery reads
// (memory.SceneClock): date variables naming different days give no day
// (M-41), else the day body.DayOf reads.
func turnSceneDay(text string) body.Day {
	if t, ok := memory.SceneClock(text); ok {
		return body.Day{Axis: "calendar", N: int(t.Unix() / 86400)}
	}
	days := map[string]bool{}
	for _, d := range memory.StoryDates(text) {
		day, _, _ := strings.Cut(d, " ")
		days[day] = true
	}
	if len(days) > 1 {
		return body.Day{}
	}
	return body.DayOf(text)
}

// CurrentKnown reads a chat's current memory: the current jobs of the turns
// in its read scope (memory.Scope; a branch reads its parent up to the
// branch point). It is the read later steps (search, injection, the admin
// screen) start from, the same range generation reads.
func (d *DB) CurrentKnown(s *lifecycle.Session) (memory.Known, error) {
	k, _, err := d.knownScope(memory.ScopeOf(s), true)
	return k, err
}

// CurrentKnownWithTurnIDs also returns each job's stored turn ID for detail lookups.
func (d *DB) CurrentKnownWithTurnIDs(s *lifecycle.Session) (memory.Known, map[int64]int, error) {
	ids := make(map[int64]int)
	k, _, err := d.readKnownScopeClock(memory.ScopeOf(s), true, true, nil, ids)
	return k, ids, err
}

// foreignNames are the names of the list written in no chat of sessions.
func (d knownRows) foreignNames(names []memory.KnownName, sessions map[string]bool) (map[string]bool, error) {
	var nums []any
	for _, n := range names {
		if num, ok := detailID(n.ID, 'N'); ok {
			nums = append(nums, num)
		}
	}
	foreign := map[string]bool{}
	for start := 0; start < len(nums); start += 500 {
		part := nums[start:min(start+500, len(nums))]
		err := d.each(`SELECT id, session_key FROM names WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")+`)`, part, func(rows *sql.Rows) error {
			var id int64
			var s string
			if err := rows.Scan(&id, &s); err != nil {
				return err
			}
			if !sessions[s] {
				foreign[fmt.Sprintf("N%d", id)] = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return foreign, nil
}

// NamesByID reads the names of the given name ids (N<n>), whatever job
// wrote them: a name id is issued once and names one entity.
func (d *DB) NamesByID(ids []string) (map[string]string, error) {
	out, _, err := d.namesAndTypes(ids)
	return out, err
}

// scopedNamesAndTypes resolves labels for memory reads in the chat's scope.
func (d *DB) scopedNamesAndTypes(ids []string, chat string, scope []memory.ScopedTurn) (map[string]string, map[string]string, error) {
	names, types, err := d.namesAndTypes(ids)
	if err != nil {
		return nil, nil, err
	}
	sessions := map[string]bool{chat: true}
	for _, t := range scope {
		if !t.Off {
			sessions[t.Source.Session] = true
			sessions[t.OwnSource().Session] = true
		}
	}
	refs := make([]memory.KnownName, 0, len(names))
	for id := range names {
		refs = append(refs, memory.KnownName{ID: id})
	}
	foreign, err := (knownRows{d.sql}).foreignNames(refs, sessions)
	if err != nil {
		return nil, nil, err
	}
	for id := range foreign {
		delete(names, id)
		delete(types, id)
	}
	return names, types, nil
}

// namesAndTypes is NamesByID with each name's type (person | place | thing
// | group, "" when none was written), keyed the same way.
func (d *DB) namesAndTypes(ids []string) (map[string]string, map[string]string, error) {
	out, types := map[string]string{}, map[string]string{}
	var nums []any
	for _, id := range ids {
		if len(id) > 1 && id[0] == 'N' {
			if n, err := strconv.ParseInt(id[1:], 10, 64); err == nil {
				nums = append(nums, n)
			}
		}
	}
	for start := 0; start < len(nums); start += 500 {
		part := nums[start:min(start+500, len(nums))]
		err := d.each(`SELECT id, name, type FROM names WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")+`)`, part, func(rows *sql.Rows) error {
			var id int64
			var name, typ string
			if err := rows.Scan(&id, &name, &typ); err != nil {
				return err
			}
			out[fmt.Sprintf("N%d", id)] = name
			types[fmt.Sprintf("N%d", id)] = typ
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return out, types, nil
}

// Candidates is the injection search: the Select generation reads with,
// over the request's text (the current input and the recent turns the host
// sent), against the chat's current memory. window is how many of the
// chat's latest turns that text holds; word rarity is counted over the
// turns before them, as generation counts it over the turns before the one
// it reads. The result is a reading range for the delivery step, not what
// is delivered.
func (d *DB) Candidates(s *lifecycle.Session, text string, window int) (memory.Selection, memory.Known, error) {
	k, err := d.CurrentKnown(s)
	if err != nil {
		return memory.Selection{}, k, err
	}
	scope := memory.ScopeOf(s)
	var earlier []string
	for _, t := range scope[:max(len(scope)-window, 0)] {
		earlier = append(earlier, memory.TurnText(t.Source))
	}
	return memory.Select(k, text, earlier), k, nil
}

// KnownFor reads the current memory of the turns of a read scope, each
// memory dated by its source's dates: the turn's dates as the reading chat
// holds them (for a branch, the dates it saw on its copy of a parent turn,
// not the parent's later ones).
func (d *DB) KnownFor(sources []memory.Source) (memory.Known, error) {
	return d.KnownForContext(context.Background(), sources)
}

func (d *DB) KnownForContext(ctx context.Context, sources []memory.Source) (memory.Known, error) {
	ids, err := jobsForSourcesOn(queryWithContext{ctx, d.sql}, sources)
	if err != nil {
		return memory.Known{}, err
	}
	var jobs []int64
	var first int64
	dates := map[int64]string{}
	for i, s := range sources {
		if id := ids[i]; id != 0 {
			if i == 0 {
				first = id
			}
			jobs = append(jobs, id)
			dates[id] = memory.DateText(s.Dates)
		}
	}
	k, err := d.knownOfAtContext(ctx, jobs, nil, dates, first, body.Day{})
	if err != nil {
		return k, err
	}
	return d.knownProfilesContext(ctx, k, jobs)
}

// KnownForStory is KnownFor for a chat with an attached past (C22): the
// first past sources are another chat's turns, numbered 1..past in story
// order, and the chat's own turns come after them (their turn + past), so
// the past's turns read as earlier than the chat's own.
func (d *DB) KnownForStory(sources []memory.Source, past int) (memory.Known, error) {
	return d.KnownForStoryContext(context.Background(), sources, past)
}

func (d *DB) KnownForStoryContext(ctx context.Context, sources []memory.Source, past int) (memory.Known, error) {
	ids, err := jobsForSourcesOn(queryWithContext{ctx, d.sql}, sources)
	if err != nil {
		return memory.Known{}, err
	}
	var jobs []int64
	var first int64
	dates := map[int64]string{}
	at := map[int64]int{}
	for i, s := range sources {
		if id := ids[i]; id != 0 {
			if i == 0 {
				first = id
			}
			jobs = append(jobs, id)
			dates[id] = memory.DateText(s.Dates)
			at[id] = s.Turn + past
			if i < past {
				at[id] = i + 1
			}
		}
	}
	k, err := d.knownOfAtContext(ctx, jobs, at, dates, first, body.Day{})
	if err != nil {
		return k, err
	}
	return d.knownProfilesContext(ctx, k, jobs)
}

// ItemIDs gives the persistent id each new item of a job's answer got, by
// array and place ("memories/0" -> "M12").
func (d *DB) ItemIDs(job int64) (map[string]string, error) {
	out := map[string]string{}
	err := d.each(`SELECT arr, pos, item_id FROM gen_items WHERE job_id=?`, []any{job}, func(rows *sql.Rows) error {
		var arr, id string
		var pos int
		if err := rows.Scan(&arr, &pos, &id); err != nil {
			return err
		}
		out[fmt.Sprintf("%s/%d", arr, pos)] = id
		return nil
	})
	return out, err
}

// UnreadAnswers gives the answers of a job in which nothing could be read,
// in the order they came.
func (d *DB) UnreadAnswers(job int64) ([]string, error) {
	var raw sql.NullString
	if err := d.sql.QueryRow(`SELECT unread_answers FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id WHERE j.job_id=?`, job).Scan(&raw); err != nil {
		return nil, err
	}
	var out []string
	if raw.Valid {
		if err := json.Unmarshal([]byte(raw.String), &out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Grant records history turns of a chat the user asked to make.
func (d *DB) Grant(session string, srcs []memory.Source) error {
	tx, err := d.sql.Begin() // all asked turns or none
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, src := range srcs {
		// a turn asked again is asked for its text now
		if _, err := tx.Exec(`INSERT INTO gen_grants (session_key, turn_id, source_key, created_at) VALUES (?,?,?,?)
			ON DUPLICATE KEY UPDATE source_key=VALUES(source_key), created_at=VALUES(created_at)`, session, src.Turn, src.Key(), time.Now().UTC()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Grants gives the history turns of a chat still asked for.
func (d *DB) Grants(session string) (map[int]bool, error) {
	return d.GrantsContext(context.Background(), session)
}

func (d *DB) GrantsContext(ctx context.Context, session string) (map[int]bool, error) {
	out := map[int]bool{}
	err := eachOnContext(ctx, d.sql, `SELECT turn_id FROM gen_grants WHERE session_key=?`, []any{session}, func(rows *sql.Rows) error {
		var t int
		if err := rows.Scan(&t); err != nil {
			return err
		}
		out[t] = true
		return nil
	})
	return out, err
}

// Ungrant drops a turn's grant once the text it asks for is made: src is
// the text a run made or found made. A grant for another text of the turn
// (asked after an edit, while a run held the chat from before it) stays
// (11-13: it was dropped and the edited turn never made, since 1.0.0). A
// remake gives the same text a new job (the retired one renamed): the grant
// goes when that new job is made, not the retired one.
func (d *DB) Ungrant(session string, src memory.Source) error {
	return d.UngrantContext(context.Background(), session, src)
}

func (d *DB) UngrantContext(ctx context.Context, session string, src memory.Source) error {
	_, err := d.sql.ExecContext(ctx, `DELETE FROM gen_grants WHERE session_key=? AND turn_id=? AND (source_key IS NULL OR source_key=?)
		AND EXISTS (SELECT 1 FROM gen_jobs WHERE session_key=? AND turn_id=? AND source_key=? AND state='done')`,
		session, src.Turn, src.Key(), session, src.Turn, src.Key())
	return err
}

// SessionKeys gives every stored chat.
func (d *DB) SessionKeys() ([]string, error) {
	return d.SessionKeysContext(context.Background())
}

func (d *DB) SessionKeysContext(ctx context.Context) ([]string, error) {
	var out []string
	err := eachOnContext(ctx, d.sql, `SELECT DISTINCT session_key FROM logical_turns ORDER BY session_key`, nil, func(rows *sql.Rows) error {
		var k string
		if err := rows.Scan(&k); err != nil {
			return err
		}
		out = append(out, k)
		return nil
	})
	return out, err
}

// Branch is a chat branched from another: its key, the parent's row it
// split at, and its active turns.
type Branch struct {
	Key     string
	Message string
	Turns   int
	TurnID  int
}

// BranchesOf lists the chats whose parent is now the given chat.
func (d *DB) BranchesOf(parent string) ([]Branch, error) {
	var out []Branch
	err := d.each(`SELECT b.session_key, b.parent_message, `+branchPoint+`,
		(SELECT COUNT(*) FROM logical_turns t WHERE t.session_key=b.session_key AND NOT t.inactive AND NOT t.greeting)
		FROM session_branch b WHERE b.parent_chat=? ORDER BY b.session_key`, []any{parent}, func(rows *sql.Rows) error {
		var b Branch
		if err := rows.Scan(&b.Key, &b.Message, &b.TurnID, &b.Turns); err != nil {
			return err
		}
		out = append(out, b)
		return nil
	})
	return out, err
}

// TurnJob is a turn's latest generation job as the cold start shows it.
type TurnJob struct {
	State    string
	Attempts int
	Notes    []string
}

// TurnJobs gives each turn of a chat its latest job.
func (d *DB) TurnJobs(session string) (map[int]TurnJob, error) {
	out := map[int]TurnJob{}
	err := d.each(`SELECT turn_id, state, attempts, COALESCE(notes,'') FROM gen_jobs j LEFT JOIN gen_job_payloads p ON p.job_id=j.job_id AND j.state IN ('failed','unreadable') WHERE session_key=? ORDER BY j.job_id`, []any{session}, func(rows *sql.Rows) error {
		var t int
		var j TurnJob
		var notes string
		if err := rows.Scan(&t, &j.State, &j.Attempts, &notes); err != nil {
			return err
		}
		if notes != "" {
			_ = json.Unmarshal([]byte(notes), &j.Notes)
		}
		out[t] = j
		return nil
	})
	return out, err
}

// UngrantAll drops every history turn of a chat still asked for (the cold
// start cancelled); a turn being made now finishes.
func (d *DB) UngrantAll(session string) (int, error) {
	r, err := d.sql.Exec(`DELETE FROM gen_grants WHERE session_key=?`, session)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}
