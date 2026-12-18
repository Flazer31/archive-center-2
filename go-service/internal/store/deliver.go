package store

import (
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/memory"
)

// BlockTitle opens the memory text's first line (not counted in the
// ceilings). The line ends with the fingerprint of the text after it, so the
// host adapter knows its own message again however the host copied it:
// "[Archive Center: records of earlier turns of this story | <h>]".
const BlockTitle = "[Archive Center: records of earlier turns of this story | "

// TextPrint is a text's fingerprint as the host adapter sends it.
type TextPrint struct {
	Len  int    `json:"len"`
	H    string `json:"h"`
	Role string `json:"role,omitempty"` // the message's role in the request, when sent
	Text string `json:"text,omitempty"` // retained host wire field; baseline selection uses fingerprints
}

// RequestPrefix compares a main-model request with the chat's previous one
// from the start (1.1 A2): a provider's prompt cache reuses only an equal
// beginning, so a beginning that changes every turn is a cache missed
// every turn. Compared are the host's messages as sent to Archive Center,
// before its own memory lines go in.
type RequestPrefix struct {
	Same      int `json:"same"`       // messages equal from the start
	Total     int `json:"total"`      // messages in this request
	PrevTotal int `json:"prev_total"` // messages in the previous request
	SameChars int `json:"same_chars"` // chars of the equal beginning
	Chars     int `json:"chars"`      // chars of this request
}

// ComparePrefix counts the messages equal from the start (length, hash and
// role), and their chars.
func ComparePrefix(prev, cur []TextPrint) RequestPrefix {
	out := RequestPrefix{Total: len(cur), PrevTotal: len(prev)}
	same := true
	for i, m := range cur {
		out.Chars += m.Len
		if same && i < len(prev) && prev[i].Len == m.Len && prev[i].H == m.H && prev[i].Role == m.Role {
			out.Same++
			out.SameChars += m.Len
		} else {
			same = false
		}
	}
	return out
}

// DeliveryRequest is what one request asks of the chat's memory.
type DeliveryRequest struct {
	Input       string      // the user's input of this request
	Payload     []TextPrint // fingerprints of the request's messages, in order
	Query       []float32   // the input's query vector; nil = order by recency only
	RecentQuery []float32   // the immediately preceding completed turn, embedded separately
	Model       string      // the embedding model of the stored vectors
	Chars       int         // ceiling of the memory text
	Secret      int         // separate ceiling of secret records (someone must not know or does not know)
	// Body is the body section (1.0 E09/E10, its own budget, already within
	// it): delivered after the records, kept as text like secret records.
	Body []string
	// Only, when set, is the records a preprocessing mode chose (E01~E03,
	// 11-07 plan step 2): the same order, ceilings and scene contrast, but a
	// candidate not in it is left out ("not_chosen"); a pinned record is
	// taken regardless. nil = every candidate, the Go basic delivery.
	Only map[string]bool
}

// Delivery is the memory a request gets.
type Delivery struct {
	Block            string   `json:"block"`                // empty: nothing to deliver
	IDs              []string `json:"ids"`                  // records, in order
	Chars            int      `json:"chars"`                // used of the memory ceiling
	SecretChars      int      `json:"secret_chars"`         // used of the secret ceiling
	BlockChars       int      `json:"block_chars"`          // length of the delivered text
	BodyChars        int      `json:"body_chars,omitempty"` // of the body sections (facts and tendencies, each its own ceiling)
	Window           int      `json:"window"`               // the latest turns the request holds
	WindowFrom       string   `json:"window_from"`          // "payload" (their texts found in it) or why none was: see requestWindow
	Ranked           string   `json:"ranked"`               // "similarity+recency" or "recency"
	Candidates       int      `json:"candidates"`           // ranked records plus facts considered to complete delivered events
	RecentQueryUsed  bool     `json:"recent_query_used"`
	RecentQueryError error    `json:"-"` // optional ranking failed; input ranking remains usable
	// SecretIDs records the existing delivery lane decision for management
	// diagnostics, including protection carried through a view's basis.
	SecretIDs map[string]bool `json:"-"`
	// Transport representations are rendered only after selection.
	PDFBlock      string `json:"-"`
	RetainedBlock string `json:"-"`
	// Trace is every candidate in the order considered and what became of
	// it: the record of one delivery kept for checking it later (10-29).
	Trace []TraceRow `json:"-"`
	// Lines are the delivered records' rendered lines, one per IDs entry
	// (a record's own line breaks kept): what a preprocessing mode shows a
	// model for each record.
	Lines []string `json:"-"`
	// Whole are the same lines before a shared basis is cut out of them: a
	// record whose body another line quotes keeps its own body here
	// ("event [text B1]" in Lines is the whole event). The decision model is
	// asked of one line at a time from Whole; asked of the stub, it called a
	// needed secret event unrelated in every run (S-026 M6, 0.72-0.81; 0.24
	// asked whole, 11-16). A view pointing to a mark another view defined
	// shows "based on B1" in both.
	Whole []string `json:"-"`
	// Names are the name relation lines (an alias, a true name) whose name
	// the scene uses, in the room the records left and shown first, counted
	// in Chars (1.2 #6); SecretNames those kept from someone, counted in
	// SecretChars. Not records, so not in IDs or Lines.
	Names       []string `json:"-"`
	SecretNames []string `json:"-"`
	// Preprocess is what a preprocessing mode did for this delivery (set by
	// the request handler; the HUD shows it)
	Preprocess *PreprocessRecord `json:"-"`
	// Narrative is what narrative support did (set by the request handler)
	Narrative *NarrativeRecord `json:"-"`
}

// TraceRow is one candidate of a delivery as it was considered.
type TraceRow struct {
	ID     string   `json:"id"`
	Turn   int      `json:"turn"` // the turn that wrote it
	Kind   string   `json:"kind"`
	Sim    *float64 `json:"sim,omitempty"`    // similarity to the request's query
	Rank   int      `json:"rank"`             // rank sum (similarity + recency)
	Parent string   `json:"parent,omitempty"` // a completing fact's event
	Secret bool     `json:"secret,omitempty"`
	Size   int      `json:"size,omitempty"` // what it counts against its ceiling
	// Result: taken, over_ceiling (did not fit), parent_not_taken,
	// contrast_removed, not_chosen (a preprocessing mode left it out)
	Result string `json:"result"`
	Hold   string `json:"hold,omitempty"` // C18 pin: taken first, unranked
	// Why: the reason a record is in the general lane (Why* in
	// deliver_general.go), or "secret" for the secret lane's single rank;
	// empty for a pinned record and for a delivery without the general lane
	Why string `json:"why,omitempty"`
	// preprocessing (E01~E03), when asked: the decision model's probability
	// that the record is unrelated to the scene, and the AI's answer
	Unrelated   *float64 `json:"unrelated,omitempty"`
	AIUnrelated *bool    `json:"ai_unrelated,omitempty"`
}

// candidate is a stored record considered for delivery.
type candidate struct {
	id  string
	pos int // its turn's place in the read scope
	mem *memory.KnownMemory
}

type renderedRecord struct {
	memory      *memory.KnownMemory
	basis       string
	formerly    string
	aware       []memory.KnownAwareness
	carried     []memory.KnownAwareness // before display deduplication, including each boundary's target
	today       time.Time               // the scene's day the line was written against (deliveryLineOn)
	english     bool
	textMark    string // the B mark defined or referenced by a shared body
	textDefines bool
	basisShared bool // the quote in basis was moved into its source line

	// the at parent delivered on its own secret line in the same delivery:
	// its subject is already shown there, so the boundary does not quote it
	parentShown string
}

// Deliver chooses the memory for a request (step 7). Generation's Select
// gives the candidate records; those of the turns the
// request already holds are left out. The order is the rank by similarity
// to the input and preceding completed turn, plus recency in story order;
// candidates are taken in that order while they fit the ceiling, secret
// records under their own ceiling. A delivered event can also bring current
// facts explicitly recorded at that event that Select did not find. Those
// facts do not change the ranked candidates or expand further connections.
// Each uses its own lane's ceiling; unused space adds no other connections.
func (d *DB) Deliver(scope []memory.ScopedTurn, req DeliveryRequest) (Delivery, error) {
	var out Delivery
	// finished turns: the input of this request has no reply yet
	n := len(scope)
	for n > 0 && len(scope[n-1].Source.Responses) == 0 {
		n--
	}
	// an attached past (C22, first in the scope) is another chat's turns:
	// never in this request, so the window counts the chat's own turns only
	past := 0
	for past < n && scope[past].Past {
		past++
	}
	// the window by the turns' own texts, never by counting messages
	// (1.6, window.go)
	out.Window, out.WindowFrom = requestWindow(scope[past:n], req.Payload, req.Input)
	cut := n - out.Window // scope places from here on are in the request
	turnTexts := make([]string, n)
	var text strings.Builder
	text.WriteString(req.Input)
	for i, t := range scope[:n] {
		turnTexts[i] = memory.TurnText(t.Source)
		if i >= cut {
			text.WriteByte('\n')
			text.WriteString(turnTexts[i])
		}
	}
	var today time.Time
	k, place, err := d.readKnownScope(scope, true, false, &today)
	if err != nil {
		return out, err
	}
	standing := memory.StandingTargets(k)
	book := NewAwarenessBook(k)
	projection := memory.ProjectKnown(k, book.closed)
	sel := projection.Select(text.String(), turnTexts[:cut])
	sup := projection.Superseded
	kept := memory.KeptEvents(k)
	// a promise, goal or question a later status effect closed is shown
	// with that status (its stored text says what it was when written, 1.4
	// scene B), and with the protection of the effect that closed it
	// a fact later records changed in part is delivered with the slots
	// they changed, so its earlier values of those are not read as current:
	// Select sets them on what it selects; the pinned and completing records
	// come from k
	partly := projection.PartlyChanged
	for i := range k.Memories {
		k.Memories[i].Changed = partly[k.Memories[i].ID]
	}
	// C18 flags (memory_hold.go): a muted memory is never delivered; a
	// pinned one is taken first, without Select or ranking
	scopeJobs := make([]int64, 0, len(place))
	for j := range place {
		scopeJobs = append(scopeJobs, j)
	}
	holds, err := d.holdsOf(scopeJobs)
	if err != nil {
		return out, err
	}
	var cands, pinned []candidate
	for i := range sel.Memories {
		m := &sel.Memories[i]
		// a value a later record replaced is not delivered (current values
		// only; measured 2026-10-25: Select's earlier values and current
		// values of events shown alone were 1 needed of 40 lines judged)
		if p := place[m.Job]; p < cut && !sup[m.ID] && holds[m.ID] == "" {
			cands = append(cands, candidate{id: m.ID, pos: p, mem: m})
		}
	}
	for i := range k.Memories {
		m := &k.Memories[i]
		if p := place[m.Job]; holds[m.ID] == HoldPin && p < cut && !sup[m.ID] {
			pinned = append(pinned, candidate{id: m.ID, pos: p, mem: m})
		}
	}
	sort.SliceStable(pinned, func(a, b int) bool { return pinned[a].pos > pinned[b].pos }) // the latest first
	out.Candidates = len(cands) + len(pinned)
	// (no early return when Select found nothing: the general lane's
	// anchors may still reach records, 1.2)
	// Facts missing from Select are completion candidates, not new roots.
	// Keep the original ranking population so finding more such facts cannot
	// change the relative order of existing candidates.
	ranked := map[string]bool{}
	events := map[string]bool{}
	for _, c := range cands {
		ranked[c.id] = true
		if c.mem.Kind == "event" {
			events[c.id] = true
		}
	}
	for _, c := range pinned {
		if c.mem.Kind == "event" {
			events[c.id] = true // a pinned event brings its facts as a ranked one does
		}
	}
	position := map[string]int{}
	for i, m := range k.Memories {
		position[m.ID] = i
	}
	parent := map[string]string{}
	var completion []candidate
	facts := projection.CurrentFacts
	for i := range facts {
		m := &facts[i]
		m.Changed = partly[m.ID]
		at := strings.SplitN(m.At, ".", 2)[0]
		if events[at] && !ranked[m.ID] && holds[m.ID] == "" && place[m.Job] < cut {
			completion = append(completion, candidate{id: m.ID, pos: place[m.Job], mem: m})
			parent[m.ID] = at
		}
	}
	sim := map[string]float64{}
	var similarities []map[string]float64
	if len(req.Query) > 0 && len(cands)+len(completion) > 0 {
		docs := []string{}
		seen := map[string]bool{}
		for _, c := range cands {
			if !seen[c.id] {
				seen[c.id] = true
				docs = append(docs, c.id)
			}
		}
		for _, c := range completion {
			docs = append(docs, c.id)
		}
		var recent map[string]float64
		var recentErr error
		sim, recent, err, recentErr = d.deliverySimilarities(req.Model, req.Query, req.RecentQuery, docs)
		if err != nil {
			return out, err
		}
		similarities = append(similarities, sim)
		if len(req.RecentQuery) > 0 {
			if recentErr != nil {
				out.RecentQueryError = recentErr
				log.Printf("memory delivery: recent turn similarity: %v", recentErr)
			} else if len(recent) == 0 {
				out.RecentQueryError = fmt.Errorf("recent turn has no matching stored vectors")
			} else {
				similarities = append(similarities, recent)
			}
		}
	}
	out.Ranked = "recency"
	rank := map[string]int{}
	hasSimilarity := false
	for _, c := range cands {
		if _, ok := sim[c.id]; ok {
			hasSimilarity = true
			break
		}
	}
	if hasSimilarity {
		out.Ranked = "similarity+recency"
		out.RecentQueryUsed = len(similarities) > 1
		for _, similarity := range similarities {
			bySim := append([]candidate(nil), cands...)
			sort.SliceStable(bySim, func(a, b int) bool { return score(similarity, bySim[a].id) > score(similarity, bySim[b].id) })
			for i, c := range bySim {
				rank[c.id] += i
			}
		}
	}
	byAge := append([]candidate(nil), cands...)
	sort.SliceStable(byAge, func(a, b int) bool { return byAge[a].pos > byAge[b].pos })
	for i, c := range byAge {
		rank[c.id] += i
	}
	// Compare each completion with the original population, using exactly
	// the same similarity and recency ordering, including storage-order ties.
	// Completions do not rank one another or renumber the original records.
	for _, f := range completion {
		for _, c := range cands {
			earlier := position[c.id] < position[f.id]
			if hasSimilarity {
				for _, similarity := range similarities {
					if score(similarity, c.id) > score(similarity, f.id) || (score(similarity, c.id) == score(similarity, f.id) && earlier) {
						rank[f.id]++
					}
				}
			}
			if c.pos > f.pos || (c.pos == f.pos && earlier) {
				rank[f.id]++
			}
		}
		// Its source event is considered first; a skipped event adds no facts.
		rank[f.id] = max(rank[f.id], rank[parent[f.id]])
	}
	order := append([]candidate(nil), cands...)
	order = append(order, completion...)
	sort.SliceStable(order, func(a, b int) bool { return rank[order[a].id] < rank[order[b].id] })
	last := ""
	if n > 0 && n-1 >= cut {
		last = turnTexts[n-1]
	}
	lex := newLexicon(k, req.Input, last)
	if hasSimilarity {
		fuseSingleRank(order, rank, lex, parent)
	}
	order = enteringFirstWithTexts(order, k, turnTexts[cut:n], req.Input, parent)
	order = append(pinned, order...)
	aware, secret, byID, closed := book.aware, book.secret, book.byID, book.closed
	names := map[string]string{}
	for _, nm := range k.Names {
		names[nm.ID] = nm.Name
	}
	// what a view's basis can point to: a record, or a value an event set
	bodies := map[string]string{}
	for _, m := range k.Memories {
		// a muted record's text is not shown as another line's basis either;
		// its protection still goes with the texts recorded at it
		muted := holds[m.ID] == HoldMute
		if !muted {
			bodies[m.ID] = m.Body
		}
		for i, e := range m.Effects {
			ref := m.ID + "." + strconv.Itoa(i+1)
			if e, keep := memory.FilterStandingEffect(standing, e); !muted && keep {
				v := strings.TrimSpace(strings.TrimSpace(e.Slot+": "+e.Before+" -> "+e.Value) + " " + e.Status)
				bodies[ref] = m.Body + " [" + v + "]"
			}
		}
	}
	alone := map[string]string{}
	placement := func(m *memory.KnownMemory, completes string, alongside bool) AwarenessPlacement {
		p := AwarenessPlacement{Completes: completes, AlongsideParent: alongside, Pinned: holds[m.ID] == HoldPin}
		if bs := m.Basis; bs != nil {
			p.OmitBasis = bodies[bs.Ref] == ""
		}
		return p
	}
	singleRank := order
	secretAsShown := func(m *memory.KnownMemory, completes string) bool {
		return book.resolveRecordAwareness(m.ID, placement(m, completes, false)).secretLane
	}
	selected := make(map[string]bool, len(cands))
	for _, c := range cands {
		selected[c.id] = true
	}
	current := make(map[string]bool, len(facts))
	for i := range facts {
		current[facts[i].ID] = true
	}
	opt := generalOptions{lex: lex, parent: parent, texts: turnTexts[cut:n]}
	if len(req.Query) > 0 {
		// this chat's records only (k is its read scope); no stored vector
		// table or another size reads as none
		opt.nearby = func(ids []string) map[string]float64 {
			ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return parent[id] != "" })
			near, err := d.similarities(req.Model, req.Query, ids)
			if err != nil {
				log.Printf("memory delivery: vector entry skipped: %v", err)
				return map[string]float64{}
			}
			return near
		}
	}
	general, lanes, generalWhy, generalSim, generalSum, anchors, err := generalOrderNear(k, place, scope, cut, n, req.Input, sup, holds, selected, current,
		func(m *memory.KnownMemory) bool { return secretAsShown(m, "") },
		func(ids []string) (map[string]float64, []float64, int, error) {
			if len(req.Query) == 0 {
				return map[string]float64{}, nil, 0, nil
			}
			return d.similaritiesWithSum(req.Model, req.Query, ids)
		}, opt)
	if err != nil {
		return out, err
	}
	isPinned := map[string]bool{}
	for _, c := range pinned {
		isPinned[c.id] = true
	}
	// A general event brings, right after it, the current facts recorded at
	// it that the general order does not hold (as the single rank does for
	// its events); one shown as a secret stays with the secret lane.
	inGeneral := map[string]*memory.KnownMemory{}
	generalEvent := map[string]bool{}
	for _, c := range general {
		inGeneral[c.id] = c.mem
		if c.mem.Kind == "event" {
			generalEvent[c.id] = true
		}
	}
	completes := map[string][]candidate{}
	for i := range facts {
		m := &facts[i]
		at := strings.SplitN(m.At, ".", 2)[0]
		if !generalEvent[at] || inGeneral[m.ID] != nil || isPinned[m.ID] || holds[m.ID] != "" || place[m.Job] >= cut || secretAsShown(m, at) {
			continue
		}
		completes[at] = append(completes[at], candidate{id: m.ID, pos: place[m.Job], mem: m})
		inGeneral[m.ID] = m
	}
	// Index the general facts recorded at each event in ordinary order.
	atEvent := map[string]string{}
	siblings := map[string][]candidate{}
	for i, c := range general {
		if isPinned[c.id] {
			continue
		}
		delete(parent, c.id)
		rank[c.id] = lanes[c.id]*10000 + i
		if _, ok := sim[c.id]; !ok {
			if v, ok := generalSim[c.id]; ok {
				sim[c.id] = v
			}
		}
		if c.mem.Kind == "fact" {
			at := strings.SplitN(c.mem.At, ".", 2)[0]
			if idx, ok := position[at]; ok && k.Memories[idx].Kind == "event" {
				atEvent[c.id] = at
				siblings[at] = append(siblings[at], c)
			}
		}
	}
	placed := map[string]bool{}
	var contrast map[string]float64
	removed := func(id string) bool {
		value, present := contrast[id]
		m := inGeneral[id]
		_, rankedGeneral := lanes[id]
		return present && value <= 0 && holds[id] != HoldPin && m != nil &&
			(!rankedGeneral || (!anchors.refersToAbsent(m) && !(cut < n && current[id] && generalLane(m) == laneOpen)))
	}
	order = nil
	eventStarts := map[int][]int{} // bundle length -> positions in the general order
	placeBundles := func() {
		clear(eventStarts)
		clear(placed)
		clear(alone)
		order = append(order[:0], pinned...)
		placeGeneral := func(c candidate) {
			order = append(order, c)
			placed[c.id] = true
		}
		for _, c := range general {
			if placed[c.id] || isPinned[c.id] {
				continue
			}
			start := len(order)
			placeGeneral(c)
			event := c.id
			if at := atEvent[c.id]; at != "" && !removed(c.id) {
				event = at
				for _, sibling := range siblings[at] {
					if sibling.mem.Slot == c.mem.Slot && !placed[sibling.id] && !removed(sibling.id) {
						placeGeneral(sibling)
					}
				}
			}
			// An event keeps its completions. A fact can bring matching
			// completions forward after its ordinary siblings, before the event.
			for _, f := range completes[event] {
				if placed[f.id] {
					continue
				}
				if event != c.id {
					if f.mem.Slot != c.mem.Slot || removed(f.id) {
						continue
					}
					alone[f.id] = event
				}
				placeGeneral(f)
				parent[f.id] = event
				rank[f.id] = rank[c.id]
				generalWhy[f.id] = WhyWithEvent
			}
			// An ordinary event leads only its own completing facts. Its
			// length therefore identifies the sequence of lanes it occupies.
			if c.mem.Kind == "event" && !slices.ContainsFunc(order[start:], func(row candidate) bool { return removed(row.id) }) {
				size := len(order) - start
				eventStarts[size] = append(eventStarts[size], start)
			}
		}
	}
	// Preserve the original vector pages and their floating-point summation order.
	placeBundles()
	generalEnd := len(order)
	// then the secret lane's records in the single rank (after the general
	// ones, so a completing secret fact comes after a general event it
	// completes, and a basis source delivered in the general lane is defined
	// once, on its own line)
	for _, c := range singleRank {
		if !isPinned[c.id] && !placed[c.id] && secretAsShown(c.mem, parent[c.id]) {
			order = append(order, c)
			if generalWhy == nil {
				generalWhy = map[string]string{}
			}
			generalWhy[c.id] = WhySecret
		}
	}
	if len(order) == 0 {
		bodyOnly(&out, req.Body) // no record to deliver; the body section still goes
		return out, nil
	}

	// The contrast is centered on the records this request can deliver (the
	// candidates, outside the recent window), not every memory of the chat
	// (1.1 B2): centered on the whole chat, right
	// after the recent window its memories pulled the mean toward the scene
	// and every baseline pick scored <=0, so the request got no memory.
	// The single rank's records keep a contrast centered on that rank's
	// population (1.2: the secret lane chooses as before); records only the
	// general order reached take theirs from the delivered order's population.
	pool := make([]string, len(singleRank))
	for i, c := range singleRank {
		pool[i] = c.mem.ID
	}
	contrast, err = d.sceneContrastIDs(pool, req)
	if err == nil && len(req.Query) > 0 && len(order) > 1 {
		// the delivered order's center: the general records' unit vectors
		// were summed when their similarities were read; the rest of the
		// order (pinned, completing facts, the secret lane) is read here
		inPool := map[string]bool{}
		for _, c := range general {
			inPool[c.id] = true
		}
		var rest, scored []string
		for _, c := range order {
			if !inPool[c.id] {
				rest = append(rest, c.id)
			}
			if _, scoredAlready := contrast[c.id]; !scoredAlready {
				scored = append(scored, c.id)
			}
		}
		sum, count := make([]float64, len(req.Query)), generalSum.count
		copy(sum, generalSum.sum)
		moreErr := d.unitVectors(req.Model, len(req.Query), rest, func(_ string, v []float64) {
			count++
			for i := range sum {
				sum[i] += v[i]
			}
		})
		var more map[string]float64
		if moreErr == nil {
			more, moreErr = d.contrastAgainst(req, sum, count, scored, func(id string) bool {
				return generalWhy[id] == WhyNear
			})
		}
		if moreErr != nil {
			log.Printf("scene contrast of the general order skipped: %v", moreErr)
		} else {
			if contrast == nil {
				contrast = map[string]float64{}
			}
			for id, v := range more {
				if _, ok := contrast[id]; !ok {
					contrast[id] = v
				}
			}
		}
	}
	if err != nil {
		log.Printf("scene contrast skipped: %v", err)
		contrast = nil // Discard partial scores and render the frozen baseline.
	}
	if len(contrast) > 0 {
		// The candidate set and prefix length are identical in both permutations.
		// Reuse the prefix storage and leave the secret suffix in place.
		secretOrder := order[generalEnd:]
		placeBundles()
		order = append(order, secretOrder...)
	}
	anchors.orderEventTransitions(order[:generalEnd], eventStarts, req.Input)

	baseline, initialAlone := out, alone
	generalNames, secretNames := aliasLines(k, anchors, aware, secret)
	weekday := sceneWeekday(scope[past:], today)
	selectPass := func(english bool, dateReserve int) (Delivery, []renderedRecord, []boundaryLabel) {
		out, alone := baseline, maps.Clone(initialAlone)
		out.Trace = slices.Clone(out.Trace)
		out.Chars += dateReserve
		var lines []string
		var rendered []renderedRecord
		// A basis text shown once gets a mark (B1, B2, ...).
		marks := map[string]string{}
		lastSize, lastSecret := 0, false
		// a secret view whose basis is a record already shown on a general line
		// refers to that line's text (1.2): the definition goes on the source
		// line, its few added chars counted in the general lane, instead of the
		// whole text quoted again on the secret line
		generalShown := map[string]bool{}
		sourceDef := map[string]string{}
		// the records counted in the secret lane (a line shown as a secret may
		// be counted in the general lane: a record only recorded at a secret)
		secretCounted := map[string]bool{}
		// A was boundary protects the replacement, but does not itself grant
		// permission to quote the earlier value in a formerly suffix.
		formerlyAware := map[string][]memory.KnownAwareness{}
		take := func(c candidate) bool {
			boundary := book.resolveRecordAwareness(c.id, placement(c.mem, alone[c.id], parent[c.id] != ""))
			closedBy, isClosed := closed[c.id]
			basis, newMark, sourceAdded := "", "", 0
			if bs := c.mem.Basis; bs != nil && bodies[bs.Ref] != "" {
				if mk, ok := marks[bs.Ref]; ok {
					basis = "based on " + mk
				} else {
					newMark = "B" + strconv.Itoa(len(marks)+1)
					basis = "based on " + newMark + " \"" + bodies[bs.Ref] + "\""
					if boundary.secretBeforeWas && generalShown[bs.Ref] {
						if added := len([]rune("[text " + newMark + "=\"\"]")); out.Chars+added <= req.Chars {
							basis, sourceAdded = "based on "+newMark, added
						}
					}
				}
			}
			formerlyAware[c.id] = boundary.beforeWas
			isSecret := boundary.secretLane
			carriedAwareness := boundary.rows
			own := distinctAwareness(carriedAwareness)
			values := withoutRepeatedRoles(currentValues(*c.mem, kept, sup), names)
			if isClosed {
				values.Status = closedBy.Status
			}
			shown := memory.VisibleStandingMemory(standing, values)
			line := deliveryLineOn(today, shown, names, basis, own, english)
			size := lineSize(line) // the general lane counts the line sent
			if isSecret {
				full := memory.RenderKnown(memory.Selection{Memories: []memory.KnownMemory{values}, Awareness: own, Standing: standing}, sup)
				size = recordSize(full, line)
			}
			if !isSecret && sourceAdded > 0 && out.Chars+size+sourceAdded > req.Chars {
				// the line and the chars it adds to its source line are counted
				// together in the general lane; when both do not fit, the basis
				// is quoted on this line as before
				basis = "based on " + newMark + " \"" + bodies[c.mem.Basis.Ref] + "\""
				sourceAdded = 0
				line = deliveryLineOn(today, shown, names, basis, own, english)
				size = lineSize(line)
			}
			shownSecret := boundary.shownSecret
			lastSize, lastSecret = size, shownSecret
			if isSecret {
				if out.SecretChars+size > req.Secret {
					return false
				}
				out.SecretChars += size
			} else {
				if out.Chars+size > req.Chars {
					return false
				}
				out.Chars += size
			}
			if newMark != "" {
				marks[c.mem.Basis.Ref] = newMark
			}
			if sourceAdded > 0 {
				sourceDef[c.mem.Basis.Ref] = newMark
				out.Chars += sourceAdded
			}
			if !shownSecret {
				generalShown[c.id] = true
			}
			if isSecret {
				secretCounted[c.id] = true
			}
			lines = append(lines, line)
			rendered = append(rendered, renderedRecord{memory: &shown, basis: basis, aware: own, carried: carriedAwareness, today: today, english: english})
			out.IDs = append(out.IDs, c.id)
			if shownSecret {
				if out.SecretIDs == nil {
					out.SecretIDs = map[string]bool{}
				}
				out.SecretIDs[c.id] = true
			}
			return true
		}
		delivered, notChosen := map[string]bool{}, map[string]bool{}
		for _, c := range order {
			row := TraceRow{ID: c.id, Turn: c.mem.Turn, Kind: c.mem.Kind, Rank: rank[c.id], Parent: parent[c.id], Hold: holds[c.id]}
			if !isPinned[c.id] {
				row.Why = generalWhy[c.id]
			}
			if v, ok := sim[c.id]; ok {
				row.Sim = &v
			}
			if at := parent[c.id]; at != "" {
				// with a chosen set, an event left out only because it was not
				// chosen (the wide list showed its fact alone after scene
				// contrast took the event) does not hold back its chosen fact
				if !delivered[at] {
					if alone[c.id] == "" && !notChosen[at] {
						row.Result = "parent_not_taken"
						out.Trace = append(out.Trace, row)
						continue
					}
					alone[c.id] = at
				}
				out.Candidates++
			}
			if req.Only != nil && !req.Only[c.id] && holds[c.id] != HoldPin {
				notChosen[c.id] = true
				row.Result = "not_chosen"
				out.Trace = append(out.Trace, row)
				continue
			}
			delivered[c.id] = take(c)
			row.Size, row.Secret, row.Result = lastSize, lastSecret, "over_ceiling"
			if delivered[c.id] {
				row.Result = "taken"
			}
			out.Trace = append(out.Trace, row)
		}
		// Replay the selected records after contrast removes some of them.
		// Freed contrast capacity never brings in another candidate.
		if len(contrast) > 0 {
			originalRendered, originalIDs := rendered, out.IDs
			lines, rendered, out.IDs = nil, nil, nil
			marks, out.SecretIDs = map[string]string{}, nil
			generalShown, sourceDef, secretCounted = map[string]bool{}, map[string]string{}, map[string]bool{}
			out.Chars, out.SecretChars = dateReserve, 0
			results := map[string]string{}
			traceIndex := map[string]int{}
			for i, row := range out.Trace {
				traceIndex[row.ID] = i
			}
			for i, r := range originalRendered {
				id := originalIDs[i]
				if removed(id) {
					results[id] = "contrast_removed"
					continue
				}
				// A fact shown without its event in this pass carries its protection.
				if at := parent[id]; at != "" && results[at] != "taken" {
					alone[id] = at
				}
				// A removed basis definition can make this row longer.
				results[id] = "over_ceiling"
				if take(candidate{id: id, mem: r.memory}) {
					results[id] = "taken"
				}
				if i, ok := traceIndex[id]; ok {
					out.Trace[i].Size, out.Trace[i].Secret = lastSize, lastSecret
				}
			}
			for i := range out.Trace {
				if result, ok := results[out.Trace[i].ID]; ok {
					out.Trace[i].Result = result
				}
			}
		}
		if len(out.IDs) == 0 {
			out.Chars -= dateReserve
		}
		out.Whole = append([]string(nil), lines...)
		shareDeliveryBasis(lines, out.IDs, rendered, marks, names, secretCounted, sourceDef)
		// the name relations whose name the scene uses take the room the
		// records left in their lane (they never push a record out: measured
		// 11-15, put first they pushed out L-140's needed old memory); shown
		// first in the text
		for _, l := range generalNames {
			if size := len([]rune(l)) + 1; out.Chars+size <= req.Chars {
				out.Names = append(out.Names, l)
				out.Chars += size
			}
		}
		for _, l := range secretNames {
			if size := len([]rune(l)) + 1; out.SecretChars+size <= req.Secret {
				out.SecretNames = append(out.SecretNames, l)
				out.SecretChars += size
			}
		}
		// Records and aliases have their room already. Only the additional
		// boundary text spends secret room, including on general-counted lines
		// protected through at. A full lane still delivers the original line.
		labels := make([]boundaryLabel, len(rendered))
		for i, r := range rendered {
			base := plainBoundary(r.aware, names)
			labels[i] = base
			if !out.SecretIDs[r.memory.ID] {
				continue
			}
			// A fact delivered with its secret event keeps the event's boundary
			// and grouping header, but does not quote the event's body a second
			// time (hotfix 1.8.3: that charged the event twice in the secret lane).
			// Only completing facts placed alongside their parent qualify; a
			// standalone view or event keeps its full boundary.
			if at := parent[r.memory.ID]; at != "" && out.SecretIDs[at] {
				r.parentShown = at
			}
			label := namedBoundary(r, names, secret, bodies, book.whoKey)
			labels[i].targets = label.targets
			extra := utf8.RuneCountInString(label.suffix) - utf8.RuneCountInString(base.suffix)
			if extra <= req.Secret-out.SecretChars {
				lines[i] = strings.TrimSuffix(lines[i], base.suffix) + label.suffix
				out.Whole[i] = strings.TrimSuffix(out.Whole[i], base.suffix) + label.suffix
				labels[i] = label
				out.SecretChars += extra
			}
		}
		// 12-02 formerly (deliver_formerly.go): a delivered fact that replaced an
		// earlier fact by was shows that earlier value after its body. Added last,
		// in the room each counted lane has left after records, names and
		// boundary labels: it never moves, drops or shortens anything chosen
		// above, and a lane without the room keeps the line as it is.
		// the protection a line showing a record's text carries
		protection := book.formerlyProtection
		for i, r := range rendered {
			suffix := formerlyText(*r.memory, distinctAwareness(formerlyAware[r.memory.ID]), byID, sup, holds, protection)
			if suffix == "" {
				continue
			}
			if r.textMark != "" {
				continue // its body is shared by a mark: left as it is
			}
			prefix, m := deliveryDocRecord(r.today, *r.memory, names, r.english)
			doc := prefix + memory.DocText(m, names)
			if !strings.HasPrefix(lines[i], doc) {
				continue
			}
			m.Body += suffix
			with := prefix + memory.DocText(m, names)
			extra := utf8.RuneCountInString(with) - utf8.RuneCountInString(doc)
			if secretCounted[out.IDs[i]] {
				if extra > req.Secret-out.SecretChars {
					continue
				}
				out.SecretChars += extra
			} else {
				if extra > req.Chars-out.Chars {
					continue
				}
				out.Chars += extra
			}
			_, rendered[i].formerly, _ = strings.Cut(suffix, ": ")
			lines[i] = with + strings.TrimPrefix(lines[i], doc)
			out.Whole[i] = with + strings.TrimPrefix(out.Whole[i], doc)
		}
		out.Lines = lines
		return out, rendered, labels
	}
	selectAndRender := func(english bool) (Delivery, []renderedRecord, []boundaryLabel, string) {
		dateLine := ""
		dateReserve := 0
		if !today.IsZero() {
			line := deliveryDateLine(today, weekday, english)
			if size := lineSize(line); size <= req.Chars {
				dateLine, dateReserve = line, size
			}
		}
		out, rendered, labels := selectPass(english, dateReserve)
		if dateReserve > 0 && len(out.IDs) == 0 {
			// Give a tight delivery a chance to fit a record without the header.
			out, rendered, labels = selectPass(english, 0)
			dateLine = ""
		} else if dateReserve > 0 && len(out.IDs) == len(out.SecretIDs) && out.Chars == dateReserve &&
			slices.ContainsFunc(out.Trace, func(row TraceRow) bool { return row.Result == "over_ceiling" && !row.Secret }) {
			// Keep the date for a secret-only delivery unless its space admits a general record.
			retry, retryRecords, retryLabels := selectPass(english, 0)
			if len(retry.IDs) > len(retry.SecretIDs) {
				return retry, retryRecords, retryLabels, ""
			}
		}
		return out, rendered, labels, dateLine
	}
	out, rendered, labels, dateLine := selectAndRender(false)
	if english, _ := englishDelivery(req.Input, rendered, names, bodies, out, labels); english {
		// Restart from the ranked candidates so every record is priced in
		// English and a smaller candidate can fit after an expensive one.
		localized, localizedRecords, localizedLabels, localizedDate := selectAndRender(true)
		if _, hangul := englishDelivery(req.Input, localizedRecords, names, bodies, localized, localizedLabels); !hangul {
			out, rendered, labels, dateLine = localized, localizedRecords, localizedLabels, localizedDate
		}
	}
	lines := out.Lines
	var bodyLines []string
	if len(req.Body) > 0 {
		bodyLines = append([]string{body.Header}, req.Body...)
		for _, l := range bodyLines {
			out.BodyChars += len([]rune(l)) + 1
		}
	}
	// the text sent: shared awareness written once (1.3); out.Lines keep
	// one whole line per record
	var laneLines [2][]string
	ordering := contradictionOrder(rendered, k.Links, out.SecretIDs, lines, labels)
	lane := deliveryIndicesByLane(ordering, rendered, out.SecretIDs)
	sent := deliveryLinesAt(lines, labels, ordering)
	for l := range lane {
		laneLines[l] = deliveryLinesAt(lines, labels, lane[l])
	}
	var generalHeader []string
	if dateLine != "" {
		generalHeader = append(generalHeader, dateLine)
	}
	generalHeader = append(generalHeader, out.Names...)
	if all := append(append(append(slices.Clone(generalHeader), out.SecretNames...), sent...), bodyLines...); len(all) > 0 {
		out.Block = deliveryBlock(all)
		out.BlockChars = len([]rune(out.Block))
		// Split the already selected, rendered lines verbatim. Basis marks
		// resolve across the PDF and retained text together; neither lane
		// repeats definitions or spends additional memory budget.
		lanes := [2][]string{nil, append(append([]string(nil), out.SecretNames...), laneLines[1]...)}
		if len(laneLines[0]) > 0 || len(out.Names) > 0 {
			lanes[0] = append(generalHeader, laneLines[0]...)
		}
		lanes[1] = append(lanes[1], bodyLines...)
		out.PDFBlock, out.RetainedBlock = deliveryBlock(lanes[0]), deliveryBlock(lanes[1])
	}
	return out, nil
}

// Selection is finished. Share only a whole record's exact body, preserving
// every record and qualifier without refilling the saved space. If its source
// precedes the defining view in the same lane, move that same quotation into
// the source marker.
// Effect references remain distinct from whole-record IDs.
func shareDeliveryBasis(lines []string, ids []string, rendered []renderedRecord, marks, names map[string]string, secret map[string]bool, sourceDef map[string]string) {
	withBody := func(r renderedRecord, body string) memory.KnownMemory {
		m := *r.memory
		// The shared text still contains the original body. Keep its subject
		// omission when the line uses a quotation or a reference to it.
		if r.english && deliverySubjectEcho(m, names) {
			m.About = ""
		}
		m.Body = body
		return m
	}
	definitions := map[string]int{}
	for i, r := range rendered {
		if bs := r.memory.Basis; bs != nil {
			if mark := marks[bs.Ref]; mark != "" && strings.HasPrefix(r.basis, "based on "+mark+" \"") {
				definitions[bs.Ref] = i
			}
		}
	}
	bodies, bases := map[int]string{}, map[int]string{}
	for i, id := range ids {
		if mark, ok := sourceDef[id]; ok {
			// a secret line refers to this general line's text; the added
			// chars were counted when that line was taken
			bodies[i] = "[text " + mark + "=\"" + rendered[i].memory.Body + "\"]"
			rendered[i].textMark, rendered[i].textDefines = mark, true
			continue
		}
		if mark, ok := marks[id]; ok {
			r := rendered[i]
			m := withBody(r, "[text "+mark+"]")
			line := deliveryLineOn(r.today, m, names, r.basis, r.aware, r.english)
			if len([]rune(line)) < len([]rune(lines[i])) {
				bodies[i] = m.Body
				rendered[i].textMark = mark
				// moved only within one counted lane: each lane's counted
				// chars stay those of its lines (1.2: the general lane counts
				// the line)
				if j, ok := definitions[id]; ok && i < j && secret[ids[i]] == secret[ids[j]] {
					bodies[i] = "[text " + mark + "=\"" + r.memory.Body + "\"]"
					bases[j] = "based on " + mark
					rendered[i].textDefines = true
				}
			}
		}
	}
	for i, r := range rendered {
		body, share := bodies[i]
		basis, rebase := bases[i]
		if !share && !rebase {
			continue
		}
		m := *r.memory
		if share {
			m = withBody(r, body)
		}
		if !rebase {
			basis = r.basis
		}
		rendered[i].basisShared = rebase
		lines[i] = deliveryLineOn(r.today, m, names, basis, r.aware, r.english)
	}
}

func deliveryIndicesByLane(order []int, records []renderedRecord, secret map[string]bool) [2][]int {
	var lanes [2][]int
	for _, i := range order {
		lane := 0
		if secret[records[i].memory.ID] {
			lane = 1
		}
		lanes[lane] = append(lanes[lane], i)
	}
	return lanes
}

func deliveryLinesAt(lines []string, labels []boundaryLabel, order []int) []string {
	if GroupAwareness {
		return groupLines(lines, labels, order)
	}
	out := make([]string, 0, len(order))
	for _, i := range order {
		out = append(out, lines[i])
	}
	return out
}

// contradictionOrder changes only the indices used to build transport
// blocks. Candidate order, line contents and budget charges stay frozen.
func contradictionOrder(records []renderedRecord, links []memory.KnownLink, secret map[string]bool, lines []string, labels []boundaryLabel) []int {
	order := make([]int, len(records))
	byID := make(map[string]int, len(records))
	for i, r := range records {
		order[i], byID[r.memory.ID] = i, i
	}
	type pair struct{ u, v int }
	seen := map[pair]bool{}
	var pairs []pair
	add := func(u int, id string) {
		v, ok := byID[id]
		if !ok || u == v || secret[records[u].memory.ID] != secret[id] ||
			GroupAwareness && labels[u].boundaryKey != labels[v].boundaryKey {
			return
		}
		key := pair{min(u, v), max(u, v)}
		if !seen[key] {
			seen[key] = true
			pairs = append(pairs, pair{u, v})
		}
	}
	linked := map[string][]string{}
	for _, link := range links {
		if link.Rel == "contradicts" {
			linked[link.From] = append(linked[link.From], link.To)
		}
	}
	for u, r := range records {
		for _, id := range r.memory.Unlike {
			add(u, id)
		}
		for _, id := range linked[r.memory.ID] {
			add(u, id)
		}
	}
	if len(pairs) == 0 {
		return order
	}
	// Fixed-width tags let the existing grouper reveal the actual emission
	// order. The same extra width on each record preserves its size tests.
	var tagged []string
	width := len(strconv.Itoa(len(records)))
	if GroupAwareness {
		tagged = make([]string, len(lines))
		for i, line := range lines {
			tagged[i] = fmt.Sprintf("%0*d%s", width, i, line)
		}
	}
	positions := func(indices []int) map[int]int {
		pos := make(map[int]int, len(indices))
		if !GroupAwareness {
			for j, i := range indices {
				pos[i] = j
			}
			return pos
		}
		for _, line := range groupLines(tagged, labels, indices) {
			line = strings.TrimPrefix(line, "  ")
			if len(line) >= width {
				if i, err := strconv.Atoi(line[:width]); err == nil {
					pos[i] = len(pos)
				}
			}
		}
		return pos
	}
	definitions := map[string]int{}
	type markReference struct {
		index int
		mark  string
	}
	var references []markReference
	for i, r := range records {
		if r.textDefines {
			definitions[r.textMark] = i
		} else if r.textMark != "" {
			references = append(references, markReference{i, r.textMark})
		}
		if b, ok := strings.CutPrefix(r.basis, "based on "); ok {
			mark, quote, _ := strings.Cut(b, " ")
			if !r.basisShared && strings.HasPrefix(quote, "\"") {
				definitions[mark] = i
			} else {
				references = append(references, markReference{i, mark})
			}
		}
	}
	size := func(indices []int) int {
		n := 0
		for _, line := range deliveryLinesAt(lines, labels, indices) {
			n += lineSize(line)
		}
		return n
	}
	adjacent := func(pos map[int]int, edge pair) bool {
		u, hasU := pos[edge.u]
		v, hasV := pos[edge.v]
		return hasU && hasV && (u == v+1 || v == u+1)
	}
	safe := func(before, after []int, old, next map[int]int) bool {
		for _, edge := range pairs {
			if adjacent(old, edge) && !adjacent(next, edge) {
				return false
			}
		}
		for _, ref := range references {
			def, exists := definitions[ref.mark]
			if !exists || def == ref.index {
				continue
			}
			d, hasDef := old[def]
			r, hasRef := old[ref.index]
			if hasDef && hasRef && d < r && next[def] > next[ref.index] {
				return false
			}
		}
		return size(after) == size(before)
	}
	for _, edge := range pairs {
		u, v := edge.u, edge.v
		lane := 0
		if secret[records[u].memory.ID] {
			lane = 1
		}
		beforeLane := deliveryIndicesByLane(order, records, secret)[lane]
		old, oldLane := positions(order), positions(beforeLane)
		if adjacent(old, edge) && adjacent(oldLane, edge) {
			continue
		}
		tryMove := func(start, end, insert int, reverse bool) bool {
			moved := order[start:end]
			if reverse {
				moved = slices.Clone(moved)
				slices.Reverse(moved)
			}
			next := make([]int, 0, len(order))
			for i := 0; i <= len(order); i++ {
				if i == insert {
					next = append(next, moved...)
				}
				if i < len(order) && (i < start || i >= end) {
					next = append(next, order[i])
				}
			}
			afterLane := deliveryIndicesByLane(next, records, secret)[lane]
			pos, lanePos := positions(next), positions(afterLane)
			if adjacent(pos, edge) && adjacent(lanePos, edge) &&
				safe(order, next, old, pos) && safe(beforeLane, afterLane, oldLane, lanePos) {
				order = next
				return true
			}
			return false
		}
		ui, vi := slices.Index(order, u), slices.Index(order, v)
		if tryMove(vi, vi+1, ui+1, false) || tryMove(vi, vi+1, ui, false) ||
			tryMove(ui, ui+1, vi, false) || tryMove(ui, ui+1, vi+1, false) {
			continue
		}
		// Move an entire adjacent chain when moving an endpoint would break it.
		satisfied := func(i int) bool {
			a, b := order[i], order[i+1]
			step := pair{min(a, b), max(a, b)}
			return seen[step] && adjacent(old, step) && adjacent(oldLane, step)
		}
		component := func(i int) (start, end int) {
			start, end = i, i+1
			for start > 0 && satisfied(start-1) {
				start--
			}
			for end < len(order) && satisfied(end-1) {
				end++
			}
			return start, end
		}
		us, ue := component(ui)
		vs, ve := component(vi)
		if us < ve && vs < ue {
			continue
		}
		for _, reverse := range []bool{false, true} {
			if tryMove(vs, ve, ue, reverse) || tryMove(vs, ve, us, reverse) ||
				tryMove(us, ue, vs, reverse) || tryMove(us, ue, ve, reverse) {
				break
			}
		}
	}
	return order
}

// GuideTitle opens a narrative guide message (E03); like the memory block it
// carries the fingerprint of the text after it, so the plugin knows its own
// message when the host hands a request back again.
const GuideTitle = "[Archive Center: narrative guide | "

// GuideMessage is a guide text as the message sent ("" stays "").
func GuideMessage(text string) string {
	if text == "" {
		return ""
	}
	body := text + "\n"
	return GuideTitle + textPrint(body).H + "]\n" + body
}

func deliveryBlock(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	body := strings.Join(lines, "\n") + "\n"
	return BlockTitle + textPrint(body).H + "]\n" + body
}

// distinctAwareness keeps each awareness a line shows once: the same
// protection reaches a line along several records (its basis and the record
// it was recorded at often carry the same awareness), and showing it twice
// only lengthens the line.
func distinctAwareness(own []memory.KnownAwareness) []memory.KnownAwareness {
	type shownAs struct{ kind, who, via, from, extent, part string }
	seen := map[shownAs]bool{}
	out := own[:0:0]
	for _, a := range own {
		k := shownAs{a.Kind, a.Who, a.Via, a.From, a.Extent, a.Part}
		if !seen[k] {
			seen[k] = true
			out = append(out, a)
		}
	}
	return out
}

// lineSize is what a general-lane candidate counts against its ceiling
// (1.2): the line sent and its line break.
func lineSize(line string) int {
	return len([]rune(line)) + 1
}

// recordSize is what a secret-lane candidate counts against its ceiling
// (the general lane counts the line sent, 1.2). The ceilings were measured
// in the full record format (ids and fields, 2026-10-25); the line sent
// (and its line break) is counted when it is longer, so the delivered lines
// never pass the ceiling.
func recordSize(full, line string) int {
	return max(len([]rune(full)), len([]rune(line))+1)
}

// turnJobs gives the current jobs a read scope's turn reads, and their
// source: the parent's memory of a branch's copy; the branch's own when the
// parent has not made it (the worker made it as the branch's).
func (d *DB) turnJobs(t memory.ScopedTurn) ([]int64, memory.Source, error) {
	src := t.Source
	ids, err := d.CurrentJobs([]memory.Source{src})
	if err != nil || !t.Inherited || len(ids) > 0 {
		return ids, src, err
	}
	src = t.OwnSource()
	ids, err = d.CurrentJobs([]memory.Source{src})
	return ids, src, err
}

// fuseSingleRank reorders the single rank (the secret lane's order, sorted
// by rank) by reciprocal rank fusion with the sparse word rank of the
// records sharing a said word. A completing fact (parent) still never comes
// before its event: its fused score is capped at the event's, and a tie keeps
// the earlier order. With no record sharing a said word nothing moves.
func fuseSingleRank(order []candidate, rank map[string]int, lex *lexicon, parent map[string]string) {
	lexical := lex.lexical(order)
	if lexical == nil {
		return
	}
	ranks := make(map[string]float64, len(order))
	for _, c := range order {
		ranks[c.id] = -float64(rank[c.id])
	}
	fused := rrfFuse(ranks, lexical)
	for _, c := range order {
		if v, ok := fused[parent[c.id]]; ok && v < fused[c.id] {
			fused[c.id] = v
		}
	}
	sort.SliceStable(order, func(a, b int) bool { return fused[order[a].id] > fused[order[b].id] })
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

func enteringFirstWithTexts(order []candidate, k memory.Known, texts []string, input string, parent map[string]string) []candidate {
	same := map[string]string{}
	for _, nm := range k.Names {
		same[nm.ID] = nm.ID
	}
	root := func(id string) string {
		if _, ok := same[id]; !ok {
			return id
		}
		r := id
		for same[r] != r {
			r = same[r]
		}
		for same[id] != r { // path compression: long alias chains stay cheap
			id, same[id] = same[id], r
		}
		return r
	}
	for _, r := range k.Relations {
		_, a := same[r.Name]
		_, b := same[r.SameAs]
		if a && b {
			same[root(r.Name)] = root(r.SameAs)
		}
	}
	names := map[string][]string{}
	for _, nm := range k.Names {
		if nm.Name != "" {
			names[root(nm.ID)] = append(names[root(nm.ID)], nm.Name)
		}
	}
	entering := map[string]bool{}
	for id, ns := range names {
		in := func(text string) bool {
			for _, n := range ns {
				if mentions(text, n) {
					return true
				}
			}
			return false
		}
		if !in(input) {
			continue
		}
		held := 0
		for _, t := range texts {
			if in(t) {
				held++
			}
		}
		if held < len(texts) {
			entering[id] = true
		}
	}
	if len(entering) == 0 {
		return order
	}
	var first, rest []candidate
	for _, c := range order {
		on := false
		if c.mem.Kind == "fact" && parent[c.id] == "" {
			on = entering[root(c.mem.About)]
			for _, w := range c.mem.To {
				on = on || entering[root(w)]
			}
		}
		if on {
			first = append(first, c)
		} else {
			rest = append(rest, c)
		}
	}
	return append(first, rest...)
}

// mentions says whether text names n as a word. In scripts written with
// spaces a name is not glued to letters before it ("린이" names 린, "어린"
// does not) nor, for a name not ending in Hangul, to letters after it
// ("Ann" is not in "Anna"); a Hangul name may take a particle, so a longer
// word that begins with it ("린넨") still counts. Next to Han, Hiragana or
// Katakana there are no spaces to read, so it counts there (花子は, 我看见小明).
func mentions(text, n string) bool {
	unspaced := func(r rune) bool {
		return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana)
	}
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	first, size := utf8.DecodeRuneInString(n)
	last, _ := utf8.DecodeLastRuneInString(n)
	for i := 0; size > 0; {
		j := strings.Index(text[i:], n)
		if j < 0 {
			return false
		}
		at := i + j
		end := at + len(n)
		prev, _ := utf8.DecodeLastRuneInString(text[:at])
		next, _ := utf8.DecodeRuneInString(text[end:])
		before := at == 0 || !word(prev) || unspaced(prev) || unspaced(first)
		after := end == len(text) || !word(next) || unspaced(next) || unspaced(last) ||
			unicode.Is(unicode.Hangul, last) || unicode.Is(unicode.Hangul, next)
		if before && after {
			return true
		}
		i = at + size // the next occurrence may overlap this one
	}
	return false
}

// knownScope reads the current memory of a read scope and the place in the
// scope of each job's turn (the scope's story order: a branch's copied
// parent turns keep the parent's turn numbers). With story, every item's
// turn is its place in that order (from 1), so Select orders the states of
// a branch as the branch reads them.
func (d *DB) knownScope(scope []memory.ScopedTurn, story bool, clock ...*time.Time) (memory.Known, map[int64]int, error) {
	return d.readKnownScope(scope, story, true, clock...)
}

func (d *DB) readKnownScope(scope []memory.ScopedTurn, story, mentions bool, clock ...*time.Time) (memory.Known, map[int64]int, error) {
	sources := make([]memory.Source, 0, len(scope)*2)
	indices := make([]int, len(scope))
	for i, t := range scope {
		indices[i] = len(sources)
		sources = append(sources, t.Source)
		if t.Inherited {
			sources = append(sources, t.OwnSource())
		}
	}
	ids, err := d.jobsForSources(sources)
	if err != nil {
		return memory.Known{}, nil, err
	}
	jobs := make([]int64, 0, len(scope))
	var first int64
	var pending memory.Source
	place := make(map[int64]int, len(scope))
	dates := make(map[int64]string, len(scope))
	for i, t := range scope {
		src := t.Source
		id := ids[indices[i]]
		if t.Inherited && id == 0 {
			// the parent's memory of the copy; the branch's own when the
			// parent has not made it (the worker made it as the branch's)
			src = t.OwnSource()
			id = ids[indices[i]+1]
		}
		if !t.Off && t.Source.Readable() {
			pending = memory.Source{}
			if id == 0 {
				pending = src
			}
		}
		if id != 0 {
			if i == 0 {
				first = id
			}
			jobs = append(jobs, id)
			place[id] = i
			dates[id] = memory.DateText(src.Dates)
		}
	}
	var at map[int64]int
	if story {
		at = map[int64]int{}
		for j, p := range place {
			at[j] = p + 1
		}
	}
	pendingDay := body.DayOf(memory.DateText(sourceWithBodyDate(pending).Dates))
	turn, date, err := d.jobDates(jobs, at, dates, first)
	if err != nil {
		return memory.Known{}, nil, err
	}
	if len(clock) > 0 {
		made := make(map[int]string, len(place))
		for j, p := range place {
			made[p] = date[j]
		}
		*clock[0] = sceneDayFromJobs(scope, 0, made)
	}
	k, err := d.readKnownWithDates(jobs, turn, date, pendingDay, mentions)
	if err != nil {
		return k, nil, err
	}
	return k, place, nil
}

// score is a record's similarity; one without a stored vector comes last.
func score(sim map[string]float64, id string) float64 {
	if v, ok := sim[id]; ok {
		return v
	}
	return -2
}

func textPrint(s string) TextPrint {
	n, h := ingest.Fingerprint(s)
	return TextPrint{Len: n, H: h}
}

// deliveryLine is one record as the request reads it: when it was recorded
// (turn, story date), its text with names instead of ids, how a person
// holds a view (basis and the record it rests on, feeling, whether it
// differs from the facts), who
// knows, does not know, must not be told or may be told.
// currentValues drops from an event a fact or view named by was (kept, 11-14)
// the values later records replaced: the delivered line shows what happened
// without an earlier value read as the current one. Other events keep their
// lines as they were (dropping their replaced values everywhere shortened
// lines enough to change which records fit: needed memories 13 -> 11 of 39
// on the 21 stored scenes). The line still carries the awareness of the
// values it leaves out: records recorded at those values rely on it for
// their protection (Sol r5).
// withoutRepeatedRoles leaves out of a delivered event what its roles already
// say (1.3, 11-17: seen by and setting repeated roles and place on g's event
// lines, 583 chars on 10 lines of 9 scenes): seen by keeps only people with
// no role in it, and a setting is left out when it and a place of the roles
// name the same place (one contains the other). The stored record, its
// search words and its vector text are not changed.
func withoutRepeatedRoles(m memory.KnownMemory, names map[string]string) memory.KnownMemory {
	r := m.Roles
	if r == nil {
		return m
	}
	inRole := map[string]bool{}
	for _, l := range [][]string{r.Actor, r.Target, r.Object, r.Place, r.Speaker, r.Listener} {
		for _, id := range l {
			inRole[id] = true
		}
	}
	if len(m.SeenBy) > 0 {
		var seen []string
		for _, id := range m.SeenBy {
			if !inRole[id] {
				seen = append(seen, id)
			}
		}
		m.SeenBy = seen
	}
	if m.Setting != "" {
		for _, id := range r.Place {
			if n := names[id]; n != "" && (strings.Contains(m.Setting, n) || strings.Contains(n, m.Setting)) {
				m.Setting = ""
				break
			}
		}
	}
	return m
}

func currentValues(m memory.KnownMemory, kept, sup map[string]bool) memory.KnownMemory {
	if !kept[m.ID] {
		return m
	}
	var keep []memory.Effect
	for i, e := range m.Effects {
		if !sup[m.ID+"."+strconv.Itoa(i+1)] {
			keep = append(keep, e)
		}
	}
	if len(keep) < len(m.Effects) {
		m.Effects = keep
	}
	return m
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
	latestMade := time.Time{}
	for i := len(scope) - 1; i >= past; i-- {
		t := scope[i]
		date, done := made[i]
		if !done || t.Off || t.Past {
			continue
		}
		if d, ok := turnCalendar(date); ok {
			latestMade = d
			break
		}
	}
	current := true
	for i := len(scope) - 1; i >= past; i-- {
		t := scope[i]
		if t.Off || t.Past || t.Inherited {
			continue
		}
		if len(t.Source.Responses) == 0 {
			if !current || len(t.Source.Dates) == 0 {
				current = false
				continue
			}
		} else if _, done := made[i]; done {
			break
		}
		var pending time.Time
		if len(t.Source.Dates) > 0 {
			pending, _ = pendingVariableDay(t.Source.Dates)
		} else {
			pending = pendingReplyDay(pendingFinalReply(t.Source))
		}
		if !pending.IsZero() && !pending.Before(latestMade) {
			return pending
		}
		break
	}
	return latestMade
}

func pendingVariableDay(dates map[string]string) (time.Time, bool) {
	var day time.Time
	for _, date := range dates {
		d, ok := turnCalendar(memory.StoryDateOf(date))
		if !ok || !day.IsZero() && !d.Equal(day) {
			return time.Time{}, false
		}
		day = d
	}
	return day, !day.IsZero()
}

func pendingFinalReply(src memory.Source) string {
	for _, response := range slices.Backward(src.Responses) {
		if response.Seq > 0 {
			visible := memory.WithoutReasoning(response.Data)
			if reply := strings.TrimSpace(memory.WithoutReasoning(memory.FinalOutput(visible))); reply != "" {
				return reply
			}
		}
	}
	return ""
}

var pendingDateLabel = regexp.MustCompile(`(?i)^(?:(?:scene date|date|datetime|날짜|일시|현재 날짜)\s*[:：]|📅\x{FE0F}?\s*[:：]?)\s*`)
var pendingStatusLabel = regexp.MustCompile(`(?i)^(?:scene status|status|장면 상태|상태창|상태)\s*[:：|·–—]\s*`)
var pendingDateToken = regexp.MustCompile(`\d+\s*년\s*\d+\s*월\s*\d+\s*일|\d+[-/.]\d+[-/.]\d+`)
var pendingDateYear = regexp.MustCompile(`^[1-9][0-9]{3}(?:[-/.]|\s*년)`)
var pendingDateHeaderTail = regexp.MustCompile(`(?i)^\s*(?:\(([월화수목금토일]|mon(?:day)?|tue(?:sday)?|wed(?:nesday)?|thu(?:rsday)?|fri(?:day)?|sat(?:urday)?|sun(?:day)?)\)|([월화수목금토일]요일|monday|tuesday|wednesday|thursday|friday|saturday|sunday))?`)
var pendingHeaderTime = regexp.MustCompile(`^\s*(?:(?:오전|오후)\s*)?(?:\d{1,2}:\d{2}(?::\d{2})?)?\s*(?:$|[|·–—])`)
var pendingKoreanHeaderTime = regexp.MustCompile(`^\s*(?:(?:오전|오후|아침|낮|저녁|밤|새벽)\s*)?\d{1,2}\s*시(?:\s*\d{1,2}\s*분)?\s*(?:$|[|·–—])`)
var pendingAside = regexp.MustCompile(`(?i)\b(?:flashbacks?|memor(?:y|ies)|dreams?|visions?)\b|회상|기억\s*속|환상|꿈`)
var pendingHeaderDivider = regexp.MustCompile(`^(?:-{3,}|_{3,}|\*{3,}|[─━═┌┐└┘╔╗╚╝╭╮╰╯+\-]{3,})$`)

var deliveryWeekdays = [...][2]string{
	{}, {"월", "Mon"}, {"화", "Tue"}, {"수", "Wed"}, {"목", "Thu"},
	{"금", "Fri"}, {"토", "Sat"}, {"일", "Sun"},
}

func sceneWeekday(scope []memory.ScopedTurn, today time.Time) int {
	if today.IsZero() {
		return 0
	}
	year := strconv.Itoa(today.Year())
	weekday := 0
	add := func(h dateHeader) bool {
		if !h.date.Equal(today) || h.weekday == 0 {
			return true
		}
		if weekday != 0 && weekday != h.weekday {
			return false
		}
		weekday = h.weekday
		return true
	}
	addHeaders := func(text string) bool {
		if strings.Contains(text, year) {
			for _, h := range replyDateHeaders(text, true) {
				if !add(h) {
					return false
				}
			}
		}
		return true
	}
	for _, t := range scope {
		if t.Off || t.Past || t.Inherited {
			continue
		}
		for _, value := range t.Source.Dates {
			if d, ok := turnCalendar(memory.StoryDateOf(value)); ok &&
				!add(dateHeader{date: d, weekday: memory.ExplicitStoryWeekday(value)}) {
				return 0
			}
		}
		for _, member := range t.Source.Members {
			text := strings.TrimSpace(member.Data)
			// The host can put the user's prose on the same line as its header.
			first, _, _ := strings.Cut(text, "\n")
			if head, tail, ok := strings.Cut(first, "]"); ok && strings.HasPrefix(head, "[") && strings.TrimSpace(tail) != "" {
				text = head + "]\n" + text[len(head)+1:]
			}
			if !addHeaders(text) {
				return 0
			}
		}
		if slices.ContainsFunc(t.Source.Responses, func(r memory.SourceResponse) bool {
			return r.Seq > 0 && strings.Contains(r.Data, year)
		}) && !addHeaders(pendingFinalReply(t.Source)) {
			return 0
		}
	}
	return weekday
}

func deliveryDateLine(today time.Time, weekday int, english bool) string {
	label, lang := "현재 날짜: ", 0
	if english {
		label, lang = "Current date: ", 1
	}
	line := label + memory.DayText(today)
	if weekday != 0 {
		line += " (" + deliveryWeekdays[weekday][lang] + ")"
	}
	return line
}

func pendingReplyDay(reply string) time.Time {
	var day time.Time
	for _, line := range replyDateHeaders(reply, false) {
		if !day.IsZero() && !day.Equal(line.date) {
			return time.Time{}
		}
		day = line.date
	}
	return day
}

type dateHeader struct {
	date          time.Time
	weekday       int
	header, aside bool
}

func replyDateHeaders(reply string, allowBareWeekday bool) []dateHeader {
	type headerLine struct {
		dateHeader
		blank, divider bool
	}
	var lines []headerLine
	var fence byte
	var fenceLen int
	for raw := range strings.SplitSeq(strings.TrimSpace(reply), "\n") {
		line := strings.TrimSpace(raw)
		var entry headerLine
		switch {
		case fenceLen > 0:
			run := len(line) - len(strings.TrimLeft(line, string(fence)))
			if run >= fenceLen && strings.TrimSpace(line[run:]) == "" {
				fenceLen = 0
			}
		case strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~"):
			fence = line[0]
			fenceLen = len(line) - len(strings.TrimLeft(line, string(fence)))
		case line == "":
			entry.blank = true
		case pendingHeaderDivider.MatchString(line):
			entry.divider = true
		default:
			entry.dateHeader = parseDateHeader(line, allowBareWeekday)
		}
		lines = append(lines, entry)
	}
	leading := 0
	for leading < len(lines) && (lines[leading].header || lines[leading].divider) {
		leading++
	}
	trailing := len(lines)
	for trailing > leading && (lines[trailing-1].header || lines[trailing-1].divider) {
		trailing--
	}
	if trailing > 0 && !lines[trailing-1].blank && (trailing == len(lines) || !lines[trailing].divider) {
		trailing = len(lines)
	}
	var dates []dateHeader
	for _, block := range [][]headerLine{lines[:leading], lines[trailing:]} {
		if slices.ContainsFunc(block, func(line headerLine) bool { return line.aside }) {
			continue
		}
		for _, line := range block {
			if !line.date.IsZero() {
				dates = append(dates, line.dateHeader)
			}
		}
	}
	return dates
}

func parseDateHeader(line string, allowBareWeekday bool) dateHeader {
	line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "*_"))
	if strings.HasPrefix(line, "│") && strings.HasSuffix(line, "│") {
		line = strings.TrimSpace(strings.Trim(line, "│"))
	}
	bracketed := strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]")
	if bracketed {
		line = strings.TrimSpace(line[1 : len(line)-1])
	}
	field := pendingDateLabel.FindStringIndex(line)
	status := pendingStatusLabel.FindStringIndex(line)
	if field != nil {
		line = strings.TrimSpace(strings.TrimLeft(line[field[1]:], "*_"))
		status = nil
	}
	matches := pendingDateToken.FindAllStringIndex(line, -1)
	aside := pendingAside.MatchString(line)
	h := dateHeader{header: field != nil || status != nil ||
		bracketed && (len(matches) > 0 && matches[0][0] == 0 || aside)}
	h.aside = h.header && aside
	if len(matches) != 1 || aside || !h.header && !allowBareWeekday {
		return h
	}
	m := matches[0]
	atFieldStart := m[0] == 0
	if status != nil && m[0] >= status[1] {
		before := strings.TrimSpace(line[status[1]:m[0]])
		if split := strings.LastIndexAny(before, "|·–—"); split >= 0 {
			_, width := utf8.DecodeRuneInString(before[split:])
			before = strings.TrimSpace(before[split+width:])
		}
		label := pendingDateLabel.FindStringIndex(before)
		atFieldStart = before == "" || label != nil && label[1] == len(before)
	}
	token := line[m[0]:m[1]]
	if !atFieldStart || !pendingDateYear.MatchString(token) {
		return h
	}
	rest := line[m[1]:]
	tail := pendingDateHeaderTail.FindStringSubmatch(rest)
	rest = rest[len(tail[0]):]
	explicit := strings.ToLower(tail[1] + tail[2])
	if bracketed && explicit != "" {
		rest, _, _ = strings.Cut(rest, ",")
	}
	if !pendingHeaderTime.MatchString(rest) && (explicit == "" || !pendingKoreanHeaderTime.MatchString(rest)) {
		return h
	}
	if h.header || explicit != "" {
		h.date, _ = turnCalendar(memory.StoryDateOf(token))
		h.header = true
	}
	if explicit != "" {
		h.weekday = memory.ExplicitStoryWeekday(line)
	}
	return h
}

func deliveryLine(m memory.KnownMemory, names map[string]string, basis string, aware []memory.KnownAwareness) string {
	return deliveryLineOn(time.Time{}, m, names, basis, aware)
}

// deliveryStamp writes the turn and date against the scene's day
// (zero: none). With both that day and the record's turn day known, the turn
// day says how long ago it was ("12일 전", "오늘"); a time that is a plain
// relative day ("yesterday", "3일 전") is given its calendar day, read
// against the record's own turn day (the day it was said on), on the
// record's own line only. Without a known turn day the line is as before.
func deliveryStamp(today time.Time, m memory.KnownMemory, english bool) (string, memory.KnownMemory) {
	var b strings.Builder
	fmt.Fprintf(&b, "- (T%d", m.Turn)
	if m.Date != "" {
		shown := memory.DateShown(m.Date)
		if day, ok := turnCalendar(m.Date); ok {
			if ago := deliveryDaysAgo(today, day, english); ago != "" {
				shown = memory.DayText(day) + ", " + ago
			}
			if d, ok := memory.RelativeDay(m.Time, day); ok {
				m.Time += " (" + memory.DayText(d) + ")"
			}
		}
		fmt.Fprintf(&b, ", %s", shown)
	}
	b.WriteString(") ")
	return b.String(), m
}

// compositeAbout accepts a list only when every token identifies a named entity.
func compositeAbout(about string, entities map[string]string) []string {
	if !strings.Contains(about, ",") {
		return nil
	}
	parts := strings.Split(about, ",")
	for i, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" || strings.TrimSpace(entities[id]) == "" {
			return nil
		}
		parts[i] = id
	}
	return parts
}

func deliverySubjectEcho(m memory.KnownMemory, names map[string]string) bool {
	// A fact slot that only repeats its mode is not shown (deliveryMetadata),
	// so it does not stand between the subject and the body either.
	if deliveryMetadata(m, false).Slot != "" || deliveryRecordRef.MatchString(m.About) || len(compositeAbout(m.About, names)) > 0 {
		return false
	}
	subject := memory.ReferenceName(names, m.About)
	body := strings.TrimSpace(m.Body)
	if subject == "" || len(body) <= len(subject) || !strings.HasPrefix(body, subject) {
		return false
	}
	next, _ := utf8.DecodeRuneInString(body[len(subject):])
	return unicode.IsSpace(next) || strings.ContainsRune(",;:.!?", next)
}

func deliveryDocRecord(today time.Time, m memory.KnownMemory, names map[string]string, english bool) (string, memory.KnownMemory) {
	if english {
		if m.Date != "" && m.Time != "" {
			if day, ok := turnCalendar(m.Date); ok && strings.ReplaceAll(memory.CleanDate(m.Time), "-", "/") == memory.DayText(day) {
				m.Time = ""
			}
		}
		if deliverySubjectEcho(m, names) {
			m.About = ""
		}
	}
	if parts := compositeAbout(m.About, names); len(parts) > 0 {
		for i, id := range parts {
			parts[i] = memory.ReferenceName(names, id)
		}
		m.About = strings.Join(parts, ", ")
	}
	prefix, m := deliveryStamp(today, m, english)
	return prefix, deliveryMetadata(m, english)
}

func deliveryLineOn(today time.Time, m memory.KnownMemory, names map[string]string, basis string, aware []memory.KnownAwareness, locale ...bool) string {
	english := len(locale) > 0 && locale[0]
	prefix, m := deliveryDocRecord(today, m, names, english)
	name := func(id string) string {
		return memory.ReferenceName(names, id)
	}
	var b strings.Builder
	b.WriteString(prefix + memory.DocText(m, names))
	if bs := m.Basis; bs != nil {
		var parts []string
		if bs.Via != "" {
			parts = append(parts, bs.Via)
		}
		if bs.From != "" {
			var from []string
			for _, p := range memory.SourceParts(bs.From) {
				from = append(from, name(p))
			}
			parts = append(parts, "from "+strings.Join(from, ", "))
		}
		if bs.Confidence != "" {
			parts = append(parts, "confidence "+bs.Confidence)
		}
		if basis != "" {
			parts = append(parts, basis)
		}
		if len(parts) > 0 {
			b.WriteString(" | basis " + strings.Join(parts, ", "))
		}
	}
	if a := m.Affect; a != nil && strings.TrimSpace(a.Intensity+a.Persistence) != "" {
		b.WriteString(" | feeling " + strings.TrimSpace(a.Intensity+" "+a.Persistence))
	}
	if m.Expressed != "" {
		b.WriteString(" | expressed " + m.Expressed)
	}
	if m.Differs != "" {
		b.WriteString(" | differs from the facts: " + m.Differs)
	}
	if len(m.Changed) > 0 {
		b.WriteString(" | changed later: " + strings.Join(m.Changed, ", "))
	}
	b.WriteString(awarenessText(aware, names))
	return b.String()
}

func englishDelivery(input string, records []renderedRecord, names, bodies map[string]string, out Delivery, labels []boundaryLabel) (english, hangul bool) {
	hasLetter := false
	check := func(text string) {
		for _, r := range text {
			if unicode.Is(unicode.Hangul, r) {
				hangul = true
			} else if unicode.IsLetter(r) {
				hasLetter = true
			}
		}
	}
	checkNames := func(ids ...string) {
		for _, id := range ids {
			name := memory.ReferenceName(names, id)
			if name != id || !deliveryRecordRef.MatchString(id) {
				check(name)
			}
		}
	}
	checkSlot := func(slot string) {
		if _, controlled := deliverySlotLabel(slot); !controlled {
			check(slot)
		}
	}
	check(input)
	for _, lane := range [][]string{out.Names, out.SecretNames} {
		for _, line := range lane {
			// Skip the turn and relation label, leaving the two names and audience.
			_, relation, _ := strings.Cut(line, ") name/")
			_, values, _ := strings.Cut(relation, " ")
			check(values)
		}
	}
	for _, label := range labels {
		// Only budgeted named boundaries carry subjects. If grouping elides
		// one, its text is already on a delivered record in that group.
		for _, subject := range label.subjects {
			if what, ok := strings.CutPrefix(subject.full, subject.people+" (what: "); ok {
				check(strings.TrimSuffix(what, ")"))
			}
		}
	}
	for _, r := range records {
		m := deliveryMetadata(*r.memory, false)
		for _, text := range []string{m.Body, m.Time, m.Setting, m.Scope, m.Terms, m.Outcome, r.formerly} {
			check(text)
		}
		checkSlot(m.Slot)
		for _, slot := range m.Changed {
			checkSlot(slot)
		}
		checkNames(m.Owner)
		if parts := compositeAbout(m.About, names); len(parts) > 0 {
			checkNames(parts...)
		} else {
			checkNames(m.About)
		}
		checkNames(m.To...)
		checkNames(m.SeenBy...)
		if roles := m.Roles; roles != nil {
			for _, ids := range [][]string{roles.Actor, roles.Target, roles.Object, roles.Place, roles.Speaker, roles.Listener} {
				checkNames(ids...)
			}
		}
		for _, effect := range m.Effects {
			checkNames(effect.About)
			checkSlot(effect.Slot)
			check(effect.Before)
			check(effect.Value)
		}
		if bs := m.Basis; bs != nil {
			check(bodies[bs.Ref])
			checkNames(memory.SourceParts(bs.From)...)
			check(bs.Confidence)
		}
		if m.Affect != nil {
			check(m.Affect.Intensity)
		}
		for _, a := range r.aware {
			check(nameOf(names, a.Who))
			check(a.Part)
			check(a.Extent)
			check(a.Via)
		}
	}
	return hasLetter && !hangul, hangul
}

var deliveryRecordRef = regexp.MustCompile(`^[MRLS]\d+(\.\d+)?$`)

func deliveryDaysAgo(today, day time.Time, english bool) string {
	if !english {
		return memory.DaysAgo(today, day)
	}
	if today.IsZero() || day.IsZero() || today.Before(day) {
		return ""
	}
	switch n := (today.Unix() - day.Unix()) / 86400; n {
	case 0:
		return "today"
	case 1:
		return "1 day ago"
	default:
		return fmt.Sprintf("%d days ago", n)
	}
}

var deliveryModes = map[string]string{
	"정체": "identity", "상태": "state", "성향": "trait", "말투": "speech",
	"습관": "habit", "관계": "relation", "경계": "boundary", "세계 규칙": "world rule",
	"의무": "obligation", "질문·위험": "question/risk", "공동 목표": "shared goal",
}
var deliverySlots = map[string]string{
	"지금/위치": "now/location", "지금/몸": "now/body", "지금/차림·소지": "now/gear",
	"지금": "now", "위치": "location",
}
var deliveryVia = map[string]string{
	"경험": "experience", "전언": "hearsay", "추론": "inference", "소문": "rumor",
	"기억": "memory", "내면 서술": "internal narration",
}
var deliveryPersistence = map[string]string{"순간": "brief", "남음": "lingering", "누적 태도": "lasting"}
var deliveryExpression = map[string]string{"속으로만": "inward", "행동으로": "by action", "고백": "confessed", "억누름": "suppressed"}

func deliverySlotLabel(slot string) (string, bool) {
	slot = strings.TrimSpace(slot)
	if label, ok := deliverySlots[slot]; ok {
		return label, true
	}
	if label, ok := deliveryModes[slot]; ok {
		return label, true
	}
	if rest, ok := strings.CutPrefix(slot, "지금/"); ok {
		if label, ok := deliveryModes[strings.TrimSpace(rest)]; ok {
			return "now/" + label, true
		}
	}
	return "", false
}

// Translate only controlled fields on the delivery copy. DocText also
// serves embeddings and keeps reading the original stored values.
func deliveryMetadata(m memory.KnownMemory, english bool) memory.KnownMemory {
	if m.Kind == "fact" && m.Mode != "" && strings.TrimSpace(m.Slot) == strings.TrimSpace(m.Mode) {
		m.Slot = ""
	}
	if !english {
		return m
	}
	label := func(text string, labels map[string]string) string {
		if translated, ok := labels[strings.TrimSpace(text)]; ok {
			return translated
		}
		return text
	}
	if m.Kind == "fact" {
		m.Mode = label(m.Mode, deliveryModes)
		if m.Status == "active" {
			m.Status = ""
		}
	}
	if slot, ok := deliverySlotLabel(m.Slot); ok {
		m.Slot = slot
	}
	m.Changed = slices.Clone(m.Changed)
	for i, changed := range m.Changed {
		if slot, ok := deliverySlotLabel(changed); ok {
			m.Changed[i] = slot
		}
	}
	m.Effects = slices.Clone(m.Effects)
	for i, effect := range m.Effects {
		if slot, ok := deliverySlotLabel(effect.Slot); ok {
			m.Effects[i].Slot = slot
		}
	}
	if m.Basis != nil {
		basis := *m.Basis
		basis.Via = label(basis.Via, deliveryVia)
		m.Basis = &basis
	}
	if m.Affect != nil {
		affect := *m.Affect
		affect.Persistence = label(affect.Persistence, deliveryPersistence)
		m.Affect = &affect
	}
	m.Expressed = label(m.Expressed, deliveryExpression)
	return m
}

// similarities are the cosine similarities of the records' stored vectors
// to the query vector, computed here from the stored bytes (1.1: no MariaDB
// vector function, so a server older than 11.7 serves too). A record without
// a vector, or a zero vector, has no similarity.
func (d *DB) similarities(model string, query []float32, ids []string) (map[string]float64, error) {
	q, norm, err := similarityQuery(query)
	if err != nil {
		return nil, err
	}
	scores, _, _, _, err := d.scoreVectors(model, ids, q, norm, nil, 0, false)
	return scores, err
}

// bodyOnly delivers the body section alone, kept as text.
func bodyOnly(out *Delivery, lines []string) {
	if len(lines) == 0 {
		return
	}
	all := append([]string{body.Header}, lines...)
	for _, l := range all {
		out.BodyChars += len([]rune(l)) + 1
	}
	out.Block = deliveryBlock(all)
	out.BlockChars = len([]rune(out.Block))
	out.RetainedBlock = out.Block
}
