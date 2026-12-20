package store

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"archivecenter2/goservice/internal/memory"
)

// The general lane's order (1.2). The single rank (similarity to the input
// and to the latest turn plus recency, summed as places) let the long event
// lines of recent turns fill the 2,000 chars and pushed older memories the
// scene needed past the ceiling. The general lane now starts from the
// scene's anchors (and Select's candidates). With query similarities the
// lanes compete after scene priorities and one diversity pass. Without
// similarities the lanes take turns. Ranking uses a weak recency
// (Archive Center 1: halves every 32 turns, never below 0.2). What no
// anchor reaches is not delivered; the ceiling only cuts. The secret lane
// keeps the single rank (measured 2026-11-15: anchored secrets filled the
// secret lane with unneeded ones).

// Kinds taken in turn. The order of one round takes current facts about
// people and things twice (on the 21 stored scenes they carried the most
// needed text per char, events the least).
const (
	laneFact  = 3 // a current fact of a person, thing or group
	laneOpen  = 5 // an open obligation, question or risk, or shared goal
	laneEvent = 2
	laneView  = 6
	laneRule  = 4 // a world rule
)

var generalRound = []int{laneFact, laneFact, laneOpen, laneEvent, laneView, laneRule}

// SkipStalledLaneHead lets relevant records behind an ineligible lane head compete.
var SkipStalledLaneHead = true

var openModes = map[string]bool{"의무": true, "공동 목표": true, "질문·위험": true}

// sceneAnchors are where the general lane starts: the entities the input or
// the latest shown turn names, the people seen in the shown turns, the
// latest shown place and the places its name lies in, and for an entity the
// input or latest turn names but the shown turns do not show, the last run
// of turns it was seen in.
type sceneAnchors struct {
	resolve   func(string, int) string   // stored reference at its record's turn
	kind      map[string]string          // entity -> person, place, thing, group
	names     map[string]string          // entity ID -> trimmed name
	inside    map[string]map[string]bool // place -> places named inside it (itself too)
	called    map[string]bool
	inputs    []string            // entities the input names, in id order
	entering  map[string]bool     // at least one shown turn omits the name (input facts)
	absent    map[string][]string // no shown turn names the entity (general records)
	roster    map[string]bool
	here      map[string]bool
	returning map[string]bool
	segment   map[string]map[int]bool // returning entity -> scope places of its last run
	entities  map[string]map[string]bool
	said      []string // the input and the latest shown turn's text
	// saidWords exclude person/group names. Input words and rare words of
	// the latest shown turn can connect a record beyond a person's name.
	saidWords map[string]bool
	lex       *lexicon
}

// lexicon is the chat's sparse word statistics, read once per delivery from
// the records already in memory (no SQL): how many records hold each word,
// their average length in words, and the words said (the input's, and the
// latest shown turn's rarer ones; never a person's or group's name).
type lexicon struct {
	df       map[string]int
	docs     int
	avgLen   float64
	words    map[string]bool
	dates    bool // date tokens only affect month/year queries
	base     map[string][]string
	calendar map[string][]string
	scores   map[string]float64
}

var lexCalendar = regexp.MustCompile(`\b(\d{4})[-/](\d{2})(?:[-/](\d{2}))?\b`)

func dateQueryWord(w string) bool {
	w = strings.ToLower(w)
	if bareCalendarYear(w) {
		return true
	}
	if len(w) == 7 && lexCalendar.MatchString(w) {
		return true
	}
	for m := time.January; m <= time.December; m++ {
		name := strings.ToLower(m.String())
		if w == name || w == name[:3] || w == strconv.Itoa(int(m))+"월" {
			return true
		}
	}
	return false
}

func bareCalendarYear(w string) bool {
	if len(w) != 4 {
		return false
	}
	for _, c := range w {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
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

func addCalendarWords(recordTime string, dates []string, addDateWord func(string)) {
	turnDates := strings.Join(dates, "; ")
	texts := []string{turnDates, recordTime}
	addMonth := func(day time.Time) {
		name := strings.ToLower(day.Month().String())
		for _, w := range []string{day.Format("2006"), day.Format("2006-01"), name, name[:3], strconv.Itoa(int(day.Month())) + "월"} {
			addDateWord(w)
		}
	}
	if strings.TrimSpace(recordTime) != "" {
		if turnDay, ok := turnCalendar(turnDates); ok {
			if start, end, ok := memory.RelativeCalendarBounds(recordTime, turnDay); ok {
				if d, ok := memory.RelativeDay(recordTime, turnDay); ok && len(memory.DayText(d)) == 4 && d.Year() >= 1000 {
					addDateWord(memory.DayText(d))
				} else {
					month := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, start.Location())
					for i := 0; i < 13 && !month.After(end); i++ {
						if month.Year() >= 1000 && month.Year() <= 9999 {
							addMonth(month)
						}
						month = month.AddDate(0, 1, 0)
					}
				}
			}
		}
	}
	for _, text := range texts {
		for _, match := range lexCalendar.FindAllStringSubmatch(text, -1) {
			y, _ := strconv.Atoi(match[1])
			mo, _ := strconv.Atoi(match[2])
			d := 1
			if match[3] != "" {
				d, _ = strconv.Atoi(match[3])
			}
			day := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
			if day.Year() != y || int(day.Month()) != mo || day.Day() != d {
				continue
			}
			addMonth(day)
		}
	}
}

func newLexicon(k memory.Known, input, last string) *lexicon {
	l := &lexicon{docs: len(k.Memories), words: map[string]bool{},
		base: make(map[string][]string, len(k.Memories)), scores: map[string]float64{}}
	// Stored IDs are unique within a delivery. A synthetic corpus with
	// repeated IDs uses per-record tokenization instead of sharing words.
	for _, m := range k.Memories {
		if _, exists := l.base[m.ID]; exists {
			l.base = nil
			break
		}
		l.base[m.ID] = memory.MemoryWordValues(m.Memory)
	}
	var peopleNames []string
	for _, nm := range k.Names {
		if nm.Type == "person" || nm.Type == "group" {
			peopleNames = append(peopleNames, nm.Name)
		}
	}
	count := func() {
		// Count records, not field occurrences: repeating a word in one
		// memory must not make it common across the corpus.
		l.df = map[string]int{}
		total := 0
		seen := map[string]int{}
		for i, m := range k.Memories {
			ws := l.wordsOf(&m)
			total += len(ws)
			for _, word := range ws {
				if seen[word] != i+1 {
					l.df[word]++
					seen[word] = i + 1
				}
			}
		}
		if l.docs > 0 {
			l.avgLen = float64(total) / float64(l.docs)
		}
	}
	count()
	for i, text := range []string{input, last} {
		words := memory.Words(text)
		// Words splits numeric dates at separators; retain their year-month
		// token as well so a specific month can reach the calendar index.
		addCalendarWords(text, nil, func(w string) {
			if len(w) == 7 && lexCalendar.MatchString(w) {
				words = append(words, w)
			}
		})
		for _, w := range words {
			if !slices.ContainsFunc(peopleNames, func(nm string) bool { return nm != "" && (strings.Contains(w, nm) || strings.Contains(nm, w)) }) &&
				(i == 0 || l.df[w]*10 <= l.docs*3) {
				if dateQueryWord(w) {
					w = strings.ToLower(w)
				}
				l.words[w] = true
			}
		}
	}
	for w := range l.words {
		if dateQueryWord(w) {
			l.dates = true
			if l.base != nil {
				l.calendar = make(map[string][]string, len(l.base))
				for _, m := range k.Memories {
					l.calendar[m.ID] = l.calendarValues(l.base[m.ID], m.Time, m.Date)
				}
			}
			count()
			break
		}
	}
	return l
}

func (l *lexicon) baseWords(m *memory.KnownMemory) []string {
	if ws, ok := l.base[m.ID]; ok {
		return ws
	}
	return memory.MemoryWordValues(m.Memory)
}

func (l *lexicon) wordsOf(m *memory.KnownMemory) []string {
	if ws, ok := l.calendar[m.ID]; ok {
		return ws
	}
	return l.calendarValues(l.baseWords(m), m.Time, m.Date)
}

func (l *lexicon) calendarValues(words []string, recordTime string, dates ...string) []string {
	if !l.dates {
		return words
	}
	words = words[:len(words):len(words)]
	seen := make(map[string]bool, len(words))
	for _, word := range words {
		seen[word] = true
	}
	addCalendarWords(recordTime, dates, func(word string) {
		if !seen[word] {
			words = append(words, word)
			seen[word] = true
		}
	})
	return words
}

// bm25 is a record's sparse word score against the said words (BM25, k1 1.2,
// b 0.75): a word few records hold counts more than a common one.
func (l *lexicon) bm25(m *memory.Memory, dates ...string) float64 {
	if l == nil || len(l.words) == 0 || l.avgLen == 0 {
		return 0
	}
	return l.scoreWords(l.calendarValues(memory.MemoryWordValues(*m), m.Time, dates...))
}

func (l *lexicon) scoreWords(ws []string) float64 {
	const k1, b = 1.2, 0.75
	tf := map[string]int{}
	for _, w := range ws {
		if l.words[w] {
			tf[w]++
		}
	}
	var s float64
	norm := k1 * (1 - b + b*float64(len(ws))/l.avgLen)
	words := make([]string, 0, len(tf))
	for w := range tf {
		words = append(words, w)
	}
	sort.Strings(words)
	for _, w := range words {
		f := tf[w]
		df := float64(l.df[w])
		idf := math.Log(1 + (float64(l.docs)-df+0.5)/(df+0.5))
		s += idf * float64(f) * (k1 + 1) / (float64(f) + norm)
	}
	return s
}

// rrfK is reciprocal rank fusion's usual constant.
const rrfK = 60

// rrfBaseWeight and rrfLexWeight weigh the lane's own order and the sparse
// word rank. With equal weights a record with no shared word at rank 1
// (1/61) fell behind one at rank 60 sharing a word (1/120+1/61); the word
// rank only breaks near ties (rank 60 plus word rank 1 reaches at most
// 1/120+0.25/61 < 1/61).
const (
	rrfBaseWeight = 1.0
	rrfLexWeight  = 0.25
)

// rrfFuse sums weight/(rrfK+rank) over the base order and the sparse word
// rank (base weighted rrfBaseWeight, lexical rrfLexWeight). A ranking is
// scores, higher first; equal scores share a rank (1, 1, 3).
func rrfFuse(base, lexical map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for _, w := range []struct {
		r      map[string]float64
		weight float64
	}{{base, rrfBaseWeight}, {lexical, rrfLexWeight}} {
		r := w.r
		ids := make([]string, 0, len(r))
		for id := range r {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(x, y int) bool { return r[ids[x]] > r[ids[y]] })
		rank := 0
		for i, id := range ids {
			if i == 0 || r[id] != r[ids[i-1]] {
				rank = i + 1
			}
			out[id] += w.weight / float64(rrfK+rank)
		}
	}
	return out
}

// lexical gives the records with a positive sparse word score, or nil.
func (l *lexicon) lexical(cs []candidate) map[string]float64 {
	if l == nil || len(l.words) == 0 || l.avgLen == 0 {
		return nil
	}
	var out map[string]float64
	for _, c := range cs {
		s, scored := l.scores[c.id]
		if !scored {
			s = l.scoreWords(l.wordsOf(c.mem))
			if _, known := l.base[c.id]; known {
				l.scores[c.id] = s
			}
		}
		if s > 0 {
			if out == nil {
				out = map[string]float64{}
			}
			out[c.id] = s
		}
	}
	return out
}

func newSceneAnchors(k memory.Known, place map[int64]int, scope []memory.ScopedTurn, cut, n int, input string, lex *lexicon, texts []string) sceneAnchors {
	a := sceneAnchors{kind: map[string]string{}, names: map[string]string{}, inside: map[string]map[string]bool{}, called: map[string]bool{},
		roster: map[string]bool{}, here: map[string]bool{}, returning: map[string]bool{},
		segment: map[string]map[int]bool{}, entities: map[string]map[string]bool{}}
	same := map[string]string{}
	for _, nm := range k.Names {
		same[nm.ID] = nm.ID
		a.kind[nm.ID] = nm.Type
		a.names[nm.ID] = strings.TrimSpace(nm.Name)
	}
	root := func(id string) string {
		r := id
		for same[r] != r {
			r = same[r]
		}
		return r
	}
	for _, r := range k.Relations {
		_, x := same[r.Name]
		_, y := same[r.SameAs]
		if x && y {
			same[root(r.Name)] = root(r.SameAs)
		}
	}
	names := map[string][]string{}
	byName := map[string][]*memory.KnownName{}
	for i := range k.Names {
		nm := &k.Names[i]
		if nm.Name != "" {
			x := root(nm.ID)
			names[x] = append(names[x], nm.Name)
			// Alias endpoints hydrated from outside this scope have no registration turn.
			if nm.Turn > 0 {
				byName[nm.Name] = append(byName[nm.Name], nm)
			}
		}
	}
	a.resolve = func(ref string, turn int) string {
		if _, ok := same[ref]; ok {
			return root(ref)
		}
		match := ""
		for _, nm := range byName[ref] {
			if nm.Turn > turn {
				continue
			}
			x := root(nm.ID)
			if match != "" && match != x {
				return ref
			}
			match = x
		}
		if match != "" {
			return match
		}
		return ref
	}
	for p := range names {
		if a.kind[p] != "place" {
			continue
		}
		a.inside[p] = map[string]bool{p: true}
		for q, qs := range names {
			if q == p || a.kind[q] != "place" {
				continue
			}
			for _, pn := range names[p] {
				for _, qn := range qs {
					if pn != qn && strings.Contains(qn, pn) {
						a.inside[p][q] = true
					}
				}
			}
		}
	}
	appear := map[string]map[int]bool{}
	for i := range k.Memories {
		m := &k.Memories[i]
		e := a.entitiesOf(m)
		a.entities[m.ID] = e
		p, ok := place[m.Job]
		if !ok {
			continue
		}
		for x := range e {
			if appear[x] == nil {
				appear[x] = map[int]bool{}
			}
			appear[x][p] = true
		}
	}
	appears := func(x string, p int) bool {
		if appear[x][p] {
			return true
		}
		for q := range a.inside[x] {
			if appear[q][p] {
				return true
			}
		}
		return false
	}
	last := ""
	if n > 0 && n-1 >= cut {
		if texts == nil {
			last = memory.TurnText(scope[n-1].Source)
		} else {
			last = texts[len(texts)-1]
		}
	}
	a.said = []string{input, last}
	if lex == nil {
		lex = newLexicon(k, input, last)
	}
	a.lex = lex
	a.saidWords = lex.words
	for x, ns := range names {
		for _, nm := range ns {
			if mentions(input, nm) {
				a.called[x] = true
				a.inputs = append(a.inputs, x)
				break
			}
		}
		if !a.called[x] && last != "" {
			for _, nm := range ns {
				if mentions(last, nm) {
					a.called[x] = true
					break
				}
			}
		}
	}
	// entities the input names that a shown turn's text does not name (their
	// facts come first, as 1.1's enteringFirst puts them first)
	if texts == nil {
		for p := cut; p < n; p++ {
			texts = append(texts, memory.TurnText(scope[p].Source))
		}
	}
	a.entering = map[string]bool{}
	a.absent = map[string][]string{}
	for _, x := range a.inputs {
		seen := false
		for _, text := range texts {
			if slices.ContainsFunc(names[x], func(name string) bool { return mentions(text, name) }) {
				seen = true
			} else {
				a.entering[x] = true
			}
			if seen && a.entering[x] {
				break
			}
		}
		if !seen {
			a.absent[x] = names[x]
		}
	}
	sort.Strings(a.inputs)
	for x := range appear {
		if t := a.kind[x]; t != "person" && t != "group" {
			continue
		}
		for p := cut; p < n; p++ {
			if appear[x][p] {
				a.roster[x] = true
			}
		}
	}
	latest := -1
	for i := range k.Memories {
		m := &k.Memories[i]
		p, ok := place[m.Job]
		if !ok || p < cut || p >= n || m.Roles == nil || len(m.Roles.Place) == 0 || p < latest {
			continue
		}
		if p > latest {
			latest, a.here = p, map[string]bool{}
		}
		for _, w := range m.Roles.Place {
			a.here[a.resolve(w, m.Turn)] = true
		}
	}
	for p := range a.inside {
		for q := range a.here {
			if a.inside[p][q] {
				a.here[p] = true
			}
		}
	}
	for x := range a.called {
		lastSeen, shown := -1, false
		for p := 0; p < n; p++ {
			if appears(x, p) {
				if p >= cut {
					shown = true
				} else {
					lastSeen = p
				}
			}
		}
		if shown || lastSeen < 0 {
			continue
		}
		a.returning[x] = true
		run := map[int]bool{}
		for p := lastSeen; p >= 0; p-- {
			if appears(x, p) {
				run[p] = true
			} else if !(p > 0 && appears(x, p-1)) {
				break
			}
		}
		a.segment[x] = run
	}
	return a
}

func (a sceneAnchors) aboutEntityIDs(about string) []string {
	if parts := compositeAbout(about, a.names); len(parts) > 0 {
		return parts
	}
	return []string{about}
}

func (a sceneAnchors) aboutHere(m *memory.KnownMemory) bool {
	return slices.ContainsFunc(a.aboutEntityIDs(m.About), func(id string) bool {
		return a.here[a.resolve(id, m.Turn)]
	})
}

// entitiesOf are the entities a record is about, owned by, addressed to or
// has in a role.
func (a sceneAnchors) entitiesOf(m *memory.KnownMemory) map[string]bool {
	e := map[string]bool{}
	add := func(id string) {
		if id != "" {
			e[a.resolve(id, m.Turn)] = true
		}
	}
	for _, id := range a.aboutEntityIDs(m.About) {
		add(id)
	}
	add(m.Owner)
	for _, w := range m.To {
		add(w)
	}
	if r := m.Roles; r != nil {
		for _, l := range [][]string{r.Actor, r.Target, r.Object, r.Place, r.Speaker, r.Listener} {
			for _, w := range l {
				add(w)
			}
		}
	}
	return e
}

// holds says whether e has x, or a place named inside x.
func (a sceneAnchors) holds(e map[string]bool, x string) bool {
	if e[x] {
		return true
	}
	for q := range a.inside[x] {
		if e[q] {
			return true
		}
	}
	return false
}

// reaches says whether an anchor reaches a record at scope place p.
func (a sceneAnchors) reaches(m *memory.KnownMemory, p int) bool {
	e := a.entities[m.ID]
	for x := range e {
		if a.called[x] || a.roster[x] {
			return true
		}
	}
	if m.Kind != "fact" {
		for x := range a.returning {
			if a.segment[x][p] && a.holds(e, x) {
				return true
			}
		}
	}
	return m.Kind == "fact" && m.Mode == "세계 규칙" && a.aboutHere(m)
}

// The end of a connection (UP10). A past event a person's name alone
// reaches (the input, the latest turn or the shown turns name someone it is
// about, and nothing else of the scene is in it) is not what the scene is
// doing: a chat's long history of one person filled the lane with that
// person's unrelated past events. Such an event is delivered only when it
// still holds (lasting) or something of the scene leads to it (generalOrder:
// a record of the scene it is linked to, or its similarity to the input).
// Facts and views are what holds now (a replaced one is never in the lane),
// open obligations among them, so a name keeps reaching them.

// byNameOnly says whether only a person's name reaches a record at scope
// place p: no entity other than a person or group the scene names, no last
// run of an entity named again (the scene it left, which it now continues),
// no world rule of the latest place, and no word of the input or the latest
// turn. A person the shown turns show reaches the whole of their past by
// name; that is what ends here.
func (a sceneAnchors) byNameOnly(m *memory.KnownMemory, p int) bool {
	if m.Kind == "fact" && m.Mode == "세계 규칙" && a.aboutHere(m) {
		return false
	}
	e := a.entities[m.ID]
	for x := range e {
		if t := a.kind[x]; a.called[x] && t != "person" && t != "group" {
			return false // a thing, place or other entity the scene names
		}
	}
	if m.Kind != "fact" {
		for x := range a.returning {
			if a.segment[x][p] && a.holds(e, x) {
				return false
			}
		}
	}
	return !a.sharesWords(m)
}

// sharesWords says whether a record shares a non-person/group word of the
// input, or a latest-turn word appearing in at most 30% of all memories.
func (a sceneAnchors) sharesWords(m *memory.KnownMemory) bool {
	if len(a.saidWords) == 0 {
		return false
	}
	for _, w := range a.lex.baseWords(m) {
		if a.saidWords[w] && !dateQueryWord(w) {
			return true
		}
	}
	for _, w := range a.lex.wordsOf(m) {
		if !a.saidWords[w] {
			continue
		}
		if bareCalendarYear(w) {
			if a.lex.df[w]*10 <= a.lex.docs*3 {
				return true
			}
		} else if a.lex.docs <= 4 || a.lex.df[w]*10 <= a.lex.docs*5 {
			return true
		}
	}
	return false
}

// lasting says whether a past event still holds: a value it set that no
// later record replaced (its result now).
func lasting(m *memory.KnownMemory, sup map[string]bool) bool {
	for i := range m.Effects {
		if !sup[m.ID+"."+strconv.Itoa(i+1)] {
			return true
		}
	}
	return false
}

// related lists the records a record is tied to, both ways: by a stored
// link (causes, condition_of, fulfills, ...), and by its fields (was, basis,
// the record it was recorded at, the records its effects name).
func related(k memory.Known) (links, fields map[string][]string) {
	links, fields = map[string][]string{}, map[string][]string{}
	tie := func(out map[string][]string, x, y string) {
		x, y = strings.SplitN(x, ".", 2)[0], strings.SplitN(y, ".", 2)[0]
		if x != "" && y != "" && x != y {
			out[x] = append(out[x], y)
			out[y] = append(out[y], x)
		}
	}
	for _, l := range k.Links {
		tie(links, l.From, l.To)
	}
	for i := range k.Memories {
		m := &k.Memories[i]
		for _, w := range m.Was {
			tie(fields, m.ID, w)
		}
		if m.Basis != nil {
			tie(fields, m.ID, m.Basis.Ref)
		}
		tie(fields, m.ID, m.At)
		for _, e := range m.Effects {
			tie(fields, m.ID, e.About)
			for _, w := range e.Was {
				tie(fields, m.ID, w)
			}
		}
	}
	return links, fields
}

// A reference for event priority and contrast comes from these structured
// fields. Facts can also name the entity in their scope or conditions.
func (a sceneAnchors) refersToAbsent(m *memory.KnownMemory) bool {
	if len(a.absent) == 0 {
		return false
	}
	match := func(ref string) bool { return a.absent[a.resolve(ref, m.Turn)] != nil }
	switch m.Kind {
	case "event":
		r := m.Roles
		return r != nil && (slices.ContainsFunc(r.Actor, match) || slices.ContainsFunc(r.Target, match) ||
			slices.ContainsFunc(r.Object, match) || slices.ContainsFunc(r.Place, match))
	case "view":
		return match(m.Owner) || slices.ContainsFunc(a.aboutEntityIDs(m.About), match)
	case "fact":
		if slices.ContainsFunc(a.aboutEntityIDs(m.About), match) || slices.ContainsFunc(m.To, match) {
			return true
		}
		if m.Scope != "" || m.Terms != "" {
			for _, names := range a.absent {
				for _, name := range names {
					if mentions(m.Scope, name) || mentions(m.Terms, name) {
						return true
					}
				}
			}
		}
	}
	return false
}

func generalLane(m *memory.KnownMemory) int {
	switch {
	case m.Kind == "event":
		return laneEvent
	case m.Kind == "view":
		return laneView
	case m.Mode == "세계 규칙":
		return laneRule
	case openModes[m.Mode]:
		return laneOpen
	}
	return laneFact
}

// recordLane is a lane record's lane: an obligation, shared goal or question
// holds the open lane only while current (CurrentFacts reads it as open).
// One a later turn closed reaches the lane only by Select's recall and then
// competes as a fact, with its terms and closing status (1.9: fulfilled
// promises filled the open slot).
func recordLane(m *memory.KnownMemory, current map[string]bool) int {
	if l := generalLane(m); l != laneOpen || current[m.ID] {
		return l
	}
	return laneFact
}

// unitSum is the sum and count of a population's unit vectors (the center
// sceneContrast takes), kept from the read that gave its similarities.
type unitSum struct {
	sum   []float64
	count int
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
	return generalOrderNear(k, place, scope, cut, n, input, sup, holds, selected, current, secretLine, similar, generalOptions{})
}

// generalOptions are generalOrder's optional inputs. nearby gives the
// similarity to the input of records no anchor reached (this chat's records
// only; none read gives an empty map); nil leaves vector entry off. lex is
// the delivery's lexicon when already read.
type generalOptions struct {
	nearby func(ids []string) map[string]float64
	lex    *lexicon
	texts  []string
	parent map[string]string // completing facts cannot enter as vector roots
}

// substantiveBaseline is UP10's comparison: the average similarity to the
// input of the pool records the scene reaches by more than a name.
func substantiveBaseline(pool []candidate, baseline map[string]bool, sim map[string]float64) (float64, int) {
	var total float64
	var count int
	for _, c := range pool {
		if v, ok := sim[c.id]; ok && baseline[c.id] {
			total += v
			count++
		}
	}
	if count == 0 {
		return 0, 0
	}
	return total / float64(count), count
}

// simBar is the similarity an outside record needs to enter.
// With a substantive baseline it is that average
// (reached: v >= avg, avg > 0). With none (a cross-language or paraphrased
// input shares no word with any record) it is the highest similarity among
// the records the lane keeps, strictly passed (v > maxKept); no kept record
// read leaves nothing to compare with. A similarity of 0 or less never
// passes.
type simBar struct {
	value  float64
	strict bool
	ok     bool
}

func (b simBar) passes(v float64) bool {
	if !b.ok || v <= 0 {
		return false
	}
	if b.strict {
		return v > b.value
	}
	return v >= b.value
}

// upTenBar gives the bar from the substantive baseline or, with none, the
// kept records' highest similarity (kept: the pool less the ending events).
func upTenBar(pool []candidate, ending map[string]bool, sim map[string]float64, avg float64, baseCount int) simBar {
	if baseCount > 0 {
		return simBar{value: avg, ok: avg > 0}
	}
	bar := simBar{strict: true}
	for _, c := range pool {
		if v, read := sim[c.id]; read && !ending[c.id] && (!bar.ok || v > bar.value) {
			bar.value, bar.ok = v, true
		}
	}
	return bar
}

func generalOrderNear(k memory.Known, place map[int64]int, scope []memory.ScopedTurn, cut, n int, input string,
	sup map[string]bool, holds map[string]string, selected, current map[string]bool, secretLine func(*memory.KnownMemory) bool,
	similar func(ids []string) (map[string]float64, []float64, int, error), opt generalOptions) ([]candidate, map[string]int, map[string]string, map[string]float64, unitSum, sceneAnchors, error) {
	a := newSceneAnchors(k, place, scope, cut, n, input, opt.lex, opt.texts)
	lane := map[string]int{}
	var pool []candidate
	// outside: records the lane may hold but no anchor or Select reached
	// (vector entry's candidates)
	var outside []candidate
	for i := range k.Memories {
		m := &k.Memories[i]
		p, ok := place[m.Job]
		if !ok || p >= cut || sup[m.ID] || holds[m.ID] != "" || m.Kind == "link" || m.Kind == "" {
			continue
		}
		stale := m.Kind == "fact" && !current[m.ID]
		if !selected[m.ID] && (stale || !a.reaches(m, p)) {
			if !stale && opt.parent[m.ID] == "" && opt.nearby != nil && !secretLine(m) {
				outside = append(outside, candidate{id: m.ID, pos: p, mem: m})
			}
			continue
		}
		if secretLine(m) {
			continue
		}
		lane[m.ID] = recordLane(m, current)
		pool = append(pool, candidate{id: m.ID, pos: p, mem: m})
	}
	// UP10, the end of a connection: an event only a name reaches
	// (byNameOnly) that no longer holds (lasting) is kept only when the scene
	// leads to it: a stored link to a record the lane keeps, a field tie to a
	// record of the scene, or a positive similarity to the input. Vector
	// ranking and scene contrast select among positively similar events.
	ending := map[string]bool{}
	scene := map[string]bool{}
	baseline := map[string]bool{}
	for _, c := range pool {
		byName := a.byNameOnly(c.mem, c.pos)
		if !byName {
			baseline[c.id] = true
		}
		switch {
		case byName && !selected[c.id] && c.mem.Kind == "event" && !lasting(c.mem, sup):
			ending[c.id] = true
		case !byName || selected[c.id] && c.mem.Kind != "fact" || lane[c.id] == laneOpen:
			// what the scene reaches by more than a name (Select finds an
			// event or view by the open scene, rare words or links; a fact
			// by a name), or a current open obligation. A record a name alone
			// reaches (a closed obligation Select recalled among them) is
			// held for itself and leads to nothing further.
			scene[c.id] = true
		}
	}
	if len(ending) > 0 {
		// a stored link to a record the lane holds (the cause of a current
		// fact, the condition of an open promise) or a field tie to a record
		// of the scene; a tie to another ending event leads nowhere
		held := map[string]bool{}
		for _, c := range pool {
			held[c.id] = true
		}
		links, fields := related(k)
		var tied []string
		for id := range ending {
			if slices.ContainsFunc(links[id], func(x string) bool { return held[x] && !ending[x] }) ||
				slices.ContainsFunc(fields[id], func(x string) bool { return scene[x] }) {
				tied = append(tied, id)
			}
		}
		for _, id := range tied {
			delete(ending, id)
		}
	}
	keep := func(sim map[string]float64) {
		if len(ending) == 0 {
			return
		}
		// Preserve positive multi-hop matches even below the scene average.
		// Without vectors, name-only past events still end here.
		for id := range ending {
			if len(sim) > 0 && sim[id] > 0 {
				delete(ending, id)
			}
		}
		pool = slices.DeleteFunc(pool, func(c candidate) bool { return ending[c.id] })
		for id := range ending {
			delete(lane, id)
		}
	}
	if len(pool) == 0 {
		return nil, lane, nil, nil, unitSum{}, a, nil
	}
	ids := make([]string, len(pool))
	for i, c := range pool {
		ids[i] = c.id
	}
	sim, sum, count, err := similar(ids)
	if err != nil {
		return nil, nil, nil, nil, unitSum{}, a, err
	}
	before := len(pool)
	avg, baseCount := substantiveBaseline(pool, baseline, sim)
	bar := upTenBar(pool, ending, sim, avg, baseCount)
	keep(sim)
	// Vector entry: a record no anchor or Select reached that passes the
	// baseline bar (read before any entry so an
	// entered record never moves it) joins the lane. An event UP10 ended
	// stays ended.
	entered := map[string]bool{}
	var near map[string]float64
	if opt.nearby != nil && bar.ok && len(outside) > 0 {
		ids := make([]string, 0, len(outside))
		for _, c := range outside {
			ids = append(ids, c.id)
		}
		near = opt.nearby(ids)
		for _, c := range outside {
			if v, ok := near[c.id]; ok && bar.passes(v) {
				entered[c.id] = true
				lane[c.id] = recordLane(c.mem, current)
				pool = append(pool, c)
			}
		}
	}
	if len(pool) != before || len(entered) > 0 {
		if len(pool) == 0 {
			return nil, lane, nil, nil, unitSum{}, a, nil
		}
		ids = ids[:0]
		for _, c := range pool {
			if !entered[c.id] {
				ids = append(ids, c.id)
			}
		}
		// the delivered order's center sums the kept records only; an
		// entered record never moves it (it would pull the center toward
		// itself and push the records the scene reached to contrast <= 0).
		// Its similarity is the one nearby read.
		if count > 0 && len(ids) != before {
			if sim, sum, count, err = similar(ids); err != nil {
				return nil, nil, nil, nil, unitSum{}, a, err
			}
		}
		for id := range entered {
			if sim == nil {
				sim = map[string]float64{}
			}
			sim[id] = near[id]
		}
	}
	recencyWeight := 0.15
	if len(sim) > 0 {
		recencyWeight = 0.06
	}
	value := func(c candidate) float64 {
		return 0.6*score(sim, c.id) + recencyWeight*math.Max(0.2, math.Pow(0.5, float64(n-1-c.pos)/32))
	}
	sort.SliceStable(pool, func(x, y int) bool { return value(pool[x]) > value(pool[y]) })
	// the value rank fused (RRF) with the sparse word rank of the records
	// sharing a said word; without input similarities recency stays intact.
	if lexical := a.lex.lexical(pool); len(sim) > 0 && lexical != nil {
		// Transition matches have their own bundle-aware priority after
		// contrast. Sparse fusion must not move them before that decision.
		for _, c := range pool {
			if a.mentionsTransition(c.mem, input) {
				delete(lexical, c.id)
			}
		}
		values := make(map[string]float64, len(pool))
		for _, c := range pool {
			values[c.id] = value(c)
		}
		fused := rrfFuse(values, lexical)
		sort.SliceStable(pool, func(x, y int) bool { return fused[pool[x].id] > fused[pool[y].id] })
	}
	// one current fact per entity the input names: an entering entity's
	// first, then in the pool's order (a closed obligation Select recalled
	// keeps its place in the fact lane but never stands for the entity)
	type pick struct {
		entering bool
		at       int
		c        candidate
	}
	taken := map[string]bool{}
	var picks []pick
	for _, x := range a.inputs {
		for i, c := range pool {
			if c.mem.Kind != "fact" || !current[c.id] || taken[c.id] {
				continue
			}
			subject := map[string]bool{}
			for _, w := range a.aboutEntityIDs(c.mem.About) {
				subject[a.resolve(w, c.mem.Turn)] = true
			}
			for _, w := range c.mem.To {
				subject[a.resolve(w, c.mem.Turn)] = true
			}
			if a.holds(subject, x) {
				picks = append(picks, pick{a.entering[x], i, c})
				taken[c.id] = true
				break
			}
		}
	}
	sort.SliceStable(picks, func(i, j int) bool {
		if picks[i].entering != picks[j].entering {
			return picks[i].entering
		}
		return picks[i].at < picks[j].at
	})
	why := map[string]string{}
	for _, c := range pool {
		why[c.id] = a.why(c.mem, c.pos, selected[c.id])
		if entered[c.id] {
			why[c.id] = WhyNear
		}
	}
	var order []candidate
	for _, p := range picks {
		why[p.c.id] = WhyInputFact
		order = append(order, p.c)
	}
	byLane := map[int][]candidate{}
	first := map[int][]candidate{}
	for _, c := range pool {
		if !taken[c.id] {
			l := lane[c.id]
			if cut < n && a.refersToAbsent(c.mem) {
				first[l] = append(first[l], c)
			} else {
				byLane[l] = append(byLane[l], c)
			}
		}
	}
	if len(sim) == 0 {
		for l, cs := range first {
			byLane[l] = append(cs, byLane[l]...)
		}
		order = appendGeneralRounds(order, byLane)
	} else {
		order = relevanceLaneOrder(order, first, byLane, taken, why, current, sim, avg, baseCount, cut < n)
	}
	return order, lane, why, sim, unitSum{sum, count}, a, nil
}

func appendGeneralRounds(order []candidate, byLane map[int][]candidate) []candidate {
	next := map[int]int{}
	for more := true; more; {
		more = false
		for _, l := range generalRound {
			if next[l] < len(byLane[l]) {
				order = append(order, byLane[l][next[l]])
				next[l]++
				more = true
			}
		}
	}
	return order
}

const relevanceBand = 0.025

func relevanceLaneOrder(order []candidate, first, byLane map[int][]candidate, taken map[string]bool,
	why map[string]string, current map[string]bool, sim map[string]float64, avg float64, baseCount int, active bool) []candidate {
	start := len(order)
	order = appendGeneralRounds(order, first)
	for _, c := range order[start:] {
		taken[c.id] = true
	}
	sceneProtected := func(c candidate, l int) bool {
		return (l == laneOpen && current[c.id]) || why[c.id] == WhyHere
	}
	meetsBaseline := func(s float64) bool { return baseCount == 0 || s >= avg }
	if SkipStalledLaneHead {
		return indexedRelevanceLaneOrder(order, byLane, taken, sim, meetsBaseline, sceneProtected, active)
	}
	next := map[int]int{}
	waiting := func(l int) []candidate {
		cs := byLane[l][next[l]:]
		if len(cs) > 0 {
			return cs[:1]
		}
		return cs
	}
	protectedCount := map[int]int{}
	for more := true; more; {
		more = false
		for _, l := range generalRound {
			// Recompute the strongest waiting similarity for every slot.
			var bestSim float64
			hasBest := false
			for lane, cs := range byLane {
				// Keep the cursor on the earliest untaken record for protection and the tail.
				i := next[lane]
				for i < len(cs) && taken[cs[i].id] {
					i++
				}
				next[lane] = i
				for _, c := range waiting(lane) {
					s := sim[c.id]
					if !hasBest || s > bestSim {
						bestSim, hasBest = s, true
					}
				}
			}
			cs := waiting(l)
			if len(cs) == 0 {
				continue
			}
			head := cs[0]
			if active && sceneProtected(head, l) && protectedCount[l] < 2 {
				order = append(order, head)
				taken[head.id] = true
				protectedCount[l]++
				more = true
				continue
			}
			pick, found := candidate{}, false
			for _, c := range cs {
				s := sim[c.id]
				if taken[c.id] {
					continue
				}
				if meetsBaseline(s) && (!hasBest || bestSim-s <= relevanceBand) {
					pick, found = c, true
					break
				}
			}
			if found {
				order = append(order, pick)
				taken[pick.id] = true
				more = true
			}
		}
	}
	tail := map[int][]candidate{}
	for l, cs := range byLane {
		for _, c := range cs[next[l]:] {
			if !taken[c.id] {
				tail[l] = append(tail[l], c)
			}
		}
	}
	return appendGeneralRounds(order, tail)
}

type laneSimilarity struct {
	pos int // one-based RRF index, with zero marking an empty subtree
	sim float64
}

func strongestLaneSimilarity(left, right laneSimilarity) laneSimilarity {
	if left.pos == 0 || (right.pos != 0 && right.sim > left.sim) {
		return right
	}
	return left // keep the earlier RRF position on ties
}

type relevanceLaneIndex struct {
	candidates []candidate
	removed    []bool
	head       int
	protected  int
	eligible   []laneSimilarity // RRF order, including NaN when the baseline allows it
	eligibleAt int
	leaf       int
	best       []laneSimilarity // each node holds the strongest eligible RRF position in its range
}

func (lane *relevanceLaneIndex) remove(pos int) {
	lane.removed[pos] = true
	node := lane.leaf + pos
	if lane.best[node].pos == 0 {
		return
	}
	lane.best[node] = laneSimilarity{}
	for node /= 2; node > 0; node /= 2 {
		lane.best[node] = strongestLaneSimilarity(lane.best[2*node], lane.best[2*node+1])
	}
}

func (lane *relevanceLaneIndex) firstEligible() laneSimilarity {
	for lane.eligibleAt < len(lane.eligible) {
		entry := lane.eligible[lane.eligibleAt]
		if !lane.removed[entry.pos-1] {
			return entry
		}
		lane.eligibleAt++
	}
	return laneSimilarity{}
}

func (lane *relevanceLaneIndex) firstWithin(competing laneSimilarity) laneSimilarity {
	if competing.pos == 0 {
		return lane.firstEligible()
	}
	passes := func(entry laneSimilarity) bool {
		return entry.pos != 0 && competing.sim-entry.sim <= relevanceBand
	}
	if !passes(lane.best[1]) {
		return laneSimilarity{}
	}
	// Descend left whenever that range contains a passing candidate.
	node := 1
	for node < lane.leaf {
		node *= 2
		if !passes(lane.best[node]) {
			node++
		}
	}
	return lane.best[node]
}

func indexedRelevanceLaneOrder(order []candidate, byLane map[int][]candidate, taken map[string]bool,
	sim map[string]float64, meetsBaseline func(float64) bool, sceneProtected func(candidate, int) bool, active bool) []candidate {
	type lanePosition struct {
		lane *relevanceLaneIndex
		pos  int
	}
	positions := make(map[string][]lanePosition)
	lanes := make(map[int]*relevanceLaneIndex, len(byLane))
	for l, cs := range byLane {
		if len(cs) == 0 {
			continue
		}
		leaf := 1
		for leaf < len(cs) {
			leaf *= 2
		}
		lane := &relevanceLaneIndex{
			candidates: cs, removed: make([]bool, len(cs)),
			leaf: leaf, best: make([]laneSimilarity, 2*leaf),
		}
		lanes[l] = lane
		for pos, c := range cs {
			if taken[c.id] {
				lane.removed[pos] = true
				continue
			}
			positions[c.id] = append(positions[c.id], lanePosition{lane, pos})
			if s, measured := sim[c.id]; measured && meetsBaseline(s) {
				entry := laneSimilarity{pos + 1, s}
				lane.eligible = append(lane.eligible, entry)
				if !math.IsNaN(s) {
					lane.best[leaf+pos] = entry
				}
			}
		}
		for node := leaf - 1; node > 0; node-- {
			lane.best[node] = strongestLaneSimilarity(lane.best[2*node], lane.best[2*node+1])
		}
	}

	for more := true; more; {
		more = false
		for _, l := range generalRound {
			lane := lanes[l]
			if lane == nil {
				continue
			}
			for lane.head < len(lane.candidates) && lane.removed[lane.head] {
				lane.head++
			}
			if lane.head == len(lane.candidates) {
				continue
			}
			pos := lane.head
			if active && lane.protected < 2 && sceneProtected(lane.candidates[pos], l) {
				lane.protected++
			} else {
				var competing laneSimilarity
				for other := range byLane {
					index := lanes[other]
					if other == l || index == nil {
						continue
					}
					// The first eligible comparison can seed the legacy maximum with NaN.
					if competing.pos == 0 {
						if first := index.firstEligible(); math.IsNaN(first.sim) {
							competing = first
							break
						}
					}
					competing = strongestLaneSimilarity(competing, index.best[1])
				}
				pick := lane.firstWithin(competing)
				if pick.pos == 0 {
					continue
				}
				top := lane.best[1]
				// If this lane holds another lane back, emit its strongest blocker first.
				if competing.pos != 0 && pick.sim-competing.sim <= relevanceBand &&
					top.sim-competing.sim > relevanceBand && top.sim-pick.sim > relevanceBand {
					pick = top
				}
				pos = pick.pos - 1
			}
			c := lane.candidates[pos]
			order = append(order, c)
			taken[c.id] = true
			for _, entry := range positions[c.id] {
				entry.lane.remove(entry.pos)
			}
			more = true
		}
	}
	tail := map[int][]candidate{}
	for l, lane := range lanes {
		for pos, c := range lane.candidates[lane.head:] {
			if !lane.removed[lane.head+pos] {
				tail[l] = append(tail[l], c)
			}
		}
	}
	return appendGeneralRounds(order, tail)
}

// orderEventTransitions keeps the original positions of pins, input facts,
// other kinds and bundles containing a contrast removal. Within the remaining
// event positions of each size, move matching events with all their followers,
// preserving the old order within each side of the partition.
func (a sceneAnchors) orderEventTransitions(order []candidate, startsBySize map[int][]int, input string) {
	for size, starts := range startsBySize {
		if len(starts) < 2 {
			continue
		}
		var preferred, ordinary []int
		for _, start := range starts {
			if a.mentionsTransition(order[start].mem, input) {
				preferred = append(preferred, start)
			} else {
				ordinary = append(ordinary, start)
			}
		}
		if len(preferred) == 0 || len(ordinary) == 0 || preferred[len(preferred)-1] < ordinary[0] {
			continue
		}
		ranked := make([]candidate, 0, len(starts)*size)
		for _, start := range append(preferred, ordinary...) {
			ranked = append(ranked, order[start:start+size]...)
		}
		for _, start := range starts {
			copy(order[start:start+size], ranked[:size])
			ranked = ranked[size:]
		}
	}
}

func (a sceneAnchors) mentionsTransition(m *memory.KnownMemory, input string) bool {
	for _, effect := range m.Effects {
		owner := a.resolve(effect.About, m.Turn)
		if effect.Slot != "" && (a.here[owner] || slices.Contains(a.inputs, owner)) && mentions(input, effect.Slot) {
			return true
		}
		if strings.TrimSpace(effect.Before) != "" {
			before := effectValueNames(effect.Before)
			for _, name := range effectValueNames(effect.Value) {
				if !slices.Contains(before, name) && mentions(input, name) {
					return true
				}
			}
		}
	}
	return false
}

// A comma-separated value may give a name's level in parentheses. A level
// change doesn't introduce a name, and a number alone isn't a name.
func effectValueNames(value string) []string {
	var names []string
	for part := range strings.SplitSeq(value, ",") {
		part = strings.TrimSpace(part)
		if stem, tail, ok := strings.Cut(part, "("); ok && strings.HasSuffix(tail, ")") {
			level := strings.TrimSpace(strings.TrimSuffix(tail, ")"))
			if level != "" && strings.IndexFunc(level, func(r rune) bool { return !unicode.IsDigit(r) }) < 0 {
				part = strings.TrimSpace(stem)
			}
		}
		if strings.IndexFunc(part, unicode.IsLetter) >= 0 {
			names = append(names, part)
		}
	}
	return names
}

// aliasLines are the stored name relations (an alias, a true name) whose
// name the input or the latest turn uses, one short line each in stored
// order: the line says whom that name is (1.2 #6; 11-15 trace: an alias
// stored at T15 was never said by a delivered line, and the state facts
// that carried it were replaced by ones without it). A relation kept from someone (its unaware or hide_from
// awareness) is a secret line carrying that awareness, as a record's line
// does.
func aliasLines(k memory.Known, a sceneAnchors, aware map[string][]memory.KnownAwareness, secret map[string]bool) (general, secrets []string) {
	name := map[string]string{}
	for _, nm := range k.Names {
		name[nm.ID] = nm.Name
	}
	label := map[string]string{"alias": "별칭", "true_name": "본명"}
	seen := map[string]bool{}
	for _, r := range k.Relations {
		x, y := name[r.Name], name[r.SameAs]
		if x == "" || y == "" || x == y || !mentions(a.said[0], x) && !mentions(a.said[1], x) {
			continue
		}
		how := label[r.How]
		if how == "" {
			how = r.How
		}
		line := "- (T" + strconv.Itoa(r.Turn) + ") name/" + how + " " + x + " = " + y
		for _, w := range aware[r.ID] {
			who := w.Who
			if n, ok := name[who]; ok {
				who = n
			}
			line += " | " + strings.ReplaceAll(w.Kind, "_", " ") + ": " + who
		}
		if seen[line] {
			continue
		}
		seen[line] = true
		if secret[r.ID] {
			secrets = append(secrets, line)
		} else {
			general = append(general, line)
		}
	}
	return general, secrets
}

// Why a record is in the general lane (TraceRow.Why; the trace view shows
// it). The first that holds, in this order.
const (
	WhyInputFact = "input_fact" // the current fact taken first for an entity the input names
	WhyCalled    = "called"     // about an entity the input or the latest turn names
	WhyReturning = "returning"  // from the last run of an entity named again
	WhyHere      = "here"       // a world rule of the latest shown place
	WhyRoster    = "roster"     // about a person seen in the shown turns
	WhySelected  = "selected"   // found by Select (words, the open scene, links)
	WhyNear      = "near"       // no anchor reached it; as close to the input as the scene's substantive records
	WhyWithEvent = "with_event" // a current fact recorded at a general event, right after it
	WhySecret    = "secret"     // the secret lane's single rank
)

func (a sceneAnchors) why(m *memory.KnownMemory, p int, selected bool) string {
	e := a.entities[m.ID]
	for x := range e {
		if a.called[x] {
			return WhyCalled
		}
	}
	if m.Kind != "fact" {
		for x := range a.returning {
			if a.segment[x][p] && a.holds(e, x) {
				return WhyReturning
			}
		}
	}
	if m.Kind == "fact" && m.Mode == "세계 규칙" && a.aboutHere(m) {
		return WhyHere
	}
	for x := range e {
		if a.roster[x] {
			return WhyRoster
		}
	}
	if selected {
		return WhySelected
	}
	return ""
}
