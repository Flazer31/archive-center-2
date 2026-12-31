package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	// LazyWhole defers independent basis expansion until a consumer reads a line.
	LazyWhole bool
	// BlendRecent ranks the general lane by the input and the preceding turn
	// together when the input is too short to say what it is about
	// (blendedQuery, 2.3). Off: the input alone, as before.
	BlendRecent bool
	// Snapshot, when set, keeps the reads and the ranking of the first Deliver
	// it is given to; the later ones of the same request (the wide list, the
	// chosen set) render from it with their own Chars, Secret, Body, Only and
	// LazyWhole. For one request's sequential calls only.
	Snapshot *DeliverySnapshot
}

// DeliverySnapshot is what Deliver read and ranked for one request, before
// any ceiling is looked at. The zero value is an empty holder.
type DeliverySnapshot struct {
	render      func(DeliveryRequest) (Delivery, error)
	sceneKnown  *memory.Known
	db          *DB
	epoch       uint64
	vectorEpoch uint64
	scopeHash   [sha256.Size]byte
	failed      bool
	scope       []memory.ScopedTurn
	req         DeliveryRequest
	reads       int
}

// Reads is how many times the holder's memory was read and ranked.
func (s *DeliverySnapshot) Reads() int { return s.reads }

// ScopeDigest identifies the story scope captured by this delivery read.
func (s *DeliverySnapshot) ScopeDigest() string {
	if s == nil || s.render == nil {
		return ""
	}
	return fmt.Sprintf("%x", s.scopeHash)
}

// Fresh reports whether the reads are still valid.
func (s *DeliverySnapshot) Fresh() bool {
	if s == nil || s.render == nil || s.failed || s.epoch != s.db.knownEpoch() {
		return false
	}
	epoch, busy := s.db.vectorSnapshotState()
	return !busy && s.vectorEpoch == epoch
}

func deliveryScopeHash(scope []memory.ScopedTurn) [sha256.Size]byte {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, t := range scope {
		_ = enc.Encode(t)
		_ = enc.Encode(t.OwnSource())
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// serves reports whether the kept reads are those d.Deliver(scope, req)
// would make: the same chat view, texts, vectors and model, and no stored
// memory changed since (a secret or an edit made while a preprocessing model
// answered is read again, as it was before the reads were shared).
func (s *DeliverySnapshot) serves(d *DB, scope []memory.ScopedTurn, req DeliveryRequest) bool {
	return s.Fresh() && s.db == d &&
		len(s.scope) == len(scope) && (len(scope) == 0 || &s.scope[0] == &scope[0]) && s.scopeHash == deliveryScopeHash(scope) &&
		s.req.Input == req.Input && s.req.Model == req.Model && s.req.BlendRecent == req.BlendRecent && slices.Equal(s.req.Payload, req.Payload) &&
		slices.Equal(s.req.Query, req.Query) && slices.Equal(s.req.RecentQuery, req.RecentQuery)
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
	Candidates       int      `json:"candidates"`           // records chosen for the scene or pinned; not the facts attached to an event, nor records only anchors reached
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
	Trace            []TraceRow                `json:"-"`
	LineMap          []DeliveryLineEntry       `json:"line_map,omitempty"`
	OutcomeBreakdown *DeliveryOutcomeBreakdown `json:"outcome_breakdown,omitempty"`
	LineStats        *DeliveryLineStats        `json:"line_stats,omitempty"`
	// Lines are the delivered records' rendered lines, one per IDs entry
	// (a record's own line breaks kept): what a preprocessing mode shows a
	// model for each record.
	Lines []string `json:"-"`
	// Whole are the same lines before a shared basis is cut out of them: a
	// record whose body another line quotes keeps its own body here
	// ("event [text B1]" in Lines is the whole event). The decision model is
	// asked of one line at a time from Whole; asked of the stub, it called a
	// needed secret event unrelated in every run (S-026 M6, 0.72-0.81; 0.24
	// asked whole, 11-16). Every basis quote in Whole is self-contained
	// and independent of the delivery's temporary B marks.
	Whole     []string `json:"-"`
	wholeLine func(int) string
	// Names are the name relation lines (an alias, a true name) whose name
	// the scene uses, in the room the records left and shown first, counted
	// in Chars (1.2 #6); SecretNames those kept from someone, counted in
	// SecretChars. Not records, so not in IDs or Lines.
	Names       []string `json:"-"`
	SecretNames []string `json:"-"`
	// Ledger are the change ledger's lines (deliver_ledger.go), in the room
	// the general lane left, counted in Chars; SecretLedger those with a
	// protected change, counted in SecretChars. Not records either.
	Ledger       []string `json:"-"`
	SecretLedger []string `json:"-"`
	// the stored words in both, for the language check
	ledgerSaid, secretLedgerSaid string
	ledgerMemoryIDs              [2][][]string
	// Preprocess is what a preprocessing mode did for this delivery (set by
	// the request handler; the HUD shows it)
	Preprocess *PreprocessRecord `json:"-"`
	// Narrative is what narrative support did (set by the request handler)
	Narrative *NarrativeRecord `json:"-"`
}

// WholeLine returns the independent, uncompressed line for a selected record.
func (d Delivery) WholeLine(i int) string {
	if i < 0 || i >= len(d.IDs) {
		return ""
	}
	if d.wholeLine != nil {
		return d.wholeLine(i)
	}
	if i < len(d.Whole) {
		return d.Whole[i]
	}
	return ""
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
	echo        echoAliases // the delivery's echo aliases the line was written with
	textMark    string      // the B mark defined or referenced by a shared body
	textDefines bool
	basisShared bool // the quote in basis was moved into its source line
	// the replaced effects as this line's audience may read them
	replaced   map[string]bool
	invalidWas map[string]bool
	// the date an unrestricted general line's stamp shows, counted for date
	// grouping when it was taken ("" for a line never grouped)
	dateHdr   string
	sourceIDs []string
	mergedIDs []string
	charge    int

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
	snap := req.Snapshot
	req.Snapshot = nil
	if snap != nil && snap.serves(d, scope, req) {
		return snap.render(req)
	}
	vectorEpoch, vectorBusy := d.vectorSnapshotState()
	epoch := d.knownEpoch() // before the reads: a change during them is seen as one
	var vectorReadFailed bool
	var sceneKnown memory.Known
	render, out, err := d.prepareDelivery(scope, req, &vectorReadFailed, &sceneKnown)
	if err != nil {
		if snap != nil {
			snap.render = nil
		}
		return out, err
	}
	if snap != nil {
		frozen := req
		frozen.Query = slices.Clone(req.Query)
		frozen.RecentQuery = slices.Clone(req.RecentQuery)
		frozen.Payload = slices.Clone(req.Payload)
		*snap = DeliverySnapshot{render: render, sceneKnown: &sceneKnown, db: d, epoch: epoch, vectorEpoch: vectorEpoch, scope: scope, scopeHash: deliveryScopeHash(scope), req: frozen, failed: vectorReadFailed || vectorBusy, reads: snap.reads + 1}
	}
	return render(req)
}

// prepareDelivery makes Deliver's reads and ranking, none of which look at a
// ceiling or a chosen set, and returns the rendering: selection under the
// request's ceilings, basis expansion, the replay after contrast, names and
// labels, all counted anew at each call. Calls to one rendering are
// sequential (the awareness book keeps its answers between them).
func (d *DB) prepareDelivery(scope []memory.ScopedTurn, req DeliveryRequest, vectorReadFailed *bool, sceneKnown *memory.Known) (func(DeliveryRequest) (Delivery, error), Delivery, error) {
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
		turnTexts[i] = memory.TurnText(memory.SourceWithoutReasoning(t.Source))
		if i >= cut {
			text.WriteByte('\n')
			text.WriteString(turnTexts[i])
		}
	}
	var clock sceneClock
	k, place, err := d.readKnownScopeClock(scope, true, false, &clock, nil)
	if err != nil {
		return nil, out, err
	}
	*sceneKnown = k
	today := clock.day
	// F1 (1.11): the user moved the story past its last recorded day without
	// naming the new one. That day is the last recorded one, not today: the
	// header says so, and no line counts days from it ("오늘", "1일 전").
	// Each record's own date and its relative time read against that date
	// stay as they are.
	stampToday := today
	if clock.transitioned {
		stampToday = time.Time{}
	}
	standing := memory.StandingTargets(k)
	// C18 flags (memory_hold.go): a muted memory is never delivered; a
	// pinned one is taken first, without Select or ranking
	scopeJobs := make([]int64, 0, len(place))
	for j := range place {
		scopeJobs = append(scopeJobs, j)
	}
	holds, err := d.holdsOf(scopeJobs)
	if err != nil {
		return nil, out, err
	}
	names := map[string]string{}
	for _, nm := range k.Names {
		names[nm.ID] = nm.Name
	}
	// what a view's basis can point to: a record, or a value an event set
	bodies := deliveryBasisBodies(k, standing, holds)
	awareness := newAwarenessEvaluator(k, names, bodies, holds)
	book, nameProtection := awareness.book, awareness.nameProtection
	// Effect-based quotations use the same prior-value checks as the line
	// that owns the effect. The independent WholeLine uses these bodies too.
	for i := range k.Memories {
		m := &k.Memories[i]
		for j, effect := range m.Effects {
			if effect.Before == "" || !awareness.hasProtectedPriors && len(m.Was) == 0 && len(effect.Was) == 0 {
				continue
			}
			ref := m.EffectRef(j)
			if bodies[ref] != "" {
				effect.EffectUID = m.EffectSlot(j)
				p, _ := awareness.evaluate(m, AwarenessPlacement{})
				if !awareness.beforeAllowed(m, effect, p) {
					effect.Before = ""
					awareness.setEffectBasis(ref, deliveryEffectBasis(m.Body, effect))
				}
			}
		}
	}
	secret, byID := book.secret, book.byID
	projection := memory.ProjectKnown(k, book.closed)
	sup := projection.Superseded
	kept := memory.KeptEvents(k)
	// what each line may show as replaced: never on the word of a record kept
	// from somebody the line is not kept from (deliver_ledger.go)
	replaced := supersededForAudience(k, replacedValues{sup, kept, projection.PartlyChanged, awareness.otherWas, awareness.invalidWas}, book, func(m *memory.KnownMemory) RecordProtection {
		p, _ := awareness.evaluate(m, AwarenessPlacement{})
		return p
	})
	echo := deliveryEchoAliases(replaced.public, secret)
	whole := replaced.whole()
	inheritPins(k, place, cut, whole, holds, book, nameProtection, replaced)
	status := maps.Clone(book.closed)
	for id := range status {
		if !replaced.protected[id] {
			delete(status, id)
		}
	}
	maps.Copy(status, replaced.publicClosed)
	statusChanged := !maps.Equal(status, book.closed)
	if !maps.Equal(whole, sup) || statusChanged {
		projection = projection.WithSuperseded(whole, status)
	}
	sel := projection.Select(text.String(), turnTexts[:cut])
	if statusChanged || len(k.Relations) != len(replaced.public.Relations) || len(k.Memories) != len(replaced.public.Memories) || len(k.Links) != len(replaced.public.Links) {
		public := replaced.selectPublic(text.String(), turnTexts[:cut])
		chosen := make(map[string]memory.KnownMemory, len(sel.Memories)+len(public.Memories))
		for _, m := range sel.Memories {
			if replaced.protected[m.ID] {
				chosen[m.ID] = m
			}
		}
		for _, m := range public.Memories {
			chosen[m.ID] = m
		}
		sel.Memories = sel.Memories[:0]
		for _, m := range k.Memories {
			if picked, ok := chosen[m.ID]; ok {
				sel.Memories = append(sel.Memories, picked)
			}
		}
	}
	var cands, pinned []candidate
	for i := range sel.Memories {
		m := &sel.Memories[i]
		// a value a later record replaced is not delivered (current values
		// only; measured 2026-10-25: Select's earlier values and current
		// values of events shown alone were 1 needed of 40 lines judged)
		if p := place[m.Job]; !m.InvalidKind && p < cut && !whole[m.ID] && holds[m.ID] == "" {
			cands = append(cands, candidate{id: m.ID, pos: p, mem: m})
		}
	}
	for i := range k.Memories {
		m := &k.Memories[i]
		if p := place[m.Job]; !m.InvalidKind && holds[m.ID] == HoldPin && p < cut && !whole[m.ID] {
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
			return nil, out, err
		}
		similarities = append(similarities, sim)
		if len(req.RecentQuery) > 0 {
			if recentErr != nil {
				*vectorReadFailed = true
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
	alone := map[string]string{}
	singleRank := order
	secretAsShown := func(m *memory.KnownMemory, completes string) bool {
		p, _ := awareness.evaluate(m, AwarenessPlacement{Completes: completes})
		return p.Retained
	}
	selected := make(map[string]bool, len(cands))
	for _, c := range cands {
		selected[c.id] = true
	}
	// A retained event is excluded from general event expansion. Its current
	// public open obligations still qualify independently when they carry no
	// protection even without their parent. Ordinary completing facts keep
	// their event-dependent eligibility.
	for _, c := range completion {
		at := parent[c.id]
		if isObligation(c.mem) && secretAsShown(byID[at], "") && !secretAsShown(c.mem, at) {
			selected[c.id] = true
		}
	}
	current := make(map[string]bool, len(facts))
	for i := range facts {
		current[facts[i].ID] = true
	}
	publicAnchors := newSceneAnchors(replaced.public, place, scope, cut, n, req.Input, lex, turnTexts[cut:n])
	opt := generalOptions{lex: lex, parent: parent, texts: turnTexts[cut:n], closedViews: projection.ClosedViews, publicAnchors: &publicAnchors, publicLinks: replaced.public.Links}
	generalQuery := blendedQuery(req) // req.Query unless the request asks for more
	if len(req.Query) > 0 {
		// this chat's records only (k is its read scope); no stored vector
		// table or another size reads as none
		opt.nearPassing = func(ids []string, bar simBar) map[string]float64 {
			ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return parent[id] != "" })
			near, err := d.similaritiesPassing(req.Model, generalQuery, ids, bar.passes)
			if err != nil {
				*vectorReadFailed = true
				log.Printf("memory delivery: vector entry skipped: %v", err)
				return map[string]float64{}
			}
			return near
		}
	}
	population := d.vectorPopulation(nil)
	general, lanes, generalWhy, generalSim, generalSum, anchors, err := generalOrderNear(k, place, scope, cut, n, req.Input, replaced.general(whole), holds, selected, current,
		func(m *memory.KnownMemory) bool { return secretAsShown(m, "") },
		func(ids []string) (map[string]float64, []float64, int, error) {
			if len(req.Query) == 0 {
				return map[string]float64{}, nil, 0, nil
			}
			population = d.vectorPopulation(ids)
			return d.similaritiesWithSum(req.Model, generalQuery, ids)
		}, opt)
	if err != nil {
		return nil, out, err
	}
	isPinned := map[string]bool{}
	for _, c := range pinned {
		isPinned[c.id] = true
	}
	pinnedCompletions := map[string][]candidate{}
	pinnedChild := map[string]bool{}
	for i := range facts {
		m := &facts[i]
		at, _, _ := strings.Cut(m.At, ".")
		if isPinned[at] && events[at] && holds[m.ID] == "" && place[m.Job] < cut {
			pinnedCompletions[at] = append(pinnedCompletions[at], candidate{id: m.ID, pos: place[m.Job], mem: m})
			pinnedChild[m.ID] = true
		}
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
	// So does a current fact of the event's own turn that names no event it
	// was recorded at, when a basis or a stored cause or condition ties the two
	// (2.3): one step from the event, each fact with one event, charged once.
	var ties map[string][]string
	for i := range facts {
		m := &facts[i]
		if m.At != "" || inGeneral[m.ID] != nil || isPinned[m.ID] || holds[m.ID] != "" || place[m.Job] >= cut || secretAsShown(m, "") {
			continue
		}
		if ties == nil {
			ties = causalTies(replaced.public.Links)
		}
		var from []string
		if m.Basis != nil {
			from = append(from, strings.SplitN(m.Basis.Ref, ".", 2)[0])
		}
		for _, id := range append(from, ties[m.ID]...) {
			if event := inGeneral[id]; event != nil && generalEvent[id] && event.Job == m.Job {
				completes[id] = append(completes[id], candidate{id: m.ID, pos: place[m.Job], mem: m})
				inGeneral[m.ID] = m
				break
			}
		}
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
	// Only the sign of a contrast is read: true is a value above 0.
	var contrast map[string]bool
	removed := func(id string) bool {
		positive, present := contrast[id]
		m := inGeneral[id]
		// the secret lane is never trimmed by contrast (1.2:
		// TestDeliverContrastKeepsSecretLane)
		if !present || positive || holds[id] == HoldPin || pinnedChild[id] || m == nil {
			return false
		}
		_, rankedGeneral := lanes[id]
		// a current open obligation keeps its place while the request shows
		// turns (1.9); with no window a standalone question is not flooded by
		// unrelated open obligations the contrast set aside (1.11 Phase 3D:
		// BEAM 100K/1M window 0)
		return !rankedGeneral || (!anchors.refersToAbsent(m) && !(cut < n && current[id] && generalLane(m) == laneOpen))
	}
	order = nil
	eventStarts := map[int][]int{} // bundle length -> positions in the general order
	placeBundles := func() {
		clear(eventStarts)
		clear(placed)
		clear(alone)
		order = order[:0]
		placeGeneral := func(c candidate) {
			order = append(order, c)
			placed[c.id] = true
		}
		for _, c := range pinned {
			placeGeneral(c)
			for _, f := range pinnedCompletions[c.id] {
				parent[f.id] = c.id
				placeGeneral(f)
			}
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
	contrast, err = d.contrastPositive(req.Model, req.Query, pool)
	if err == nil && len(req.Query) > 0 && len(order) > 1 {
		// the delivered order's center: the general records' unit vectors
		// were summed when their similarities were read; the rest of the
		// order (pinned, completing facts, the secret lane) is read here
		inPool := map[string]bool{}
		for _, c := range general {
			inPool[c.id] = true
		}
		// Keep exactly the general records contributing to the center,
		// excluding entries admitted by proximity and records later ended.
		population.general = slices.DeleteFunc(population.general, func(id string) bool { return !inPool[id] })
		var rest, scored []string
		for _, c := range order {
			if !inPool[c.id] {
				rest = append(rest, c.id)
			}
			if _, scoredAlready := contrast[c.id]; !scoredAlready {
				scored = append(scored, c.id)
			}
		}
		population.rest = rest // vectorPopulation.sum repeats the two passes below
		sum, count := make([]float64, len(req.Query)), generalSum.count
		copy(sum, generalSum.sum)
		moreErr := d.unitVectors(req.Model, len(req.Query), rest, func(_ string, v []float64) {
			count++
			for i := range sum {
				sum[i] += v[i]
			}
		})
		var more map[string]bool
		if moreErr == nil {
			more, moreErr = d.contrastPositiveAgainst(req.Model, req.Query, sum, count, scored, func(id string) bool {
				return generalWhy[id] == WhyNear
			}, population)
		}
		if moreErr != nil {
			*vectorReadFailed = true
			log.Printf("scene contrast of the general order skipped: %v", moreErr)
		} else {
			if contrast == nil {
				contrast = map[string]bool{}
			}
			for id, v := range more {
				if _, ok := contrast[id]; !ok {
					contrast[id] = v
				}
			}
		}
	}
	if err != nil {
		*vectorReadFailed = true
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
	generalNames, secretNames := aliasLines(k, anchors, book, nameProtection)
	weekday := sceneWeekday(scope[past:], today)
	fullAnchors := anchors
	if len(k.Relations) != len(replaced.public.Relations) || len(k.Memories) != len(replaced.public.Memories) {
		fullAnchors = newSceneAnchors(k, place, scope, cut, n, req.Input, lex, turnTexts[cut:n])
	}
	ledger := changeLedger(ledgerSource{
		k: k, place: place, cut: cut, n: n, shown: append([]string{req.Input}, turnTexts[cut:n]...),
		sup: sup, publicSup: replaced.line(nil, false).sup, holds: holds, anchors: fullAnchors, publicAnchors: anchors,
		book: book, names: names, nameProtection: nameProtection,
		awareness:    awareness,
		publicWhoKey: awarenessWhoKey(names, awarenessPublicIDs(replaced.public, book.aware, names)),
		standing:     standing, replaced: replaced,
	})
	render := deliveryRendering{
		ledger: ledger, attendance: newAttendance(k, book, anchors, names, holds, nameProtection),
		k: k, clock: clock, today: today, stampToday: stampToday, weekday: weekday,
		standing: standing, book: book, kept: kept, sup: sup, replaced: replaced, holds: holds,
		order: order, rank: rank, parent: parent, sim: sim, generalWhy: generalWhy,
		isPinned: isPinned, pinnedChild: pinnedChild, contrasted: len(contrast) > 0, removed: removed,
		names: names, bodies: bodies, echo: echo, nameProtection: nameProtection, awareness: awareness,
		generalNames: generalNames, secretNames: secretNames, baseline: baseline, initialAlone: initialAlone,
	}
	render.admission, render.duplicateRecords = observeDeliveryAdmission(k.Memories, scope, order, place, cut, whole, holds, replaced.protected)
	return render.deliver, out, nil
}

func (replaced *audienceReplaced) selectPublic(text string, earlier []string) memory.Selection {
	publicProjection := replaced.publicProjection
	if !replaced.hasPublicProjection {
		publicProjection = memory.ProjectKnown(replaced.public, replaced.publicClosed)
	}
	public := publicProjection.Select(text, earlier)
	replaced.publicProjection = memory.KnownProjection{}
	replaced.hasPublicProjection = false
	return public
}

// DeliverySettings are the settings a memory request reads before it chooses.
// Each keeps the error its own read gives, for the caller to treat as before.
type DeliverySettings struct {
	TTL            CacheTTLSettings
	TTLErr         error
	Chars          int
	Secret         int
	BudgetsErr     error
	Body           body.Toggles
	BodyErr        error
	Placement      string
	Anchor         string
	PlacementErr   error
	Transport      string
	TransportErr   error
	UserRole       bool // the memory goes as user messages; off when not readable
	Cache          CacheSettings
	PreprocessMode string // for the TTL-bypass trace
}

// DeliverySettings reads them in one statement. When that read fails, or a
// value in it is not what its own reader accepts, the setting is read with
// CacheTTLSettings, MemoryBudgets, BodyTracking, MemoryPlacement or
// MemoryTransport, whose result and error stand.
func (d *DB) DeliverySettings() DeliverySettings {
	values := map[string]string{}
	readErr := d.each(`SELECT name, value FROM settings WHERE name IN (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		[]any{ttlGuardSetting, ttlWindowSetting, "memory_chars", "secret_chars", "body_tracking", "memory_placement", "memory_anchor", "memory_transport_mode", userRoleSetting,
			shiftCachePointSetting, cacheInRateSetting, cacheOutRateSetting, "prep_mode"},
		func(rows *sql.Rows) error {
			var name, value string
			if err := rows.Scan(&name, &value); err != nil {
				return err
			}
			values[name] = value
			return nil
		})
	number := func(name string, to *int) bool {
		value, saved := values[name]
		if !saved {
			return true
		}
		n, err := strconv.Atoi(value)
		if err == nil {
			*to = n
		}
		return err == nil
	}
	s := DeliverySettings{Chars: DefaultMemoryChars, Secret: DefaultSecretChars, UserRole: values[userRoleSetting] == "true", Cache: cacheSettingsOf(values)}
	s.PreprocessMode = values["prep_mode"]
	if readErr != nil || !number(ttlGuardSetting, &s.TTL.Guard) || !number(ttlWindowSetting, &s.TTL.Window) {
		s.TTL, s.TTLErr = d.CacheTTLSettings()
	} else if s.TTL.Guard > 0 && s.TTL.Window == 0 {
		s.TTL.Window = 300
	}
	if readErr != nil || !number("memory_chars", &s.Chars) || !number("secret_chars", &s.Secret) {
		s.Chars, s.Secret, s.BudgetsErr = d.MemoryBudgets()
	}
	raw, saved := values["body_tracking"]
	if readErr != nil || saved && json.Unmarshal([]byte(raw), &s.Body) != nil {
		s.Body, s.BodyErr = d.BodyTracking()
	}
	if readErr != nil {
		s.Placement, s.Anchor, s.PlacementErr = d.MemoryPlacement()
		s.Transport, s.TransportErr = d.MemoryTransport()
		s.UserRole, _ = d.UserRoleDelivery()
		s.Cache, _ = d.CacheSettings()
		return s
	}
	mode, saved := values["memory_placement"]
	if !saved {
		mode = "auto"
	}
	s.Placement, s.Anchor = memory.PlacementMode(mode), values["memory_anchor"]
	s.Transport = MemoryTransportMode(values["memory_transport_mode"])
	return s
}

// deliveryRendering is one prepared delivery: everything Deliver read and
// ranked. deliver only reads it.
type deliveryRendering struct {
	k                         memory.Known
	clock                     sceneClock
	today, stampToday         time.Time
	weekday                   int
	standing                  map[string]bool
	book                      *AwarenessBook
	kept, sup                 map[string]bool
	replaced                  *audienceReplaced // what a line of one audience shows of kept and sup
	holds                     map[string]string
	order                     []candidate
	rank                      map[string]int
	parent                    map[string]string
	sim                       map[string]float64
	generalWhy                map[string]string
	isPinned, pinnedChild     map[string]bool
	contrasted                bool // a contrast was read: selected records are replayed without the removed ones
	removed                   func(string) bool
	names, bodies             map[string]string
	echo                      echoAliases
	nameProtection            nameProtector
	awareness                 *AwarenessEvaluator
	generalNames, secretNames []string
	ledger                    []ledgerEntry
	attendance                attendance
	baseline                  Delivery
	initialAlone              map[string]string
	admission                 DeliveryOutcomeBreakdown
	duplicateRecords          [2]int
}

func (r *deliveryRendering) deliver(req DeliveryRequest) (Delivery, error) {
	k, clock, today, stampToday, weekday := r.k, r.clock, r.today, r.stampToday, r.weekday
	standing, book, sup, holds := r.standing, r.book, r.sup, r.holds
	order, rank, parent, sim, generalWhy := r.order, r.rank, r.parent, r.sim, r.generalWhy
	isPinned, pinnedChild, removed := r.isPinned, r.pinnedChild, r.removed
	names, bodies, echo := r.names, r.bodies, r.echo
	nameProtection, awareness := r.nameProtection, r.awareness
	generalNames, secretNames := r.generalNames, r.secretNames
	baseline, initialAlone := r.baseline, r.initialAlone
	secret, byID, closed := book.secret, book.byID, book.closed
	contrasted := r.contrasted
	dedupReferenced := sync.OnceValue(func() map[string]bool { return referencedDeliveryIDs(k, r.ledger) })
	pass := func(english bool, dateReserve int, held []heldLine) (Delivery, []renderedRecord, []boundaryLabel) {
		out, alone := baseline, maps.Clone(initialAlone)
		out.Trace = slices.Clone(out.Trace)
		out.Chars += dateReserve
		// the room held for ledger lines counts as used until they are written
		// (sayChanges), or a record that says the same is taken
		room, roomFor := [2]int{}, map[string][2]int{}
		for _, h := range held {
			lane := 0
			if h.secret {
				lane = 1
			}
			room[lane] += h.size
			own := roomFor[h.record]
			own[lane] += h.size
			roomFor[h.record] = own
		}
		out.Chars += room[0]
		out.SecretChars += room[1]
		var lines []string
		var rendered []renderedRecord
		// A basis text shown once gets a mark (B1, B2, ...).
		marks := map[string]string{}
		markSecret := map[string]bool{}
		nextMark := 1
		lastSize, lastSecret := 0, false
		// a secret view whose basis is a non-event record already shown on a general line
		// refers to that line's text (1.2): the definition goes on the source
		// line, its few added chars counted in the general lane, instead of the
		// whole text quoted again on the secret line
		generalShown := map[string]int{}
		sourceDef := map[string]string{}
		// The records charged to the same lane as their retained transport.
		secretCounted := map[string]bool{}
		mandatoryBoundary := map[string]int{}
		// A was boundary protects the replacement, but does not itself grant
		// permission to quote the earlier value in a formerly suffix.
		formerlyAware := map[string][]memory.KnownAwareness{}
		// the unrestricted general lines taken per shown date: a later line
		// of a date is charged what it adds once the lines of that date are
		// written under one date header (dateGroupedLines)
		dateTaken := dateGrouping{}
		// A shared basis spanning distinct date headers must retain its
		// definition/reference order even when other dates are grouped.
		basisDates := map[string]string{}
		crossDate := map[string]bool{}
		for _, c := range order {
			if bs := c.mem.Basis; bs != nil && bs.Ref != "" && bodies[bs.Ref] != "" {
				p, _ := awareness.evaluate(c.mem, AwarenessPlacement{Completes: alone[c.id], AlongsideParent: parent[c.id] != ""})
				if p.Retained {
					continue
				}
				header := deliveryDateHeader(stampToday, *c.mem, english)
				if first, ok := basisDates[bs.Ref]; ok && first != header {
					crossDate[bs.Ref] = true
				}
				basisDates[bs.Ref] = header
				if source := byID[bs.Ref]; source != nil && deliveryDateHeader(stampToday, *source, english) != header {
					crossDate[bs.Ref] = true
				}
			}
		}
		take := func(c candidate) bool {
			p := AwarenessPlacement{Completes: alone[c.id], AlongsideParent: parent[c.id] != ""}
			protection, boundary := awareness.evaluate(c.mem, p)
			for _, a := range protection.Unresolved {
				if !slices.Contains(boundary.rows, a) {
					boundary.rows = append(boundary.rows, a)
				}
			}
			boundary.shownSecret = protection.Retained
			boundary.secretLane = protection.Retained
			lastSize, lastSecret = 0, protection.Retained
			if emptyDeliveryRecord(*c.mem, protection) {
				return false
			}
			closedBy, isClosed := r.replaced.publicClosed[c.id]
			if protection.Retained {
				closedBy, isClosed = closed[c.id]
			}
			if isClosed {
				base, _, _ := strings.Cut(closedBy.Ref, ".")
				if holds[base] == HoldMute {
					isClosed = false
				} else if closing := byID[base]; closing != nil && protection.Retained {
					source, _ := awareness.evaluate(closing, AwarenessPlacement{})
					isClosed = coversBoundaries(protection.Unresolved, source.Unresolved)
				}
			}
			basis, newMark, sourceAdded := "", "", 0
			if bs := c.mem.Basis; bs != nil && bodies[bs.Ref] != "" {
				if mk, ok := marks[bs.Ref]; ok && (boundary.shownSecret || !markSecret[bs.Ref]) {
					basis = "based on " + mk
				} else {
					newMark = "B" + strconv.Itoa(nextMark)
					basis = "based on " + newMark + " \"" + bodies[bs.Ref] + "\""
					if i, ok := generalShown[bs.Ref]; boundary.secretBeforeWas && ok && rendered[i].memory.Kind != "event" {
						r := rendered[i]
						m := deliveryEcholessWith(*r.memory, names, r.echo)
						m.Body = "[text " + newMark + "=\"" + r.memory.Body + "\"]"
						defined := deliveryLineWith(r.today, m, names, r.echo, r.basis, r.aware, r.english)
						if added := lineSize(defined) - lineSize(lines[i]); added > 0 && out.Chars+added <= req.Chars {
							basis, sourceAdded = "based on "+newMark, added
						}
					}
				}
			}
			formerlyAware[c.id] = boundary.beforeWas
			isSecret := boundary.secretLane
			carriedAwareness := boundary.rows
			own := distinctAwareness(carriedAwareness)
			past := r.replaced.publicValues
			if protection.Retained {
				past = r.replaced.line(book.Hidden(protection), protection.Retained)
			}
			values := currentValues(*c.mem, past.kept, past.sup)
			values.Effects = slices.Clone(values.Effects)
			for i, effect := range values.Effects {
				effect.EffectUID = values.EffectSlot(i)
				if (effect.Before != "" || effect.Delta != "") && !awareness.beforeAllowed(c.mem, effect, protection) {
					values.Effects[i].Before = ""
					values.Effects[i].Delta = ""
				}
			}
			values = withoutRepeatedRoles(pastStates(values, past.sup), names)
			values.Changed = past.partly[c.id]
			if isClosed {
				values.Status = closedBy.Status
			}
			shown := memory.VisibleStandingMemory(standing, values)
			line := deliveryLineWith(stampToday, shown, names, echo, basis, own, english)
			// only a general-lane line with no boundary of its own is grouped
			// under its date; a secret or awareness line keeps its whole stamp
			dateHdr := ""
			crossDateBasis := crossDate[c.id] || c.mem.Basis != nil && c.mem.Basis.Ref != "" && bodies[c.mem.Basis.Ref] != "" && crossDate[c.mem.Basis.Ref]
			if !isSecret && !boundary.shownSecret && len(own) == 0 && !crossDateBasis {
				dateHdr = deliveryGroupDate(line, shown.Turn, deliveryDateHeader(stampToday, shown, english))
			}
			// Trace keeps the standalone record size; only the general budget
			// receives the credit for sharing a date header.
			size := lineSize(line)
			charge := size - dateTaken.discount(dateHdr)
			if isSecret {
				full := memory.RenderKnown(memory.Selection{Memories: []memory.KnownMemory{values}, Awareness: own, Standing: standing}, sup)
				size = recordSize(full, line)
				charge = size
			}
			if !isSecret && sourceAdded > 0 && out.Chars+charge+sourceAdded > req.Chars {
				// the line and the chars it adds to its source line are counted
				// together in the general lane; when both do not fit, the basis
				// is quoted on this line as before
				basis = "based on " + newMark + " \"" + bodies[c.mem.Basis.Ref] + "\""
				sourceAdded = 0
				line = deliveryLineWith(stampToday, shown, names, echo, basis, own, english)
				size = lineSize(line)
				charge = size - dateTaken.discount(dateHdr)
			}
			shownSecret := boundary.shownSecret
			extra := 0
			if shownSecret {
				r := renderedRecord{memory: &shown, carried: carriedAwareness}
				if at := parent[c.id]; at != "" && out.SecretIDs[at] {
					r.parentShown = at
				}
				subjects := map[string]bool{}
				for _, a := range protection.Unresolved {
					subjects[a.Target] = true
				}
				if len(subjects) >= 2 {
					label := namedBoundary(r, names, secret, bodies, book.whoKey)
					extra = max(0, utf8.RuneCountInString(label.suffix)-utf8.RuneCountInString(plainBoundary(own, names).suffix))
				}
			}
			lastSize, lastSecret = size+extra, shownSecret
			if extra > 0 && extra > req.Secret-out.SecretChars {
				return false
			}
			if isSecret {
				if out.SecretChars+size+extra > req.Secret {
					return false
				}
				out.SecretChars += size
			} else {
				if out.Chars+charge > req.Chars {
					return false
				}
				out.Chars += charge
			}
			out.SecretChars += extra
			if extra > 0 {
				mandatoryBoundary[c.id] = extra
			}
			if newMark != "" {
				marks[c.mem.Basis.Ref] = newMark
				markSecret[c.mem.Basis.Ref] = shownSecret && sourceAdded == 0
				nextMark++
			}
			if sourceAdded > 0 {
				sourceDef[c.mem.Basis.Ref] = newMark
				out.Chars += sourceAdded
			}
			if !shownSecret {
				generalShown[c.id] = len(lines)
			}
			if isSecret {
				secretCounted[c.id] = true
			}
			dateTaken.add(dateHdr)
			lines = append(lines, line)
			rendered = append(rendered, renderedRecord{memory: &shown, basis: basis, aware: own, carried: carriedAwareness, today: stampToday, english: english, echo: echo, dateHdr: dateHdr, replaced: past.sup, invalidWas: past.invalidDirectWas[c.id], charge: charge})
			if isClosed && values.Status != c.mem.Status {
				ref, _, _ := strings.Cut(closedBy.Ref, ".")
				if byID[ref] != nil {
					rendered[len(rendered)-1].sourceIDs = []string{ref}
				}
			}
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
			}
			if req.Only != nil && !req.Only[c.id] && holds[c.id] != HoldPin && !pinnedChild[c.id] {
				notChosen[c.id] = true
				row.Result = "not_chosen"
				out.Trace = append(out.Trace, row)
				continue
			}
			own := roomFor[c.id]
			out.Chars -= own[0]
			out.SecretChars -= own[1]
			delivered[c.id] = take(c)
			row.Size, row.Secret, row.Result = lastSize, lastSecret, "over_ceiling"
			if delivered[c.id] {
				row.Result = "taken"
				room[0] -= own[0]
				room[1] -= own[1]
				delete(roomFor, c.id)
			} else {
				if lastSize == 0 {
					row.Result = "empty_record"
				}
				out.Chars += own[0]
				out.SecretChars += own[1]
			}
			out.Trace = append(out.Trace, row)
		}
		// Replay the selected records after contrast removes some of them.
		// Freed contrast capacity never brings in another candidate.
		if contrasted {
			originalRendered, originalIDs := rendered, out.IDs
			lines, rendered, out.IDs = nil, nil, nil
			marks, out.SecretIDs = map[string]string{}, nil
			markSecret, nextMark = map[string]bool{}, 1
			generalShown, sourceDef, secretCounted = map[string]int{}, map[string]string{}, map[string]bool{}
			mandatoryBoundary = map[string]int{}
			// the dates are counted again over the lines that remain: a date
			// left with one line is charged its whole line
			dateTaken = dateGrouping{}
			out.Chars, out.SecretChars = dateReserve+room[0], room[1]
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
		lines, rendered = mergeConfirmedDelivery(&out, lines, rendered, byID, dedupReferenced, mandatoryBoundary)
		wholeBase := slices.Clone(lines)
		wholeDoc := make(map[int][2]string)
		unshared := slices.Clone(rendered)
		shareDeliveryBasis(lines, out.IDs, rendered, marks, names, secretCounted, sourceDef)
		renderDelta := func() (general, retained int) {
			for i, id := range out.IDs {
				if secretCounted[id] {
					retained += lineSize(lines[i]) - lineSize(wholeBase[i])
				} else if sourceDef[id] == "" {
					general += lineSize(lines[i]) - lineSize(wholeBase[i])
				}
			}
			return
		}
		generalDelta, retainedDelta := renderDelta()
		if out.Chars+generalDelta > req.Chars || out.SecretChars+retainedDelta > req.Secret {
			copy(lines, wholeBase)
			copy(rendered, unshared)
			shareDeliveryBasis(lines, out.IDs, rendered, nil, names, secretCounted, sourceDef)
			generalDelta, retainedDelta = renderDelta()
		}
		out.Chars += max(0, generalDelta)
		out.SecretChars += max(0, retainedDelta)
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
		// boundary text spends secret room. Multiple protected subjects reserve their
		// mandatory labels during take; single-subject labels are optional.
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
			reserved := mandatoryBoundary[r.memory.ID]
			if extra <= req.Secret-out.SecretChars+reserved {
				lines[i] = strings.TrimSuffix(lines[i], base.suffix) + label.suffix
				labels[i] = label
				out.SecretChars += extra - reserved
			}
		}
		// 12-02 formerly (deliver_formerly.go): a delivered fact that replaced an
		// earlier fact by was shows that earlier value after its body. Added last,
		// in the room each counted lane has left after records, names and
		// boundary labels: it never moves, drops or shortens anything chosen
		// above, and a lane without the room keeps the line as it is.
		// the protection a line showing a record's text carries
		protection := func(id string) ([]memory.KnownAwareness, bool) {
			rows, protected := book.formerlyProtectionUnion(id)
			named := nameProtection.boundaries(byID[id], rows)
			return append(rows, named...), protected || len(named) > 0
		}
		for i, r := range rendered {
			lineAware := distinctAwareness(formerlyAware[r.memory.ID])
			suffix := formerlyText(*r.memory, lineAware, byID, r.replaced, holds, protection, r.invalidWas)
			if suffix == "" {
				continue
			}
			text := memory.KnownMemory{Memory: memory.Memory{Kind: "fact", Body: suffix}}
			if !coversBoundaries(lineAware, nameProtection.boundaries(&text, nil)) {
				continue
			}
			if r.textMark != "" {
				continue // its body is shared by a mark: left as it is
			}
			prefix, m := deliveryDocRecordWith(r.today, *r.memory, names, r.echo, r.english)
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
			for _, id := range r.memory.Was {
				if prior := byID[id]; prior != nil && prior.Kind == "fact" && prior.Turn <= r.memory.Turn && !r.invalidWas[id] {
					rendered[i].sourceIDs = append(rendered[i].sourceIDs, id)
					break
				}
			}
			lines[i] = with + strings.TrimPrefix(lines[i], doc)
			wholeDoc[i] = [2]string{doc, with}
		}
		out.Chars -= room[0]
		out.SecretChars -= room[1]
		r.sayChanges(req, &out, english, lines, rendered, secretCounted, wholeDoc, held)
		out.wholeLine = func(i int) string {
			r := rendered[i]
			line := wholeBase[i]
			if bs := r.memory.Basis; bs != nil && bodies[bs.Ref] != "" {
				basis := "based on \"" + bodies[bs.Ref] + "\""
				line = deliveryLineWith(r.today, *r.memory, names, r.echo, basis, r.aware, r.english)
			}
			base := plainBoundary(r.aware, names)
			if labels[i].suffix != base.suffix {
				line = strings.TrimSuffix(line, base.suffix) + labels[i].suffix
			}
			if doc, ok := wholeDoc[i]; ok {
				line = doc[1] + strings.TrimPrefix(line, doc[0])
			}
			return line
		}
		if !req.LazyWhole {
			out.Whole = make([]string, len(rendered))
			for i := range rendered {
				out.Whole[i] = out.wholeLine(i)
			}
			out.wholeLine = nil
		}
		out.Lines = lines
		return out, rendered, labels
	}
	// A ledger line the scene asks for that found no room is given some, and
	// the selection made again, unless that costs its lane a record the scene
	// rests on: then with one line fewer there. With every such line said, or
	// none, the first selection stands as it is.
	selectPass := func(english bool, dateReserve int) (Delivery, []renderedRecord, []boundaryLabel) {
		out, rendered, labels := pass(english, dateReserve, nil)
		held := r.heldLines(req, &out, english)
		for len(held[0])+len(held[1]) > 0 {
			again, records, marks := pass(english, dateReserve, slices.Concat(held[0], held[1]))
			fits := true
			for lane, lines := range held {
				if len(lines) == 0 || r.keepsCore(req, lane, &out, &again) && !unsaid(&again, lines) {
					continue
				}
				fits = false
				if held[lane] = lines[:len(lines)-1]; !unsaid(&out, held[lane]) {
					held[lane] = nil
				}
			}
			if fits {
				return again, records, marks
			}
		}
		return out, rendered, labels
	}
	selectAndRender := func(english bool) (Delivery, []renderedRecord, []boundaryLabel, string) {
		dateLine := ""
		dateReserve := 0
		if !today.IsZero() {
			line := deliveryDateLine(today, weekday, english, clock.transitioned)
			if size := lineSize(line); size <= req.Chars {
				dateLine, dateReserve = line, size
			}
		}
		out, rendered, labels := selectPass(english, dateReserve)
		if dateReserve > 0 && len(out.IDs) == len(out.SecretIDs) {
			// Release the date for public records or ledger entries that need its room.
			retry, retryRecords, retryLabels := selectPass(english, 0)
			if len(retry.IDs) > len(retry.SecretIDs) || len(retry.Ledger) > len(out.Ledger) || len(out.Ledger) > 0 || len(out.IDs) == 0 {
				return retry, retryRecords, retryLabels, ""
			}
		}
		// 1.11: the date header never displaces a record the user
		// pinned. Ordinary records still give their room to it.
		if dateLine != "" && slices.ContainsFunc(out.Trace, func(row TraceRow) bool {
			return row.Result == "over_ceiling" && !row.Secret && row.Hold == HoldPin
		}) {
			retry, retryRecords, retryLabels := selectPass(english, 0)
			if pinSelectionImproved(out.Trace, retry.Trace) {
				return retry, retryRecords, retryLabels, ""
			}
		}
		return out, rendered, labels, dateLine
	}
	out, rendered, labels, dateLine := selectAndRender(false)
	publicLanguage := len(out.IDs) > len(out.SecretIDs) || len(generalNames)+len(out.Ledger) > 0 ||
		slices.ContainsFunc(order, func(c candidate) bool { return !r.replaced.protected[c.id] }) ||
		slices.ContainsFunc(r.ledger, func(e ledgerEntry) bool { return !e.secret })
	if english, _ := deliveryLanguage(req.Input, rendered, names, bodies, out, labels, publicLanguage); english {
		// Restart from the ranked candidates so every record is priced in
		// English and a smaller candidate can fit after an expensive one.
		localized, localizedRecords, localizedLabels, localizedDate := selectAndRender(true)
		if _, hangul := deliveryLanguage(req.Input, localizedRecords, names, bodies, localized, localizedLabels, publicLanguage); !hangul {
			out, rendered, labels, dateLine = localized, localizedRecords, localizedLabels, localizedDate
		}
	}
	lines := out.Lines
	var bodyLines []string
	for _, line := range req.Body {
		if !deliveryBoilerplate(line) {
			bodyLines = append(bodyLines, line)
		}
	}
	if len(bodyLines) > 0 {
		if bodyLines[0] != body.TendencyHeader && bodyLines[0] != body.Header {
			bodyLines = append([]string{body.Header}, bodyLines...)
		}
		for _, l := range bodyLines {
			out.BodyChars += len([]rune(l)) + 1
		}
	}
	// the text sent: shared awareness written once (1.3); out.Lines keep
	// one whole line per record
	var laneLines [2][]string
	links := slices.DeleteFunc(slices.Clone(k.Links), func(link memory.KnownLink) bool {
		return r.replaced.protected[link.ID] && !(out.SecretIDs[link.From] && out.SecretIDs[link.To])
	})
	ordering, keepDateOrder := contradictionTransportOrder(rendered, links, out.SecretIDs, lines, labels)
	lane := deliveryIndicesByLane(ordering, rendered, out.SecretIDs)
	// unrestricted general lines of one date are written under that date
	// once, as their selection counted them; out.Lines and out.Whole keep
	// each record's whole line with its date
	dated := make([]datedLine, len(rendered))
	for i, r := range rendered {
		dated[i] = datedLine{header: r.dateHdr, turn: r.memory.Turn}
	}
	// If audience grouping would pull a basis use before its definition,
	// retain the standalone boundary on all shared-basis participants.
	if slices.ContainsFunc(rendered, func(r renderedRecord) bool { return r.textMark != "" || r.basis != "" }) {
		for _, indices := range append([][]int{ordering}, lane[:]...) {
			if basisOrderInverted(rendered, transportPositions(lines, labels, indices, dated, keepDateOrder)) {
				for i, r := range rendered {
					if r.textMark != "" || r.basis != "" {
						labels[i].header = ""
					}
				}
				break
			}
		}
	}
	sent := dateGroupedLines(lines, labels, ordering, dated, keepDateOrder)
	for l := range lane {
		laneLines[l] = dateGroupedLines(lines, labels, lane[l], dated, keepDateOrder)
	}
	var generalHeader []string
	if dateLine != "" {
		generalHeader = append(generalHeader, dateLine)
	}
	generalHeader = append(append(generalHeader, out.Names...), out.Ledger...)
	secretHeader := slices.Concat(out.SecretNames, out.SecretLedger)
	if all := slices.Concat(generalHeader, secretHeader, sent, bodyLines); len(all) > 0 {
		out.Block = deliveryBlock(all)
		out.BlockChars = len([]rune(out.Block))
		// Split the already selected, rendered lines verbatim. Basis marks
		// resolve across the PDF and retained text together; neither lane
		// repeats definitions or spends additional memory budget.
		lanes := [2][]string{nil, slices.Concat(secretHeader, laneLines[1])}
		if len(laneLines[0]) > 0 || len(out.Names) > 0 || len(out.Ledger) > 0 {
			lanes[0] = append(generalHeader, laneLines[0]...)
		}
		lanes[1] = append(lanes[1], bodyLines...)
		out.PDFBlock, out.RetainedBlock = deliveryBlock(lanes[0]), deliveryBlock(lanes[1])
		out.observeDeliveryLines(dateLine, bodyLines, sent, laneLines[1], labels, ordering, lane[1], dated, keepDateOrder, rendered, byID)
	}
	out.observeDeliveryOutcomes(r.admission, r.duplicateRecords)
	return out, nil
}

func deliveryBoilerplate(text string) bool {
	text = strings.TrimSpace(text)
	if strings.TrimFunc(text, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) }) == "" {
		return true
	}
	switch strings.TrimRight(normalForm(text), ".!。") {
	case "n/a", "no relevant information", "no new information", "no memories to report", "해당 없음", "관련 정보 없음", "새로운 정보 없음":
		return true
	}
	return false
}

func emptyDeliveryRecord(m memory.KnownMemory, p RecordProtection) bool {
	if !deliveryBoilerplate(m.Body) || p.Retained || m.Q != "" || m.Basis != nil || m.Affect != nil || len(m.Changed) > 0 ||
		m.Expressed != "" || m.Differs != "" || len(m.Was) > 0 || len(m.Unlike) > 0 {
		return false
	}
	m.Body, m.Kind = "", ""
	return memory.DocText(m, nil) == ""
}

// Keep identities that can affect text other than their own, such as a
// parent, basis definition, contradiction endpoint, or a ledger chain slot.
func referencedDeliveryIDs(k memory.Known, ledger []ledgerEntry) map[string]bool {
	ids := map[string]bool{}
	add := func(ref string) {
		base, _, _ := strings.Cut(canonicalRecordID(ref), ".")
		if _, ok := detailID(base, 'M'); ok {
			ids[base] = true
		}
	}
	for _, m := range k.Memories {
		for _, ref := range memory.MemoryRefs(m.Memory) {
			add(ref.Value)
		}
	}
	for _, l := range k.Links {
		add(l.From)
		add(l.To)
	}
	for _, a := range k.Awareness {
		add(a.Ref)
	}
	for _, e := range ledger {
		add(e.latest)
		add(e.base)
		add(e.priorID)
		for _, id := range e.bridgeRecords {
			add(id)
		}
	}
	return ids
}

func confirmedDeliveryKey(m *memory.KnownMemory, r renderedRecord, line string, secret bool, byID map[string]*memory.KnownMemory) string {
	if m == nil || m.Job <= 0 || r.basis != "" {
		return ""
	}
	values := m.Memory
	values.At = canonicalRecordID(strings.TrimSpace(values.At))
	at, _, _ := strings.Cut(values.At, ".")
	if event := byID[at]; event == nil || event.Kind != "event" {
		return "" // a repeated description alone does not confirm one event
	}
	about := memory.AboutMembers(values.About)
	if len(about) == 0 && values.Owner == "" && (values.Roles == nil || len(values.Roles.Actor)+len(values.Roles.Speaker) == 0) {
		return ""
	}
	for i, id := range about {
		about[i] = canonicalRecordID(id)
	}
	values.About = strings.Join(about, ",")
	values.ID, values.Imp = "", nil
	values.Body = deliveryDedupText(values.Body)
	carried := slices.Clone(r.carried)
	for i, a := range carried {
		if a.Target == m.ID || strings.HasPrefix(a.Target, m.ID+".") {
			carried[i].Target = strings.TrimPrefix(a.Target, m.ID)
		}
	}
	// Keep the full content fields, including Q, From, roles, owner, audience
	// and the final unshared wording. Only presentation whitespace is folded.
	key, err := json.Marshal(struct {
		Job     int64
		Values  memory.Memory
		Line    string
		Carried []memory.KnownAwareness
		Sources []string
		Secret  bool
	}{m.Job, values, deliveryDedupText(line), carried, r.sourceIDs, secret})
	if err != nil {
		return ""
	}
	return string(key)
}

func deliveryDedupText(text string) string {
	if strings.ContainsAny(text, "\r\n\t`\"") {
		return strings.TrimSpace(text) // preserve quoted and formatted whitespace
	}
	return strings.Join(strings.Fields(text), " ")
}

// Merge only admitted records and keep the first occurrence in rank order.
// Restore the duplicate's charge in the lane that actually paid it.
func mergeConfirmedDelivery(out *Delivery, lines []string, records []renderedRecord, byID map[string]*memory.KnownMemory, referenced func() map[string]bool, boundaryCharges map[string]int) ([]string, []renderedRecord) {
	first := map[string]int{}
	merged := map[string]bool{}
	var references map[string]bool
	originalDates, keptDates := dateGrouping{}, dateGrouping{}
	n := 0
	for i, r := range records {
		id := r.memory.ID
		secret := out.SecretIDs[id]
		originalDiscount := originalDates.discount(r.dateHdr)
		originalDates.add(r.dateHdr)
		if !references[id] {
			if key := confirmedDeliveryKey(byID[id], r, lines[i], secret, byID); key != "" {
				if j, found := first[key]; found {
					if references == nil && referenced != nil {
						references = referenced()
					}
					if !references[id] && !references[records[j].memory.ID] {
						records[j].mergedIDs = append(records[j].mergedIDs, id)
						records[j].sourceIDs = append(records[j].sourceIDs, id)
						if secret {
							out.SecretChars -= r.charge + boundaryCharges[id]
							delete(out.SecretIDs, id)
						} else {
							out.Chars -= r.charge
						}
						merged[id] = true
						continue
					}
				}
				if !references[id] {
					first[key] = n
				}
			}
		}
		if r.dateHdr != "" {
			delta := originalDiscount - keptDates.discount(r.dateHdr)
			out.Chars += delta
			r.charge += delta
			keptDates.add(r.dateHdr)
		}
		lines[n], records[n], out.IDs[n] = lines[i], r, id
		n++
	}
	if len(merged) > 0 {
		for i := range out.Trace {
			if merged[out.Trace[i].ID] {
				out.Trace[i].Result = "confirmed_duplicate"
			}
		}
	}
	out.IDs = out.IDs[:n]
	return lines[:n], records[:n]
}

// Selection is finished. Share only a whole record's exact body, preserving
// every record and qualifier without refilling the saved space. If its source
// precedes the defining view in the same lane, move that same quotation into
// the source marker.
// Effect references remain distinct from whole-record IDs.
func shareDeliveryBasis(lines []string, ids []string, rendered []renderedRecord, marks, names map[string]string, secret map[string]bool, sourceDef map[string]string) {
	// withBody puts the shared text in place of the body. keep: what the
	// original body says (subject, owner, roles) stays left out, as on the
	// counted line; a definition ([text B1="..."]) still carries that body on
	// this line. A bare reference ([text B1]) does not, so its line is read
	// again against the reference (1.11) and used only when that is shorter
	// than the counted line.
	withBody := func(r renderedRecord, body string, keep bool) memory.KnownMemory {
		m := *r.memory
		if keep {
			m = deliveryEcholessWith(m, names, r.echo)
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
			reference := "[text " + mark + "]"
			shorter := func(keep bool) bool {
				line := deliveryLineWith(r.today, withBody(r, reference, keep), names, r.echo, r.basis, r.aware, r.english)
				return len([]rune(line)) < len([]rune(lines[i]))
			}
			if shorter(true) {
				// moved only within one counted lane: each lane's counted
				// chars stay those of its lines (1.2: the general lane counts
				// the line)
				if j, ok := definitions[id]; ok && i < j && secret[ids[i]] == secret[ids[j]] {
					bodies[i] = "[text " + mark + "=\"" + r.memory.Body + "\"]"
					bases[j] = "based on " + mark
					rendered[i].textMark, rendered[i].textDefines = mark, true
				} else if j, ok := definitions[id]; ok && j < i &&
					(!secret[ids[j]] || secret[id]) && shorter(false) {
					bodies[i] = reference
					rendered[i].textMark = mark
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
			m = withBody(r, body, r.textDefines)
		}
		if !rebase {
			basis = r.basis
		}
		rendered[i].basisShared = rebase
		lines[i] = deliveryLineWith(r.today, m, names, r.echo, basis, r.aware, r.english)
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

func transportPositions(lines []string, labels []boundaryLabel, order []int, dated []datedLine, keep map[int]bool) map[int]int {
	tagged := slices.Clone(lines)
	for i, line := range lines {
		suffix := labels[i].suffix
		if suffix != "" && strings.HasSuffix(line, suffix) {
			line = strings.TrimSuffix(line, suffix)
		} else {
			suffix = ""
		}
		tagged[i] = line + "\x00" + strconv.Itoa(i) + "\x00" + suffix
	}
	pos := make(map[int]int, len(order))
	for _, line := range dateGroupedLines(tagged, labels, order, dated, keep) {
		_, tail, ok := strings.Cut(line, "\x00")
		if !ok {
			continue
		}
		id, _, _ := strings.Cut(tail, "\x00")
		if i, err := strconv.Atoi(id); err == nil {
			pos[i] = len(pos)
		}
	}
	return pos
}

func basisOrderInverted(records []renderedRecord, pos map[int]int) bool {
	definitions := map[string]int{}
	references := map[int][]string{}
	for i, r := range records {
		if r.textDefines {
			definitions[r.textMark] = i
		} else if r.textMark != "" {
			references[i] = append(references[i], r.textMark)
		}
		if b, ok := strings.CutPrefix(r.basis, "based on "); ok {
			mark, quote, _ := strings.Cut(b, " ")
			if !r.basisShared && strings.HasPrefix(quote, "\"") {
				definitions[mark] = i
			} else {
				references[i] = append(references[i], mark)
			}
		}
	}
	for i, marks := range references {
		ref, visible := pos[i]
		if !visible {
			continue
		}
		for _, mark := range marks {
			if def, exists := definitions[mark]; exists {
				if at, shown := pos[def]; shown && at > ref {
					return true
				}
			}
		}
	}
	return false
}

func contradictionTransportOrder(records []renderedRecord, links []memory.KnownLink, secret map[string]bool, lines []string, labels []boundaryLabel) ([]int, map[int]bool) {
	order := make([]int, len(records))
	byID := make(map[string]int, len(records))
	for i, r := range records {
		order[i], byID[r.memory.ID] = i, i
	}
	type pair struct{ u, v int }
	seen := map[pair]bool{}
	keepDateOrder := map[int]bool{}
	for i, r := range records {
		if r.textDefines || r.textMark != "" || r.basisShared || r.basis != "" {
			keepDateOrder[i] = true
		}
	}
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
			keepDateOrder[u], keepDateOrder[v] = true, true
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
		return order, keepDateOrder
	}
	dated := make([]datedLine, len(records))
	for i, r := range records {
		dated[i] = datedLine{header: r.dateHdr, turn: r.memory.Turn}
	}
	positions := func(indices []int) map[int]int {
		return transportPositions(lines, labels, indices, dated, keepDateOrder)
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
		for _, line := range dateGroupedLines(lines, labels, indices, dated, keepDateOrder) {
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
	return order, keepDateOrder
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
	return deliveryReferenceBlock(lines, nil)
}

func deliveryReferenceBlock(lines []string, references []memory.ReferenceBlock) string {
	body, _ := memory.FormatReferenceBlocks(strings.Join(lines, "\n"), references)
	if len(lines) == 0 && body == "" {
		return ""
	}
	body += "\n"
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
	var sc sceneClock
	k, place, err := d.readKnownScopeClock(scope, story, mentions, &sc, nil)
	if err == nil && len(clock) > 0 {
		*clock[0] = sc.day
	}
	return k, place, err
}

// readKnownScopeClock is readKnownScope with the scene's whole clock: its day
// and whether the user moved past it without naming the new day.
func (d *DB) readKnownScopeClock(scope []memory.ScopedTurn, story, mentions bool, clock *sceneClock, turnIDs map[int64]int) (memory.Known, map[int64]int, error) {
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
			if turnIDs != nil {
				turnIDs[id] = t.OwnSource().Turn
			}
		}
	}
	var at map[int64]int
	if story {
		at = map[int64]int{}
		for j, p := range place {
			at[j] = p + 1
		}
	}
	turn, date, err := d.jobDates(jobs, at, dates, first)
	if err != nil {
		return memory.Known{}, nil, err
	}
	made := make(map[int]string, len(place))
	for j, p := range place {
		made[p] = date[j]
	}
	sc := sceneClockFromJobs(scope, 0, made)
	if clock != nil {
		*clock = sc
	}
	// The body boundaries' day now is the scene's clock (1.11): a
	// date a pending reply or the user's turn only mentions (a flashback, a
	// quotation) no longer moves it. A chat counted in Days reads its pending
	// turn's Day as before.
	var pendingDay body.Day
	if !sc.day.IsZero() {
		pendingDay = body.DayOf(memory.DayText(sc.day))
	} else if day := body.DayOf(memory.DateText(pending.Dates)); day.Known() && day.Axis != "calendar" {
		pendingDay = day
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
// their protection (r5).
// withoutRepeatedRoles leaves out of a delivered event what its roles already
// say (1.3, 11-17: seen by and setting repeated roles and place on g's event
// lines, 583 chars on 10 lines of 9 scenes): seen by keeps only people with
// no role in it, and a setting is left out when it and a place of the roles
// name the same place (one contains the other). The stored record, its
// search words and its vector text are not changed.
func withoutRepeatedRoles(m memory.KnownMemory, names map[string]string) memory.KnownMemory {
	r := m.Roles
	if r == nil || carriesCondition(m.Body, m.Terms, m.Scope) {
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
			if n := names[id]; n != "" && strings.Contains(n, m.Setting) {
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
		if !sup[m.EffectRef(i)] {
			e.EffectUID = m.EffectSlot(i)
			keep = append(keep, e)
		}
	}
	if len(keep) < len(m.Effects) {
		m.Effects = keep
	}
	return m
}

// sceneClock is the scene's day (1.11 F1) as delivery and the body states
// read it. confirmed: the user's current turn names that day itself.
// transitioned: the user's current turn moves the story past day without
// naming the new day ("다음날 아침", "the next morning"), so day is only the
// last recorded day, not the scene's.
type sceneClock struct {
	day          time.Time
	confirmed    bool
	transitioned bool
}

// sceneClockFromJobs reads the scene's day from the turns' dates, latest
// first. The user's unanswered current turn comes first: its date variables,
// else a date its own header or OOC note names (never one in its prose, a
// quotation or a flashback). Then a reply not made yet, as a date variable or
// a date header. Else the latest made turn's day. A date earlier than the
// latest made day never rewinds the clock.
func sceneClockFromJobs(scope []memory.ScopedTurn, past int, made map[int]string) sceneClock {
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
	base := latestMade
	current, transitioned := true, false
	for i := len(scope) - 1; i >= past; i-- {
		t := scope[i]
		if t.Off || t.Past || t.Inherited {
			continue
		}
		if len(t.Source.Responses) == 0 {
			if !current {
				continue
			}
			current = false
			variables := len(t.Source.Dates) > 0
			userDay := pendingUserDay(t.Source.Members, latestMade)
			transitioned = hasUserDateTransitionCue(t.Source.Members)
			if variables {
				if pending, ok := pendingVariableDay(t.Source.Dates); ok && !pending.Before(latestMade) {
					if !pending.Equal(latestMade) || !userDay.After(latestMade) && !transitioned {
						return sceneClock{day: pending, confirmed: true}
					}
				}
			}
			if !userDay.IsZero() && !userDay.Before(latestMade) {
				return sceneClock{day: userDay, confirmed: true}
			}
			if variables {
				break // its own date variables name no day it can use: as before
			}
			continue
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
			base = pending
		}
		break
	}
	return sceneClock{day: base, transitioned: transitioned && !base.IsZero()}
}

// userFrameDate is a date the user's own turn names in its frame: a leading
// or trailing header line ("[2025/04/24 아침]", "날짜: 4월 24일") or an OOC
// note ("(OOC: 4/24 아침부터)"). legacy: a whole date in a header line, which
// the reply header reader (replyDateHeaders) also reads.
type userFrameDate struct {
	date    time.Time
	weekday int
	legacy  bool
}

var (
	userOOCNote            = regexp.MustCompile(`(?i)[\(\[]\s*\(?\s*OOC\s*[:：]\s*([^\)\]\n]*)\)?[\)\]]`)
	userOOCLine            = regexp.MustCompile(`(?i)^\(*\s*OOC\s*[:：]\s*(.*)$`)
	userQuoted             = regexp.MustCompile(`"[^"]*"|“[^”]*”|‘[^’]*’|「[^」]*」|『[^』]*』|(^|\s)'[^']*'|([(\[])'[^'\n]*'`)
	userOOCDateLabelBefore = regexp.MustCompile(`(?i)(?:scene date|date|datetime|날짜|일시|현재 날짜)\s*[:：]\s*$`)
	userOOCDateContext     = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:(?:아침|오전|낮|점심|오후|저녁|밤|새벽)(?:부터|으로|로|에|이|가|은|는|까지|쯤)?|morning|afternoon|evening|night)(?:$|[^\p{L}\p{N}])`)
	userOOCDateTransition  = regexp.MustCompile(`^(?:부터(?:\s*시작)?|로\s*(?:이동|전환|넘어|건너뛰)|에서\s*시작)`)
	userOOCClock           = regexp.MustCompile(`^\s*(?:[01]?\d|2[0-3]):[0-5]\d(?:$|[^\p{L}\p{N}])`)
	userFrameDivide        = regexp.MustCompile(`^(?:-{3,}|_{3,}|\*{3,}|={3,})$`)
)

// userFrameSegments are the frame texts of one user message: its leading
// header lines (the first line may go on with prose after "]", as the host
// writes it), its trailing header lines, and its OOC notes. A header block
// that marks a flashback, memory or dream gives none. legacy: a header line,
// which replyDateHeaders also reads; false for an OOC note.
func userFrameSegments(text string) (segments []string, legacy []bool) {
	text = userQuoted.ReplaceAllStringFunc(text, func(quote string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return r
			}
			return ' '
		}, quote)
	})
	lines := strings.Split(strings.TrimSpace(text), "\n")
	// frame reads one line: its frame text, whether it is a frame line, and
	// whether prose follows its header on the same line
	frame := func(raw string, first bool) (seg string, ok, prose bool) {
		line := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "*_"))
		if at := userOOCNote.FindStringIndex(line); at != nil && at[0] == 0 {
			return "", true, false // read with the OOC notes below
		}
		switch {
		case strings.HasPrefix(line, "["):
			head, tail, found := strings.Cut(line[1:], "]")
			if !found {
				return "", false, false
			}
			prose = strings.TrimSpace(strings.Trim(tail, "*_ ")) != ""
			if prose && !first {
				return "", false, false
			}
			return head, true, prose
		case userOOCLine.MatchString(line):
			return "", true, false // read with the OOC notes below
		case pendingDateLabel.MatchString(line):
			return line, true, false
		}
		return "", false, false
	}
	read := func(order []int) {
		var texts []string
		aside := false
		for _, i := range order {
			line := strings.TrimSpace(lines[i])
			if line == "" || userFrameDivide.MatchString(line) {
				continue
			}
			seg, ok, prose := frame(line, i == 0)
			if !ok {
				break
			}
			aside = aside || pendingAside.MatchString(seg)
			if seg != "" {
				texts = append(texts, seg)
			}
			if prose {
				break
			}
		}
		if aside {
			return
		}
		for _, s := range texts {
			segments = append(segments, s)
			legacy = append(legacy, true)
		}
	}
	forward := make([]int, len(lines))
	backward := make([]int, len(lines))
	for i := range lines {
		forward[i], backward[i] = i, len(lines)-1-i
	}
	read(forward)
	if len(lines) > 1 {
		read(backward)
	}
	for _, m := range userOOCNote.FindAllStringSubmatch(text, -1) {
		if !pendingAside.MatchString(m[1]) {
			segments = append(segments, m[1])
			legacy = append(legacy, false)
		}
	}
	for _, line := range lines {
		if m := userOOCLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil && !userOOCNote.MatchString(line) && !pendingAside.MatchString(m[1]) {
			segments = append(segments, m[1])
			legacy = append(legacy, false)
		}
	}
	return segments, legacy
}

// userFrameDates reads the dates of the user's frames. A date without its
// year ("4/24", "4월 24일") is read only in a frame and only with a base day
// (the latest made day): in the base day's year, or the next year when the
// story crosses from December into January. A quotation inside a frame is
// not read.
func userFrameDates(members []memory.SourceMember, base time.Time) []userFrameDate {
	var out []userFrameDate
	for _, member := range members {
		segments, legacy := userFrameSegments(member.Data)
		for s, seg := range segments {
			seg = userQuoted.ReplaceAllString(seg, "$1$2")
			weekday := memory.ExplicitStoryWeekday(seg)
			for _, date := range memory.StoryDates(seg) {
				if day, ok := memory.SceneClock(date); ok {
					out = append(out, userFrameDate{date: day, weekday: weekday, legacy: legacy[s]})
				}
			}
			if base.IsZero() {
				continue
			}
			for _, md := range memory.MonthDays(seg) {
				month, day := md.Month, md.Day
				year := base.Year()
				if base.Month() == time.December && month == int(time.January) {
					year++
				}
				if !md.Korean && !legacy[s] {
					before, after := strings.TrimSpace(seg[:md.Start]), seg[md.End:]
					clock := userOOCClock.MatchString(after)
					if !clock && !userOOCDateLabelBefore.MatchString(before) && weekday == 0 && !userOOCDateContext.MatchString(seg) && !userOOCDateTransition.MatchString(after) {
						continue
					}
				}
				// A bare, unpadded [2/3] header may be a part counter.
				if !md.Korean && legacy[s] && !pendingDateLabel.MatchString(seg) {
					raw := seg[md.Start:md.End]
					mo, d, _ := strings.Cut(raw, "/")
					if strings.TrimSpace(seg) == raw && month <= 12 && day <= 12 && mo[0] != '0' && d[0] != '0' {
						continue
					}
				}
				if date, ok := userCalendarDay(strconv.Itoa(year), strconv.Itoa(month), strconv.Itoa(day)); ok {
					out = append(out, userFrameDate{date: date, weekday: weekday})
				}
			}
		}
	}
	return out
}

func userCalendarDay(y, mo, d string) (time.Time, bool) {
	year, err1 := strconv.Atoi(y)
	month, err2 := strconv.Atoi(mo)
	day, err3 := strconv.Atoi(d)
	if err1 != nil || err2 != nil || err3 != nil {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if t.Year() != year || int(t.Month()) != month || t.Day() != day {
		return time.Time{}, false
	}
	return t, true
}

// pendingUserDay is the one day the user's current turn names in its frames
// (zero when it names none, or different days). A day before latestMade is
// not taken: the clock never goes back.
func pendingUserDay(members []memory.SourceMember, latestMade time.Time) time.Time {
	var day time.Time
	for _, d := range userFrameDates(members, latestMade) {
		if !day.IsZero() && !day.Equal(d.date) {
			return time.Time{}
		}
		day = d.date
	}
	if day.IsZero() || day.Before(latestMade) {
		return time.Time{}
	}
	return day
}

var (
	userSentenceEnd = regexp.MustCompile(`[.!?。…]+\s+|\n`)
	userCueLead     = regexp.MustCompile(`^[\s*_#>\-\[\(「『~]+`)
	// a new day the user moves the story to without naming it
	userKoreanDayCue  = regexp.MustCompile(`^(?:그\s*)?(?:다음\s?날|이튿날)(?:\s*(?:아침|오전|낮|점심|오후|저녁|밤|새벽)|\s*(?:[,.…:\]\)*_~—–-]|(?:이|가)\s*(?:되|밝|왔|찾아)|$))`)
	userKoreanSpanCue = regexp.MustCompile(`^(?:그\s*(?:후|뒤로?)\s*,?\s*)?(?:며칠|일주일|한\s*달)\s*(?:이\s*|가\s*)?(?:뒤|후|지나)`)
	userEnglishCue    = regexp.MustCompile(`(?i)^(?:(?:the\s+)?next\s+(?:morning|day|evening|night)|the\s+following\s+(?:morning|day)|(?:a\s+few|several|\d+)\s+(?:days|weeks|months)\s+later)\b`)
	// a flashback, memory or dream told in the same sentence
	userCueAside = regexp.MustCompile(`(?i)회상|기억|떠올|꿈(?:\s*속|에서|에|을|이|처럼|같)|flashback|remember|recall|dream`)
)

// hasUserDateTransitionCue reports whether the user's turn opens a sentence
// with a move to a later day ("다음날 아침,", "며칠 뒤", "The next morning")
// outside quotations, and not in a flashback, memory or dream.
func hasUserDateTransitionCue(members []memory.SourceMember) bool {
	for _, member := range members {
		text := strings.TrimSpace(member.Data)
		if text == "" {
			continue
		}
		// a message whose header marks a flashback or dream moves no day
		if first, _, _ := strings.Cut(text, "\n"); strings.HasPrefix(strings.TrimSpace(first), "[") && pendingAside.MatchString(first) {
			continue
		}
		text = userQuoted.ReplaceAllString(text, "$1$2")
		sentences := userSentenceEnd.Split(text, -1)
		for _, note := range userOOCNote.FindAllStringSubmatch(text, -1) {
			sentences = append(sentences, note[1])
		}
		for _, sentence := range sentences {
			s := userCueLead.ReplaceAllString(strings.TrimSpace(sentence), "")
			if m := userOOCLine.FindStringSubmatch(s); m != nil {
				s = strings.TrimSpace(m[1])
			}
			if s == "" || userCueAside.MatchString(s) {
				continue
			}
			if userKoreanDayCue.MatchString(s) || userKoreanSpanCue.MatchString(s) || userEnglishCue.MatchString(s) {
				return true
			}
		}
	}
	return false
}

func pendingVariableDay(dates map[string]string) (time.Time, bool) {
	normalized := make(map[string]string, len(dates))
	for name, value := range dates {
		normalized[name] = memory.StoryDateOf(value)
	}
	return memory.SceneClock(memory.DateText(normalized))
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

// pendingTimeOfDayTail is a time of day with no clock digits closing a date
// header or opener ("[2025/04/23 밤]", "1423년 5월 20일 아침이다") (1.11).
var pendingTimeOfDayTail = regexp.MustCompile(`(?i)^\s*(?:(?:오전|오후|아침|낮|점심|저녁|밤|새벽)(?:이다|이었다|였다)?|morning|afternoon|evening|night)\s*(?:$|[|·–—])`)

// A dream header ("[꿈]", "[꿈 속]", "[꿈에서]", "상태: 꿈", "꿈 장면") is an
// aside; a name that starts with 꿈 ("꿈나무 카페", "꿈결") is not (1.11).
var pendingAside = regexp.MustCompile(`(?i)\b(?:flashbacks?|memor(?:y|ies)|dreams?|visions?)\b|회상|기억\s*속|(?:^|[^\p{L}\p{N}])(?:환상|꿈)(?:\s*속(?:에서)?|에서|에|\s*장면)?(?:$|[^\p{L}\p{N}])`)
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
	// The user's current turn can name the day without its year, or in an OOC
	// note ("[4/24 (목) 아침]", "(OOC: 4/24 목요일 아침)"); its weekday for that
	// day counts as a header's does (1.11). Header lines with a whole date
	// were read above.
	for i := len(scope) - 1; i >= 0; i-- {
		t := scope[i]
		if t.Off || t.Past || t.Inherited {
			continue
		}
		if len(t.Source.Responses) == 0 {
			for _, d := range userFrameDates(t.Source.Members, today) {
				if !d.legacy && !add(dateHeader{date: d.date, weekday: d.weekday}) {
					return 0
				}
			}
		}
		break
	}
	return weekday
}

// deliveryDateLine is the date header. After a move to a day the user did not
// name (transitioned), today is only the last recorded day and says so.
func deliveryDateLine(today time.Time, weekday int, english, transitioned bool) string {
	label, lang := "현재 날짜: ", 0
	if english {
		label, lang = "Current date: ", 1
	}
	if transitioned {
		label = "직전 기록 날짜: "
		if english {
			label = "Last recorded date: "
		}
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
	// A line that opens with its date can be a bare header when only a time
	// of day follows ("1423년 5월 20일 아침이다"); prose after the date is not.
	opener := !h.header && len(matches) == 1 && matches[0][0] == 0
	if len(matches) != 1 || aside || !h.header && !allowBareWeekday && !opener {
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
	timeOfDay := pendingTimeOfDayTail.MatchString(rest)
	if !timeOfDay && !pendingHeaderTime.MatchString(rest) && (explicit == "" || !pendingKoreanHeaderTime.MatchString(rest)) {
		return h
	}
	if !h.header && (explicit == "" || !allowBareWeekday) && !(opener && timeOfDay) {
		return h
	}
	h.date, _ = turnCalendar(memory.StoryDateOf(token))
	h.header = true
	if explicit != "" {
		h.weekday = memory.ExplicitStoryWeekday(line)
	}
	return h
}

// deliveryStamp writes the turn and date against the scene's day
// (zero: none). With both that day and the record's turn day known, the turn
// day says how long ago it was ("12일 전", "오늘"); a time that is a plain
// relative day ("yesterday", "3일 전") is given its calendar day, read
// against the record's own turn day (the day it was said on), on the
// record's own line only. Without a known turn day the line is as before.
// Exact days, months and years use memory.RelativeDay. Plain relative weeks
// and weekends are anchored to the record's turn day without assigning fixed
// calendar endpoints. Period spans stay in search indexing (addCalendarWords).
func deliveryStamp(today time.Time, m memory.KnownMemory, english bool) (string, memory.KnownMemory) {
	var b strings.Builder
	fmt.Fprintf(&b, "- (T%d", m.Turn)
	if m.Date != "" {
		if day, ok := turnCalendar(m.Date); ok {
			if resolved, ok := memory.RelativeDay(m.Time, day); ok {
				m.Time += " (" + memory.DayText(resolved) + ")"
			} else {
				m.Time = deliveryRelativeWeek(m.Time, day, english)
			}
		}
		fmt.Fprintf(&b, ", %s", deliveryDateHeader(today, m, english))
	}
	b.WriteString(") ")
	return b.String(), m
}

// deliveryRelativeWeek anchors plain week and weekend phrases to their turn day.
func deliveryRelativeWeek(text string, day time.Time, english bool) string {
	phrase := strings.ToLower(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), ".!,")))
	phrase = strings.Join(strings.Fields(phrase), " ")
	var en, ko string
	switch phrase {
	case "last week", "the previous week", "지난주", "지난 주":
		en, ko = "week before %s", "%s 이전 주"
	case "last weekend", "this past weekend", "지난 주말":
		en, ko = "weekend before %s", "%s 이전 주말"
	case "next week", "the following week", "다음주", "다음 주":
		en, ko = "week after %s", "%s 다음 주"
	case "next weekend", "다음 주말":
		en, ko = "weekend after %s", "%s 다음 주말"
	default:
		return text
	}
	if english {
		return text + " (" + fmt.Sprintf(en, memory.DayText(day)) + ")"
	}
	return text + " (" + fmt.Sprintf(ko, memory.DayText(day)) + ")"
}

// deliveryDateHeader is the date a record's stamp shows after its turn
// ("2023/07/17, 97d ago", "Day 4"; "" without a date). Lines of one date
// can share it as one header (dateGroupedLines).
func deliveryDateHeader(today time.Time, m memory.KnownMemory, english bool) string {
	if m.Date == "" {
		return ""
	}
	shown := memory.DateShown(m.Date)
	if day, ok := turnCalendar(m.Date); ok {
		if ago := deliveryDaysAgo(today, day, english); ago != "" {
			shown += ", " + ago
		}
	}
	return shown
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

// deliverySubjectEcho reports whether a record's body already names its
// subject (1.11, both languages, with or without a slot): a single subject
// by its name, a composite one by every name in it. A record id or an
// unresolved composite is never left out.
func deliverySubjectEcho(m memory.KnownMemory, names map[string]string, echo ...echoAliases) bool {
	about := strings.TrimSpace(m.About)
	if about == "" || deliveryRecordRef.MatchString(about) {
		return false
	}
	var aliases echoAliases
	if len(echo) > 0 {
		aliases = echo[0]
	}
	view := m.Kind == "view"
	if view && slices.ContainsFunc([]string{"he ", "she ", "they ", "him ", "her ", "his ", "their ", "it ",
		"he's ", "she's ", "they're ", "it's ", "he’s ", "she’s ", "they’re ", "it’s ",
		"그 ", "그는", "그가", "그를", "그녀", "그들", "이 사람", "저 사람"}, func(pronoun string) bool {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(m.Body)), pronoun)
	}) {
		return false
	}
	if parts := compositeAbout(about, names); len(parts) > 0 {
		for _, id := range parts {
			if !aliases.inText(m.Body, memory.ReferenceName(names, id), id, view) {
				return false
			}
		}
		return true
	}
	// a view is about what its body names anywhere ("Caroline feels accepted
	// because of the support group" is about the support group); a fact's
	// single subject goes only when the body opens with it
	if m.Kind == "view" {
		return aliases.inText(m.Body, memory.ReferenceName(names, about), about, true)
	}
	return aliases.leads(m.Body, memory.ReferenceName(names, about), about)
}

// echoAliases are the other names a delivered body may call a person by
// (1.11, lossless): a name id's aliases that any reader takes for that one
// person from the name itself. A body that writes one already says who it
// is, so the label that repeats the full name is left out of the delivery
// copy. nil: the full name only, as before.
type echoAliases map[string][]string

// deliveryKoreanSurnames start a three-syllable Korean person name whose
// last two syllables are the given name ("도서하" -> "서하").
var deliveryKoreanSurnames = map[rune]bool{}

func init() {
	for _, r := range "김이박최정강조윤장임한오서신권황안송류전홍고문양손배백허유남심노하곽성차주우구민진지엄채원천방공현함변염여추도소석선설마길연위표명기반왕금옥육인맹제모탁국은편용예봉경사부가복태목형피두감음빈동온호범좌라" {
		deliveryKoreanSurnames[r] = true
	}
}

func hangulSyllables(name string) bool {
	for _, r := range name {
		if r < 0xAC00 || r > 0xD7A3 {
			return false
		}
	}
	return name != ""
}

// derivableAlias reports whether alias is a part of full any reader reads
// as the same person: a Korean full name's given name (its last syllables,
// at least two), or a whole word of a name written in words.
func derivableAlias(full, alias string) bool {
	full, alias = strings.TrimSpace(full), strings.TrimSpace(alias)
	if full == alias || utf8.RuneCountInString(alias) < 2 {
		return false
	}
	if hangulSyllables(full) && hangulSyllables(alias) {
		return utf8.RuneCountInString(full) == 3 && strings.HasSuffix(full, alias)
	}
	return slices.Contains(strings.Fields(full), alias)
}

// deliveryEchoAliases builds the echo aliases of a delivery once: a
// three-syllable Korean person name's two-syllable given name, and a
// registered alias or true name (not a secret one) that is such a part of
// the name it stands for. A text that could be read as two people (another
// name with the same given name or the same words, another entity called
// so) is nobody's alias.
func deliveryEchoAliases(k memory.Known, secret map[string]bool) echoAliases {
	name := map[string]string{}
	for _, nm := range k.Names {
		name[nm.ID] = strings.TrimSpace(nm.Name)
	}
	// the people a registered alias or true name makes one
	root := map[string]string{}
	var find func(string) string
	find = func(id string) string {
		if r, ok := root[id]; ok && r != id {
			r = find(r)
			root[id] = r
			return r
		}
		return id
	}
	type claim struct{ id, text string }
	var claims []claim
	for _, r := range k.Relations {
		if secret[r.ID] || (r.How != "alias" && r.How != "true_name") {
			continue
		}
		x, y := name[r.Name], name[r.SameAs]
		if x == "" || y == "" {
			continue
		}
		if a, b := find(r.Name), find(r.SameAs); a != b {
			root[a] = b
		}
		if derivableAlias(y, x) {
			claims = append(claims, claim{r.SameAs, x})
		}
		if derivableAlias(x, y) {
			claims = append(claims, claim{r.Name, y})
		}
	}
	// every text that reads as some entity: its name, and a three-syllable
	// person name's given name (with any surname: a clash is never guessed)
	readsAs := map[string]map[string]bool{}
	add := func(text, id string) {
		if readsAs[text] == nil {
			readsAs[text] = map[string]bool{}
		}
		readsAs[text][find(id)] = true
	}
	for _, nm := range k.Names {
		n := name[nm.ID]
		if n == "" {
			continue
		}
		add(n, nm.ID)
		if nm.Type == "person" && hangulSyllables(n) && utf8.RuneCountInString(n) == 3 {
			_, size := utf8.DecodeRuneInString(n)
			add(n[size:], nm.ID)
			if first, _ := utf8.DecodeRuneInString(n); deliveryKoreanSurnames[first] {
				claims = append(claims, claim{nm.ID, n[size:]})
			}
		}
		for _, w := range strings.Fields(n) {
			if w != n && utf8.RuneCountInString(w) >= 2 {
				add(w, nm.ID)
			}
		}
	}
	for _, c := range claims {
		add(c.text, c.id)
	}
	out := echoAliases{}
	for _, c := range claims {
		if len(readsAs[c.text]) != 1 || c.text == name[c.id] || slices.Contains(out[c.id], c.text) {
			continue
		}
		out[c.id] = append(out[c.id], c.text)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a echoAliases) of(id string) []string {
	if a == nil {
		return nil
	}
	if got, ok := a[id]; ok {
		return got
	}
	return a[memory.PersistentCase(id)]
}

// inText reports whether text writes the name id is shown as, or one of
// its aliases, as a whole name.
func (a echoAliases) inText(text, shown, id string, nonPossessive ...bool) bool {
	if shown == "" {
		return false
	}
	if nameInText(text, shown, nonPossessive...) {
		return true
	}
	for _, alias := range a.of(id) {
		if nameInText(text, alias, nonPossessive...) {
			return true
		}
	}
	return false
}

// leads reports whether text opens with the name id is shown as, or one of
// its aliases.
func (a echoAliases) leads(text, shown, id string) bool {
	if shown == "" {
		return false
	}
	if nameLeads(text, shown) {
		return true
	}
	for _, alias := range a.of(id) {
		if nameLeads(text, alias) {
			return true
		}
	}
	return false
}

func (a echoAliases) leadsPerson(text, shown, id string) bool {
	if !a.leads(text, shown, id) {
		return false
	}
	text = strings.ToLower(strings.TrimSpace(text))
	for _, name := range append([]string{shown}, a.of(id)...) {
		name = strings.ToLower(name)
		tail, leading := strings.CutPrefix(text, name)
		if !leading {
			continue
		}
		if strings.HasPrefix(tail, "'s") || strings.HasPrefix(tail, "’s") || strings.HasPrefix(tail, "의 ") ||
			strings.HasSuffix(name, "s") && (tail == "'" || tail == "’" || strings.HasPrefix(tail, "' ") || strings.HasPrefix(tail, "’ ")) {
			return false
		}
	}
	return true
}

// deliveryShownName is a name id as DocText writes it ("" for another
// record's id, which DocText leaves out).
func deliveryShownName(names map[string]string, id string) string {
	if n := memory.ReferenceName(names, id); n != id {
		return n
	}
	if deliveryRecordRef.MatchString(id) {
		return ""
	}
	return id
}

// withoutEchoed keeps the people a body does not already name. The input
// slice is never changed.
func (a echoAliases) withoutEchoed(ids []string, body string, names map[string]string, nonPossessive bool) []string {
	var kept []string
	dropped := false
	for _, id := range ids {
		if a.inText(body, deliveryShownName(names, id), id, nonPossessive) {
			dropped = true
			continue
		}
		kept = append(kept, id)
	}
	if !dropped {
		return ids
	}
	return kept
}

func (a echoAliases) firstMention(text, shown, id string) int {
	first := -1
	if shown != "" {
		for _, name := range append([]string{shown}, a.of(id)...) {
			if at := nameIndexInText(text, name, true); at >= 0 && (first < 0 || at < first) {
				first = at
			}
		}
	}
	return first
}

func (a echoAliases) reversesActorTarget(body string, names map[string]string, roles *memory.Roles) bool {
	firstTarget := len(body)
	for _, id := range roles.Target {
		if at := a.firstMention(body, deliveryShownName(names, id), id); at >= 0 {
			firstTarget = min(firstTarget, at)
		}
	}
	return firstTarget < len(body) && slices.ContainsFunc(roles.Actor, func(id string) bool {
		return a.firstMention(body, deliveryShownName(names, id), id) > firstTarget
	})
}

// A leading Korean given name with a subject particle can establish the
// actor's position even when the full name must stay to resolve ambiguity.
func leadsKoreanActor(body, name string) bool {
	surname, size := utf8.DecodeRuneInString(name)
	if !deliveryKoreanSurnames[surname] || !hangulSyllables(name) || utf8.RuneCountInString(name) != 3 {
		return false
	}
	tail, ok := strings.CutPrefix(strings.TrimSpace(body), name[size:])
	if !ok {
		return false
	}
	particle, width := utf8.DecodeRuneInString(tail)
	return strings.ContainsRune("은는이가", particle) && particleEnds(tail[width:])
}

const koreanSpeechPredicate = `(?:말했|물었|답했|전했|알렸|설명했|속삭|외쳤|부탁했|요청했)`

var deliverySpeech = regexp.MustCompile(`^\s+(?:said|says|told|tells|informed|informs|relayed|relays|asked|asks|requested|requests|answered|answers|replied|replies|whispered|whispers|warned|warns|shouted|shouts|explained|explains|` +
	`provided|provides|reported|reports|confirmed|confirms|mentioned|mentions|noted|notes|stated|states|shared|shares|wrote|writes|offered|offers|suggested|suggests|proposed|proposes|claimed|claims|promised|promises|admitted|admits|denied|denies)\b`)

var deliveryKoreanSpeechDirect = regexp.MustCompile(`^[은는이가]?\s*` + koreanSpeechPredicate)

// The speaker leads the clause, with quoted speech and objects before the verb.
var deliveryKoreanSpeech = regexp.MustCompile(`^[은는이가](\s+(?:"[^"\r\n]*"|“[^”\r\n]*”|[^"“”\r\n.!?。！？;；,，])*?)\s` + koreanSpeechPredicate)
var deliverySpeechQuote = regexp.MustCompile(`(?:"[^"\r\n]*"|“[^”\r\n]*”)(?:이라는|라는|이라고|라고|이란|란)?`)

func koreanSpeechLeads(tail string) bool {
	match := deliveryKoreanSpeech.FindStringSubmatch(tail)
	if match == nil {
		return false
	}
	for _, word := range strings.Fields(deliverySpeechQuote.ReplaceAllString(match[1], " ")) {
		word = strings.TrimRightFunc(word, unicode.IsPunct)
		last, _ := utf8.DecodeLastRuneInString(word)
		if strings.ContainsRune("은는이가", last) || strings.HasSuffix(word, "께서") ||
			strings.HasSuffix(word, "께서도") || strings.HasSuffix(word, "께서만") {
			return false
		}
	}
	return true
}

func (a echoAliases) leadsSpeech(text, shown, id string, qualified bool) bool {
	if !a.leadsPerson(text, shown, id) {
		return false
	}
	text = strings.ToLower(strings.TrimSpace(text))
	// Scope and terms can qualify the statement without changing who spoke.
	// A Korean clause that explicitly names its speaker already says the role.
	koreanClause := !carriesCondition(text)
	for _, name := range append([]string{shown}, a.of(id)...) {
		if name == "" {
			continue
		}
		if tail, ok := strings.CutPrefix(text, strings.ToLower(name)); ok &&
			(!qualified && deliverySpeech.MatchString(tail) ||
				koreanClause && (!qualified && deliveryKoreanSpeechDirect.MatchString(tail) || koreanSpeechLeads(tail))) {
			return true
		}
	}
	return false
}

// deliveryEcholessWith leaves out of the delivery copy what its body already
// says word for word (1.11, lossless): the subject, a view's owner when the
// body opens with it, and the people of roles the body
// names, by the full name or an echo alias ("서하" for "도서하"). The stored
// record, its search words and its vector text (memory.DocText of the
// stored record) are not changed.
func deliveryEcholessWith(m memory.KnownMemory, names map[string]string, echo echoAliases) memory.KnownMemory {
	body := m.Body
	if deliverySubjectEcho(m, names, echo) && (!carriesCondition(body, m.Terms, m.Scope) || echo.leadsPerson(body, deliveryShownName(names, m.About), m.About)) {
		m.About = ""
	}
	// the owner goes only with nothing between it and the body: a subject
	// left in front of the body would be read as its owner. A subject that
	// is another record's id is not written (DocText), so it stands between
	// nothing either.
	if m.Kind == "view" && m.Owner != "" && m.Terms == "" && m.Scope == "" && (m.About == "" || deliveryShownName(names, m.About) == "") &&
		echo.leadsPerson(body, deliveryShownName(names, m.Owner), m.Owner) {
		m.Owner = ""
	}
	if r := m.Roles; r != nil {
		roles := *r
		if !echo.reversesActorTarget(body, names, r) {
			roles.Actor = echo.withoutEchoed(r.Actor, body, names, true)
			if len(roles.Actor) == 0 || len(r.Actor) == 1 && leadsKoreanActor(body, deliveryShownName(names, r.Actor[0])) {
				roles.Target = echo.withoutEchoed(r.Target, body, names, true)
			}
		}
		roles.Object = echo.withoutEchoed(r.Object, body, names, true)
		roles.Place = echoAliases(nil).withoutEchoed(r.Place, body, names, false)
		// A leading name can stand for the speaker only when the body does
		// not also name the listener. The listener's role is always explicit.
		if len(r.Speaker) == 1 && !slices.ContainsFunc(r.Listener, func(id string) bool {
			return echo.inText(body, deliveryShownName(names, id), id)
		}) && echo.leadsSpeech(body, deliveryShownName(names, r.Speaker[0]), r.Speaker[0], carriesCondition(m.Terms, m.Scope)) {
			roles.Speaker = nil
		}
		m.Roles = &roles
	}
	return m
}

// deliveryKoreanParticles may follow a name the body writes ("가람이", "다온에게서").
var deliveryKoreanParticles = []string{
	"에게서", "한테서", "에서", "에게", "한테", "으로", "이랑", "보다", "부터", "까지", "처럼", "같이",
	"은", "는", "이", "가", "의", "을", "를", "과", "와", "에", "께", "도", "만", "로", "랑",
}

// nameInText reports whether text writes name as a whole name: not a part of
// a longer word ("Al" in "always", "채린" in "윤채린"). A name may be followed
// by a possessive ("Evan's") or a Korean particle ("가람이", "다온에게도").
// A name of one character is never matched.
func nameInText(text, name string, nonPossessive ...bool) bool {
	return nameIndexInText(text, name, nonPossessive...) >= 0
}

func nameIndexInText(text, name string, nonPossessive ...bool) int {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) < 2 {
		return -1
	}
	for from := 0; from < len(text); {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return -1
		}
		start := from + i
		end := start + len(name)
		tail := text[end:]
		possessive := len(nonPossessive) > 0 && nonPossessive[0] &&
			(strings.HasPrefix(tail, "'s") || strings.HasPrefix(tail, "’s") || strings.HasPrefix(tail, "의 ") ||
				strings.HasSuffix(strings.ToLower(name), "s") && (tail == "'" || tail == "’" ||
					strings.HasPrefix(tail, "' ") || strings.HasPrefix(tail, "’ ")))
		if !possessive && nameBoundaryBefore(text, start) && nameBoundaryAfter(text, end) {
			return start
		}
		_, width := utf8.DecodeRuneInString(text[start:])
		from = start + width
	}
	return -1
}

// nameLeads reports whether text opens with name as a whole name.
func nameLeads(text, name string) bool {
	text, name = strings.TrimSpace(text), strings.TrimSpace(name)
	return utf8.RuneCountInString(name) >= 2 && strings.HasPrefix(text, name) && nameBoundaryAfter(text, len(name))
}

func nameBoundaryBefore(text string, at int) bool {
	if at == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:at])
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.Mn, r)
}

func nameBoundaryAfter(text string, at int) bool {
	if at >= len(text) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(text[at:])
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.Mn, r) {
		return true
	}
	if !unicode.Is(unicode.Hangul, r) {
		return false
	}
	rest := text[at:]
	for _, first := range deliveryKoreanParticles {
		after, ok := strings.CutPrefix(rest, first)
		if !ok {
			continue
		}
		if particleEnds(after) {
			return true
		}
		for _, second := range deliveryKoreanParticles {
			if more, ok := strings.CutPrefix(after, second); ok && particleEnds(more) {
				return true
			}
		}
	}
	return false
}

func particleEnds(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

// deliveryDefaultOutcome is the outcome a record has unless its line says
// otherwise (1.11): it is not written; "failed", "partial" and every other
// outcome are.
func deliveryDefaultOutcome(outcome string) bool {
	o := strings.TrimSpace(outcome)
	return strings.EqualFold(o, "success") || o == "성공"
}

func deliveryDocRecordWith(today time.Time, m memory.KnownMemory, names map[string]string, echo echoAliases, english bool) (string, memory.KnownMemory) {
	m.Time = deliveryTime(m)
	// a time that is the record's own day says nothing more (1.11: both
	// languages; a clock time or another day stays)
	if m.Date != "" && m.Time != "" {
		if day, ok := turnCalendar(m.Date); ok && strings.ReplaceAll(memory.CleanDate(m.Time), "-", "/") == memory.DayText(day) {
			m.Time = ""
		}
	}
	if deliveryDefaultOutcome(m.Outcome) {
		m.Outcome = ""
	}
	m = deliveryEcholessWith(m, names, echo)
	// "지금/..." already says the fact is a state (1.11)
	if m.Kind == "fact" && m.Mode == "상태" && strings.HasPrefix(strings.TrimSpace(m.Slot), "지금/") {
		m.Mode = ""
	}
	if parts := compositeAbout(m.About, names); len(parts) > 0 {
		for i, id := range parts {
			parts[i] = memory.ReferenceName(names, id)
		}
		m.About = strings.Join(parts, ", ")
	}
	prefix, m := deliveryStamp(today, m, english)
	m = deliveryMetadata(m, english)
	if m.Kind == "fact" && deliveryDecorativeModes[strings.ToLower(strings.TrimSpace(m.Mode))] {
		m.Mode = ""
	}
	return prefix, m
}

// deliveryDecorativeModes are the fact modes that only sort a fact (who or
// what it is, a trait, a habit, a relation, a background, a state): the
// body says it, so the delivery copy leaves them out. A mode that changes
// what a fact asks of the story (obligation, boundary, rule, world rule,
// promise, shared goal, question, secret, condition, taboo) is always
// written; the stored mode, its search words and vector text are unchanged.
var deliveryDecorativeModes = map[string]bool{
	"정체": true, "특성": true, "성향": true, "습관": true, "공동": true, "관계": true, "배경": true, "상태": true,
	"identity": true, "trait": true, "habit": true, "shared": true, "relation": true, "relationship": true,
	"background": true, "state": true,
}

// deliveryTempTime is a time written against an unresolved temporary record
// id of the extraction ("m1 중", "m526 이후 밤"): the id names nothing to a
// reader, so it is left out with its relation word.
var deliveryTempTime = regexp.MustCompile(`(?i)^m\d+(?:의)?\s*(?:날(?:\s+(?:중|이후|전|직후|직전))?|중|이후|전|직후|직전)?(?:\s+|$)`)

// deliveryTime is a record's time as its line writes it: without an
// unresolved temporary id in front, and "" when it only repeats the
// record's own date ("day 4" on Day 4) or turn ("T21" on turn 21), which the
// stamp already shows.
func deliveryTime(m memory.KnownMemory) string {
	t := strings.TrimSpace(m.Time)
	if t == "" {
		return m.Time
	}
	if rest := deliveryTempTime.ReplaceAllString(t, ""); rest != t {
		t = strings.TrimSpace(rest)
		base := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)
		relative := func(s string) bool {
			// These phrases are relative to the stripped record even where
			// RelativeDay does not assign them a calendar date.
			if s == "전날" || s == "다음날" || s == "다음 날" {
				return true
			}
			if _, ok := memory.RelativeDay(s, base); ok {
				return true
			}
			_, _, _, ok := memory.RelativePeriod(s, base)
			return ok
		}
		if relative(t) {
			return ""
		}
		parts := strings.Fields(t)
		if len(parts) > 1 {
			tail := parts[len(parts)-1]
			switch strings.ToLower(tail) {
			case "오전", "오후", "아침", "낮", "점심", "저녁", "밤", "새벽", "morning", "afternoon", "evening", "night":
				if relative(strings.Join(parts[:len(parts)-1], " ")) {
					t = tail
				}
			}
		}
	}
	if t == "" ||
		m.Date != "" && strings.EqualFold(t, strings.TrimSpace(memory.DateShown(m.Date))) ||
		m.Turn > 0 && strings.EqualFold(t, fmt.Sprintf("T%d", m.Turn)) {
		return ""
	}
	if t == strings.TrimSpace(m.Time) {
		return m.Time
	}
	return t
}

// deliveryDefaultViewVia is a view's own first-hand basis: its inner
// narration or what its owner went through. With nothing more about it
// (no source, confidence or basis text) it is not written (1.11); every
// other basis is.
var deliveryDefaultViewVia = map[string]bool{
	"내면 서술": true, "internal narration": true, "경험": true, "experience": true,
}

func deliveryLineWith(today time.Time, m memory.KnownMemory, names map[string]string, echo echoAliases, basis string, aware []memory.KnownAwareness, english bool) string {
	prefix, m := deliveryDocRecordWith(today, m, names, echo, english)
	name := func(id string) string {
		return memory.ReferenceName(names, id)
	}
	var b strings.Builder
	b.WriteString(prefix + memory.DocText(m, names))
	if bs := m.Basis; bs != nil && !(m.Kind == "view" && deliveryDefaultViewVia[bs.Via] &&
		bs.From == "" && bs.Confidence == "" && basis == "") {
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
	return deliveryLanguage(input, records, names, bodies, out, labels, false)
}

func deliveryLanguage(input string, records []renderedRecord, names, bodies map[string]string, out Delivery, labels []boundaryLabel, publicOnly bool) (english, hangul bool) {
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
	check(out.ledgerSaid)
	public := publicOnly || len(out.Ledger)+len(out.Names) > 0 || len(records) > len(out.SecretIDs)
	nameLines := [][]string{out.Names}
	if !public {
		check(out.secretLedgerSaid)
		nameLines = append(nameLines, out.SecretNames)
	}
	for _, lane := range nameLines {
		for _, line := range lane {
			// Skip the turn and relation label, leaving the two names and audience.
			_, relation, _ := strings.Cut(line, ") name/")
			_, values, _ := strings.Cut(relation, " ")
			check(values)
		}
	}
	for i, label := range labels {
		if public && out.SecretIDs[records[i].memory.ID] {
			continue
		}
		// Only budgeted named boundaries carry subjects. If grouping elides
		// one, its text is already on a delivered record in that group.
		for _, subject := range label.subjects {
			if what, ok := strings.CutPrefix(subject.full, subject.people+" (what: "); ok {
				check(strings.TrimSuffix(what, ")"))
			}
		}
	}
	for _, r := range records {
		if public && out.SecretIDs[r.memory.ID] {
			continue
		}
		m := deliveryMetadata(*r.memory, false)
		m.Time = deliveryTime(m) // not written as it was stored (deliveryDocRecordWith)
		if deliveryDefaultOutcome(m.Outcome) {
			m.Outcome = "" // not written (deliveryDocRecordWith)
		}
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
			if _, controlled := deliveryConfidence[strings.TrimSpace(bs.Confidence)]; !controlled {
				check(bs.Confidence)
			}
		}
		if m.Affect != nil {
			if _, controlled := deliveryIntensity[strings.TrimSpace(m.Affect.Intensity)]; !controlled {
				check(m.Affect.Intensity)
			}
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
	default:
		return fmt.Sprintf("%dd ago", n) // 1.11: "1d ago", "12d ago"
	}
}

// pinSelectionImproved checks pin priority in trace order, including a
// newly admitted newer pin that displaces an older one.
func pinSelectionImproved(before, after []TraceRow) bool {
	selected := map[string]bool{}
	for _, row := range before {
		selected[row.ID] = row.Result == "taken"
	}
	for _, row := range after {
		if row.Hold == HoldPin && !row.Secret && selected[row.ID] != (row.Result == "taken") {
			return row.Result == "taken"
		}
	}
	return false
}

var deliveryModes = map[string]string{
	"정체": "identity", "상태": "state", "성향": "trait", "말투": "speech",
	"습관": "habit", "관계": "relation", "경계": "boundary", "세계 규칙": "world rule",
	"의무": "obligation", "질문·위험": "question/risk", "공동 목표": "shared goal",
}
var deliverySlots = map[string]string{
	"지금/위치": "now/location", "지금/몸": "now/body", "지금/차림·소지": "now/gear", "지금/상태": "now/state",
	"지금": "now", "위치": "location",
	"그때 위치": "then/location", "그때 상태": "then/state", "그때": "then", // pastStates
	"내용": "content", "몸": "body", "차림·소지": "gear",
}
var deliveryVia = map[string]string{
	"경험": "experience", "전언": "hearsay", "추론": "inference", "소문": "rumor",
	"기억": "memory", "내면 서술": "internal narration",
}
var deliveryIntensity = map[string]string{
	"낮음": "low", "약함": "weak", "중": "moderate", "중간": "moderate",
	"보통": "moderate", "높음": "high", "강함": "strong",
}
var deliveryConfidence = map[string]string{"낮음": "low", "중간": "moderate", "높음": "high", "확신": "certain"}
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
	// a fact is active unless its line says otherwise (1.11: both languages;
	// every other status is shown)
	if m.Kind == "fact" && m.Status == "active" {
		m.Status = ""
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
		basis.Confidence = label(basis.Confidence, deliveryConfidence)
		m.Basis = &basis
	}
	if m.Affect != nil {
		affect := *m.Affect
		affect.Intensity = label(affect.Intensity, deliveryIntensity)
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
