package main

import (
	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/generate"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// A chat keeps its previous main request's fingerprints (1.1 A2) and
// its last completed answer for provider retries (1.4 I081).
type chatRequestHistory struct {
	payload   []store.TextPrint
	started   time.Time
	ttlWindow string
	answer    sentAnswer
}

type requestHistory struct {
	mu        sync.Mutex
	chats     map[string]*chatRequestHistory
	order     []string // least recently used first
	clockFile string
	saveMu    sync.Mutex
	lastSaved []byte
}

func (h *requestHistory) begin(chat string, payload []store.TextPrint, handedBack []string, now time.Time, window ...string) (*chatRequestHistory, cacheObservation) {
	h.mu.Lock()
	entry := h.chats[chat]
	if entry == nil {
		entry = &chatRequestHistory{}
		if h.chats == nil {
			h.chats = make(map[string]*chatRequestHistory)
		}
		h.chats[chat] = entry
	}
	cur := cachePayload(payload, handedBack, entry.payload, entry.answer.rewrite)
	observation := cacheObservation{total: len(cur)}
	if len(window) > 0 {
		observation.ttlWindow = window[0]
	}
	if !entry.started.IsZero() {
		elapsed := max(0, now.Sub(entry.started).Seconds())
		p := store.ComparePrefix(entry.payload, cur)
		observation.elapsed, observation.prefix = &elapsed, &p
		observation.ttlChanged = entry.ttlWindow != observation.ttlWindow
	}
	// A handed-back request may already hold an improved input. It can
	// inspect the baseline, but never replaces the baseline or its clock.
	if len(handedBack) == 0 && !now.Before(entry.started) {
		entry.payload, entry.started = cur, now
		entry.ttlWindow = observation.ttlWindow
	}
	if i := slices.Index(h.order, chat); i >= 0 {
		h.order = slices.Delete(h.order, i, i+1)
	}
	h.order = append(h.order, chat)
	if len(h.order) > injectionsKept {
		delete(h.chats, h.order[0])
		h.order = h.order[1:]
	}
	save := h.clockFile != ""
	h.mu.Unlock()
	if save {
		if err := h.saveClock(); err != nil {
			log.Printf("cache clock: save: %s", diagnostics.ErrorSummary(err.Error()))
		}
	}
	return entry, observation
}

// injectHandler answers the memory a request gets: POST {"chat_id",
// "input", "payload": [{"len","h"}]} -> the memory block and what was
// chosen. Without a query vector (no key, or the provider failed) the order
// is by recency and "warning" says why.
// query gives the current query vector provider (nil = none); the settings
// screen may change it between requests.
// st, when set, keeps the result for the status screen.
func injectHandler(server *observe.Server, pipe *pipeline.Pipeline, db *store.DB, query func() *provider.Embedder, st *status) http.HandlerFunc {
	transportBuilder := &memoryTransportBuilder{}
	history := &requestHistory{}
	if st != nil {
		history = &st.requests
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		started := time.Now()
		// the whole answer shares one deadline: the plugin waits 100 s, so
		// the query, a preprocessing mode and narrative support all end by
		// narrDeadline from the start; what has not finished by then is
		// left out and the memory goes as chosen so far
		within, cancel := context.WithDeadline(r.Context(), started.Add(narrDeadline))
		defer cancel()
		// each step's time, in order (1.1 A1): the log and the last-delivery
		// screens show where a slow request spent its time
		var stages []store.DeliveryStage
		mark := started
		step := func(name string) {
			now := time.Now()
			stages = append(stages, store.DeliveryStage{Name: name, MS: now.Sub(mark).Milliseconds()})
			mark = now
		}
		var req struct {
			ChatID            string                  `json:"chat_id"`
			Input             string                  `json:"input"`
			Payload           []store.TextPrint       `json:"payload"`
			Observation       *observe.Batch          `json:"observation"`
			PlacementMessages []memory.PayloadMessage `json:"placement_messages"`
			Type              string                  `json:"type"`        // the host's request type
			HandedBack        []string                `json:"handed_back"` // fingerprints of this plugin's messages the request came back with
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ChatID == "" {
			http.Error(w, "chat_id required", http.StatusBadRequest)
			return
		}
		// this request's observation is applied first (it also goes through
		// /observe; applying it again is safe), so the choice reads the chat
		// as the request leaves it
		applyWarning := ""
		resend := false
		if b := req.Observation; b != nil && len(b.Events) > 0 {
			var err error
			if b.Contract != observe.ContractVersion {
				applyWarning = "observation_contract"
			} else if _, resend, _, err = server.Apply(*b); err != nil {
				applyWarning = "observation_not_applied"
				log.Printf("memory delivery: apply observation: %v", err)
			}
		}
		// as AC1: only the main model's request gets memory; auxiliary
		// requests (otherAx, submodel, translate, ...) go on unchanged and
		// leave the chat's last injection as it was
		if req.Type != "" && req.Type != "model" {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"skipped": "request_type", "observation": applyWarning, "resend_text": resend,
				"cache_guard": cacheGuard{Verdict: "unknown", Reasons: []string{"request_type"}, TotalMessages: len(req.Payload), LastCacheIndex: -1, InsertionIndex: -1},
			})
			return
		}
		// the main-model request against the chat's previous one (1.1 A2)
		ttl, ttlErr := db.CacheTTLSettings()
		if ttlErr != nil {
			log.Printf("memory delivery: cache TTL settings: %s", diagnostics.ErrorSummary(ttlErr.Error()))
		}
		entry, cacheSeen := history.begin(req.ChatID, req.Payload, req.HandedBack, started, cacheTTLWindow(req.PlacementMessages, ttl))
		if guard := ttlWindowLabel(ttl.Window); guard != cacheSeen.ttlWindow {
			cacheSeen.guardWindow = guard
		}
		prefix := cacheSeen.prefix
		nearExpiry := ttlErr == nil && cacheSeen.nearExpiry(ttl)
		step("observe")
		// the chat as last observed, read under the observation lock
		var scope []memory.ScopedTurn
		var storyDates [32]byte
		var locator *store.DeliveryLocator
		var turn int
		if err := pipe.WithSession("chat:"+req.ChatID, func(s *lifecycle.Session) {
			scope = memory.ScopeOf(s)
			storyDates = storyDatesRevision(scope)
			turn = tendencyTurnOf(s)
			turns := s.ActiveTurns()
			if len(turns) > 0 {
				last := turns[len(turns)-1]
				locator = &store.DeliveryLocator{TurnID: last.ID, Turn: len(turns), SourceKey: memory.SourceOf(s.Key, last).Key()}
			}
		}); err != nil {
			log.Printf("memory delivery: chat %s failed at session: %s", req.ChatID, diagnostics.ErrorSummary(err.Error()))
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		step("session")
		// the input is the host's own row of this turn: a preset can put more
		// user-role prompt parts after it, so the request's last user message
		// is not always what the user wrote (2026-10-29: a 545-char preset part
		// was searched instead of the 28-char input)
		input := req.Input
		if t := currentInput(scope); t != "" {
			input = t
		}
		chars, secret, err := db.MemoryBudgets()
		if err != nil {
			log.Printf("memory delivery: chat %s failed at budgets: %s", req.ChatID, diagnostics.ErrorSummary(err.Error()))
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		chatKey := "chat:" + req.ChatID
		toggles, trackingErr := db.BodyTracking()
		mode, marker, err := db.MemoryPlacement()
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		transportMode, transportErr := db.MemoryTransport()
		placement, check := memory.ResolveCachePlacement(req.PlacementMessages, mode, marker)
		placementKey := replayPlacement{Mode: mode, Anchor: marker, Transport: transportMode,
			Messages: req.PlacementMessages, TTL: ttl}
		// the same request sent again by the host (1.4 I081). When it came
		// back with the very messages of the answer kept for this chat (its
		// block or PDF parts, guide and improved input), at the same turn and
		// input, payload window and placement, that answer goes again
		// without its input
		// improvement (the request holds it); any other
		// request is answered anew, as is one whose observation had something
		// to tell (texts to resend, an observation not applied). This is no
		// gate: not reusing only means choosing as before.
		handedBack := len(req.HandedBack) > 0
		var prior sentAnswer
		if handedBack {
			history.mu.Lock()
			prior = entry.answer
			history.mu.Unlock()
		}
		// a request holding this turn's input as this plugin improved it
		// gets no other improvement over it
		_, inputPrint := ingest.Fingerprint(input)
		var heldRewrite []string
		for _, h := range req.HandedBack {
			if strings.HasPrefix(h, rewritePrint) && strings.HasSuffix(h, ":"+inputPrint) {
				heldRewrite = append(heldRewrite, h)
			}
		}
		heldIndex := prior.rewrite.heldIndex(req.Payload, req.HandedBack)
		if len(heldRewrite) == 0 && heldIndex >= 0 {
			heldRewrite = append(heldRewrite, prior.rewrite.tag)
		}
		holdsRewrite := len(heldRewrite) > 0
		at := ""
		revision, revisionErr := db.ScopeRevisionMark(within, scope)
		var bodyRevision string
		var bodyRevisionErr error
		if toggles.Any() {
			bodyRevision, bodyRevisionErr = db.BodySettingsRevisionMark(within, chatKey, scope)
		}
		if trackingErr == nil && revisionErr == nil && bodyRevisionErr == nil && ttlErr == nil && transportErr == nil && !resend && applyWarning == "" {
			at = fmt.Sprintf("%d\x00%d\x00%t\x00%t\x00%s\x00%x\x00", chars, secret, toggles.Cycle, toggles.Pregnancy, revision, storyDates)
			if locator != nil {
				at += fmt.Sprintf("%d\x00%s", locator.TurnID, locator.SourceKey)
			}
		}
		if at != "" && handedBack {
			back := sortedCopy(req.HandedBack)
			if prior.at == at && prior.bodyRevision == bodyRevision && prior.requestKey != "" &&
				slices.ContainsFunc(prior.prints, func(p []string) bool { return slices.Equal(p, back) }) &&
				(prior.requestKey == replayRequestKey(input, req.Payload, placementKey, back, prior.rewrite) ||
					heldIndex >= 0 && prior.requestKey == replayRequestKey(input, req.Payload, placementKey, back, rewriteFingerprint{})) {
				log.Printf("memory delivery: chat %s: the host sent the same request again; the previous answer goes again", req.ChatID)
				w.Header().Set("Content-Type", "application/json")
				w.Write(prior.again(placement, marker, req.PlacementMessages, check, cacheSeen, nearExpiry))
				return
			}
		}
		dr := store.DeliveryRequest{Input: input, Payload: req.Payload, Chars: chars, Secret: secret}
		warning := ""
		var queryErr error
		embedMS := int64(0)
		q := query()
		embedCtx := within
		stopEmbed := func() {}
		if nearExpiry {
			embedCtx, stopEmbed = context.WithTimeout(within, 800*time.Millisecond)
		}
		asked := askQuery(embedCtx, q, input, previousTurnText(scope), queryVectors)
		ttlSkipped := nearExpiry && (asked.err != nil || asked.recentErr != nil) &&
			errors.Is(embedCtx.Err(), context.DeadlineExceeded) && within.Err() == nil
		stopEmbed()
		warning, queryErr, embedMS = asked.warning, asked.err, asked.ms
		if ttlSkipped {
			warning = "query_vector_ttl_skipped"
		}
		switch {
		case asked.warning == "observe_timeout":
			// the deadline ended while the observation was stored or the
			// session read: no embedding was asked, so this is no key problem
			log.Printf("memory delivery: chat %s: time ran out before the query vector (%s); embedding not asked", req.ChatID, stageText(stages))
		case asked.err != nil:
			log.Printf("memory delivery: query vector: %v", asked.err)
		case asked.called:
			dr.Query, dr.Model = asked.vector, q.VectorModel()
			dr.RecentQuery = asked.recent
			if asked.recentErr != nil {
				log.Printf("memory delivery: recent turn vector: %v", asked.recentErr)
			}
		}
		step("embed")
		// body tracking (1.0 E09/E10): its own section and budget; a failed
		// read is logged and the memory is delivered without it. With the
		// switch on, the latest reply's memory is waited for first, so its
		// days and body events count; the wait is the body step's time
		if st != nil && !nearExpiry {
			waitLatestReply(within, db, st.worker, "chat:"+req.ChatID, scope, bodyWaitMax)
		}
		scene := input + "\n" + previousTurnText(scope)
		if lines, err := bodyLines(db, chatKey, scope, turn, scene); err != nil {
			log.Printf("memory delivery: body state: %v", err)
			at = ""
		} else {
			dr.Body = lines
			if at != "" && toggles.Any() {
				// BodyStates can persist a first read's intensity and reference.
				// Accept that revision if those settings reproduce the same lines.
				after, err := db.BodySettingsRevisionMark(within, chatKey, scope)
				if err != nil {
					at = ""
				} else if after != bodyRevision {
					repeated, readErr := bodyLines(db, chatKey, scope, turn, scene)
					confirmed, markErr := db.BodySettingsRevisionMark(within, chatKey, scope)
					if readErr != nil || markErr != nil || confirmed != after || !slices.Equal(lines, repeated) {
						at = ""
					} else {
						bodyRevision = after
					}
				}
			}
		}
		step("body")
		d, err := db.Deliver(scope, dr)
		if err != nil {
			log.Printf("memory delivery: chat %s failed at select: %s", req.ChatID, diagnostics.ErrorSummary(err.Error()))
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		step("select")
		// a preprocessing mode (E01~E03) chooses among the ranked records;
		// any failure keeps this basic delivery
		var prep *store.PreprocessRecord
		if nearExpiry {
			prep = &store.PreprocessRecord{Ran: "go", Fallback: "ttl_guard_bypass"}
		} else if st != nil {
			p, problem := st.mods.prepFor()
			switch {
			case p != nil:
				d, prep = preprocess(within, p, db, scope, dr, d, input)
			case problem != "":
				prep = &store.PreprocessRecord{Ran: "go", Fallback: problem}
			}
		}
		step("preprocess")
		// narrative support (E03, step 4): a guide beside the memory and the
		// input improved for the main model only; any failure sends without
		var guide narrGuide
		var rewrite *inputRewrite
		var narr *store.NarrativeRecord
		if st != nil && !nearExpiry {
			n, problem := st.mods.narrativeFor()
			switch {
			case n != nil:
				if holdsRewrite {
					own := *n
					own.s.Input = store.InputOff
					n = &own
				}
				guide, rewrite, narr = narrative(within, n, d, scope, input, started)
			case problem != "":
				narr = &store.NarrativeRecord{Guide: problem}
			}
		}
		step("narrative")
		if d.RecentQueryError != nil && !ttlSkipped {
			warning = "recent_query_vector_failed"
		}
		// what a preprocessing mode or narrative support could not do goes to
		// the log with its whole error (credentials masked)
		if prep != nil && (prep.Fallback != "" || prep.Error != "") {
			log.Printf("memory delivery: preprocess %s ran %s fallback %q: %s", prep.Mode, prep.Ran, prep.Fallback, diagnostics.ErrorSummary(prep.Error))
		}
		if narr != nil && (narr.GuideError != "" || narr.InputError != "" || (narr.Guide != "" && narr.Guide != "made" && narr.Guide != "nothing_kept" && narr.Guide != "nothing_to_guide")) {
			log.Printf("memory delivery: narrative guide %q input %q: %s %s", narr.Guide, narr.InputResult, diagnostics.ErrorSummary(narr.GuideError), diagnostics.ErrorSummary(narr.InputError))
		}
		transport := transportBuilder.selected(transportMode, d, transportErr)
		step("other")
		total := mark.Sub(started).Milliseconds()
		d.Preprocess = prep
		d.Narrative = narr
		// no record delivered is a normal outcome with a reason (1.6, REQ-v2
		// 7.4), told apart from a failure (which answers 500 above)
		empty := emptyReason(db, scope, d)
		var in *injection
		if st != nil {
			statusErr := queryErr
			if ttlSkipped {
				statusErr = nil
			}
			in = st.injectedWhy(req.ChatID, d, warning, empty, chars, secret, total, statusErr, dr.Query != nil, stages, scope...)
		}
		// the delivery is kept in the database too, with every candidate
		// considered, so it can be checked after a restart (10-29); a failed
		// write is logged and never fails the delivery
		sum := store.DeliverySummary{Locator: locator, Input: input, Window: d.Window, WindowFrom: d.WindowFrom, Ranked: d.Ranked, RecentQueryUsed: &d.RecentQueryUsed, Candidates: d.Candidates,
			Chars: d.Chars, CharsMax: chars, SecretChars: d.SecretChars, SecretMax: secret, BlockChars: &d.BlockChars, BodyChars: d.BodyChars, IDs: d.IDs, SecretIDs: []string{}, Warning: warning, EmptyReason: empty, QueryError: rawDetail(queryErr), TotalMS: total, Stages: stages, Preprocess: prep, Narrative: narr, Prefix: prefix}
		for _, id := range d.IDs {
			if d.SecretIDs[id] {
				sum.SecretIDs = append(sum.SecretIDs, id)
			}
		}
		if in != nil {
			sum.Memories = in.Memories
		}
		// one line per memory request in the log (the log must show what
		// happened)
		log.Printf("memory delivery: chat %s: %d memories, %d/%d chars, secret %d/%d, ranked %s, warning %q, %d ms (%s); %s", req.ChatID, len(d.IDs), d.Chars, chars, d.SecretChars, secret, d.Ranked, warning, total, stageText(stages), prefixText(prefix))
		if queryErr != nil {
			log.Printf("memory delivery: chat %s: query: %s", req.ChatID, diagnostics.ErrorSummary(queryErr.Error()))
		}
		deliveryID, traceErr := db.SaveDeliveryTrace("chat:"+req.ChatID, time.Now(), sum, d.Block, d.Trace)
		if traceErr != nil {
			log.Printf("memory delivery: keep trace: %v", traceErr)
		}
		if in != nil {
			// Publish a copy: a concurrent management reader may hold in.
			updated := *in
			updated.DeliveryID, updated.Prefix = deliveryID, prefix
			st.mu.Lock()
			if st.last[req.ChatID] == in {
				st.last[req.ChatID] = &updated
			}
			st.mu.Unlock()
		}
		ans := injectAnswer{d, deliveryID, warning, empty, applyWarning, resend, embedMS, total, stages, placement, transport, marker, prep, guideOrNil(guide), rewrite, cacheGuard{}}
		ans.CacheGuard = ans.assessCache(req.PlacementMessages, req.Payload, check, cacheSeen, nearExpiry, nearExpiry)
		if rewrite == nil && heldIndex >= 0 && len(req.Payload) == len(req.PlacementMessages) && heldIndex <= check.LastCacheIndex {
			ans.CacheGuard.add("risk", "input_rewrite_before_cache_point")
			ans.CacheGuard.attribute(cacheSeen, check.MergeRisk)
		}
		body, err := json.Marshal(ans)
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		body = append(body, '\n')
		prints := ans.prints()
		if rewrite == nil && holdsRewrite {
			// made anew for a request holding an improved input: that
			// input stays in the request, so its print is this answer's
			for i, p := range prints {
				prints[i] = sortedCopy(append(p, heldRewrite...))
			}
		}
		// A replay sends the kept delivery, without saving the prompt text
		// that was used to make the input rewrite.
		replay := body
		if rewrite != nil {
			ans.Input = nil
			replay, err = json.Marshal(ans)
			if err != nil {
				at = ""
			}
		}
		rewritePrints := rememberRewrite(rewrite, req.PlacementMessages, req.Payload)
		if rewrite == nil && heldIndex >= 0 {
			rewritePrints = prior.rewrite
		}
		requestKey := replayRequestKey(input, req.Payload, placementKey, nil, rewriteFingerprint{})
		// If reset or eviction detached this entry, an in-flight answer
		// finishes against the old entry, outside the new chat history.
		history.mu.Lock()
		if !started.Before(entry.started) {
			entry.answer = sentAnswer{at: at, bodyRevision: bodyRevision, requestKey: requestKey, prints: prints, body: replay, rewrite: rewritePrints,
				rewriteRisk: slices.Contains(ans.CacheGuard.Reasons, "input_rewrite_before_cache_point")}
		}
		history.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	}
}

// A source key identifies the text and reply revisions independently of date variables.
func storyDatesRevision(scope []memory.ScopedTurn) [32]byte {
	h := sha256.New()
	for i, turn := range scope {
		if turn.Off {
			continue
		}
		for sourceIndex, src := range []memory.Source{turn.Source, turn.OwnSource()} {
			// An unanswered turn's date variables can already supply the
			// current day or an explicit weekday in this chat's own scope.
			ownScene := sourceIndex == 0 && !turn.Past && !turn.Inherited
			if (sourceIndex == 1 && !turn.Inherited) || (!ownScene && !src.Readable()) || len(src.Dates) == 0 {
				continue
			}
			fmt.Fprintf(h, "%d %d\n", i, sourceIndex)
			for _, name := range slices.Sorted(maps.Keys(src.Dates)) {
				fmt.Fprintf(h, "%q %q\n", name, src.Dates[name])
			}
		}
	}
	return [32]byte(h.Sum(nil))
}

// injectAnswer is the /memory/inject answer to a main-model request.
type injectAnswer struct {
	store.Delivery
	DeliveryID  int64                   `json:"delivery_id,omitempty"`
	Warning     string                  `json:"warning,omitempty"`
	EmptyReason string                  `json:"empty_reason,omitempty"` // why no record went (emptyReason)
	Observation string                  `json:"observation,omitempty"`
	ResendText  bool                    `json:"resend_text,omitempty"` // as /observe: texts sent as fingerprints only are not known
	EmbedMS     int64                   `json:"embed_ms"`
	TotalMS     int64                   `json:"total_ms"`
	Stages      []store.DeliveryStage   `json:"stages"`
	Placement   memory.Placement        `json:"placement"`
	Transport   *memoryTransport        `json:"transport,omitempty"`
	Anchor      string                  `json:"anchor"` // the marker the plugin looks for in the next request
	Preprocess  *store.PreprocessRecord `json:"preprocess,omitempty"`
	Guide       *narrGuide              `json:"guide,omitempty"`
	Input       *inputRewrite           `json:"input_rewrite,omitempty"`
	CacheGuard  cacheGuard              `json:"cache_guard"`
}

// prints are the fingerprints in the title lines of the messages this
// answer can put in a request, each list sorted: the plugin sends them back
// when the host hands the request in again. The memory goes as the block or,
// in a PDF mode, as the PDF part and the part kept as text; which one the
// plugin used is its own (a PDF hook may be missing), so both are listed.
func (a injectAnswer) prints() [][]string {
	var guide []string
	if a.Guide != nil {
		for _, text := range []string{a.Guide.AfterMemory, a.Guide.BeforeReply} {
			if h := titlePrint(text, store.GuideTitle); h != "" {
				guide = append(guide, h)
			}
		}
	}
	memories := [][]string{titlePrints(a.Block)}
	if t := a.Transport; t != nil && t.Mode != "text" {
		memories = append(memories, titlePrints(t.PDFText, t.RetainedText))
	}
	if a.Input != nil && a.Input.To != "" {
		_, to := ingest.Fingerprint(a.Input.To)
		_, from := ingest.Fingerprint(a.Input.From)
		guide = append(guide, rewritePrint+to+":"+from)
	}
	var out [][]string
	for _, m := range memories {
		out = append(out, sortedCopy(append(m, guide...)))
	}
	return out
}

// rewritePrint opens the print the plugin sends for an improved input it
// finds in a request: "rw:<improved text's fingerprint>:<the text it
// improved's fingerprint>".
const rewritePrint = "rw:"

// titlePrints are the fingerprints of the memory texts that hold one.
func titlePrints(texts ...string) []string {
	var out []string
	for _, text := range texts {
		if h := titlePrint(text, store.BlockTitle); h != "" {
			out = append(out, h)
		}
	}
	return out
}

func sortedCopy(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	return c
}

// titlePrint is the fingerprint a titled message's first line ends with.
func titlePrint(text, title string) string {
	line, _, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(line, title) || !strings.HasSuffix(line, "]") {
		return ""
	}
	return line[len(title) : len(line)-1]
}

// sentAnswer is a chat's last /memory/inject answer as sent, the turn and
// input and settings it was made for, and its messages' fingerprints (1.4 I081).
type sentAnswer struct {
	at           string
	bodyRevision string
	requestKey   string
	prints       [][]string
	body         []byte
	rewrite      rewriteFingerprint
	rewriteRisk  bool
}

// again is the kept answer for a resent request: placed in that request,
// with the marker set now, and without an input improvement (the request
// holds it already).
func (a sentAnswer) again(p memory.Placement, marker string, messages []memory.PayloadMessage, check memory.CachePlacement, seen cacheObservation, near bool) []byte {
	var v map[string]json.RawMessage
	if err := json.Unmarshal(a.body, &v); err != nil {
		return a.body
	}
	v["placement"], _ = json.Marshal(p)
	v["anchor"], _ = json.Marshal(marker)
	delete(v, "input_rewrite")
	var ans injectAnswer
	json.Unmarshal(v["block"], &ans.Block)
	json.Unmarshal(v["transport"], &ans.Transport)
	json.Unmarshal(v["guide"], &ans.Guide)
	json.Unmarshal(v["cache_guard"], &ans.CacheGuard)
	ans.Placement = p
	guard := ans.assessCache(messages, nil, check, seen, near, ans.CacheGuard.TTLGuardBypass)
	if a.rewriteRisk {
		guard.add("risk", "input_rewrite_before_cache_point")
		guard.attribute(seen, check.MergeRisk)
	}
	v["cache_guard"], _ = json.Marshal(guard)
	out, err := json.Marshal(v)
	if err != nil {
		return a.body
	}
	return append(out, '\n')
}

// prefixText is the log form of the comparison with the previous request.
func prefixText(p *store.RequestPrefix) string {
	if p == nil {
		return "no previous request to compare"
	}
	return fmt.Sprintf("same start as the previous request: %d/%d messages, %d/%d chars (previous %d messages)", p.Same, p.Total, p.SameChars, p.Chars, p.PrevTotal)
}

// stageText is the log form of a request's steps: "embed 512 ms, select 40 ms".
func stageText(stages []store.DeliveryStage) string {
	parts := make([]string, 0, len(stages))
	for _, s := range stages {
		parts = append(parts, fmt.Sprintf("%s %d ms", s.Name, s.MS))
	}
	return strings.Join(parts, ", ")
}

// currentInput is the text of the host's user rows of the turn the request
// answers (the last turn, with no reply yet); "" when there is none or the
// texts were not captured.
func currentInput(scope []memory.ScopedTurn) string {
	if len(scope) == 0 || len(scope[len(scope)-1].Source.Responses) > 0 {
		return ""
	}
	var parts []string
	for _, m := range scope[len(scope)-1].Source.Members {
		if strings.TrimSpace(m.Data) != "" {
			parts = append(parts, m.Data)
		}
	}
	return strings.Join(parts, "\n")
}

// The request's scope already resolves branch ownership and visible revisions.
// Read just its last completed turn, before the current unanswered input.
func previousTurnText(scope []memory.ScopedTurn) string {
	for i := len(scope) - 1; i >= 0; i-- {
		if len(scope[i].Source.Responses) > 0 {
			// the turn as shown: a reply's hidden reasoning is never embedded
			return memory.TurnText(memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(scope[i].Source)))
		}
	}
	return ""
}

// queryAsk is what asking for the query vectors gave.
type queryAsk struct {
	called         bool // the embedding was asked
	vector, recent []float32
	err, recentErr error
	warning        string
	ms             int64
}

// askQuery asks for the query vectors unless there is nothing to ask with
// (no embedder, no input) or the request's time already ran out while its
// observation was stored or its session read: then no embedding is asked
// and the warning says the observation step was slow ("observe_timeout"),
// not that the embedding failed.
func askQuery(within context.Context, q *provider.Embedder, input, recent string, vectors func(context.Context, *provider.Embedder, string, string) ([]float32, []float32, error, error)) queryAsk {
	var a queryAsk
	switch {
	case q == nil:
		a.warning = "query_vector_off"
	case strings.TrimSpace(input) == "":
		a.warning = "no_input_text"
	case errors.Is(within.Err(), context.DeadlineExceeded):
		a.warning = "observe_timeout"
	default:
		t := time.Now()
		a.called = true
		a.vector, a.recent, a.err, a.recentErr = vectors(within, q, input, recent)
		a.ms = time.Since(t).Milliseconds()
		if a.err != nil {
			a.warning = "query_vector_failed"
		} else if a.recentErr != nil {
			a.warning = "recent_query_vector_failed"
		}
	}
	return a
}

// Queries remain separate texts (separate singleton groups for contextual
// embedding). If the optional turn fails, retain a valid input vector. A
// whole-batch failure gets one input-only call through the established path.
func queryVectors(ctx context.Context, v *provider.Embedder, input, recent string) ([]float32, []float32, error, error) {
	if recent == "" {
		q, err := queryVector(ctx, v, input)
		return q, nil, err, nil
	}
	// Voyage alone keeps its model name unprefixed and batches in Embed.
	// Other providers retain their existing one-text request path.
	if v.VectorModel() != v.Model() {
		q, err := queryVector(ctx, v, input)
		if err != nil {
			return nil, nil, err, nil
		}
		r, recentErr := queryVector(ctx, v, recent)
		return q, r, nil, recentErr
	}
	batchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	var r provider.Embedding
	var err error
	if v.Contextual() {
		var groups provider.GroupEmbedding
		groups, err = v.EmbedGroups(batchCtx, [][]string{{input}, {recent}}, "query")
		for _, group := range groups.Vectors {
			r.Vectors = append(r.Vectors, group[0])
		}
	} else {
		r, err = v.Embed(batchCtx, []string{input, recent}, "query")
	}
	cancel()
	if len(r.Vectors) > 0 && len(r.Vectors[0]) > 0 {
		if err == nil && len(r.Vectors) > 1 && len(r.Vectors[1]) > 0 {
			return r.Vectors[0], r.Vectors[1], nil, nil
		}
		if err == nil {
			err = errors.New("embedding: no recent turn vector")
		}
		return r.Vectors[0], nil, nil, err
	}
	if err == nil {
		err = errors.New("embedding: no input vector in batch")
	}
	q, inputErr := queryVector(ctx, v, input)
	return q, nil, inputErr, err
}

func queryVector(ctx context.Context, v *provider.Embedder, input string) ([]float32, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if v.Contextual() {
		r, err := v.EmbedGroups(ctx, [][]string{{input}}, "query")
		if err != nil {
			return nil, err
		}
		return r.Vectors[0][0], nil
	}
	r, err := v.Embed(ctx, []string{input}, "query")
	if err != nil {
		return nil, err
	}
	return r.Vectors[0], nil
}

// storeFailed answers "store_failed" and puts the database error itself in
// the log (the log must show why), credentials masked.
func storeFailed(w http.ResponseWriter, status int, err error) {
	if err != nil {
		log.Printf("store_failed: %s", diagnostics.ErrorSummary(err.Error()))
	}
	settingsError(w, status, "store_failed")
}

// settingsError answers a settings request with a stable code the settings
// screen shows.
func settingsError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"status": "error", "code": code})
}

// settingsHandler reads (GET) or sets (POST {"memory_chars","secret_chars"})
// the memory ceilings shown on the settings screen.
func settingsHandler(db *store.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			var req struct {
				MemoryChars    *int    `json:"memory_chars"`
				SecretChars    *int    `json:"secret_chars"`
				Placement      *string `json:"placement"`
				Anchor         *string `json:"anchor"`
				TransportMode  *string `json:"transport_mode"`
				CacheTTLGuard  *int    `json:"cache_ttl_guard_seconds"`
				CacheTTLWindow *int    `json:"cache_ttl_window_seconds"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				settingsError(w, http.StatusBadRequest, "bad_request")
				return
			}
			chars, secret, err := db.MemoryBudgets()
			var mode, marker string
			if err == nil {
				mode, marker, err = db.MemoryPlacement()
			}
			if err == nil {
				if req.Placement != nil {
					mode = *req.Placement
				}
				if req.Anchor != nil {
					marker = *req.Anchor
				}
				if req.MemoryChars != nil {
					chars = *req.MemoryChars
				}
				if req.SecretChars != nil {
					secret = *req.SecretChars
				}
				err = db.SaveMemorySettings(chars, secret, mode, marker, req.TransportMode, req.CacheTTLGuard, req.CacheTTLWindow)
			}
			if errors.Is(err, store.ErrCacheTTL) {
				settingsError(w, http.StatusBadRequest, "invalid_cache_ttl")
				return
			}
			if errors.Is(err, store.ErrNegativeBudget) {
				settingsError(w, http.StatusBadRequest, "invalid_budget")
				return
			}
			if err != nil {
				storeFailed(w, http.StatusInternalServerError, err)
				return
			}
		default:
			settingsError(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		chars, secret, err := db.MemoryBudgets()
		if err != nil {
			storeFailed(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		mode, marker, err := db.MemoryPlacement()
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		transportMode, err := db.MemoryTransport()
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		ttl, err := db.CacheTTLSettings()
		if err != nil {
			storeFailed(w, 500, err)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"cache_ttl_guard_seconds": ttl.Guard, "cache_ttl_window_seconds": ttl.Window, "transport_mode": transportMode, "transport_modes": []string{"text", "google_pdf", "llm_gateway_pdf", "provider_manager_pdf"}, "memory_chars": chars, "secret_chars": secret, "placement": mode, "anchor": marker, "placements": memory.PlacementModes})
	}
}

// bodyWaitMax is the longest a request waits for the latest reply's memory
// (body.Toggles.WaitLatest); after it the body is read as it is, with the
// note that the latest reply is not counted. 11-12 live chat: the critic
// took a median 50 s (18~112 s, 39 turns), a request found it running 34
// times in 44, 31 s left at the median.
var bodyWaitMax = 60 * time.Second

// waitLatestReply waits, when the body switch asks for it, until the latest
// reply of the scope has its memory made: no longer than max, and not at
// all when body tracking is off, the reply is made, or the worker is
// neither making nor about to make this chat (no critic, a wait after a
// failed call), and never past the request's own deadline (ctx). It never
// changes what is delivered, only when.
func waitLatestReply(ctx context.Context, db *store.DB, worker *generate.Worker, chatKey string, scope []memory.ScopedTurn, max time.Duration) {
	on, err := db.BodyTracking()
	if err != nil || !on.Any() || !on.WaitLatest || worker == nil {
		return
	}
	deadline := time.Now().Add(max)
	for {
		made, err := db.LatestReplyMade(scope)
		if err != nil || made {
			return
		}
		if !worker.Making(chatKey) {
			return
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(wait, 250*time.Millisecond)):
		}
	}
}

// bodyLines are the body section of a chat's delivery: the body on the
// story's latest day of every tracked person under the section's ceiling,
// the people the scene names (the input or the previous turn, by any of
// their names) first — 1.1 tracks every woman, so the people of this scene
// are not cut by people of other scenes; no one is left out for not being
// named (absence is no ground to exclude) — with names for ids.
func bodyLines(db *store.DB, chatKey string, scope []memory.ScopedTurn, turn int, scene string) ([]string, error) {
	all, err := db.BodyStates(chatKey, scope)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	var refs []string
	for _, st := range all {
		refs = append(refs, st.Refs()...)
	}
	names, err := db.NamesByID(refs)
	if err != nil {
		return nil, err
	}
	var states, rest []body.State
	for _, st := range all {
		named := false
		for _, id := range append([]string{st.Who}, st.Joined...) {
			if n := names[id]; n != "" && strings.Contains(scene, n) {
				named = true
			}
		}
		if named {
			states = append(states, st)
		} else {
			rest = append(rest, st)
		}
	}
	states = append(states, rest...)
	name := func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return id
	}
	// the tendencies follow the facts, under their own ceiling, with one
	// turn in body.TendencyEvery of the chat's own turns (1.1); the body
	// screen shows them always
	lines := body.Lines(states, name)
	if body.TendencyTurn(turn) {
		lines = append(lines, body.TendencyLines(states, name)...)
	}
	return lines, nil
}

// tendencyTurnOf is the chat's own turn count, for how often the body tendencies
// go: turning a turn off or attaching a past does not change it (the read
// scope's length did), a reroll keeps it.
func tendencyTurnOf(s *lifecycle.Session) int { return len(s.ActiveTurns()) }

// guideOrNil is the guide as sent, each part a titled message.
func guideOrNil(g narrGuide) *narrGuide {
	if g.AfterMemory == "" && g.BeforeReply == "" {
		return nil
	}
	return &narrGuide{AfterMemory: store.GuideMessage(g.AfterMemory), BeforeReply: store.GuideMessage(g.BeforeReply)}
}
