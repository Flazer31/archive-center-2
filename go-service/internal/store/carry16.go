package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"archivecenter2/goservice/internal/memory"
)

// Marks bind to the original item, before the first user mutation. Neither host
// row identity, generation request identity nor embedding document keys change.
func markMemory(tx *sql.Tx, chat string, id int64, origin memory.Memory, column string, value any) error {
	if e := ensureMark(tx, chat, id, origin); e != nil {
		return e
	}
	if _, e := tx.Exec(`UPDATE memory_user_marks SET `+column+`=? WHERE memory_id=?`, value, id); e != nil {
		return e
	}
	_, e := tx.Exec(`INSERT INTO memory_revisions(job_id,parent_job,operation) SELECT m.job_id,g.parent_job,? FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE m.id=?`, column, id)
	return e
}

// originKey uses source evidence, never output array position or temporary ID.
// Ambiguous evidence is not rebound; the anchored item keeps its existing ID.
// Effect slots are matched separately by stableRevisionEffects.
func originKey(m memory.Memory) string {
	q := m.Q
	if q == "" {
		q = m.Body
	}
	b, _ := json.Marshal([]string{m.Kind, m.About, m.Owner, m.Slot, q})
	return TextHash(string(b))
}

type carryItem struct {
	id       int64
	preserve bool
	deleted  bool
	// manual: the awareness ops the user made on the memory screen (1.10),
	// replayed over the remake's refreshed awareness
	manual []manualAwarenessOp
}

type unmatchedAwareness struct {
	id        int64
	targetIdx int
	origin    memory.Memory
	manual    []manualAwarenessOp
}

// manualAwarenessKey is the key, in a memory_user_marks origin (LONGTEXT
// JSON of the original item; memory.Memory has no such field, so every
// reader of the origin as a memory ignores it), of the awareness ops the
// user made on the memory screen, in order (1.10). No column is added.
const manualAwarenessKey = "ac2_manual_awareness"

// manualAwarenessOp is one persisted awareness op: Target is relative to
// the memory ("" itself, ".k" its effect k), so it follows the record
// through a remake (same id) and a copy (a new id); Who is the person id.
type manualAwarenessOp struct {
	Op     string `json:"op"`
	Target string `json:"target,omitempty"`
	Kind   string `json:"kind"`
	Who    string `json:"who"`
}

// manualAwarenessOf reads the persisted ops of a mark's origin (none when
// there are none or the origin is not an object).
func manualAwarenessOf(origin string) []manualAwarenessOp {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(origin), &fields) != nil {
		return nil
	}
	raw, ok := fields[manualAwarenessKey]
	if !ok {
		return nil
	}
	var ops []manualAwarenessOp
	if json.Unmarshal(raw, &ops) != nil {
		return nil
	}
	return ops
}

// withManualAwareness is the origin with its persisted ops replaced (none:
// the key is left out). The origin's memory fields are kept as stored.
func withManualAwareness(origin string, ops []manualAwarenessOp) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(origin), &fields); err != nil {
		return "", err
	}
	if _, had := fields[manualAwarenessKey]; !had && len(ops) == 0 {
		return origin, nil // as stored, byte for byte
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	delete(fields, manualAwarenessKey)
	if len(ops) > 0 {
		b, err := json.Marshal(ops)
		if err != nil {
			return "", err
		}
		fields[manualAwarenessKey] = b
	}
	b, err := json.Marshal(fields)
	return string(b), err
}

// ensureMark binds the memory's mark to its original item once (the first
// user mutation), without setting a mark column.
func ensureMark(tx *sql.Tx, chat string, id int64, origin memory.Memory) error {
	key, e := originKeyOn(tx, origin)
	if e != nil {
		return e
	}
	b, e := json.Marshal(origin)
	if e != nil {
		return e
	}
	_, e = tx.Exec(`INSERT IGNORE INTO memory_user_marks(memory_id,session_key,origin,origin_key,turn_id) SELECT m.id,m.session_key,?,?,g.turn_id FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE m.id=? AND m.session_key=?`, string(b), key, id, chat)
	return e
}

// recordManualAwareness appends checked ops (targets given, AwarenessOp)
// to the memory's mark, made with ensureMark first. It does not mark the
// memory edited: an awareness-only edit leaves the record to be refreshed
// by a remake, with these ops replayed over it.
func recordManualAwareness(tx *sql.Tx, chat string, n int64, id string, before memory.Memory, ops []AwarenessOp) error {
	if len(ops) == 0 {
		return nil
	}
	if err := ensureMark(tx, chat, n, before); err != nil {
		return err
	}
	var origin string
	if err := tx.QueryRow(`SELECT origin FROM memory_user_marks WHERE memory_id=? FOR UPDATE`, n).Scan(&origin); err != nil {
		return err
	}
	list := manualAwarenessOf(origin)
	for _, op := range ops {
		list = append(list, manualAwarenessOp{Op: op.Op, Target: strings.TrimPrefix(op.Target, id), Kind: op.Kind, Who: op.PersonID})
	}
	next, err := withManualAwareness(origin, list)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE memory_user_marks SET origin=? WHERE memory_id=?`, next, n)
	return err
}

// manualAwarenessOps resolves persisted ops onto the record pid: targets
// absolute, each person the canonical one of the user's name merges.
func manualAwarenessOps(pid string, ops []manualAwarenessOp, canon *resolver) []AwarenessOp {
	out := make([]AwarenessOp, 0, len(ops))
	for _, op := range ops {
		who := op.Who
		if canon != nil {
			if c, ok := canon.ids[who]; ok && c != "" {
				who = c
			}
		}
		out = append(out, AwarenessOp{Op: op.Op, Target: pid + op.Target, Kind: op.Kind, PersonID: who})
	}
	return out
}

// replayManualAwareness applies resolved ops to a job's rows after the
// remake wrote its own (applyAwarenessOps without its checks: a removal of
// a row the remake did not write again is nothing, no revision is added).
func replayManualAwareness(tx *sql.Tx, chat string, job int64, ops []AwarenessOp) error {
	for _, op := range ops {
		if err := setAwarenessRow(tx, chat, job, op); err != nil {
			return err
		}
	}
	return nil
}

// Replay edits from paraphrased records onto newly issued memories only.
// The previous records remain in the retired job's history.
func replayUnmatchedAwareness(tx *sql.Tx, j Job, unmatched []unmatchedAwareness, ids []int64) error {
	canon, err := userNameResolver(tx)
	if err != nil {
		return err
	}
	for _, old := range unmatched {
		id := ids[old.targetIdx]
		pid := fmt.Sprintf("M%d", id)
		var raw string
		if err := tx.QueryRow("SELECT detail FROM memories WHERE id=? AND job_id=?", id, j.ID).Scan(&raw); err != nil {
			return err
		}
		var m memory.Memory
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return err
		}
		// Keep the last occurrence of a repeated op, preserving intervening opposite ops.
		ops := manualAwarenessOps(pid, old.manual, canon)
		seen := map[AwarenessOp]bool{}
		var manual []AwarenessOp
		for i := len(ops) - 1; i >= 0; i-- {
			if !seen[ops[i]] {
				manual = append(manual, ops[i])
				seen[ops[i]] = true
			}
		}
		slices.Reverse(manual)
		if err := recordManualAwareness(tx, j.Session, id, pid, m, manual); err != nil {
			return err
		}
		if err := replayManualAwareness(tx, j.Session, j.ID, manual); err != nil {
			return err
		}
		awarenessOnMemory(&m, pid, manual)
		detail, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE memories SET detail=? WHERE id=?", string(detail), id); err != nil {
			return err
		}
	}
	return nil
}

func replayBody(text string) []rune {
	var out []rune
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			out = append(out, r)
		}
	}
	return out
}

func replaySimilarity(a, b []rune) float64 {
	if string(a) == string(b) {
		return 1
	}
	if len(a) < 4 || len(b) < 4 {
		return 0
	}
	counts := map[string]int{}
	for i := 1; i < len(a); i++ {
		counts[string(a[i-1:i+1])]++
	}
	shared := 0
	for i := 1; i < len(b); i++ {
		key := string(b[i-1 : i+1])
		if counts[key] > 0 {
			shared++
			counts[key]--
		}
	}
	return float64(2*shared) / float64(len(a)+len(b)-2)
}

func qualifiedSubjectMatch(a, b string) bool {
	if a == b {
		return true
	}
	if strings.Contains(a, ",") || strings.Contains(b, ",") {
		return false
	}
	if len(a) < len(b) {
		a, b = b, a
	}
	return strings.HasSuffix(a, " "+b) || strings.HasSuffix(a, "의 "+b)
}

func replayScore(old, cand memory.Memory, body, other []rune) float64 {
	if cand.Kind != old.Kind {
		return 0
	}
	if old.Owner != "" && cand.Owner != "" && old.Owner != cand.Owner {
		return 0
	}
	if old.About != "" && cand.About != "" && !qualifiedSubjectMatch(old.About, cand.About) {
		return 0
	}
	return replaySimilarity(body, other)
}

type replayRecord struct {
	id     int64
	memory memory.Memory
	body   []rune
}

func replayTarget(old memory.Memory, oldID int64, candidates []memory.Memory, eligible func(int) bool, parents ...replayRecord) int {
	target := -1
	best, second := 0.0, 0.0
	body := replayBody(old.Body)
	for i, cand := range candidates {
		if !eligible(i) {
			continue
		}
		sim := replayScore(old, cand, body, replayBody(cand.Body))
		if sim < 0.50 {
			continue
		}
		if sim > best {
			second, best, target = best, sim, i
		} else if sim > second {
			second = sim
		}
	}
	if second >= 0.50 && best-second < 0.15 {
		return -1
	}
	if target >= 0 {
		candidate := candidates[target]
		body := replayBody(candidate.Body)
		if slices.ContainsFunc(parents, func(q replayRecord) bool {
			return q.id != oldID && replayScore(q.memory, candidate, q.body, body) >= best
		}) {
			return -1
		}
	}
	return target
}

// Retired basis markers use a separate target namespace so the retired item is
// neither a candidate nor a source of text. Part holds only the subject key.
const retiredBasisPrefix = "retired:"
const retiredBasisKind = "retired_basis"
const retiredSourceKind = "retired_source"

func basisSubjectKey(m memory.Memory) string {
	// Canonicalize both old detail rows and regenerated records at their
	// shared coordinate boundary. The existing hash identifies the subject
	// and slot independently of wording and mode.
	m.Mode = memory.NormalizeMemoryMode(m.Mode)
	m.Slot = memory.NormalizeMemorySlot(m.Slot)
	if m.About == "" && m.Slot == "" {
		return ""
	}
	return originKey(memory.Memory{Kind: m.Kind, About: m.About, Slot: m.Slot})
}

func originKeyOn(tx *sql.Tx, m memory.Memory) (string, error) {
	var err error
	nameOf := func(id string) string {
		if err != nil || !strings.HasPrefix(id, "N") {
			return id
		}
		var name string
		e := tx.QueryRow(`SELECT name FROM names WHERE id=?`, strings.TrimPrefix(id, "N")).Scan(&name)
		if e == nil {
			return name
		}
		if e != sql.ErrNoRows {
			err = e
		}
		return id
	}
	// a composite about ("N2,N3") reads each subject's name, as one does
	m.About = memory.MapAbout(m.About, nameOf)
	m.Owner = nameOf(m.Owner)
	if err != nil {
		return "", err
	}
	return originKey(m), nil
}

// aboutByName reads each subject of an about by its name where names has
// it; a single about is looked up whole, as before.
func aboutByName(about string, names map[string]string) string {
	return memory.MapAbout(about, func(id string) string {
		if name, ok := names[id]; ok {
			return name
		}
		return id
	})
}

func revisionParent(tx *sql.Tx, job int64) (sql.NullInt64, error) {
	var parent sql.NullInt64
	err := tx.QueryRow(`SELECT parent_job FROM gen_jobs WHERE job_id=?`, job).Scan(&parent)
	for err == nil && parent.Valid {
		var state string
		var previous sql.NullInt64
		err = tx.QueryRow(`SELECT state,parent_job FROM gen_jobs WHERE job_id=?`, parent.Int64).Scan(&state, &previous)
		if err != nil || state == "done" || !previous.Valid {
			break
		}
		parent = previous
	}
	return parent, err
}

// carryRevision moves surviving anchors into the remake with their original IDs.
// Later-turn references are left as written.
func carryRevision(tx *sql.Tx, j Job, originCounts map[string]int, generation memory.Output, originKeys []string, nameIDs map[string]string, unmatched *[]unmatchedAwareness) (map[string]carryItem, error) {
	parent, e := revisionParent(tx, j.ID)
	if e != nil {
		return nil, e
	}
	out := map[string]carryItem{}
	if !parent.Valid {
		return out, nil
	}
	names := map[string]string{}
	nr, e := tx.Query(`SELECT id,name FROM names WHERE session_key=?`, j.Session)
	if e != nil {
		return nil, e
	}
	for nr.Next() {
		var id int64
		var name string
		if e = nr.Scan(&id, &name); e != nil {
			break
		}
		names[fmt.Sprintf("N%d", id)] = name
	}
	if e == nil {
		e = nr.Err()
	}
	nr.Close()
	if e != nil {
		return nil, e
	}
	canon, e := userNameResolver(tx)
	if e != nil {
		return nil, e
	}
	replayNames := make(map[string]string, len(names))
	for id, name := range names {
		replayNames[id] = name
	}
	for alias, keep := range canon.ids {
		if name, ok := names[keep]; ok {
			replayNames[alias] = name
		}
	}
	for _, entity := range generation.Entities {
		if entity.ID != "" {
			if name, ok := replayNames[nameIDs[entity.ID]]; ok {
				replayNames[entity.ID] = name
			} else {
				replayNames[entity.ID] = entity.Name
			}
		}
	}
	normalize := func(m memory.Memory) memory.Memory {
		m.About = aboutByName(m.About, replayNames)
		m.Owner = aboutByName(m.Owner, replayNames)
		return m
	}
	candidates := make([]memory.Memory, len(generation.Memories))
	for i, m := range generation.Memories {
		candidates[i] = normalize(m)
	}
	bodyExternalRefs := map[int64]bool{}
	br, e := tx.Query("SELECT detail FROM body_events WHERE session_key=? AND job_id<>?", j.Session, parent.Int64)
	if e != nil {
		return nil, e
	}
	for br.Next() {
		var raw string
		var event memory.BodyEvent
		if e = br.Scan(&raw); e != nil {
			break
		}
		if e = json.Unmarshal([]byte(raw), &event); e != nil {
			break
		}
		for _, k := range event.Knows {
			base, _, _ := strings.Cut(k.Ref, ".")
			if prefix, ok := strings.CutPrefix(base, "M"); ok {
				if id, err := strconv.ParseInt(prefix, 10, 64); err == nil && id > 0 && strconv.FormatInt(id, 10) == prefix {
					bodyExternalRefs[id] = true
				}
			}
		}
	}
	if e == nil {
		e = br.Err()
	}
	br.Close()
	if e != nil {
		return nil, e
	}
	external := `(EXISTS(SELECT 1 FROM search_refs r WHERE r.job_id<>m.job_id AND (r.ref=CONCAT('M',m.id) OR r.ref LIKE CONCAT('M',m.id,'.%')))
	 OR EXISTS(SELECT 1 FROM awareness a WHERE a.job_id<>m.job_id AND (a.target=CONCAT('M',m.id) OR a.target LIKE CONCAT('M',m.id,'.%') OR a.ref=CONCAT('M',m.id) OR a.ref LIKE CONCAT('M',m.id,'.%')))
	 OR EXISTS(SELECT 1 FROM mentions x WHERE x.job_id<>m.job_id AND (x.target=CONCAT('M',m.id) OR x.target LIKE CONCAT('M',m.id,'.%')))
	 OR EXISTS(SELECT 1 FROM links l WHERE l.job_id<>m.job_id AND (l.from_ref=CONCAT('M',m.id) OR l.from_ref LIKE CONCAT('M',m.id,'.%') OR l.to_ref=CONCAT('M',m.id) OR l.to_ref LIKE CONCAT('M',m.id,'.%'))))`
	rows, e := tx.Query(`SELECT m.id,COALESCE(u.origin,m.detail),COALESCE(u.edited,FALSE),COALESCE(u.origin_key,''),
	 u.memory_id IS NULL AND m.hold='' AND m.kind='fact' AND EXISTS(
	  SELECT 1 FROM awareness a WHERE a.job_id=m.job_id AND a.target=CONCAT('M',m.id) AND a.kind IN ('hide_from','unaware')),
	 u.memory_id IS NOT NULL AND NOT u.edited AND NOT u.deleted AND u.hold='' AND m.hold='' AND NOT `+external+`
	, (u.memory_id IS NOT NULL OR m.hold<>'' OR `+external+`
	 OR EXISTS(SELECT 1 FROM links l WHERE l.from_ref=CONCAT('M',m.id) OR l.from_ref LIKE CONCAT('M',m.id,'.%') OR l.to_ref=CONCAT('M',m.id) OR l.to_ref LIKE CONCAT('M',m.id,'.%'))) FROM memories m LEFT JOIN memory_user_marks u ON u.memory_id=m.id WHERE m.job_id=? ORDER BY m.id`, parent.Int64)
	if e != nil {
		return nil, e
	}
	var ids []int64
	included := map[int64]bool{}
	duplicates := map[string]bool{}
	retired := map[int64]string{}
	type pendingItem struct {
		item     unmatchedAwareness
		raw, key string
		preserve bool
	}
	var pending []pendingItem
	add := func(id int64, raw string, preserve bool, key string, generatedSecret, awarenessOnly bool) error {
		if included[id] {
			return nil
		}
		var m memory.Memory
		if e := json.Unmarshal([]byte(raw), &m); e != nil {
			return e
		}
		subject := basisSubjectKey(m)
		origin := m
		if key == "" || key == originKey(m) {
			m.About = aboutByName(m.About, names)
			if name, ok := names[m.Owner]; ok {
				m.Owner = name
			}
			key = originKey(m)
		}
		// A later reference alone cannot bring an unmatched generated secret
		// fact into the remake. User anchors and their evidence still carry.
		if generatedSecret && originCounts[key] == 0 {
			retired[id] = subject
			return nil
		}
		manual := manualAwarenessOf(raw)
		if awarenessOnly && len(manual) > 0 && originCounts[key] == 0 && !slices.ContainsFunc(manual, func(op manualAwarenessOp) bool { return strings.Contains(op.Target, ".") }) {
			pending = append(pending, pendingItem{unmatchedAwareness{id: id, origin: normalize(origin), manual: manual}, raw, key, preserve})
			return nil
		}
		included[id] = true
		if existing, ok := out[key]; ok {
			duplicates[key] = true
			if existing.deleted {
				return nil
			}
		}
		out[key] = carryItem{id: id, preserve: preserve, manual: manual}
		return nil
	}
	for rows.Next() {
		var id int64
		var raw string
		var edited, generatedSecret, awarenessOnly, anchor bool
		var key string
		if e = rows.Scan(&id, &raw, &edited, &key, &generatedSecret, &awarenessOnly, &anchor); e != nil {
			break
		}
		if !anchor && !bodyExternalRefs[id] {
			continue
		}
		if e = add(id, raw, edited, key, generatedSecret && !bodyExternalRefs[id], awarenessOnly && !bodyExternalRefs[id]); e != nil {
			break
		}
		if included[id] {
			ids = append(ids, id)
		}
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return nil, e
	}
	// Retain each anchor's same-revision evidence closure as well. In particular,
	// a pinned view must not lose the event or condition named by its basis.
	at := 0
	closure := func() error {
		for ; at < len(ids); at++ {
			// the record's evidence: what it names (search_refs) and the
			// records its awareness rows cite as evidence (knows.ref, M-67: a
			// held view known only through a fact of the same job kept the
			// view and retired the fact its awareness rests on)
			item := fmt.Sprintf("M%d", ids[at])
			rows, e := tx.Query(`SELECT DISTINCT m.id,COALESCE(u.origin,m.detail),COALESCE(u.edited,FALSE),COALESCE(u.origin_key,'')
	 FROM memories m LEFT JOIN memory_user_marks u ON u.memory_id=m.id WHERE m.job_id=? AND (
	  EXISTS(SELECT 1 FROM search_refs r WHERE r.job_id=? AND r.item=? AND (r.ref=CONCAT('M',m.id) OR r.ref LIKE CONCAT('M',m.id,'.%')))
	  OR EXISTS(SELECT 1 FROM awareness a WHERE a.job_id=? AND (a.target=? OR a.target LIKE ?) AND (a.ref=CONCAT('M',m.id) OR a.ref LIKE CONCAT('M',m.id,'.%'))))
	 ORDER BY m.id`, parent.Int64, parent.Int64, item, parent.Int64, item, item+".%")
			if e != nil {
				return e
			}
			for rows.Next() {
				var id int64
				var raw string
				var edited bool
				var key string
				if e = rows.Scan(&id, &raw, &edited, &key); e != nil {
					break
				}
				if included[id] {
					continue
				}
				ids = append(ids, id)
				if e = add(id, raw, edited, key, false, false); e != nil {
					break
				}
			}
			if e == nil {
				e = rows.Err()
			}
			rows.Close()
			if e != nil {
				return e
			}
		}
		return nil
	}
	if e = closure(); e != nil {
		return nil, e
	}
	// Tombstones have no memory row but retain the origin binding through all
	// remakes of this logical turn.
	rows, e = tx.Query(`SELECT u.memory_id,u.origin,u.origin_key FROM memory_user_marks u WHERE u.session_key=? AND u.turn_id=? AND u.deleted=TRUE`, j.Session, j.Turn)
	if e != nil {
		return nil, e
	}
	for rows.Next() {
		var id int64
		var raw string
		var key string
		if e = rows.Scan(&id, &raw, &key); e != nil {
			break
		}
		if e = add(id, raw, true, key, false, false); e != nil {
			break
		}
		var m memory.Memory
		if e = json.Unmarshal([]byte(raw), &m); e != nil {
			break
		}
		if key == "" || key == originKey(m) {
			m.About = aboutByName(m.About, names)
			if name, ok := names[m.Owner]; ok {
				m.Owner = name
			}
			key = originKey(m)
		}
		it := out[key]
		it.deleted = true
		out[key] = it
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return nil, e
	}
	// An unchanged or better-matching sibling owns its own regeneration.
	pendingIDs := map[int64]bool{}
	for _, p := range pending {
		if !included[p.item.id] {
			pendingIDs[p.item.id] = true
		}
	}
	parentKeys := map[string]bool{}
	var parentRecords []replayRecord
	if len(pendingIDs) > 0 {
		rows, e = tx.Query("SELECT m.id, COALESCE(u.origin, m.detail) FROM memories m LEFT JOIN memory_user_marks u ON u.memory_id=m.id WHERE m.job_id=?", parent.Int64)
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			var id int64
			var raw string
			if e = rows.Scan(&id, &raw); e != nil {
				break
			}
			var m memory.Memory
			if e = json.Unmarshal([]byte(raw), &m); e != nil {
				break
			}
			parentRecords = append(parentRecords, replayRecord{id, normalize(m), replayBody(m.Body)})
			if pendingIDs[id] {
				continue
			}
			origin := m
			origin.About = aboutByName(origin.About, names)
			if name, ok := names[origin.Owner]; ok {
				origin.Owner = name
			}
			parentKeys[originKey(origin)] = true
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return nil, e
		}
	}
	eligible := func(i int) bool {
		if mention(generation.Memories[i]) || parentKeys[originKeys[i]] {
			return false
		}
		item, exists := out[originKeys[i]]
		return !exists || (!item.deleted && originCounts[originKeys[i]] != 1)
	}
	targets := map[int]int{}
	for i := range pending {
		p := &pending[i]
		p.item.targetIdx = -1
		if !included[p.item.id] {
			p.item.targetIdx = replayTarget(p.item.origin, p.item.id, candidates, eligible, parentRecords...)
			targets[p.item.targetIdx]++
		}
	}
	// Resolve conflicts before skipping any record. Carry failed bindings and
	// their evidence; newly carried evidence may itself occupy a candidate.
	for {
		changed := false
		for i := range pending {
			p := &pending[i]
			if included[p.item.id] {
				continue
			}
			idx := p.item.targetIdx
			if idx >= 0 && targets[idx] == 1 && eligible(idx) {
				continue
			}
			if e = add(p.item.id, p.raw, p.preserve, p.key, false, false); e != nil {
				return nil, e
			}
			ids = append(ids, p.item.id)
			changed = true
		}
		if !changed {
			break
		}
		if e = closure(); e != nil {
			return nil, e
		}
	}
	for _, p := range pending {
		if !included[p.item.id] {
			*unmatched = append(*unmatched, p.item)
		}
	}
	for key := range duplicates {
		if !out[key].deleted {
			delete(out, key)
		}
	}
	if e = unbindQuoteSiblings(tx, parent.Int64, out, generation, originKeys, names); e != nil {
		return nil, e
	}
	// refreshed: the records whose own awareness the remake writes again. A
	// preserved (edited) record keeps its rows, unless the user edited its
	// awareness (1.10): then the remake's awareness is written and the
	// user's ops replayed over it (saveGeneration), so a grant the remake
	// retracted is not carried back by an unrelated manual edit.
	refreshed := map[int64]bool{}
	for key, item := range out {
		if originCounts[key] == 1 && !item.deleted && (!item.preserve || len(item.manual) > 0) {
			refreshed[item.id] = true
		}
	}
	for _, id := range ids {
		if _, e = tx.Exec(`UPDATE memories SET origin_job=COALESCE(origin_job,job_id),revision_seq=revision_seq+1,doc_revision=doc_revision+1,doc_hash='',job_id=? WHERE id=?`, j.ID, id); e != nil {
			return nil, e
		}
		for _, table := range []string{"search_words", "search_refs"} {
			if _, e = tx.Exec(`UPDATE `+table+` SET job_id=? WHERE job_id=? AND item=?`, j.ID, parent.Int64, fmt.Sprintf("M%d", id)); e != nil {
				return nil, e
			}
		}
		// Keep pre-disclosure unaware in history when a later job fully discloses
		// the fact. Other replaced boundaries stay on the retired job.
		ref := fmt.Sprintf("M%d", id)
		// A refreshed record's own knows and allow_to rows are written again by
		// the remake (saveAwareness); a retracted grant is never carried over.
		update := `UPDATE awareness SET job_id=? WHERE job_id=? AND (target LIKE ? OR target=?`
		args := []any{j.ID, parent.Int64, ref + ".%", ref}
		if refreshed[id] {
			// M-06: the effect_uid of an effect continues, the old answer's
			// awareness of it does not. Only the concealment of its effects
			// (M5.1 hide_from, unaware) is carried; their knows and allow_to
			// are the old answer's and are written again by the remake, so an
			// old knows never cancels a hide_from the remake introduces. What
			// the remake writes again over a carried row is merged by
			// dedupeEffectAwareness (no stale row accumulates).
			update = `UPDATE awareness SET job_id=? WHERE job_id=? AND ((target LIKE ? AND kind IN ('hide_from','unaware'))`
			args = args[:3]
			rows, err := tx.Query(`SELECT k.who,k.via,k.extent FROM awareness k JOIN gen_jobs g ON g.job_id=k.job_id
			 WHERE k.session_key=? AND k.target=? AND k.kind='knows' AND k.job_id<>?
			  AND g.turn_id>? AND g.state='done' AND g.source_key NOT LIKE 'remade:%'`,
				j.Session, ref, parent.Int64, j.Turn)
			if err != nil {
				return nil, err
			}
			full := map[string]bool{}
			var who []any
			for rows.Next() {
				a := memory.KnownAwareness{Kind: "knows"}
				if err = rows.Scan(&a.Who, &a.Via, &a.Extent); err != nil {
					break
				}
				if IsFullKnowledge(a) && !full[a.Who] {
					full[a.Who] = true
					who = append(who, a.Who)
				}
			}
			if err == nil {
				err = rows.Err()
			}
			rows.Close()
			if err != nil {
				return nil, err
			}
			if len(full) > 0 {
				// Match the exact stored who value used to build full.
				update += ` OR (target=? AND kind='unaware' AND BINARY who IN (?` + strings.Repeat(",?", len(full)-1) + `))`
				args = append(args, ref)
				args = append(args, who...)
			}
		}
		if _, e = tx.Exec(update+`)`, args...); e != nil {
			return nil, e
		}
	}
	if e = carryRetiredBases(tx, j, parent.Int64, retired, included); e != nil {
		return nil, e
	}
	// Keep identity and scene endpoints used by the retained records. Their
	// stable IDs also preserve references from later turns.
	e = carryDependencies(tx, j, parent.Int64)
	return out, e
}

// unbindQuoteSiblings keeps a carried record from being bound to a remade
// item that is its sibling, not itself (M-07). Two records of one turn with
// the same quote and subject (a letter and a ring given in one sentence)
// share an origin key; when only one of them is anchored (the user removed
// the letter's concealment) and the remake writes only the other, the key
// alone bound the ring to the letter's id and replayed the letter's removal
// onto it. A key the parent job holds for two or more records binds only when
// the remade item's body is closer to the anchored record than to every
// sibling; otherwise the anchored record stays as it is (still carried, its
// own rows kept) and the remade item is a record of its own, with the
// awareness the remake gives it.
func unbindQuoteSiblings(tx *sql.Tx, parent int64, out map[string]carryItem, generation memory.Output, originKeys []string, names map[string]string) error {
	if len(out) == 0 {
		return nil
	}
	siblings := map[string][]replayRecord{}
	err := eachOn(tx, `SELECT m.id, COALESCE(u.origin, m.detail), COALESCE(u.origin_key,'') FROM memories m LEFT JOIN memory_user_marks u ON u.memory_id=m.id WHERE m.job_id=? ORDER BY m.id`, []any{parent}, func(rows *sql.Rows) error {
		var id int64
		var raw, key string
		if err := rows.Scan(&id, &raw, &key); err != nil {
			return err
		}
		var m memory.Memory
		if json.Unmarshal([]byte(raw), &m) != nil {
			return nil
		}
		if key == "" || key == originKey(m) {
			n := m
			n.About = aboutByName(n.About, names)
			if name, ok := names[n.Owner]; ok {
				n.Owner = name
			}
			key = originKey(n)
		}
		if _, bound := out[key]; bound {
			siblings[key] = append(siblings[key], replayRecord{id, m, replayBody(m.Body)})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for key, item := range out {
		if item.deleted || len(siblings[key]) < 2 {
			continue
		}
		cand := -1
		for i, m := range generation.Memories {
			if i < len(originKeys) && originKeys[i] == key && !mention(m) {
				if cand >= 0 {
					cand = -1 // several remade items: the key binds none (duplicates)
					break
				}
				cand = i
			}
		}
		if cand < 0 {
			continue
		}
		body := replayBody(generation.Memories[cand].Body)
		own := -1.0
		for _, s := range siblings[key] {
			if s.id == item.id {
				own = replaySimilarity(s.body, body)
			}
		}
		for _, s := range siblings[key] {
			if s.id != item.id && replaySimilarity(s.body, body) >= own {
				delete(out, key)
				break
			}
		}
	}
	return nil
}

// The new output has not been written at carry time. Preserve the coordinates
// needed to check its active boundaries at read time, without moving old text.
func carryRetiredBases(tx *sql.Tx, j Job, parent int64, retired map[int64]string, included map[int64]bool) error {
	if _, err := tx.Exec(`INSERT INTO awareness (session_key,job_id,target,kind,who,part,ref,q)
	 SELECT session_key,?,target,kind,who,part,ref,'' FROM awareness WHERE job_id=? AND kind IN (?,?)`,
		j.ID, parent, retiredBasisKind, retiredSourceKind); err != nil {
		return err
	}
	for id, subject := range retired {
		if included[id] {
			continue // the retained evidence closure already protects this basis
		}
		ref := fmt.Sprintf("M%d", id)
		// A retired intermediate can still connect a later derivation to its
		// evidence. Keep the outgoing coordinates on its logical turn only.
		if _, err := tx.Exec(`INSERT INTO awareness (session_key,job_id,target,kind,who,part,ref,q)
		 SELECT DISTINCT ?,?,?,?,'',r.field,r.ref,'' FROM search_refs r
		 WHERE r.job_id=? AND r.item=? AND r.field IN ('basis','basis_from','about','was','at')
		   AND r.ref REGEXP '^M[0-9]+([.].+)?$'
		   AND EXISTS (SELECT 1 FROM search_refs x WHERE x.job_id<>r.job_id
		    AND x.field IN ('basis','basis_from','about','was','at')
		    AND (x.ref=r.item OR x.ref LIKE CONCAT(r.item,'.%')))`,
			j.Session, j.ID, retiredBasisPrefix+ref, retiredSourceKind, parent, ref); err != nil {
			return err
		}
		if subject == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO awareness (session_key,job_id,target,kind,who,part,q)
		 SELECT DISTINCT a.session_key,?,?,?,a.who,?,'' FROM awareness a
		 WHERE a.job_id=? AND a.target=? AND a.kind IN ('hide_from','unaware')
	 AND EXISTS (SELECT 1 FROM search_refs r WHERE r.job_id<>a.job_id AND r.field IN ('basis','basis_from','about','was','at')
		  AND (r.ref=a.target OR r.ref LIKE CONCAT(a.target,'.%')))`,
			j.ID, retiredBasisPrefix+ref, retiredBasisKind, subject, parent, ref); err != nil {
			return err
		}
	}
	return nil
}

// Bindings retain an opaque identity when the original quotation is discarded.
// The new provenance storage follows the existing source-purge contract.
func scrubMarks16(tx *sql.Tx, job int64, kept func(string) bool) error {
	rows, err := tx.Query(`SELECT u.memory_id,u.origin FROM memory_user_marks u JOIN gen_jobs g ON g.session_key=u.session_key AND g.turn_id=u.turn_id WHERE g.job_id=?`, job)
	if err != nil {
		return err
	}
	type item struct {
		id     int64
		origin string
	}
	var items []item
	for rows.Next() {
		var it item
		if err = rows.Scan(&it.id, &it.origin); err != nil {
			break
		}
		items = append(items, it)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for _, it := range items {
		var v any
		if json.Unmarshal([]byte(it.origin), &v) != nil || !dropQuotes(v, kept) {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE memory_user_marks SET origin=? WHERE memory_id=?`, string(b), it.id); err != nil {
			return err
		}
	}
	return nil
}
