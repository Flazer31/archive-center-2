package store

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"

	"archivecenter2/goservice/internal/memory"
)

type EpistemicStatus string

const (
	Known           EpistemicStatus = "Known"
	PartialOrGuess  EpistemicStatus = "PartialOrGuess"
	HiddenOrUnaware EpistemicStatus = "HiddenOrUnaware"
	PublicDefault   EpistemicStatus = "PublicDefault"
)

// MigrationVectors separates backup inventory, compatible cache entries and
// actual active-memory reuse. A cache entry alone is not a reused memory.
type MigrationVectors struct{ Original, Compatible, Reused, ManualRebuild int }

func (d *DB) MigrationVectorCounts() (MigrationVectors, error) {
	var out MigrationVectors
	rows, e := d.sql.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE()`)
	if e != nil {
		return out, e
	}
	var tables []string
	backups := map[string]bool{}
	for rows.Next() {
		var n string
		if e = rows.Scan(&n); e != nil {
			rows.Close()
			return out, e
		}
		if vector16.MatchString(n) {
			tables = append(tables, n)
		}
		if strings.HasPrefix(n, "ac16bak_") && vector16.MatchString(strings.TrimPrefix(n, "ac16bak_")) {
			backups[strings.TrimPrefix(n, "ac16bak_")] = true
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	live, e := d.liveMemoryHashes16()
	if e != nil {
		return out, e
	}
	covered := map[string]bool{}
	for _, n := range tables {
		var dim, total int
		fmt.Sscanf(n, "embedding_vectors_%d", &dim)
		if backups[n] {
			if e = d.sql.QueryRow("SELECT COUNT(*) FROM " + quote16("ac16bak_"+n)).Scan(&total); e != nil {
				return out, e
			}
		}
		compatible := fmt.Sprintf("SELECT v.text_hash FROM %s v JOIN embedding_models em ON em.space_key=v.space_key AND em.dim=%d WHERE OCTET_LENGTH(v.`vector`)=%d AND v.text_hash REGEXP '^[0-9a-f]{64}$'", quote16(n), dim, dim*4)
		e = d.each(compatible, nil, func(rows *sql.Rows) error {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			out.Compatible++
			covered[h] = true
			if live[h] > 0 {
				out.Reused++
			}
			return nil
		})
		if e != nil {
			return out, e
		}
		out.Original += total
	}
	for n := range backups {
		found := false
		for _, table := range tables {
			found = found || n == table
		}
		if !found {
			var total int
			if e = d.sql.QueryRow("SELECT COUNT(*) FROM " + quote16("ac16bak_"+n)).Scan(&total); e != nil {
				return out, e
			}
			out.Original += total
		}
	}
	for h, n := range live {
		if !covered[h] {
			out.ManualRebuild += n
		}
	}
	return out, nil
}

// liveMemoryHashes16 counts the doc hashes of the memories the chats read now:
// the done job of each active turn's current source, as jobsForSources selects
// it. Superseded rerolls and retired remakes keep their own source keys and are
// excluded. A job of a chat with no stored session falls back to "not remade".
func (d *DB) liveMemoryHashes16() (map[string]int, error) {
	var sessions []string
	if err := d.each(`SELECT DISTINCT session_key FROM gen_jobs WHERE state='done'`, nil, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		sessions = append(sessions, s)
		return nil
	}); err != nil {
		return nil, err
	}
	var jobs []int64
	var unknown []any
	for _, key := range sessions {
		s, ok, err := d.LoadSession(key)
		if err != nil {
			return nil, err
		}
		if !ok {
			unknown = append(unknown, key)
			continue
		}
		var sources []memory.Source
		for _, t := range s.ActiveTurns() {
			sources = append(sources, memory.SourceOf(s.Key, t))
		}
		ids, err := d.jobsForSources(sources)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if id != 0 {
				jobs = append(jobs, id)
			}
		}
	}
	out := map[string]int{}
	add := func(rows *sql.Rows) error {
		var h string
		if err := rows.Scan(&h); err != nil {
			return err
		}
		out[h]++
		return nil
	}
	for start := 0; start < len(jobs); start += 500 {
		in, args := inJobs(jobs[start:min(start+500, len(jobs))])
		if err := d.each(`SELECT COALESCE(doc_hash,'') FROM memories WHERE job_id IN `+in, args, add); err != nil {
			return nil, err
		}
	}
	for start := 0; start < len(unknown); start += 500 {
		part := unknown[start:min(start+500, len(unknown))]
		in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ")"
		if err := d.each(`SELECT COALESCE(m.doc_hash,'') FROM memories m JOIN gen_jobs g ON g.job_id=m.job_id WHERE g.state='done' AND g.source_key NOT LIKE 'remade:%' AND g.session_key IN `+in, part, add); err != nil {
			return nil, err
		}
	}
	return out, nil
}

var vector16 = regexp.MustCompile(`^embedding_vectors_[0-9]+$`)

// RecordAwareness describes one person's knowledge and the line's delivery
// classification. Unresolved contains the effective boundaries for all people.
// Secret includes historical annotations; SecretLane says which budget pays.
type RecordAwareness struct {
	Status     EpistemicStatus
	Unresolved []memory.KnownAwareness
	Secret     bool
	SecretLane bool
}

// PersonKnowsRecord reads the supplied placement using Deliver's awareness rules.
func (b *AwarenessBook) PersonKnowsRecord(person, record string, placement AwarenessPlacement) RecordAwareness {
	line := b.resolveRecordAwareness(record, placement)
	result := RecordAwareness{Status: PublicDefault, Secret: line.shownSecret, SecretLane: line.secretLane}
	who := b.whoKey(person)
	turns := fullKnowledgeTurns(line.rows, b.whoKey)
	for _, a := range line.rows {
		key := b.whoKey(a.Who)
		if isAwarenessBoundary(a) && !resolvesBoundary(turns, a.Target, key, a) {
			result.Unresolved = append(result.Unresolved, a)
			if key == who {
				result.Status = HiddenOrUnaware
			}
		}
	}
	if result.Status != HiddenOrUnaware {
		for _, ref := range b.refs(record) {
			for _, a := range b.aware[ref] {
				if a.Kind != "knows" || b.whoKey(a.Who) != who {
					continue
				}
				if IsFullKnowledge(a) {
					result.Status = Known
				} else if result.Status == PublicDefault {
					result.Status = PartialOrGuess
				}
			}
		}
	}
	return result
}

// secretObjectProtection carries unresolved audience boundaries between facts
// about a known non-person entity and records from the same job that mention it.
// An owner's view may also inherit a boundary from a fact or a body event.
func secretObjectProtection(k memory.Known, aware map[string][]memory.KnownAwareness) func(*memory.KnownMemory, []memory.KnownAwareness, bool) ([]memory.KnownAwareness, bool) {
	names := awarenessNames(k)
	publicIDs := awarenessPublicIDs(k, aware, names)
	protect := secretObjectProtectionWithKey(k, aware, awarenessWhoKey(names, publicIDs), publicIDs)
	return func(m *memory.KnownMemory, rows []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
		return protect(m, m.Job, rows, secret)
	}
}

func secretObjectProtectionWithKey(k memory.Known, aware map[string][]memory.KnownAwareness, whoKey func(string) string, publicIDs map[string]string) objectProtector {
	protect := secretObjectProtectionWithOrigins(k, aware, whoKey, publicIDs)
	return func(m *memory.KnownMemory, sourceJob int64, own []memory.KnownAwareness, secret bool) ([]memory.KnownAwareness, bool) {
		return protect(m, sourceJob, own, secret, nil)
	}
}

func inheritWasProtection(id string, own []memory.KnownAwareness, isSecret bool, byID map[string]*memory.KnownMemory, aware map[string][]memory.KnownAwareness) ([]memory.KnownAwareness, bool) {
	var k memory.Known
	for _, m := range byID {
		k.Memories = append(k.Memories, *m)
	}
	for _, rows := range aware {
		k.Awareness = append(k.Awareness, rows...)
	}
	was := NewAwarenessBook(k).newEval(awarenessPath{id: true}).protectWas(id, own)
	return append(own, was...), isSecret || len(was) > 0
}

// contradictionOrder changes only the indices used to build transport
// blocks. Candidate order, line contents and budget charges stay frozen.
func contradictionOrder(records []renderedRecord, links []memory.KnownLink, secret map[string]bool, lines []string, labels []boundaryLabel) []int {
	order, _ := contradictionTransportOrder(records, links, secret, lines, labels)
	return order
}

// enteringFirst puts first, in rank order, the current facts (not a
// completing fact) about a name the input gives that is missing from at
// least one turn of the request's window, so the dialog does not keep
// carrying its state (1.1 B1). With a long window this reads close to "a
// name the input gives". Names the chat records as the same are one. Only
// the order changes; the ceilings decide what is delivered as before; with
// no window turn nothing moves.
func enteringFirst(order []candidate, k memory.Known, window []memory.ScopedTurn, input string, parent map[string]string) []candidate {
	texts := make([]string, 0, len(window))
	for _, t := range window {
		texts = append(texts, memory.TurnText(t.Source))
	}
	return enteringFirstWithTexts(order, k, texts, input, parent)
}

// sceneDay is the calendar day of the scene a request is in: the date of the
// latest turn of the chat's own scope (past turns of an attached chat never
// count) that names one day, read from the turn's date variables or, when a
// later turn has a recorded date (carried over, or read by the critic), from
// that. Only turn dates are read, never a record's own time, so a private
// record's day does not become the scene's clock. Zero when none names one.
func sceneDay(scope []memory.ScopedTurn, past int, k memory.Known) time.Time {
	made := make(map[int]string, len(k.Memories))
	for _, m := range k.Memories {
		made[m.Turn-1] = m.Date
	}
	return sceneDayFromJobs(scope, past, made)
}

// Use the canonical job dates, including made turns with no memory rows.
func sceneDayFromJobs(scope []memory.ScopedTurn, past int, made map[int]string) time.Time {
	return sceneClockFromJobs(scope, past, made).day
}

func deliveryLine(m memory.KnownMemory, names map[string]string, basis string, aware []memory.KnownAwareness) string {
	return deliveryLineOn(time.Time{}, m, names, basis, aware)
}

func deliveryDocRecord(today time.Time, m memory.KnownMemory, names map[string]string, english bool) (string, memory.KnownMemory) {
	return deliveryDocRecordWith(today, m, names, nil, english)
}

func deliveryLineOn(today time.Time, m memory.KnownMemory, names map[string]string, basis string, aware []memory.KnownAwareness, locale ...bool) string {
	english := len(locale) > 0 && locale[0]
	return deliveryLineWith(today, m, names, nil, basis, aware, english)
}

// documentWords adds each calendar token once, including the turn's date
// and relative times resolved against it at their original precision.
func (l *lexicon) documentWords(m memory.Memory, dates ...string) []memory.IndexEntry {
	return l.withCalendar(memory.MemoryWords(m), m.Time, dates...)
}

func (l *lexicon) withCalendar(ws []memory.IndexEntry, recordTime string, dates ...string) []memory.IndexEntry {
	if !l.dates {
		return ws
	}
	ws = ws[:len(ws):len(ws)] // date additions leave the base projection intact
	seen := map[string]bool{}
	for _, w := range ws {
		seen[w.Value] = true
	}
	addDateWord := func(w string) {
		if !seen[w] {
			ws = append(ws, memory.IndexEntry{Field: "date", Value: w})
			seen[w] = true
		}
	}
	addCalendarWords(recordTime, dates, addDateWord)
	return ws
}

// bm25 is a record's sparse word score against the said words (BM25, k1 1.2,
// b 0.75): a word few records hold counts more than a common one.
func (l *lexicon) bm25(m *memory.Memory, dates ...string) float64 {
	if l == nil || len(l.words) == 0 || l.avgLen == 0 {
		return 0
	}
	return l.scoreWords(l.calendarValues(memory.MemoryWordValues(*m), m.Time, dates...))
}

// generalOrder is the general lane's order: one current fact for each
// entity the input names, then the kinds in turn. Its records are those
// Select found (by words, the open scene and links) and the current
// records an anchor reaches (a fact current as CurrentFacts reads it); it
// leaves out what is replaced, held, in the request, a link, or a line
// secretLine says is shown as a secret (the secret lane keeps those).
// similar gives each record's similarity to the input (none when the
// request has no input vector) and, from the same read, the sum and count
// of their unit vectors.
func generalOrder(k memory.Known, place map[int64]int, scope []memory.ScopedTurn, cut, n int, input string,
	sup map[string]bool, holds map[string]string, selected, current map[string]bool, secretLine func(*memory.KnownMemory) bool,
	similar func(ids []string) (map[string]float64, []float64, int, error)) ([]candidate, map[string]int, map[string]string, map[string]float64, unitSum, sceneAnchors, error) {
	return generalOrderNear(k, place, scope, cut, n, input, sup, holds, selected, current, secretLine, similar, generalOptions{publicLinks: k.Links})
}

// The caller supplies one target's stored rows before display deduplication.
// Date only states for which this person's earlier ignorance and later
// knowledge are both recorded. Keep the instruction to hide it independent.
func knowledgeBoundary(aware []memory.KnownAwareness, names map[string]string, whoKey func(string) string) boundaryLabel {
	return knowledgeBoundarySep(aware, names, whoKey, " | ")
}

// sceneContrast centers each score on the other unit vectors in the corpus.
// Two streamed passes avoid retaining a dimension-sized vector per memory.
// Missing vectors have no score and keep the baseline delivery decision.
func (d *DB) sceneContrast(k memory.Known, req DeliveryRequest) (map[string]float64, error) {
	ids := make([]string, len(k.Memories))
	for i, m := range k.Memories {
		ids[i] = m.ID
	}
	return d.sceneContrastIDs(ids, req)
}
