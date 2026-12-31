package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"archivecenter2/goservice/internal/memory"
)

const sceneProjection = "scene_index"

var ltmTables = []string{"scene_index", "ltm_sources", "ltm_projection_meta"}

// RebuildSceneIndex rebuilds the session as it is read now, including copied
// turns and attached past. The caller owns the transaction.
func RebuildSceneIndex(ctx context.Context, tx *sql.Tx, sessionKey string) error {
	s, found, err := loadSessionOn(tx, sessionKey)
	if err != nil {
		return err
	}
	var scope []memory.ScopedTurn
	if found {
		scope = memory.ScopeOf(s)
	}
	p, err := readIndexedScope(ltmQuery{ctx, tx}, scope)
	if err != nil {
		return err
	}
	rev, err := ltmCanonicalRevision(ctx, tx, sessionKey, p)
	if err != nil {
		return err
	}
	return rebuildSceneIndex(ctx, tx, sessionKey, scope, p, rev)
}

func ensureSceneIndex(ctx context.Context, tx *sql.Tx, session string, scope []memory.ScopedTurn, p indexedScope) error {
	valid, rev, err := sceneIndexRevision(ctx, tx, session, p)
	if err != nil || valid {
		return err
	}
	return rebuildSceneIndex(ctx, tx, session, scope, p, rev)
}

func sceneIndexRevision(ctx context.Context, tx *sql.Tx, session string, p indexedScope) (bool, string, error) {
	var known string
	err := tx.QueryRowContext(ctx, `SELECT canonical_rev FROM ltm_projection_meta WHERE session_key=? AND projection_kind=?`,
		session, sceneProjection).Scan(&known)
	if err != nil && err != sql.ErrNoRows {
		return false, "", err
	}
	rev, err := ltmCanonicalRevision(ctx, tx, session, p)
	return known != "" && known == rev, rev, err
}

// ltmCanonicalRevision checks live canonical rows, including edits made by
// older binaries that do not know about the lifecycle registry. The stamp is
// internal and never used as a public segment revision.
func ltmCanonicalRevision(ctx context.Context, tx *sql.Tx, session string, p indexedScope) (string, error) {
	h := sha256.New()
	fmt.Fprintln(h, "scene-index-v3")
	for _, job := range p.jobs {
		fmt.Fprintf(h, "%d %d %q\n", job, p.turn[job], p.dates[job])
	}
	fmt.Fprintf(h, "%q\n", memory.DateText(p.pending.Dates))
	sessions := slices.Clone(p.sessions)
	if !slices.Contains(sessions, session) {
		sessions = append(sessions, session)
	}
	slices.Sort(sessions)
	// Fingerprint in SQL so raw detail and awareness text are not transferred
	// to Go on a projection hit. Typed JSON arrays delimit fields and nulls.
	tables := []struct{ table, fields string }{
		{"gen_jobs", "job_id,turn_id,state,source_key,JSON_EXTRACT(source,'$.dates'),story_date,elapsed_days"},
		{"memories", "id,job_id,detail,doc_revision,revision_seq"},
		{"scene_marks", "id,job_id,scene,change_kind,q"},
		{"awareness", "id,job_id,target,kind,who,via,from_who,extent,part,ref,q"},
		{"names", "id,job_id,name,type,person_uid"},
		{"name_relations", "id,job_id,name_ref,same_as,how,q"},
		{"name_ref_changes", "id,job_id,row_table,row_id,path,origin_ref"},
		{"name_merges", "id,job_id,keep_ref,merge_ref,undone_at"},
		{"memory_user_marks", "memory_id,edited,deleted,hold"},
		{"links", "id,job_id,from_ref,to_ref,rel"},
		{"body_events", "id,job_id,pos,kind,who,episode_id,detail"},
	}
	for batch := range slices.Chunk(sessions, min(inBatch, 1000)) {
		in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",") + ")"
		var columns []string
		args := make([]any, 0, len(batch)*len(tables))
		dest := make([]any, len(tables))
		marks := make([]string, len(tables))
		for i, t := range tables {
			columns = append(columns, `(SELECT CONCAT(COUNT(*),':',BIT_XOR(CAST(CONV(LEFT(SHA2(JSON_ARRAY(session_key,`+
				t.fields+`),256),16),16,10) AS UNSIGNED))) FROM `+t.table+` WHERE session_key IN `+in+`)`)
			for _, s := range batch {
				args = append(args, s)
			}
			dest[i] = &marks[i]
		}
		if err := tx.QueryRowContext(ctx, "SELECT "+strings.Join(columns, ","), args...).Scan(dest...); err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%q %s\n", batch, strings.Join(marks, " "))
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

type indexedSceneMark struct {
	id, job            int64
	ref, change, quote string
}

// saveSceneMarks keeps the emitted sequence, including a return to an
// earlier scene. A remake may already have carried marks with a scene.
// Reuse the identical sequence, or return the replaced marks to history.
func saveSceneMarks(tx *sql.Tx, j Job, scenes []memory.Scene, r *resolver) error {
	if len(scenes) == 0 {
		return nil
	}
	type mark struct{ scene, change, quote string }
	var marks []mark
	mentioned := map[string]bool{}
	for _, sc := range scenes {
		target := sc.Ref
		if target == "" {
			target = sc.ID
		}
		m := mark{fitRunes(r.ref(target), 500), sc.Change, sc.Q}
		if len(marks) == 0 || marks[len(marks)-1] != m {
			marks = append(marks, m)
			mentioned[m.scene] = true
		}
	}
	var carried []mark
	var ids []int64
	err := eachOn(tx, `SELECT id,scene,change_kind,q FROM scene_marks WHERE job_id=? ORDER BY id`, []any{j.ID}, func(row *sql.Rows) error {
		var id int64
		var m mark
		if err := row.Scan(&id, &m.scene, &m.change, &m.quote); err != nil {
			return err
		}
		if mentioned[m.scene] {
			ids = append(ids, id)
			carried = append(carried, m)
		}
		return nil
	})
	if err != nil || slices.Equal(carried, marks) {
		return err
	}
	if len(ids) != 0 {
		parent, err := revisionParent(tx, j.ID)
		if err != nil {
			return err
		}
		if parent.Valid && parent.Int64 > 0 {
			if err := inJobChunks(ids, func(in string, args []any) error {
				_, err := tx.Exec(`UPDATE scene_marks SET job_id=? WHERE id IN `+in, append([]any{parent.Int64}, args...)...)
				return err
			}); err != nil {
				return err
			}
		} else if err := inJobChunks(ids, func(in string, args []any) error {
			_, err := tx.Exec(`DELETE FROM scene_marks WHERE id IN `+in, args...)
			return err
		}); err != nil {
			return err
		}
	}
	var values []any
	for _, m := range marks {
		values = append(values, j.Session, j.ID, m.scene, m.change, m.quote)
	}
	return insertRows(tx, "scene_marks (session_key,job_id,scene,change_kind,q)", 5, values)
}

type sceneDependency struct {
	kind string
	id   int64
}

type projectedScene struct {
	SceneSegment
	deps map[sceneDependency]bool
}

func indexedSceneMarks(q querier, jobs []int64) (map[int64][]indexedSceneMark, error) {
	marks := make(map[int64][]indexedSceneMark)
	err := inJobChunks(jobs, func(in string, args []any) error {
		return eachOn(q, `SELECT id,job_id,scene,change_kind,q FROM scene_marks WHERE job_id IN `+in+` ORDER BY id`, args, func(row *sql.Rows) error {
			var m indexedSceneMark
			if err := row.Scan(&m.id, &m.job, &m.ref, &m.change, &m.quote); err != nil {
				return err
			}
			marks[m.job] = append(marks[m.job], m)
			return nil
		})
	})
	return marks, err
}

func rebuildSceneIndex(ctx context.Context, tx *sql.Tx, session string, scope []memory.ScopedTurn, p indexedScope, rev string) error {
	q := ltmQuery{ctx, tx}
	marks, err := indexedSceneMarks(q, p.jobs)
	if err != nil {
		return err
	}
	var segments []projectedScene
	if len(marks) != 0 {
		var seeds []int64
		if err := inJobChunks(p.jobs, func(in string, args []any) error {
			return eachOn(q, `SELECT id FROM memories WHERE job_id IN `+in+` AND scene REGEXP '^S[1-9][0-9]*$'`, args, func(row *sql.Rows) error {
				var id int64
				if err := row.Scan(&id); err != nil {
					return err
				}
				seeds = append(seeds, id)
				return nil
			})
		}); err != nil {
			return err
		}
		g, err := evidenceIndexOn(q, p)
		if err != nil {
			return err
		}
		k, err := p.hydrate(knownRows{q}, scope, g.closure(seeds), g.aliasRefs()...)
		if err != nil {
			return err
		}
		segments = projectScenes(p, marks, k)
		if err := indexSceneDependencies(q, p, k, segments); err != nil {
			return err
		}
	}
	if err := discardSceneIndex(ctx, tx, session); err != nil {
		return err
	}
	if len(p.jobs) == 0 {
		return nil
	}
	var rows, sources []any
	// Scene rows are content-addressed. A fixed timestamp keeps public rows
	// independent of private write timing; the internal marker stores rebuild time.
	const epoch = "1970-01-01 00:00:00"
	for _, s := range segments {
		rows = append(rows, session, s.Visibility, s.SegmentID, s.StartJob, s.EndJob, s.StartTurn, s.EndTurn,
			s.DateFrom, s.DateTo, s.TopicKey, s.TitleMemoryID, s.SourceRev, epoch)
		for dep := range s.deps {
			sources = append(sources, session, dep.kind, dep.id, s.Visibility, sceneProjection, s.SegmentID)
		}
	}
	if err := insertRows(tx, "scene_index", 13, rows); err != nil {
		return err
	}
	if err := insertRows(tx, "ltm_sources", 6, sources); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ltm_projection_meta VALUES (?,?,?,UTC_TIMESTAMP(6))`, session, sceneProjection, rev)
	return err
}

// DiagnoseSceneGap evaluates canonical scene coverage without rebuilding the index.
func (d *DB) DiagnoseSceneGap(ctx context.Context, session string) (SceneGapDiag, error) {
	return d.diagnoseSceneGap(ctx, session, nil, nil)
}

// DiagnoseSceneGapForScope uses the preprocessing request's existing scope.
func (d *DB) DiagnoseSceneGapForScope(ctx context.Context, scope []memory.ScopedTurn) (SceneGapDiag, error) {
	return d.diagnoseSceneGap(ctx, "", scope, nil)
}

// DiagnoseSceneGapForDelivery reuses the existing memory hydration for this request.
func (d *DB) DiagnoseSceneGapForDelivery(ctx context.Context, scope []memory.ScopedTurn, snap *DeliverySnapshot) (SceneGapDiag, error) {
	var known *memory.Known
	if snap != nil && snap.db == d && snap.epoch == d.knownEpoch() && snap.scopeHash == deliveryScopeHash(scope) {
		known = snap.sceneKnown
	}
	return d.diagnoseSceneGap(ctx, "", scope, known)
}

func (d *DB) diagnoseSceneGap(ctx context.Context, session string, scope []memory.ScopedTurn, known *memory.Known) (SceneGapDiag, error) {
	tx, err := d.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return SceneGapDiag{}, err
	}
	defer tx.Rollback()
	q := ltmQuery{ctx, tx}
	if session != "" {
		s, found, err := loadSession(q, session, nil)
		if err != nil {
			return SceneGapDiag{}, err
		}
		if !found {
			return SceneGapDiag{UnobservedReason: "session_unobserved"}, nil
		}
		scope = memory.ScopeOf(s)
	}
	p, err := readIndexedScope(q, scope)
	if err != nil {
		return SceneGapDiag{}, err
	}
	marks, err := indexedSceneMarks(q, p.jobs)
	if err != nil {
		return SceneGapDiag{}, err
	}
	var refs []sceneMemoryRef
	var seeds []int64
	err = inJobChunks(p.jobs, func(in string, args []any) error {
		return eachOn(q, `SELECT id,job_id,scene FROM memories WHERE job_id IN `+in+` ORDER BY id`, args, func(row *sql.Rows) error {
			var m sceneMemoryRef
			if err := row.Scan(&m.id, &m.job, &m.scene); err != nil {
				return err
			}
			refs = append(refs, m)
			if canonicalSceneID(m.scene) {
				seeds = append(seeds, m.id)
			}
			return nil
		})
	})
	if err != nil {
		return SceneGapDiag{}, err
	}
	var k memory.Known
	if known != nil {
		k = *known
	} else if len(seeds) != 0 && len(marks) != 0 {
		g, err := evidenceIndexOn(q, p)
		if err != nil {
			return SceneGapDiag{}, err
		}
		k, err = p.hydrate(knownRows{q}, scope, g.closure(seeds), g.aliasRefs()...)
		if err != nil {
			return SceneGapDiag{}, err
		}
	}
	return sceneGap(p, marks, refs, k), nil
}

type sceneMemoryRef struct {
	id, job int64
	scene   string
}

// MaxSceneGapSampleIDs caps diagnostic samples without affecting selection.
const MaxSceneGapSampleIDs = 32

func canonicalSceneID(ref string) bool {
	id, ok := detailID(ref, 'S')
	return ok && ref == "S"+strconv.FormatInt(id, 10)
}

func sceneGap(p indexedScope, marks map[int64][]indexedSceneMark, refs []sceneMemoryRef, k memory.Known) SceneGapDiag {
	out := SceneGapDiag{}
	type coordinate struct {
		job   int64
		scene string
	}
	quotes := map[coordinate]map[string]bool{}
	for _, m := range k.Memories {
		if canonicalSceneID(m.Scene) {
			key := coordinate{m.Job, m.Scene}
			if quotes[key] == nil {
				quotes[key] = map[string]bool{}
			}
			quotes[key][strings.TrimSpace(m.Q)] = true
		}
	}
	for job, rows := range marks {
		out.MarksCount += len(rows)
		for _, mark := range rows {
			seen := quotes[coordinate{job, mark.ref}]
			q := strings.TrimSpace(mark.quote)
			switch {
			case len(seen) == 0:
				out.UnlinkedMarks++
			case q == "" || !seen[q]:
				out.QuoteMismatchCount++
			}
		}
	}
	lanes := map[int64]string{}
	segments := projectScenes(p, marks, k, func(m *memory.KnownMemory, visibility string) {
		lanes[ltmMemoryID(m.ID)] = visibility
	})
	out.SegmentsCount = len(segments)
	byScene := map[string][]projectedScene{}
	public := map[string]bool{}
	for _, segment := range segments {
		byScene[segment.TopicKey] = append(byScene[segment.TopicKey], segment)
		public[segment.TopicKey] = public[segment.TopicKey] || segment.Visibility == "public"
	}
	for _, visible := range public {
		if !visible {
			out.SecretOnlyScenes++
		}
	}
	slices.SortFunc(refs, func(a, b sceneMemoryRef) int { return cmp.Compare(a.id, b.id) })
	for _, m := range refs {
		if !canonicalSceneID(m.scene) {
			out.MemoriesMissingScene++
			if len(out.MissingSceneIDMemories) < MaxSceneGapSampleIDs {
				out.MissingSceneIDMemories = append(out.MissingSceneIDMemories, "M"+strconv.FormatInt(m.id, 10))
			}
			continue
		}
		out.MemoriesWithScene++
		if !slices.ContainsFunc(byScene[m.scene], func(s projectedScene) bool {
			return s.Visibility == lanes[m.id] && s.StartTurn <= p.turn[m.job] && p.turn[m.job] <= s.EndTurn
		}) {
			out.UnmarkedSceneMemories++
			if len(out.UnmarkedSceneMemoryIDs) < MaxSceneGapSampleIDs {
				out.UnmarkedSceneMemoryIDs = append(out.UnmarkedSceneMemoryIDs, "M"+strconv.FormatInt(m.id, 10))
			}
		}
	}
	switch {
	case out.MarksCount == 0:
		out.UnobservedReason = "no_scene_marks"
	case out.MemoriesWithScene == 0:
		out.UnobservedReason = "missing_memory_scene_id"
	case out.QuoteMismatchCount > 0:
		out.UnobservedReason = "quote_mismatch"
	case out.MemoriesMissingScene > 0:
		out.UnobservedReason = "missing_memory_scene_id"
	case out.UnlinkedMarks > 0:
		out.UnobservedReason = "no_matching_scene_memory"
	case len(public) > 0 && out.SecretOnlyScenes == len(public):
		out.UnobservedReason = "secret_only"
	case out.UnmarkedSceneMemories > 0:
		out.UnobservedReason = "missing_scene_mark"
	case out.SecretOnlyScenes > 0:
		out.UnobservedReason = "some_secret_only"
	case out.SegmentsCount == 0:
		out.UnobservedReason = "no_segment"
	default:
		out.UnobservedReason = "ok"
	}
	return out
}

// indexSceneDependencies records direct audience and name-merge inputs. The
// scope revision also covers changes that create a previously absent edge.
func indexSceneDependencies(db querier, p indexedScope, k memory.Known, segments []projectedScene) error {
	if len(segments) == 0 {
		return nil
	}
	memorySegments := map[int64][]int{}
	nameSegments := map[string][]int{}
	for i, s := range segments {
		for dep := range s.deps {
			if dep.kind == "memory" {
				memorySegments[dep.id] = append(memorySegments[dep.id], i)
			}
		}
	}
	for _, m := range k.Memories {
		owners := memorySegments[ltmMemoryID(m.ID)]
		if len(owners) == 0 {
			continue
		}
		for _, ref := range memory.MemoryRefs(m.Memory) {
			if _, ok := detailID(ref.Value, 'N'); ok {
				nameSegments[ref.Value] = append(nameSegments[ref.Value], owners...)
			}
		}
	}
	if err := inJobChunks(p.jobs, func(in string, args []any) error {
		return eachOn(db, `SELECT id,target FROM awareness WHERE job_id IN `+in, args, func(row *sql.Rows) error {
			var id int64
			var target string
			if err := row.Scan(&id, &target); err != nil {
				return err
			}
			for _, i := range memorySegments[ltmMemoryID(target)] {
				segments[i].deps[sceneDependency{"awareness", id}] = true
			}
			return nil
		})
	}); err != nil {
		return err
	}
	if len(nameSegments) == 0 {
		return nil
	}
	return ltmStrings(p.sessions, func(in string, args []any) error {
		return eachOn(db, `SELECT id,keep_ref,merge_ref FROM name_merges WHERE session_key IN `+in+` AND undone_at IS NULL`, args, func(row *sql.Rows) error {
			var id int64
			var keep, merge string
			if err := row.Scan(&id, &keep, &merge); err != nil {
				return err
			}
			for _, name := range []string{keep, merge} {
				for _, i := range nameSegments[name] {
					segments[i].deps[sceneDependency{"name_merge", id}] = true
				}
			}
			return nil
		})
	})
}

func projectScenes(p indexedScope, marks map[int64][]indexedSceneMark, k memory.Known, observe ...func(*memory.KnownMemory, string)) []projectedScene {
	names := map[string]string{}
	for _, n := range k.Names {
		names[n.ID] = n.Name
	}
	byID := make(map[string]*memory.KnownMemory, len(k.Memories))
	for i := range k.Memories {
		m := &k.Memories[i]
		byID[m.ID] = m
	}
	standing := memory.StandingTargets(k)
	book, nameProtection, _, _ := deliveryAwarenessBook(k, names, func(ref string) string {
		base, part, dotted := strings.Cut(ref, ".")
		m := byID[base]
		if m == nil || m.InvalidKind {
			return ""
		}
		if !dotted {
			return m.Body
		}
		slot, err := strconv.Atoi(part)
		if e, ok := m.EffectAtSlot(slot); err == nil && ok {
			if e, keep := memory.FilterStandingEffect(standing, e); keep {
				return deliveryEffectBasis(m.Body, e)
			}
		}
		return ""
	})
	var out []projectedScene
	members := map[int64][2][]*memory.KnownMemory{}
	for i := range k.Memories {
		m := &k.Memories[i]
		if canonicalSceneID(m.Scene) {
			p, _ := recordProtectionWithNames(m, book, nameProtection, AwarenessPlacement{})
			lane := 0
			if p.Retained {
				lane = 1
			}
			if len(observe) > 0 {
				observe[0](m, [2]string{"public", "secret"}[lane])
			}
			pair := members[m.Job]
			pair[lane] = append(pair[lane], m)
			members[m.Job] = pair
		}
	}
	for i, lane := range []string{"public", "secret"} {
		var segment *projectedScene
		var serial int64
		finish := func() {
			if segment != nil {
				s := segment.SceneSegment
				segment.SourceRev = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%#v", s))))
				out = append(out, *segment)
				segment = nil
			}
		}
		for _, job := range uniqueJobs(p.jobs) {
			allowed := members[job][i]
			extend := func(m *memory.KnownMemory) {
				segment.EndJob, segment.EndTurn = job, p.turn[job]
				segment.deps[sceneDependency{"job", job}] = true
				segment.deps[sceneDependency{"memory", ltmMemoryID(m.ID)}] = true
				if segment.TitleMemoryID == "" && strings.TrimSpace(m.Body) != "" {
					segment.TitleMemoryID = m.ID
				}
				// Only a date explicitly supported by lane-local evidence can
				// become a date key. Job-level dates may come from other lanes.
				src := memory.Source{Members: []memory.SourceMember{{Data: m.Q}}}
				if day, ok := memory.SceneClock(extractBodyAnchorDate(src, false)); ok {
					date := day.Format(time.DateOnly)
					if segment.DateFrom == "" {
						segment.DateFrom = date
					}
					segment.DateTo = date
				}
			}
			hadMark := false
			var previous indexedSceneMark
			for _, mark := range marks[job] {
				quote := strings.TrimSpace(mark.quote)
				if quote == "" {
					continue
				}
				i := slices.IndexFunc(allowed, func(m *memory.KnownMemory) bool {
					return m.Scene == mark.ref && strings.TrimSpace(m.Q) == quote
				})
				if i < 0 {
					continue
				}
				if hadMark && mark.ref == previous.ref && mark.change == previous.change &&
					quote == strings.TrimSpace(previous.quote) {
					continue
				}
				hadMark = true
				previous = mark
				m := allowed[i]
				if mark.change == "close" {
					if segment != nil && segment.TopicKey == mark.ref {
						extend(m)
						segment.deps[sceneDependency{"scene_mark", mark.id}] = true
						finish()
					}
					continue
				}
				if segment == nil || mark.change == "open" || segment.TopicKey != mark.ref {
					finish()
					serial++
					segment = &projectedScene{SceneSegment: SceneSegment{Visibility: lane, SegmentID: serial,
						StartJob: job, StartTurn: p.turn[job], TopicKey: mark.ref}, deps: map[sceneDependency]bool{}}
				}
				extend(m)
				segment.deps[sceneDependency{"scene_mark", mark.id}] = true
			}
			if !hadMark && segment != nil {
				for _, m := range allowed {
					if m.Scene == segment.TopicKey {
						extend(m)
					}
				}
			}
		}
		finish()
	}
	return out
}

// discardSceneIndex is used for copies after remapping and for rebuilds.
func discardSceneIndex(ctx context.Context, tx *sql.Tx, session string) error {
	for _, table := range ltmTables {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE session_key=?", session); err != nil {
			return err
		}
	}
	return nil
}

func invalidateLTM(tx *sql.Tx, session string) error {
	_, err := tx.Exec(`DELETE FROM ltm_projection_meta WHERE session_key=? AND projection_kind=?`, session, sceneProjection)
	return err
}

// invalidateLTMSource removes known affected segments and the marker for
// their owning scopes. The lazy rebuild also detects previously unseen edges
// or scopes through the canonical revision.
func invalidateLTMSource(tx *sql.Tx, kind string, id int64) error {
	if id == 0 {
		return nil
	}
	for _, q := range []string{
		`DELETE p FROM ltm_projection_meta p JOIN ltm_sources s ON s.session_key=p.session_key AND s.projection_kind=p.projection_kind WHERE s.source_kind=? AND s.source_id=?`,
		`DELETE p FROM scene_index p JOIN ltm_sources s ON s.session_key=p.session_key AND s.source_slot=p.visibility AND s.projection_id=p.segment_id AND s.projection_kind='scene_index' WHERE s.source_kind=? AND s.source_id=?`,
		`DELETE p FROM ltm_sources p JOIN ltm_sources s ON s.session_key=p.session_key AND s.source_slot=p.source_slot AND s.projection_id=p.projection_id AND s.projection_kind=p.projection_kind WHERE s.source_kind=? AND s.source_id=?`,
	} {
		if _, err := tx.Exec(q, kind, id); err != nil {
			return err
		}
	}
	return nil
}

func scrubLTMJob(tx *sql.Tx, job int64, _ func(string) bool) error {
	if err := invalidateLTMSource(tx, "job", job); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE p FROM ltm_projection_meta p JOIN gen_jobs g ON g.session_key=p.session_key
		WHERE g.job_id=? AND p.projection_kind='scene_index'`, job)
	return err
}
