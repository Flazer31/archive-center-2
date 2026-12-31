package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// The memory screen (step 9-4): a chat's memories, read in its read scope;
// a memory of the chat's own turns can have its body and importance edited
// or be deleted (as AC1). A branch reads its parent's memories as they are
// stored, so they are read only there.

var (
	ErrMemoryNotFound = errors.New("memory_not_found")
	// ErrInheritedOnly: a branch's memory read from its parent (the caller
	// tells it from the chat's list)
	ErrInheritedOnly = errors.New("inherited_read_only")
	ErrEmptyBody     = errors.New("empty_body")
	ErrBadImportance = errors.New("bad_importance")
)

// ListedMemory is one memory as the memory screen shows it.
type ListedMemory struct {
	LogicalID   string            `json:"logical_id,omitempty"`
	OriginJob   *int64            `json:"origin_job,omitempty"`
	RevisionSeq int               `json:"revision_seq,omitempty"`
	ID          string            `json:"id"`
	Turn        int               `json:"turn"` // its turn's place among the chat's turns, from 1
	DisplayTurn int               `json:"display_turn,omitempty"`
	Kind        string            `json:"kind"`
	About       string            `json:"about,omitempty"` // a name, as read
	Owner       string            `json:"owner,omitempty"`
	Slot        string            `json:"slot,omitempty"`
	Body        string            `json:"body"`
	Imp         *float64          `json:"imp,omitempty"`
	Effects     []memory.Effect   `json:"effects,omitempty"`
	Secret      bool              `json:"secret"`    // someone is kept unaware of it
	Inherited   bool              `json:"inherited"` // the parent chat's: read only here
	Aware       []ListedAwareness `json:"awareness,omitempty"`
	Q           string            `json:"q,omitempty"`
	Ref         string            `json:"ref,omitempty"`
	At          string            `json:"at,omitempty"`
	Was         memory.Refs       `json:"was,omitempty"`
	Scene       string            `json:"scene,omitempty"`
	Roles       *memory.Roles     `json:"roles,omitempty"`
	Time        string            `json:"time,omitempty"`
	Outcome     string            `json:"outcome,omitempty"`
	Setting     string            `json:"setting,omitempty"`
	SeenBy      memory.Who        `json:"seen_by,omitempty"`
	Mode        string            `json:"mode,omitempty"`
	Standing    bool              `json:"standing,omitempty"` // an obligation that stays open whatever its status
	To          memory.Who        `json:"to,omitempty"`
	Scope       string            `json:"scope,omitempty"`
	Terms       string            `json:"terms,omitempty"`
	Status      string            `json:"status,omitempty"`
	Aspect      string            `json:"aspect,omitempty"`
	Basis       *memory.Basis     `json:"basis,omitempty"`
	Affect      *memory.Affect    `json:"affect,omitempty"`
	Expressed   string            `json:"expressed,omitempty"`
	Differs     string            `json:"differs,omitempty"`

	TurnID     int `json:"turn_id,omitempty"` // local logical turn, independent of display order
	SourceTurn int `json:"source_turn,omitempty"`

	// Date is the recorded date of its turn (the story date, else Day N);
	// When is when it happened (C12, memory.WhenOf).
	Date string `json:"date,omitempty"`
	memory.When

	// Replaced is a memory a later record replaced (memory.Superseded over
	// the story): not delivered, kept for the record (C14).
	Replaced bool `json:"replaced,omitempty"`
	// Changed is the slots later records changed of a fact they changed in
	// part (memory.PartlyChanged over the story): it stays current, as
	// delivered with "changed later".
	Changed []string `json:"changed,omitempty"`
	// Person is whom the by-person view files it under (listedMemory): a
	// fact's about, a view's owner, by name; "" = about nobody.
	Person string `json:"person,omitempty"`
	// Hold is its C18 flag: pin | mute | "" (memory_hold.go).
	Hold string `json:"hold,omitempty"`
	// PersonRef is Person's stored reference (N12), which tells two names
	// that read the same apart.
	PersonRef string `json:"person_ref,omitempty"`
	// NameTypes is the type ("" when none was written) of its person and its
	// effects' names, by stored reference, for the by-name view's tabs
	// (memories.go); a reference to a record is not in it. EffectRefs is
	// each effect's stored about, in the order of Effects. Not sent.
	NameTypes  map[string]string `json:"-"`
	EffectRefs []string          `json:"-"`
}

// ListedAwareness is who knows or does not know a memory.
type ListedAwareness struct {
	Kind   string `json:"kind"` // knows | unaware | hide_from | allow_to
	Who    string `json:"who"`
	Target string `json:"-"`
}

// ChatMemories lists the memories of a chat's read scope, in story order;
// turns are the chat's turns (memory.Own), numbered from 1 as the
// worldline numbers them; a turn turned off is skipped (its memory is not
// read). chatKey is the chat's session key.
func (d *DB) ChatMemories(chatKey string, turns []memory.ScopedTurn, roles ...*SpoilerRole) ([]ListedMemory, error) {
	return d.ChatMemoriesIn(chatKey, turns, turns, roles...)
}

// ChatMemoriesIn lists the memories of turns with dates and when they
// happened read over story, the whole read scope delivery reads (an
// attached past first, turns turned off left out): a list of some turns
// gives each memory the date injection gives it.
func (d *DB) ChatMemoriesIn(chatKey string, turns, story []memory.ScopedTurn, roles ...*SpoilerRole) ([]ListedMemory, error) {
	turnOf := map[int64]int{}
	localOf := map[int64]int{}
	sourceOf := map[int64]int{}
	var jobs []int64
	found, _, err := d.turnJobsBatch(turns) // as delivery reads them
	if err != nil {
		return nil, err
	}
	for i, t := range turns {
		if t.Off {
			continue
		}
		for _, j := range found[i] {
			turnOf[j] = i + 1
			localOf[j] = t.OwnSource().Turn
			jobs = append(jobs, j)
		}
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	// recorded dates as delivery reads them (the Day from the story's first
	// turn), and when each memory happened over the whole story
	scopeDates := map[int64]string{}
	storyTurn := map[int64]int{}
	var storyJobs []int64
	var first int64
	started := false
	told, sources, err := d.turnJobsBatch(story)
	if err != nil {
		return nil, err
	}
	for i, t := range story {
		if t.Off {
			continue
		}
		js := told[i]
		if !started && len(js) > 0 {
			first = js[0]
		}
		started = true
		for _, j := range js {
			storyTurn[j] = i + 1
			scopeDates[j] = memory.DateText(sources[i].Dates)
			storyJobs = append(storyJobs, j)
		}
	}
	dates := map[int64]string{}
	if len(storyJobs) > 0 {
		if _, dates, err = d.jobDates(storyJobs, nil, scopeDates, first); err != nil {
			return nil, err
		}
	}
	every, err := d.itemsOf(storyJobs, false)
	if err != nil {
		return nil, err
	}
	dated := make([]memory.KnownMemory, 0, len(every.Memories))
	for _, m := range every.Memories {
		dated = append(dated, memory.KnownMemory{ID: m.ID, Turn: storyTurn[m.Job], Job: m.Job, Date: dates[m.Job], Memory: m.Memory})
	}
	role := firstSpoilerRole(roles)
	if role != nil {
		// Only visible records and effects contribute time or change history.
		visible := dated[:0]
		for _, m := range dated {
			if role.AllowsMemoryDetail(MemoryDetail{ID: m.ID, Memory: m.Memory}) {
				m.Effects, _ = role.projectPriorEffects(m.ID, m.Effects)
				visible = append(visible, m)
			}
		}
		dated = visible
	}
	when := memory.WhenOf(dated)
	replaced := memory.Superseded(memory.Known{Memories: dated})
	partly := memory.PartlyChanged(memory.Known{Memories: dated})
	// The listed turns are nearly always the story's own: their items are
	// taken from the story read, in the same (row id) order.
	it := Items{}
	if slices.ContainsFunc(jobs, func(j int64) bool { _, ok := scopeDates[j]; return !ok }) {
		if it, err = d.itemsOf(jobs, false); err != nil {
			return nil, err
		}
	} else {
		for _, m := range every.Memories {
			if _, ok := turnOf[m.Job]; ok {
				it.Memories = append(it.Memories, m)
			}
		}
		for _, a := range every.Awareness {
			if _, ok := turnOf[a.Job]; ok {
				it.Awareness = append(it.Awareness, a)
			}
		}
	}
	own := map[int64]bool{}
	err = inJobChunks(jobs, func(in string, args []any) error {
		return d.each(`SELECT job_id, session_key, turn_id FROM gen_jobs WHERE job_id IN `+in, args, func(rows *sql.Rows) error {
			var j int64
			var s string
			var sourceTurn int
			if err := rows.Scan(&j, &s, &sourceTurn); err != nil {
				return err
			}
			own[j] = s == chatKey
			sourceOf[j] = sourceTurn
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// names the memories use, whatever turn wrote them
	var refs []string
	for _, m := range it.Memories {
		refs = append(refs, listedNameRefs(m.Memory)...)
	}
	for _, a := range it.Awareness {
		refs = append(refs, a.Who)
	}
	names, types, err := d.scopedNamesAndTypes(refs, chatKey, story)
	if err != nil {
		return nil, err
	}
	// Lowercase legacy references resolve only within this chat's visible past.
	visibleNames := map[string]StoredName{}
	for _, n := range every.Names {
		visibleNames[n.ID] = n
	}
	for _, ref := range refs {
		if upper := memory.PersistentCase(ref); upper != ref {
			if n, ok := visibleNames[upper]; ok {
				names[ref], names[upper] = n.Name, n.Name
				types[ref], types[upper] = n.Type, n.Type
			}
		}
	}
	name := func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return id
	}
	aware := map[string][]ListedAwareness{}
	secret := map[string]bool{}
	for _, a := range it.Awareness {
		target := a.Target
		row := ListedAwareness{Kind: a.Kind, Who: name(a.Who)}
		if i := strings.Index(target, "."); i > 0 {
			if role != nil {
				row.Target = a.Target // The spoiler projection checks the exact effect.
			}
			target = target[:i] // an effect's awareness is its memory's
		}
		aware[target] = append(aware[target], row)
		if a.Kind == "hide_from" || a.Kind == "unaware" {
			secret[target] = true
		}
	}
	holds, err := d.holdsOf(jobs)
	if err != nil {
		return nil, err
	}
	out := make([]ListedMemory, 0, len(it.Memories))
	for _, m := range it.Memories {
		v := listedMemory(m.Memory, name)
		v.Standing = bool(m.Standing)
		v.ID, v.Turn = m.ID, turnOf[m.Job]
		v.DisplayTurn = v.Turn
		v.LogicalID, v.OriginJob, v.RevisionSeq = m.LogicalID, m.OriginJob, m.RevisionSeq
		v.TurnID, v.SourceTurn = localOf[m.Job], sourceOf[m.Job]
		v.Secret, v.Inherited, v.Aware = secret[m.ID], !own[m.Job], aware[m.ID]
		v.Date, v.When = dates[m.Job], when[m.ID]
		v.Date = memory.DateShown(v.Date)
		v.When.Text = memory.DateShown(memory.CleanDate(v.When.Text))
		v.Replaced, v.Changed = replaced[m.ID], partly[m.ID]
		v.Hold = holds[m.ID]
		// the types of the names the by-name view files it under: its
		// person and the names its effects change (이름별 tabs show a name's
		// kind and its changed values) by reference, not by the name shown:
		// two names may read the same, and a name may read like a record
		for _, ref := range append([]string{m.About, m.Owner}, effectAbouts(m.Memory)...) {
			if _, ok := names[ref]; ok { // a name, not a record (M12) left as it is
				if v.NameTypes == nil {
					v.NameTypes = map[string]string{}
				}
				v.NameTypes[ref] = types[ref]
			}
		}
		v.EffectRefs = effectAbouts(m.Memory)
		// Legacy lowercase references file under the persistent person's tab.
		if upper := memory.PersistentCase(v.PersonRef); upper != v.PersonRef && visibleNames[upper].ID != "" {
			v.PersonRef = upper
		}
		for i, ref := range v.EffectRefs {
			if upper := memory.PersistentCase(ref); upper != ref && visibleNames[upper].ID != "" {
				v.EffectRefs[i] = upper
				v.NameTypes[upper] = types[upper]
			}
		}
		out = append(out, v)
	}
	// Materializing an inherited past issues IDs after the child's later
	// records. The list still follows story order, not allocation order.
	sort.SliceStable(out, func(i, j int) bool { return out[i].Turn < out[j].Turn })
	return out, nil
}

// ownMemory reads a memory of the chat for a change, locked.
func ownMemory(tx *sql.Tx, chatKey, id string) (int64, int64, memory.Memory, error) {
	var m memory.Memory
	n, err := strconv.ParseInt(strings.TrimPrefix(id, "M"), 10, 64)
	if err != nil || !strings.HasPrefix(id, "M") {
		return 0, 0, m, ErrMemoryNotFound
	}
	var session, detail string
	var job int64
	err = tx.QueryRow(`SELECT session_key, job_id, detail FROM memories WHERE id=? FOR UPDATE`, n).Scan(&session, &job, &detail)
	if err == sql.ErrNoRows {
		return 0, 0, m, ErrMemoryNotFound
	}
	if err != nil {
		return 0, 0, m, err
	}
	if session != chatKey {
		return 0, 0, m, ErrMemoryNotFound // another chat's
	}
	if err := json.Unmarshal([]byte(detail), &m); err != nil {
		return 0, 0, m, fmt.Errorf("memory %d detail: %w", n, err)
	}
	return n, job, m, nil
}

// unlinkVectors leaves the memories of a job without a vector until the
// next index of the chat: a memory's text changed or a memory left, and a
// contextualized vector is made from the turn's memories together (embed
// indexGroups), so none of them holds its vector any more. A text whose
// vector is stored already is not sent again. The writer whose transaction it
// is brackets it with beginVectorWrite, from before the commit.
func unlinkVectors(tx *sql.Tx, job int64) error {
	_, err := tx.Exec(`UPDATE memories SET doc_hash='',doc_revision=doc_revision+1 WHERE job_id=?`, job)
	return err
}

// EditMemory changes a memory's body and importance (nil = kept). Its
// search words are made again; its turn's vectors are made again by the
// next index of the chat (unlinkVectors).
func (d *DB) EditMemory(chatKey, id string, body *string, imp *float64) error {
	_, err := d.EditMemoryPatch(chatKey, id, body, imp, nil)
	return err
}

// DeleteMemory deletes a memory of the chat with its effects, its earlier
// records list, the chat's awareness of it and its search entries; its
// turn's other memories wait for their vectors again (unlinkVectors). Records of other turns that
// point to it keep the reference, which then reads as nothing.
func (d *DB) DeleteMemory(chatKey, id string) error {
	return d.DeleteMemories(chatKey, []string{id})
}

// DeleteMemories uses the single-memory deletion in one transaction, so a
// failed selection leaves every selected memory intact.
// The rows are locked in ascending numeric order (M-57: "M10" before "M2" in
// string order let two deletions lock the same rows the other way round),
// at most memoryLockRows primary keys per locking read.
func (d *DB) DeleteMemories(chatKey string, ids []string) error {
	_, err := againOnConflict(func() (bool, error) { return true, d.deleteMemories(chatKey, ids) })
	return err
}

func (d *DB) deleteMemories(chatKey string, ids []string) error {
	defer d.beginVectorWrite()()
	defer d.invalidateKnown() // after the commit
	ordered := memoryLockOrder(ids)
	hints := make(map[string]int64, len(ordered))
	var jobs []int64
	for _, id := range ordered {
		job, err := d.memoryJobHint(chatKey, id)
		if err != nil {
			return err
		}
		hints[id] = job
		jobs = append(jobs, job)
	}
	slices.Sort(jobs)
	jobs = slices.Compact(jobs)
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock every selected job before locking any memory rows.
	active := make(map[int64]bool, len(jobs))
	for _, job := range jobs {
		current, err := activeMemoryJob(tx, job)
		if err != nil {
			return err
		}
		active[job] = current
	}
	if err := lockMemoryRows(tx, ordered); err != nil {
		return err
	}
	for _, id := range ordered {
		if err := deleteMemory(tx, chatKey, id, hints[id], active[hints[id]]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// memoryLockRows is the most memory primary keys one locking read names.
const memoryLockRows = 100

// memoryLockOrder is ids in ascending order of their memory number (M2
// before M10); an id that is not a memory's comes first, as given (it fails
// before any row is locked).
func memoryLockOrder(ids []string) []string {
	out := slices.Clone(ids)
	num := func(id string) (int64, bool) {
		n, ok := detailID(id, 'M')
		return n, ok
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, okA := num(out[i])
		b, okB := num(out[j])
		if okA != okB {
			return !okA
		}
		return okA && a < b
	})
	return out
}

// lockMemoryRows locks the memories ids name, in ascending primary key
// order, memoryLockRows keys per read.
func lockMemoryRows(tx *sql.Tx, ordered []string) error {
	var keys []any
	for _, id := range ordered {
		if n, ok := detailID(id, 'M'); ok && !slices.Contains(keys, any(n)) {
			keys = append(keys, n)
		}
	}
	for start := 0; start < len(keys); start += memoryLockRows {
		part := keys[start:min(start+memoryLockRows, len(keys))]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		if err := eachOn(tx, `SELECT id FROM memories WHERE id IN (`+marks+`) ORDER BY id FOR UPDATE`, part, func(*sql.Rows) error { return nil }); err != nil {
			return err
		}
	}
	return nil
}

// materializeDeletedProtection keeps the concealment of a record being
// deleted on the records of the chat that cite it (M-04): a view or fact
// whose about, basis.ref or basis.from names it (or one of its effects,
// M1.2), or an event whose effect is about it. Each such record gets the
// unaware and hide_from rows protecting the deleted record, including those
// on its cited ancestors, as its own, on its own job, so
// the secret never reads as public once its source is gone. Only who is kept
// from it is copied: no text, quote or reference of the deleted record is
// written again. A record that cites one of those records (M3 on M2) keeps
// the protection through it as before.
func materializeDeletedProtection(tx *sql.Tx, chatKey, id string) error {
	type derived struct {
		id  string
		job int64
	}
	ancestors := map[string][]string{}
	var found []derived
	if err := eachOn(tx, `SELECT id, job_id, detail FROM memories WHERE session_key=? ORDER BY id`, []any{chatKey}, func(r *sql.Rows) error {
		var n, job int64
		var detail string
		if err := r.Scan(&n, &job, &detail); err != nil {
			return err
		}
		var m memory.Memory
		if json.Unmarshal([]byte(detail), &m) != nil {
			return nil
		}
		refs := memory.SplitAbout(m.About)
		if m.Basis != nil {
			refs = append(refs, m.Basis.Ref)
			refs = append(refs, memory.SourceParts(m.Basis.From)...)
		}
		for _, e := range m.Effects {
			refs = append(refs, memory.SplitAbout(e.About)...)
		}
		key := fmt.Sprintf("M%d", n)
		ancestors[key] = nil
		for _, ref := range refs {
			base, _, _ := strings.Cut(canonicalRecordID(strings.TrimSpace(ref)), ".")
			if _, ok := detailID(base, 'M'); ok && !slices.Contains(ancestors[key], base) {
				ancestors[key] = append(ancestors[key], base)
			}
		}
		if key != id && slices.Contains(ancestors[key], id) {
			found = append(found, derived{key, job})
		}
		return nil
	}); err != nil {
		return err
	}
	if len(found) == 0 {
		return nil
	}
	// Follow the deleted record's own citations, including effect references,
	// within this chat. Cyclic views must terminate and each boundary is copied once.
	type conceal struct{ kind, who string }
	var rows []conceal
	seen := map[string]bool{}
	pending := []string{id}
	for len(pending) > 0 {
		key := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		refs, exists := ancestors[key]
		if seen[key] || !exists {
			continue
		}
		seen[key] = true
		pending = append(pending, refs...)
		if err := eachOn(tx, `SELECT kind, who FROM awareness WHERE session_key=? AND (target=? OR target LIKE ?) AND kind IN ('unaware','hide_from') ORDER BY id`,
			[]any{chatKey, key, key + ".%"}, func(r *sql.Rows) error {
				var c conceal
				if err := r.Scan(&c.kind, &c.who); err != nil {
					return err
				}
				if !slices.Contains(rows, c) {
					rows = append(rows, c)
				}
				return nil
			}); err != nil {
			return err
		}
	}
	for _, f := range found {
		for _, c := range rows {
			if _, err := tx.Exec(`INSERT INTO awareness (session_key, job_id, target, kind, who, via, from_who, extent, part, ref, q)
				SELECT ?,?,?,?,?,'','','','','','' WHERE NOT EXISTS (SELECT 1 FROM awareness WHERE session_key=? AND job_id=? AND target=? AND kind=? AND who=?)`,
				chatKey, f.job, f.id, c.kind, c.who, chatKey, f.job, f.id, c.kind, c.who); err != nil {
				return err
			}
		}
	}
	return nil
}

func deleteMemory(tx *sql.Tx, chatKey, id string, hint int64, active bool) error {
	n, job, m, err := ownMemoryOnJob(tx, chatKey, id, hint, active)
	if err != nil {
		return err
	}
	// one id per record: M01 deletes the rows saved on M1 (M-54)
	id = fmt.Sprintf("M%d", n)
	if err := materializeDeletedProtection(tx, chatKey, id); err != nil {
		return err
	}
	if err := markMemory(tx, chatKey, n, m, "deleted", true); err != nil {
		return err
	}
	if err := unlinkVectors(tx, job); err != nil {
		return err
	}
	for _, s := range []struct {
		q    string
		args []any
	}{
		{`DELETE FROM memories WHERE id=?`, []any{n}},
		{`DELETE FROM memory_was WHERE memory_id=?`, []any{n}},
		{`DELETE FROM awareness WHERE session_key=? AND (target=? OR target LIKE ?)`, []any{chatKey, id, id + ".%"}},
		{`DELETE FROM search_words WHERE session_key=? AND item=?`, []any{chatKey, id}},
		{`DELETE FROM search_refs WHERE session_key=? AND item=?`, []any{chatKey, id}},
	} {
		if _, err := tx.Exec(s.q, s.args...); err != nil {
			return err
		}
	}
	if err := invalidateLTMSource(tx, "memory", n); err != nil {
		return err
	}
	return invalidateLTM(tx, chatKey)
}

// 1.10 per-person awareness on the memory screen. Direct awareness is the
// stored rows of the memory and its effects (M7, M7.1: kept apart, never
// flattened) read in the chat's read scope, by the exact (target, kind,
// person); a row on the memory's own job in the chat is editable, a row a
// later turn or a parent chat wrote is shown read only. Inherited awareness
// is what the evaluator carries from other records (RecordProvenance), with
// the record it comes from; it is never edited here.

var (
	// ErrBadAwarenessOp: an awareness op that names no target, kind, person
	// or row of the memory
	ErrBadAwarenessOp = errors.New("bad_awareness_op")
	// ErrInheritedAwareness: a removal names a boundary the memory carries
	// from another record (InheritedAwarenessError gives the record)
	ErrInheritedAwareness = errors.New("inherited_awareness_read_only")
)

// InheritedAwarenessError is ErrInheritedAwareness with the record the
// boundary comes from.
type InheritedAwarenessError struct{ OriginID string }

func (e *InheritedAwarenessError) Error() string { return ErrInheritedAwareness.Error() }
func (e *InheritedAwarenessError) Unwrap() error { return ErrInheritedAwareness }

// awarenessKinds are the kinds a person's awareness of a record has.
var awarenessKinds = []string{"knows", "unaware", "hide_from", "allow_to"}

// AwarenessEdit is a memory's awareness as the memory screen edits it.
type AwarenessEdit struct {
	// Editable: the memory is the chat's own (not read from a parent)
	Editable    bool                 `json:"editable"`
	Direct      []DirectAwareness    `json:"direct"`
	Inherited   []InheritedAwareness `json:"inherited"`
	KnownPeople []AwarenessPerson    `json:"known_people"`
}

// DirectAwareness is one stored row of the memory or one of its effects.
type DirectAwareness struct {
	Target   string `json:"target"` // M7, or M7.1 for an effect
	Kind     string `json:"kind"`   // knows | unaware | hide_from | allow_to
	PersonID string `json:"person_id"`
	Name     string `json:"name"`
	// Manual: added on the memory screen, as recorded by the user's ops
	Manual bool `json:"manual,omitempty"`
	// Editable: on the memory's own turn in this chat; a row a later turn or
	// a parent chat wrote is read only here
	Editable   bool `json:"editable"`
	OriginTurn int  `json:"origin_turn,omitempty"` // the turn that wrote it, from 1
}

// InheritedAwareness is one boundary the memory carries from another record.
// OriginTurn is the turn id GET /memory/detail opens the origin with;
// OriginChat names the chat that made it (without "chat:") when that is not
// this chat (an attached past), and OriginTurn is then that chat's turn.
type InheritedAwareness struct {
	PersonID   string `json:"person_id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // unaware | hide_from
	OriginID   string `json:"origin_id"`
	OriginChat string `json:"origin_chat,omitempty"`
	OriginTurn int    `json:"origin_turn,omitempty"`
	Reason     string `json:"reason"`
}

// AwarenessPerson is a person the chat's read scope names.
type AwarenessPerson struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AwarenessOp is one change of a memory's direct awareness: add or remove
// the row (target, kind, person); target "" is the memory itself.
type AwarenessOp struct {
	Op       string `json:"op"` // add | remove
	Target   string `json:"target,omitempty"`
	Kind     string `json:"kind"`
	PersonID string `json:"person_id"`
}

// memoryRefs are a memory's own target and its effects' (M7, M7.1, ...).
func memoryRefs(id string, m memory.Memory) []string {
	refs := []string{id}
	for k := range m.Effects {
		refs = append(refs, fmt.Sprintf("%s.%d", id, m.EffectSlot(k)))
	}
	return refs
}

type awarenessEditRow struct {
	job               int64
	target, kind, who string
}

// awarenessEditRows bounds the combined parameters and restores the order of
// one query, including when equivalent targets occur in different chunks.
func (d *DB) awarenessEditRows(jobs []int64, refs []string) ([]awarenessEditRow, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	var rows []awarenessEditRow
	var rowIDs []int64
	seen := map[int64]bool{}
	jobSize := min(inBatch, sqlInBatch-min(len(refs), sqlInBatch/2))
	err := inJobChunksOf(jobs, jobSize, func(in string, args []any) error {
		for part := range slices.Chunk(refs, sqlInBatch-len(args)) {
			q := `SELECT id, job_id, target, kind, who FROM awareness WHERE job_id IN ` + in + ` AND kind IN ('knows','unaware','hide_from','allow_to') AND target IN (` + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ") ORDER BY id"
			params := slices.Clone(args)
			for _, ref := range part {
				params = append(params, ref)
			}
			if err := d.each(q, params, func(r *sql.Rows) error {
				var x awarenessEditRow
				var id int64
				if err := r.Scan(&id, &x.job, &x.target, &x.kind, &x.who); err != nil {
					return err
				}
				if !seen[id] {
					seen[id] = true
					rowIDs = append(rowIDs, id)
					rows = append(rows, x)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	sortByID(rowIDs, rows)
	return rows, err
}

// MemoryAwarenessEdit reads a memory's awareness for the memory screen in
// the chat's read scope (memory.ScopeOf); it writes nothing.
func (d *DB) MemoryAwarenessEdit(chat, id string, scope []memory.ScopedTurn) (AwarenessEdit, error) {
	out := AwarenessEdit{Direct: []DirectAwareness{}, Inherited: []InheritedAwareness{}, KnownPeople: []AwarenessPerson{}}
	_, err := d.MemoryEditLocator(chat, id)
	switch {
	case errors.Is(err, ErrInheritedOnly):
	case err != nil:
		return out, err
	default:
		out.Editable = true
	}
	n, _ := detailID(id, 'M')
	var job int64
	var detail string
	if err := d.sql.QueryRow(`SELECT job_id, detail FROM memories WHERE id=?`, n).Scan(&job, &detail); err != nil {
		if err == sql.ErrNoRows {
			return out, ErrMemoryNotFound
		}
		return out, err
	}
	var m memory.Memory
	if err := json.Unmarshal([]byte(detail), &m); err != nil {
		return out, fmt.Errorf("memory %d detail: %w", n, err)
	}
	refs := memoryRefs(id, m)
	// the jobs of the read scope, by turn place (as the list numbers turns)
	turnOf := map[int64]int{}
	ownOf := map[int64]memory.Source{} // the chat's own source of each job's turn
	var jobs []int64
	found, _, err := d.turnJobsBatch(scope)
	if err != nil {
		return out, err
	}
	for i, t := range scope {
		if t.Off {
			continue
		}
		for _, j := range found[i] {
			turnOf[j] = i + 1
			if !t.Past { // an attached past's turn is not one of this chat's
				ownOf[j] = t.OwnSource()
			}
			jobs = append(jobs, j)
		}
	}
	if _, ok := turnOf[job]; !ok {
		// the memory's own turn is not read now (turned off): nothing to edit
		jobs = append(jobs, job)
	}
	manual := map[[3]string]bool{}
	var origin sql.NullString
	if err := d.sql.QueryRow(`SELECT origin FROM memory_user_marks WHERE memory_id=?`, n).Scan(&origin); err != nil && err != sql.ErrNoRows {
		return out, err
	}
	// A remake replays each op on the canonical person of the user's name
	// merges (manualAwarenessOps), so an op and a row are matched by the
	// canonical person on both sides: a manual row on a merged name keeps
	// its badge.
	var aliases map[string]string
	if ops := manualAwarenessOf(origin.String); len(ops) > 0 {
		if aliases, err = d.userAliases(); err != nil {
			return out, err
		}
		for _, op := range ops {
			manual[[3]string{id + op.Target, op.Kind, canonicalBodyID(op.Who, aliases)}] = op.Op == "add"
		}
	}
	rows, err := d.awarenessEditRows(jobs, refs)
	if err != nil {
		return out, err
	}
	// names: of the rows, and the people of the read scope
	k, _, err := d.readKnownScope(scope, true, false)
	if err != nil {
		return out, err
	}
	var whos []string
	for _, x := range rows {
		whos = append(whos, x.who)
	}
	book := NewAwarenessBook(k)
	provenance := book.RecordProvenance(id)
	for _, p := range provenance {
		whos = append(whos, p.Who)
	}
	names, _, err := d.namesAndTypes(whos)
	if err != nil {
		return out, err
	}
	name := func(who string) string {
		if n, ok := names[who]; ok {
			return n
		}
		return who
	}
	// one entry per (target, kind, person) of each job: the same row a later
	// job wrote again (a later disclosure) is its own entry with its turn
	type key struct {
		target, kind, who string
		job               int64
	}
	shown := map[key]int{}
	for _, x := range rows {
		rk := key{x.target, x.kind, x.who, x.job}
		editable := out.Editable && x.job == job
		if _, ok := shown[rk]; ok {
			continue
		}
		shown[rk] = len(out.Direct)
		out.Direct = append(out.Direct, DirectAwareness{Target: x.target, Kind: x.kind, PersonID: x.who, Name: name(x.who),
			Manual: x.job == job && manual[[3]string{x.target, x.kind, canonicalBodyID(x.who, aliases)}], Editable: editable, OriginTurn: turnOf[x.job]})
	}
	// the turn that made each origin, as GET /memory/detail opens it: the
	// chat's own turn id when the chat reads that job (its own turn or a
	// recorded branch copy), else the maker chat's gen_jobs turn (an attached
	// past or another chat), with that chat named
	type place struct {
		chat string
		turn int
	}
	places := map[string]place{}
	for _, p := range provenance {
		origin, _, _ := strings.Cut(p.Target, ".")
		if _, done := places[origin]; done {
			continue
		}
		on, ok := detailID(origin, 'M')
		if !ok {
			places[origin] = place{}
			continue
		}
		var oj int64
		var session string
		var turn int
		err := d.sql.QueryRow(`SELECT m.job_id, g.session_key, g.turn_id FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE m.id=?`, on).Scan(&oj, &session, &turn)
		switch {
		case err == sql.ErrNoRows:
			places[origin] = place{}
		case err != nil:
			return out, err
		case ownOf[oj].Session == chat:
			places[origin] = place{turn: ownOf[oj].Turn}
		case session == chat:
			places[origin] = place{turn: turn}
		default:
			places[origin] = place{chat: strings.TrimPrefix(session, "chat:"), turn: turn}
		}
	}
	for _, p := range provenance {
		origin, _, _ := strings.Cut(p.Target, ".")
		at := places[origin]
		out.Inherited = append(out.Inherited, InheritedAwareness{PersonID: p.Who, Name: name(p.Who), Kind: p.Kind, OriginID: origin, OriginChat: at.chat, OriginTurn: at.turn, Reason: p.Reason})
	}
	people := map[string]bool{}
	for _, nm := range k.Names {
		// people by the one rule generation and reading use (M-62)
		if (memory.PersonType(nm.Type) || strings.TrimSpace(nm.Type) == "") && strings.TrimSpace(nm.Name) != "" && !people[nm.ID] {
			people[nm.ID] = true
			out.KnownPeople = append(out.KnownPeople, AwarenessPerson{ID: nm.ID, Name: nm.Name})
		}
	}
	for _, x := range out.Direct {
		if !people[x.PersonID] {
			people[x.PersonID] = true
			out.KnownPeople = append(out.KnownPeople, AwarenessPerson{ID: x.PersonID, Name: x.Name})
		}
	}
	sort.SliceStable(out.KnownPeople, func(i, j int) bool { return out.KnownPeople[i].Name < out.KnownPeople[j].Name })
	return out, nil
}

// checkAwarenessOps checks the ops against the memory's awareness and
// returns them with their targets given (the memory's id for "").
func checkAwarenessOps(id string, view AwarenessEdit, refs []string, ops []AwarenessOp) ([]AwarenessOp, error) {
	if !view.Editable {
		return nil, ErrInheritedOnly
	}
	people := map[string]bool{}
	for _, p := range view.KnownPeople {
		people[p.ID] = true
	}
	out := make([]AwarenessOp, 0, len(ops))
	for _, op := range ops {
		if op.Target == "" {
			op.Target = id
		}
		op.PersonID = strings.TrimSpace(op.PersonID)
		if (op.Op != "add" && op.Op != "remove") || !slices.Contains(awarenessKinds, op.Kind) || !slices.Contains(refs, op.Target) || op.PersonID == "" {
			return nil, ErrBadAwarenessOp
		}
		if op.Op == "add" && !people[op.PersonID] {
			return nil, ErrBadAwarenessOp
		}
		if op.Op == "remove" {
			// the memory's own row is removed; the same row of a later turn
			// or a parent is its own entry, read only
			found, editable := false, false
			for _, x := range view.Direct {
				if x.Target == op.Target && x.Kind == op.Kind && x.PersonID == op.PersonID {
					found = true
					editable = editable || x.Editable
				}
			}
			if found && !editable {
				return nil, ErrBadAwarenessOp // only a later turn's or a parent's row
			}
			if !found {
				for _, x := range view.Inherited {
					if x.PersonID == op.PersonID && x.Kind == op.Kind {
						return nil, &InheritedAwarenessError{OriginID: x.OriginID}
					}
				}
				return nil, ErrBadAwarenessOp
			}
		}
		out = append(out, op)
	}
	return out, nil
}

// applyAwarenessOps changes the memory's direct rows on its own job, by
// exact (target, kind, person): a removal deletes that row; an addition
// writes it (once) and takes away the same person's row of the other side
// on that target (knows against unaware and hide_from), so the added row is
// what the evaluator reads. Each op is recorded in memory_revisions.
func applyAwarenessOps(tx *sql.Tx, chat string, job int64, ops []AwarenessOp) error {
	for _, op := range ops {
		if op.Op == "remove" {
			res, err := tx.Exec(`DELETE FROM awareness WHERE job_id=? AND session_key=? AND target=? AND kind=? AND BINARY who=?`, job, chat, op.Target, op.Kind, op.PersonID)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				if err == nil {
					err = ErrBadAwarenessOp // changed meanwhile
				}
				return err
			}
		} else if err := setAwarenessRow(tx, chat, job, op); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO memory_revisions(job_id,parent_job,operation) SELECT job_id,parent_job,? FROM gen_jobs WHERE job_id=?`, "awareness_"+op.Op, job); err != nil {
			return err
		}
	}
	return nil
}

// awarenessOpposite: an added row takes away the same person's rows of the
// other side on its target.
var awarenessOpposite = map[string][]string{"knows": {"unaware", "hide_from"}, "allow_to": {"hide_from"}, "unaware": {"knows"}, "hide_from": {"knows", "allow_to"}}

// setAwarenessRow applies one op to a job's rows by exact (target, kind,
// person): a removal deletes the row (none: nothing), an addition takes
// away the opposite rows and writes the row once. The opposite rows taken
// away are the person's under every name the user merged into one with
// theirs (1.11): a row kept under a merged-away name is read as the same
// person, so it would otherwise outlive the edit.
func setAwarenessRow(tx *sql.Tx, chat string, job int64, op AwarenessOp) error {
	switch op.Op {
	case "remove":
		_, err := tx.Exec(`DELETE FROM awareness WHERE job_id=? AND session_key=? AND target=? AND kind=? AND BINARY who=?`, job, chat, op.Target, op.Kind, op.PersonID)
		return err
	case "add":
		same, err := samePersonIDs(tx, op.PersonID)
		if err != nil {
			return err
		}
		for _, kind := range awarenessOpposite[op.Kind] {
			for _, who := range same {
				if _, err := tx.Exec(`DELETE FROM awareness WHERE job_id=? AND session_key=? AND target=? AND kind=? AND BINARY who=?`, job, chat, op.Target, kind, who); err != nil {
					return err
				}
			}
		}
		_, err = tx.Exec(`INSERT INTO awareness (session_key, job_id, target, kind, who, via, from_who, extent, part, ref, q)
		 SELECT ?,?,?,?,?,'','','','','','' WHERE NOT EXISTS (SELECT 1 FROM awareness WHERE job_id=? AND session_key=? AND target=? AND kind=? AND BINARY who=?)`,
			chat, job, op.Target, op.Kind, op.PersonID, job, chat, op.Target, op.Kind, op.PersonID)
		return err
	}
	return nil
}

// samePersonIDs is a person id with every name id the user's name merges
// make one with it (its canonical name and the names merged into that),
// the person's own id first.
func samePersonIDs(tx *sql.Tx, who string) ([]string, error) {
	r, err := userNameResolver(tx)
	if err != nil {
		return nil, err
	}
	canon := canonicalBodyID(who, r.ids)
	out := []string{who}
	if canon != who {
		out = append(out, canon)
	}
	var merged []string
	for alias, keep := range r.ids {
		if keep == canon && alias != who && alias != canon {
			merged = append(merged, alias)
		}
	}
	slices.Sort(merged)
	return append(out, merged...), nil
}

// awarenessOnMemory applies the ops on the memory itself (target id) to its
// stored detail, so the detail reads as its rows do.
func awarenessOnMemory(m *memory.Memory, id string, ops []AwarenessOp) {
	drop := func(list memory.Who, who string) memory.Who {
		return slices.DeleteFunc(list, func(w string) bool { return w == who })
	}
	opposite := awarenessOpposite
	set := func(kind, who string, on bool) {
		switch kind {
		case "knows":
			m.Knows = slices.DeleteFunc(m.Knows, func(k memory.Knows) bool { return k.Who == who })
			if on {
				m.Knows = append(m.Knows, memory.Knows{Who: who})
			}
		case "unaware":
			m.Unaware = drop(m.Unaware, who)
			if on {
				m.Unaware = append(m.Unaware, who)
			}
		case "hide_from":
			m.HideFrom = drop(m.HideFrom, who)
			if on {
				m.HideFrom = append(m.HideFrom, who)
			}
		case "allow_to":
			m.AllowTo = drop(m.AllowTo, who)
			if on {
				m.AllowTo = append(m.AllowTo, who)
			}
		}
	}
	for _, op := range ops {
		if op.Target != id {
			continue
		}
		if op.Op == "remove" {
			set(op.Kind, op.PersonID, false)
			continue
		}
		for _, kind := range opposite[op.Kind] {
			set(kind, op.PersonID, false)
		}
		if op.Kind == "knows" && slices.ContainsFunc(m.Knows, func(k memory.Knows) bool { return k.Who == op.PersonID }) {
			continue // a stored knows keeps its details
		}
		set(op.Kind, op.PersonID, true)
	}
}

// EditMemoryAwareness is EditMemoryPatch with awareness ops (1.10), in one
// transaction: the body, importance and patch as before (absent = kept),
// then the ops on the memory's direct rows. The ops are persisted on the
// memory's mark (recordManualAwareness); only a change of its content marks
// it edited. A remake writes the record's awareness again as the new output
// gives it (a grant it retracts is gone) and replays the ops over it
// (saveGeneration): a person added stays, one removed is not written back,
// an edited body is kept. Inherited boundaries are never changed. No op:
// EditMemoryPatch. scope is the chat's read scope.
func (d *DB) EditMemoryAwareness(chat, id string, body *string, imp *float64, patch MemoryPatch, ops []AwarenessOp, scope []memory.ScopedTurn) (bool, error) {
	if len(ops) == 0 {
		return d.EditMemoryPatch(chat, id, body, imp, patch)
	}
	// M01 and M1 are one record, and so are their targets (M-54)
	id = canonicalRecordID(id)
	ops = slices.Clone(ops)
	for i := range ops {
		if ops[i].Target != "" {
			ops[i].Target = canonicalRecordID(ops[i].Target)
		}
	}
	if _, err := d.MemoryEditLocator(chat, id); err != nil {
		return false, err
	}
	view, err := d.MemoryAwarenessEdit(chat, id, scope)
	if err != nil {
		return false, err
	}
	n, _ := detailID(id, 'M')
	var detail string
	if err := d.sql.QueryRow(`SELECT detail FROM memories WHERE id=?`, n).Scan(&detail); err != nil {
		return false, err
	}
	var m memory.Memory
	if err := json.Unmarshal([]byte(detail), &m); err != nil {
		return false, err
	}
	checked, err := checkAwarenessOps(id, view, memoryRefs(id, m), ops)
	if err != nil {
		return false, err
	}
	return againOnConflict(func() (bool, error) { return d.editMemoryPatchOps(chat, id, body, imp, patch, checked) })
}

// MemoryCounts counts the memories of a chat's turns (memory.Own), by turn
// place from 1, choosing each turn's job as delivery does (turnJobs); a
// turn turned off has none. The chat's and its ancestors' done jobs are read
// in one query and the memories counted in another, so a long chat's map
// does not read the memories themselves.
func (d *DB) MemoryCounts(turns []memory.ScopedTurn) (map[int]int, error) {
	sessions := map[string]bool{}
	for _, t := range turns {
		sessions[t.Source.Session], sessions[t.OwnSource().Session] = true, true
	}
	if len(sessions) == 0 {
		return map[int]int{}, nil
	}
	var args []any
	for s := range sessions {
		args = append(args, s)
	}
	type key struct {
		session string
		turn    int
		source  string
	}
	done := map[key]int64{}
	for part := range slices.Chunk(args, inBatch) {
		in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ")"
		err := d.each(`SELECT job_id, session_key, turn_id, source_key FROM gen_jobs WHERE state='done' AND session_key IN `+in, part, func(rows *sql.Rows) error {
			var j int64
			var k key
			if err := rows.Scan(&j, &k.session, &k.turn, &k.source); err != nil {
				return err
			}
			done[k] = j
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	turnOf := map[int64]int{}
	var jobs []int64
	for i, t := range turns {
		if t.Off {
			continue
		}
		j, ok := done[key{t.Source.Session, t.Source.Turn, t.Source.Key()}]
		if !ok && t.Inherited {
			own := t.OwnSource()
			j, ok = done[key{own.Session, own.Turn, own.Key()}]
		}
		if ok {
			turnOf[j] = i + 1
			jobs = append(jobs, j)
		}
	}
	out := map[int]int{}
	if len(jobs) == 0 {
		return out, nil
	}
	err := inJobChunks(jobs, func(in string, args []any) error {
		return d.each(`SELECT job_id, COUNT(*) FROM memories WHERE job_id IN `+in+` GROUP BY job_id`, args, func(rows *sql.Rows) error {
			var j int64
			var n int
			if err := rows.Scan(&j, &n); err != nil {
				return err
			}
			out[turnOf[j]] += n
			return nil
		})
	})
	return out, err
}
