package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// Preprocessing (1.0 E01~E03). A mode chooses among the records Go ranked; every record
// stays the stored original and Go renders the choice
// (store.DeliveryRequest.Only).
//   - JEV (GXW): the decision model judges the basic delivery separately
//     from a bounded reading of the wider list. Basic lines at 0.5 or more
//     are left out. Related additions go in least-unrelated order, within
//     each lane's final ceiling.
//   - AI (AX): the AI is shown the basic delivery and names unrelated lines;
//     they are left out.
//   - AI + JEV (AND): both are asked of the basic delivery; a line both call
//     unrelated is left out.
//
// JEV alone: any decision error delivers the basic delivery unchanged.
// AI + JEV can use the available model when the other fails; output is never held.

// prepTimeout bounds the whole preprocessing of one request; the measured
// slowest AI answer was 62 s (deepseek-v4.1-flash, 236 lines).
const prepTimeout = 90 * time.Second

// prepWide is "no ceiling" for the wide list (as measured 11-07).
const prepWide = 10000000

// Reading ceilings for the candidates outside the basic delivery.
var (
	prepWideMaxRestCandidates = 192
	prepWideMaxRestChars      = 64000
)

const prepBatchSize = 64

// prepParallel is the most decision requests sent at once.
const prepParallel = 4

// decisionTurns is how many of the window's latest turns the decision
// model reads (1.1 C1).
const decisionTurns = 2

const prepUnrelatedYes = "지금 장면과 관계가 없다: 지금 장면의 인물·장소·진행 중인 일과 이어지지 않는 다른 일·다른 장소·끝난 다른 사건이다"
const prepUnrelatedNo = "지금 장면과 이어진다: 지금 장면의 인물·장소·진행 중인 일, 아직 이행되지 않은 의무나 약속, 누적된 변화와 현재 상태값, 지금 상황의 원인이 된 사건, 또는 이 장면이 떠올리게 하는 지난 일과 관련 있다"
const prepQuestion = "아래 기억이 지금 장면과 관계없는 다른 일인가?\n기억: "

// prepAIHead is the AI's instruction (the measured AX wording).
const prepAIHead = `너는 롤플레이 기억 편집자다. [대화]는 다음 응답을 쓰는 모델이 이미 받는 현재 사용자 입력과 최근 대화다. [기억 줄]은 이번에 함께 넣을 저장된 기억이다.
기억 줄의 "unaware: X"는 X가 아직 모른다는 뜻이고(장면에서 드러나면 알게 될 수 있음), "hide from: X"는 X에게 말하면 안 된다는 뜻이다.
지금 장면과 관계가 없는 줄만 골라라. 나머지는 모두 그대로 넣는다.
관계가 없다: 지금 장면의 인물·장소·진행 중인 일과 이어지지 않는 다른 일·다른 장소·끝난 다른 사건이다.
관계가 있다(고르지 마라): 지금 장면의 인물·장소·진행 중인 일, 또는 이 장면이 떠올리게 하는 지난 일과 관련 있다. 관계가 있으면 필요해 보이지 않아도 고르지 마라.
출력은 JSON 하나만: {"unrelated":["L3","L7"]} — 없으면 {"unrelated":[]}.`

// prepDeps are the connections of one request's preprocessing.
type prepDeps struct {
	mode    string
	decider provider.DecisionClient // nil: none set or it lacks something
	ai      provider.Chatter        // nil: none set or it lacks something
	// why a needed connection is missing ("decision_off", "ai_off", ...)
	decisionProblem, aiProblem string
}

// prepFor reads the saved mode and builds its connections (nil = off). A
// failed read is told apart from off: the basic delivery goes and the
// delivery's record says why.
func (m *models) prepFor() (*prepDeps, string) {
	if m == nil || m.db == nil {
		return nil, ""
	}
	s, err := m.db.PreprocessSettings(m.box)
	if err != nil {
		return nil, "store_failed"
	}
	if s.Mode == store.PreprocessOff {
		return nil, ""
	}
	p := &prepDeps{mode: s.Mode}
	if s.Mode == store.PreprocessJev || s.Mode == store.PreprocessAIJev {
		ds, err := m.db.DecisionSettings(m.box)
		switch {
		case err != nil:
			p.decisionProblem = "store_failed"
		case ds.Provider == "":
			p.decisionProblem = "decision_off"
		default:
			if dec, err := provider.NewDecider(provider.DecisionConfig{Provider: ds.Provider, URL: ds.URL, Model: ds.Model, Key: ds.Key}); err != nil {
				p.decisionProblem = err.Error()
			} else {
				p.decider = m.interactiveDecision(dec)
			}
		}
	}
	if s.Mode == store.PreprocessAI || s.Mode == store.PreprocessAIJev {
		cfg := s.AI
		if !s.AIOwn {
			m.mu.RLock()
			saved := m.saved
			m.mu.RUnlock()
			cfg, _ = m.critic(saved)
		}
		// the key and the story go only to the address set
		cfg.NoRedirect = true
		if cfg.Provider == "" {
			p.aiProblem = "ai_off"
		} else if c, err := provider.New(cfg); err != nil {
			p.aiProblem = err.Error()
		} else {
			p.ai = m.interactiveChat(c, cfg)
		}
	}
	return p, ""
}

// prepState is what the models read of the scene: the input and the latest
// turns the request already holds (the delivery's window), as the measured
// judge packets showed them.
func prepState(input string, scope []memory.ScopedTurn, window int) string {
	n := len(scope)
	for n > 0 && len(scope[n-1].Source.Responses) == 0 {
		n--
	}
	from := max(0, n-window)
	var b strings.Builder
	b.WriteString("### 현재 사용자 입력\n" + input + "\n\n### 최근 대화 (직전 " + fmt.Sprint(n-from) + "턴, 전문)\n")
	for _, t := range scope[from:n] {
		// the turn as the story shows it: a reply's hidden reasoning and
		// markup are never read by the preprocessing models
		src := memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(t.Source))
		for _, m := range src.Members {
			b.WriteString("[user]\n" + m.Data + "\n")
		}
		for _, r := range src.Responses {
			b.WriteString("[assistant]\n" + r.Data + "\n")
		}
	}
	return b.String()
}

// wholeLines are a delivery's lines by id with each record's own text (no
// shared-basis stub): the decision model is asked of one line at a time.
func wholeLines(d store.Delivery) map[string]string {
	out := map[string]string{}
	for i, id := range d.IDs {
		out[id] = d.WholeLine(i)
	}
	return out
}

func prepLineDigest(id, line string, secret bool) decisionDigest {
	line = strings.TrimSpace(strings.ReplaceAll(line, "\r\n", "\n"))
	return decisionHash(id, line, strconv.FormatBool(secret))
}

func prepDigests(d store.Delivery, lines map[string]string, digests map[string]decisionDigest) {
	for id, line := range lines {
		digests[id] = prepLineDigest(id, line, d.SecretIDs[id])
	}
}

type prepRestReading struct {
	ids   [2][]string // public, secret
	lines map[string]string
	chars int
}

func prepLane(secret bool) int {
	if secret {
		return 1
	}
	return 0
}

func prepBatches(count int) int { return (count + prepBatchSize - 1) / prepBatchSize }

// readPrepRest reserves one whole candidate per lane when both can fit.
// Then it reads down the supplied priority order within the shared ceilings.
func readPrepRest(wide store.Delivery, order []int) prepRestReading {
	var out prepRestReading
	maxCandidates, maxChars := prepWideMaxRestCandidates, prepWideMaxRestChars
	if maxCandidates <= 0 || maxChars <= 0 || len(order) == 0 {
		return out
	}
	// Allow each lane its initial batch, while the default cap permits
	// three initial batches in total.
	maxBatches := max(2, prepBatches(maxCandidates))
	laneOf := func(i int) int { return prepLane(wide.SecretIDs[wide.IDs[i]]) }
	counts := [2]int{}
	selected := make(map[int]bool, min(maxCandidates, len(order)))
	sizes := make(map[int]int, min(maxCandidates, len(order)))
	size := func(i int) int {
		n, ok := sizes[i]
		if !ok {
			n = utf8.RuneCountInString(wide.WholeLine(i))
			sizes[i] = n
		}
		return n
	}
	add := func(i int) {
		selected[i] = true
		counts[laneOf(i)]++
		out.chars += size(i)
	}
	// If the first public and secret lines cannot fit together, find the
	// highest-ranked public line that can fit with any whole secret line,
	// then the highest-ranked secret line that fits alongside it.
	if maxCandidates >= 2 {
		first := [2]int{-1, -1}
		for _, i := range order {
			lane := laneOf(i)
			if first[lane] < 0 {
				first[lane] = i
			}
			if first[0] >= 0 && first[1] >= 0 {
				break
			}
		}
		if first[0] >= 0 && first[1] >= 0 {
			public, secret := first[0], first[1]
			if size(public)+size(secret) > maxChars {
				minSecret := size(secret)
				for _, i := range order {
					if laneOf(i) == 1 {
						minSecret = min(minSecret, size(i))
					}
				}
				at := slices.IndexFunc(order, func(i int) bool { return laneOf(i) == 0 && size(i)+minSecret <= maxChars })
				if at >= 0 {
					public = order[at]
					at = slices.IndexFunc(order, func(i int) bool { return laneOf(i) == 1 && size(i)+size(public) <= maxChars })
					secret = order[at]
				}
			}
			if size(public)+size(secret) <= maxChars {
				add(public)
				add(secret)
			}
		}
	}
	for _, i := range order {
		if len(selected) == maxCandidates || out.chars == maxChars {
			break
		}
		if selected[i] {
			continue
		}
		lane := laneOf(i)
		if prepBatches(counts[lane]+1)+prepBatches(counts[1-lane]) <= maxBatches && size(i) <= maxChars-out.chars {
			add(i)
		}
	}
	out.lines = make(map[string]string, len(selected))
	for _, i := range order {
		if selected[i] {
			id, lane := wide.IDs[i], laneOf(i)
			out.ids[lane] = append(out.ids[lane], id)
			out.lines[id] = wide.WholeLine(i)
		}
	}
	return out
}

func readWidePrepRest(ctx context.Context, db *store.DB, scope []memory.ScopedTurn, basic, wide store.Delivery, rec *store.PreprocessRecord) prepRestReading {
	inBasic := make(map[string]bool, len(basic.IDs))
	for _, id := range basic.IDs {
		inBasic[id] = true
	}
	var order []int
	for i, id := range wide.IDs {
		if !inBasic[id] {
			order = append(order, i)
		}
	}
	var reading prepRestReading
	var gap *store.SceneGapDiag
	capOrder := order
	if len(order) <= prepWideMaxRestCandidates {
		reading = readPrepRest(wide, order)
	}
	needsPriority := len(reading.lines) < len(order)
	if rec.Trace != nil {
		if rec.Trace.SceneGap == nil {
			rec.Trace.SceneGap = &store.SceneGapDiag{}
		}
		gap = rec.Trace.SceneGap
		if needsPriority {
			gap.PrioritizationReason = "scene_priority_unobserved"
			gap.UnobservedReason = "scene_priority_unobserved"
		} else {
			gap.PrioritizationReason = "within_read_budget"
			gap.UnobservedReason = "within_read_budget"
		}
	}
	prioritize := needsPriority && prepWideMaxRestCandidates > 0 && prepWideMaxRestChars > 0
	if prioritize && db != nil && len(scope) != 0 {
		chat := scope[len(scope)-1].OwnSource().Session
		if chat != "" {
			segments, err := db.LTMReader(chat, "public").LoadSceneSegments(ctx, scope)
			if err == nil && len(segments) > 0 {
				recent := segments[max(0, len(segments)-2):]
				capOrder = prioritizePrepScenes(wide, order, recent, gap)
				reading = readPrepRest(wide, capOrder)
				if gap != nil {
					gap.PrioritizationReason = "prioritized"
					for _, s := range recent {
						gap.PrioritizedScenes = append(gap.PrioritizedScenes, s.SegmentID)
					}
				}
			} else if gap != nil {
				gap.PrioritizationReason = "no_public_segments"
				if err != nil {
					gap.PrioritizationReason = "scene_index_read_failed"
				}
			}
		}
	}
	if needsPriority && reading.lines == nil {
		reading = readPrepRest(wide, order)
	}
	rec.ReadCandidates, rec.ReadChars, rec.CappedRest = len(reading.lines), reading.chars, len(order)-len(reading.lines)
	if rec.Trace != nil {
		for _, i := range capOrder {
			id := wide.IDs[i]
			if _, read := reading.lines[id]; !read {
				rec.Trace.CappedIDs = append(rec.Trace.CappedIDs, id)
			}
		}
	}
	return reading
}

// Scene and trace turns both refer to the request's story scope.
func prioritizePrepScenes(wide store.Delivery, order []int, recent []store.SceneSegment, observe ...*store.SceneGapDiag) []int {
	inScene := make(map[string]bool)
	for _, row := range wide.Trace {
		for _, s := range recent {
			if s.StartTurn <= row.Turn && row.Turn <= s.EndTurn {
				inScene[row.ID] = true
				break
			}
		}
	}
	prioritized := make([]int, 0, len(order))
	for _, preferred := range []bool{true, false} {
		for _, i := range order {
			if inScene[wide.IDs[i]] == preferred {
				prioritized = append(prioritized, i)
				if preferred && len(observe) > 0 && observe[0] != nil && len(observe[0].PrioritizedIDs) < store.MaxSceneGapSampleIDs {
					observe[0].PrioritizedIDs = append(observe[0].PrioritizedIDs, wide.IDs[i])
				}
			}
		}
	}
	return prioritized
}

func rejectStalePrep(basic, wide store.Delivery, basicLines map[string]string, digests map[string]decisionDigest, p0 map[string]float64, ai map[string]bool, rec *store.PreprocessRecord) {
	stale := map[string]bool{}
	valid := make(map[string]bool, len(digests))
	check := func(d store.Delivery, i int, id string) {
		if want, ok := digests[id]; ok {
			valid[id] = prepLineDigest(id, d.WholeLine(i), d.SecretIDs[id]) == want
		}
	}
	for i, id := range basic.IDs {
		check(basic, i, id)
	}
	for i, id := range wide.IDs {
		_, wasBasic := basicLines[id]
		_, nowBasic := valid[id]
		if !wasBasic && !nowBasic {
			check(wide, i, id)
		}
	}
	for id := range digests {
		if valid[id] {
			continue
		}
		_, judged := p0[id]
		_, wasBasic := basicLines[id]
		if judged || (ai != nil && wasBasic) {
			rec.StaleRejected++
			stale[id] = true
		}
		delete(digests, id)
		delete(p0, id)
		delete(ai, id)
	}
	if rec.Trace != nil {
		for _, ids := range [][]string{rec.Trace.BasicIDs, rec.Trace.WideIDs} {
			for _, id := range ids {
				if stale[id] {
					rec.Trace.StaleIDs = append(rec.Trace.StaleIDs, id)
					delete(stale, id)
				}
			}
		}
	}
}

// askUnrelated asks the decision model of uncached lines (by id, in order) and
// returns P(unrelated) by id; requests of 64 go at most prepParallel at once.
// A failed request leaves its lines unanswered; err is the first failure.
func askUnrelated(ctx context.Context, dec provider.DecisionClient, state string, ids []string, lines map[string]string, rec *store.PreprocessRecord) (map[string]float64, error) {
	return askUnrelatedBy(ctx, dec, state, ids, func(id string) string { return lines[id] }, rec)
}

func askUnrelatedBy(ctx context.Context, dec provider.DecisionClient, state string, ids []string, line func(string) string, rec *store.PreprocessRecord) (map[string]float64, error) {
	return askUnrelatedIn(ctx, newPrepSlots(), dec, state, ids, line, rec)
}

// prepSlots are the model requests one preprocessing sends at once. Every
// group of questions of a request takes from the same prepParallel slots: the
// Host relay answers four jobs at a time and refuses a fifth.
type prepSlots chan struct{}

func newPrepSlots() prepSlots { return make(prepSlots, prepParallel) }

func decidesOnHost(dec provider.DecisionClient) bool {
	if dec == nil {
		return false
	}
	service, _, _ := dec.Connection()
	return service == provider.HostProviderID
}

func askUnrelatedIn(ctx context.Context, slots prepSlots, dec provider.DecisionClient, state string, ids []string, line func(string) string, rec *store.PreprocessRecord) (map[string]float64, error) {
	return askUnrelatedWithLanes(ctx, slots, dec, state, ids, line, nil, rec)
}

func askUnrelatedWithLanes(ctx context.Context, slots prepSlots, dec provider.DecisionClient, state string, ids []string, line func(string) string, secretIDs map[string]bool, rec *store.PreprocessRecord) (map[string]float64, error) {
	service, endpoint, model := dec.Connection()
	scene := decisionHash(service, endpoint, model, state)
	// Read the warm answers once. Later batches must not become cache hits
	// solely because another batch of this same request just finished.
	prepDecisionCache.mu.Lock()
	warm := maps.Clone(prepDecisionCache.scene(scene))
	prepDecisionCache.mu.Unlock()
	out := map[string]float64{}
	rec.Asked = len(ids)
	var mu sync.Mutex
	var first error
	var wg sync.WaitGroup
	for b := 0; b < len(ids); {
		slots <- struct{}{}
		part := make([]provider.Question, 0, prepBatchSize)
		keys := make(map[string]decisionDigest, prepBatchSize)
		for b < len(ids) && len(part) < prepBatchSize {
			id := ids[b]
			b++
			q := provider.Question{ID: id, Text: prepQuestion + line(id), Yes: prepUnrelatedYes, No: prepUnrelatedNo}
			key := decisionHash(q.Text, q.Yes, q.No, strconv.FormatBool(secretIDs[id]))
			if v, ok := warm[key]; ok {
				mu.Lock()
				out[id] = v
				rec.Reused++
				mu.Unlock()
				if rec.Trace != nil {
					rec.Trace.ReusedIDs = append(rec.Trace.ReusedIDs, id)
				}
				continue
			}
			keys[id] = key
			part = append(part, q)
			if rec.Trace != nil {
				rec.Trace.DecisionAskedIDs = append(rec.Trace.DecisionAskedIDs, id)
			}
		}
		if len(part) == 0 {
			<-slots
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			a, err := dec.Ask(ctx, state, part)
			mu.Lock()
			defer mu.Unlock()
			for k, v := range a.Yes {
				out[k] = prepDecisionCache.remember(scene, keys[k], v)
			}
			rec.DecisionCalls += a.Calls
			rec.DecisionRejected += a.Rejected
			rec.InputTokens += a.InputTokens
			if err != nil && first == nil {
				first = err
			}
		}()
	}
	wg.Wait()
	return out, first
}

// askAI shows the AI the lines (in order) and returns the ids it calls
// unrelated. The answer's first JSON object is read (a model may add prose
// after it); an answer without one is a failure.
func askAI(ctx context.Context, ai provider.Chatter, state string, ids []string, lines map[string]string, rec *store.PreprocessRecord) (map[string]bool, error) {
	var b strings.Builder
	ref := map[string]string{}
	for i, id := range ids {
		l := strings.TrimPrefix(lines[id], "- ")
		ref[fmt.Sprintf("L%d", i+1)] = id
		fmt.Fprintf(&b, "L%d %s\n", i+1, l)
	}
	rec.AICalls++
	if rec.Trace != nil {
		rec.Trace.AIAskedIDs = slices.Clone(ids)
	}
	r, err := ai.Chat(ctx, prepAIHead+"\n\n[대화]\n"+state+"\n\n[기억 줄]\n"+b.String())
	if err != nil {
		return nil, err
	}
	r.Content = memory.FinalOutput(r.Content)
	at := strings.Index(r.Content, "{")
	if at < 0 {
		return nil, errors.New("ai_answer_without_json")
	}
	var a struct {
		Unrelated []string `json:"unrelated"`
	}
	if err := json.NewDecoder(strings.NewReader(r.Content[at:])).Decode(&a); err != nil {
		return nil, errors.New("ai_answer_not_json")
	}
	out := map[string]bool{}
	for _, l := range a.Unrelated {
		if id, ok := ref[strings.TrimSpace(l)]; ok {
			out[id] = true
		}
	}
	return out, nil
}

// pickWide is the JEV choice (GXW): the basic delivery's records the model
// does not call unrelated (an unanswered one stays), then records of the
// wide list outside it that it calls related (answered, below 0.5), least
// unrelated first, each within its lane's ceiling counted in Go's sizes.
func pickWide(basic, wide store.Delivery, p map[string]float64, chars, secret int) (map[string]bool, []string) {
	size := map[string]int{}
	for _, r := range wide.Trace {
		if r.Result == "taken" {
			size[r.ID] = r.Size
		}
	}
	only := map[string]bool{}
	used := [2]int{}
	lane := func(id string) int {
		if wide.SecretIDs[id] {
			return 1
		}
		return 0
	}
	pinned := map[string]bool{}
	for _, r := range basic.Trace {
		if r.Result == "taken" {
			size[r.ID] = r.Size
		}
		if r.Hold == store.HoldPin {
			pinned[r.ID] = true // taken regardless of the answer, in its budget
		}
	}
	inBasic := map[string]bool{}
	for _, id := range basic.IDs {
		inBasic[id] = true
		if v, ok := p[id]; ok && v >= 0.5 && !pinned[id] {
			continue
		}
		only[id] = true
		l := 0
		if basic.SecretIDs[id] {
			l = 1
		}
		used[l] += size[id]
	}
	order := map[string]int{}
	var extra []string
	for i, id := range wide.IDs {
		order[id] = i
		if v, ok := p[id]; ok && v < 0.5 && !inBasic[id] {
			extra = append(extra, id)
		}
	}
	sort.SliceStable(extra, func(a, b int) bool {
		if p[extra[a]] != p[extra[b]] {
			return p[extra[a]] < p[extra[b]]
		}
		return order[extra[a]] < order[extra[b]]
	})
	ceiling := [2]int{chars, secret}
	var added []string
	for _, id := range extra {
		l := lane(id)
		if used[l]+size[id] <= ceiling[l] {
			used[l] += size[id]
			only[id] = true
			added = append(added, id)
		}
	}
	return only, added
}

// removeLowerPriorityAdditions resolves a failed admission only against a
// later successful addition from that same budget lane.
func removeLowerPriorityAdditions(d store.Delivery, added []string, only, wideSecret map[string]bool) bool {
	result := map[string]string{}
	secretLane := maps.Clone(wideSecret)
	if secretLane == nil {
		secretLane = map[string]bool{}
	}
	for _, row := range d.Trace {
		result[row.ID] = row.Result
		if row.Size > 0 {
			secretLane[row.ID] = row.Secret
		}
	}
	first, last := [2]int{-1, -1}, [2]int{-1, -1}
	for i, id := range added {
		if !only[id] {
			continue
		}
		lane := 0
		if secretLane[id] {
			lane = 1
		}
		if result[id] != "taken" && first[lane] < 0 {
			first[lane] = i
		}
		if result[id] == "taken" {
			last[lane] = i
		}
	}
	changed := false
	for lane := range first {
		if first[lane] >= 0 && last[lane] > first[lane] {
			delete(only, added[last[lane]])
			changed = true
		}
	}
	return changed
}

func unobservedPreprocess(basic store.Delivery, scope []memory.ScopedTurn, dr store.DeliveryRequest, input, mode, reason string) *store.PreprocessRecord {
	state := prepState(input, scope, basic.Window)
	scopeDigest := dr.Snapshot.ScopeDigest()
	tag := prepTraceFallback(reason)
	return &store.PreprocessRecord{Mode: mode, Ran: "go", Fallback: reason, Trace: &store.PreprocessTrace{
		Digest: fmt.Sprintf("%x", decisionHash(scopeDigest, state, basic.Block)), ScopeDigest: scopeDigest,
		BasicIDs: slices.Clone(basic.IDs), FinalIDs: slices.Clone(basic.IDs), FallbackReason: tag,
		SceneGap: &store.SceneGapDiag{UnobservedReason: tag, PrioritizationReason: "wide_read_not_run"},
	}}
}

func prepTraceFallback(reason string) string {
	switch reason {
	case "", "ttl_guard_bypass", "store_failed", "decision_off", "ai_off", "fresh_delivery_failed",
		"nothing_to_choose", "wide_list_failed", "decision_failed", "ai_failed", "ai_and_decision_failed",
		"unknown_mode", "final_delivery_failed", "memory_changed":
		return reason
	default:
		return "preprocess_connection_error"
	}
}

// preprocess runs the request's mode over the basic delivery and returns the
// delivery to send with what was done. JEV alone returns the basic delivery
// unchanged on a decision error; AI + JEV retains its available-model behavior.
func preprocess(ctx context.Context, p *prepDeps, db *store.DB, scope []memory.ScopedTurn, dr store.DeliveryRequest, basic store.Delivery, input string) (final store.Delivery, _ *store.PreprocessRecord) {
	started := time.Now()
	trace := &store.PreprocessTrace{BasicIDs: slices.Clone(basic.IDs), SceneGap: &store.SceneGapDiag{PrioritizationReason: "wide_read_not_run"}}
	trace.ScopeDigest = dr.Snapshot.ScopeDigest()
	rec := &store.PreprocessRecord{Mode: p.mode, Ran: "go", Trace: trace}
	initialKnownEpoch := db.KnownEpoch()
	observationCtx := ctx
	defer func() {
		rec.MS = time.Since(started).Milliseconds()
		trace.FinalIDs = slices.Clone(final.IDs)
		trace.FallbackReason = prepTraceFallback(rec.Fallback)
		trace.AskedIDs = slices.Clone(trace.AIAskedIDs)
		asked := make(map[string]bool, len(trace.AIAskedIDs))
		for _, id := range trace.AIAskedIDs {
			asked[id] = true
		}
		for _, id := range trace.DecisionAskedIDs {
			if !asked[id] {
				trace.AskedIDs = append(trace.AskedIDs, id)
			}
		}
		gap := trace.SceneGap
		switch {
		case gap.PrioritizationReason == "within_read_budget":
			// The wide reader did not use scenes.
		case len(scope) == 0:
			gap.UnobservedReason = "no_scope"
		case db.KnownEpoch() != initialKnownEpoch:
			gap.UnobservedReason = "snapshot_changed"
		default:
			diag, err := db.DiagnoseSceneGapForDelivery(observationCtx, scope, dr.Snapshot)
			switch {
			case err != nil:
				gap.UnobservedReason = "scene_diagnosis_failed"
			case db.KnownEpoch() != initialKnownEpoch:
				gap.UnobservedReason = "snapshot_changed"
			default:
				diag.PrioritizedScenes, diag.PrioritizationReason = gap.PrioritizedScenes, gap.PrioritizationReason
				diag.PrioritizedIDs = gap.PrioritizedIDs
				*gap = diag
			}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, prepTimeout)
	defer cancel()
	// The wide list and the final renders share one read of the memory with
	// the basic delivery (or, for a caller that kept none, with each other).
	knownEpoch, vectorEpoch := db.KnownEpoch(), db.VectorEpoch()
	originalBasic := basic
	var original *store.DeliverySnapshot
	if dr.Snapshot != nil {
		snapshot := *dr.Snapshot
		original = &snapshot
	}
	if dr.Snapshot == nil {
		dr.Snapshot = &store.DeliverySnapshot{}
	}
	epochsCurrent := func() bool {
		return knownEpoch == db.KnownEpoch() && vectorEpoch == db.VectorEpoch() && (original == nil || original.Fresh())
	}
	refreshBasic := func() store.Delivery {
		if epochsCurrent() {
			return basic
		}
		fresh, err := db.Deliver(scope, dr)
		if err != nil {
			rec.Fallback, rec.Ran = "fresh_delivery_failed", "go"
			rec.Error = err.Error()
			return store.Delivery{}
		}
		return fresh
	}
	state := prepState(input, scope, basic.Window)
	trace.Digest = fmt.Sprintf("%x", decisionHash(trace.ScopeDigest, state, basic.Block))
	if len(basic.IDs) == 0 && p.mode != store.PreprocessJev {
		rec.Fallback = "nothing_to_choose"
		return refreshBasic(), rec
	}
	// the decision model reads the input and the last decisionTurns turns
	// of the window (1.1 C1); the AI reads the window
	decState := prepState(input, scope, min(basic.Window, decisionTurns))
	fail := func(code string, err error) (store.Delivery, *store.PreprocessRecord) {
		rec.Fallback, rec.Ran = code, "go"
		if err != nil {
			rec.Error = err.Error() // the provider package masks keys
		}
		return refreshBasic(), rec
	}
	var p0 map[string]float64
	var ai map[string]bool
	var only map[string]bool
	var added []string // JEV additions, least unrelated first
	var wide store.Delivery
	wr := dr
	wr.Chars, wr.Secret = prepWide, prepWide
	wr.LazyWhole = true
	basicLines := wholeLines(basic)
	digests := make(map[string]decisionDigest, len(basic.IDs))
	prepDigests(basic, basicLines, digests)
	switch p.mode {
	case store.PreprocessJev:
		if p.decider == nil {
			return fail(p.decisionProblem, nil)
		}
		var err error
		wide, err = db.Deliver(scope, wr)
		if err != nil {
			return fail("wide_list_failed", err)
		}
		trace.WideIDs = slices.Clone(wide.IDs)
		// The basic delivery's lines are asked in a request of their own and
		// the rest of the wide list apart: asked within the wide list, 8 of
		// 193 basic lines fell on the other side of 0.5, while the same
		// request asked twice moved 1 (11-08); the measured GXW asked so.
		rest := readWidePrepRest(ctx, db, scope, basic, wide, rec)
		prepDigests(wide, rest.lines, digests)
		groups := []struct {
			ids     []string
			lines   map[string]string
			secret  map[string]bool
			answers map[string]float64
			err     error
			record  store.PreprocessRecord
		}{
			{ids: basic.IDs, lines: basicLines, secret: basic.SecretIDs},
			{ids: rest.ids[0], lines: rest.lines, secret: wide.SecretIDs},
			{ids: rest.ids[1], lines: rest.lines, secret: wide.SecretIDs},
		}
		var wg sync.WaitGroup
		slots := newPrepSlots()
		for i := range groups {
			group := &groups[i]
			if len(group.ids) != 0 {
				group.record.Trace = &store.PreprocessTrace{}
				wg.Go(func() {
					group.answers, group.err = askUnrelatedWithLanes(ctx, slots, p.decider, decState, group.ids, func(id string) string { return group.lines[id] }, group.secret, &group.record)
				})
			}
		}
		wg.Wait()
		p0 = map[string]float64{}
		var failures []error
		for i, group := range groups {
			maps.Copy(p0, group.answers)
			r := group.record
			if r.Trace != nil {
				trace.DecisionAskedIDs = append(trace.DecisionAskedIDs, r.Trace.DecisionAskedIDs...)
				trace.ReusedIDs = append(trace.ReusedIDs, r.Trace.ReusedIDs...)
			}
			rec.Reused += r.Reused
			rec.Asked += r.Asked
			rec.DecisionCalls += r.DecisionCalls
			rec.DecisionRejected += r.DecisionRejected
			rec.InputTokens += r.InputTokens
			if i != 0 {
				rec.WideBatches += prepBatches(r.Asked - r.Reused)
			}
			failures = append(failures, group.err)
		}
		askErr := errors.Join(failures...)
		if len(p0) == 0 {
			if rec.Asked == 0 && askErr == nil {
				return fail("nothing_to_choose", nil) // no line was asked: nothing failed
			}
			return fail("decision_failed", askErr)
		}
		if askErr != nil {
			return fail("decision_failed", askErr)
		}
		rec.Ran = store.PreprocessJev
	case store.PreprocessAI:
		if p.ai == nil {
			return fail(p.aiProblem, nil)
		}
		var err error
		if ai, err = askAI(ctx, p.ai, state, basic.IDs, basicLines, rec); err != nil {
			return fail("ai_failed", err)
		}
		rec.Ran = store.PreprocessAI
	case store.PreprocessAIJev:
		var aiErr, decErr error
		var wg sync.WaitGroup
		slots := newPrepSlots()
		if p.ai != nil {
			// with both on the Host, the AI is answered by the same four relay
			// slots as the decision requests and takes one of them (free: none
			// is taken yet)
			release := func() {}
			if provider.IsHostRelay(p.ai) && decidesOnHost(p.decider) {
				slots <- struct{}{}
				release = func() { <-slots }
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer release()
				ai, aiErr = askAI(ctx, p.ai, state, basic.IDs, basicLines, rec)
			}()
		} else {
			aiErr = errors.New(p.aiProblem)
		}
		if p.decider != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := store.PreprocessRecord{Trace: &store.PreprocessTrace{}}
				p0, decErr = askUnrelatedWithLanes(ctx, slots, p.decider, decState, basic.IDs, func(id string) string { return basicLines[id] }, basic.SecretIDs, &r)
				trace.DecisionAskedIDs, trace.ReusedIDs = r.Trace.DecisionAskedIDs, r.Trace.ReusedIDs
				rec.Reused = r.Reused
				rec.Asked, rec.DecisionCalls, rec.DecisionRejected, rec.InputTokens = r.Asked, r.DecisionCalls, r.DecisionRejected, r.InputTokens
			}()
		} else {
			decErr = errors.New(p.decisionProblem)
		}
		wg.Wait()
		aiOK, decOK := aiErr == nil, len(p0) > 0
		switch {
		case !aiOK && !decOK:
			return fail("ai_and_decision_failed", errors.Join(aiErr, decErr))
		case aiOK && decOK:
			rec.Ran = store.PreprocessAIJev
		case aiOK:
			rec.Ran, rec.Fallback = store.PreprocessAI, "decision_failed"
			if p.decider == nil {
				rec.Fallback = p.decisionProblem // not set, not a failed call (1.1)
			}
		default:
			rec.Ran, rec.Fallback = store.PreprocessJev, "ai_failed"
			if p.ai == nil {
				rec.Fallback = p.aiProblem
			}
		}
		if decErr != nil && decOK {
			rec.Error = decErr.Error()
		}
	default:
		return fail("unknown_mode", nil)
	}
	if !epochsCurrent() {
		known, vector := db.KnownEpoch(), db.VectorEpoch()
		basic = refreshBasic()
		if rec.Fallback == "fresh_delivery_failed" {
			return basic, rec
		}
		knownEpoch, vectorEpoch, original = known, vector, nil
		if p.mode == store.PreprocessJev && rec.ReadCandidates != 0 {
			var err error
			wide, err = db.Deliver(scope, wr)
			if err != nil {
				return fail("wide_list_failed", err)
			}
		}
		rejectStalePrep(basic, wide, basicLines, digests, p0, ai, rec)
	}
	if p.mode == store.PreprocessJev {
		only, added = pickWide(basic, wide, p0, dr.Chars, dr.Secret)
		seen := make(map[string]bool, len(trace.WideIDs))
		for _, id := range slices.Concat(trace.BasicIDs, trace.WideIDs) {
			if !seen[id] && !only[id] && p0[id] >= 0.5 {
				trace.ModelRejectedIDs = append(trace.ModelRejectedIDs, id)
			}
			seen[id] = true
		}
	} else {
		only = make(map[string]bool, len(basic.IDs))
		for _, id := range basic.IDs {
			v, answered := p0[id]
			out := false
			switch rec.Ran {
			case store.PreprocessAIJev:
				out = ai[id] && answered && v >= 0.5
			case store.PreprocessAI:
				out = ai[id]
			default:
				out = answered && v >= 0.5
			}
			if !out {
				only[id] = true
			} else {
				trace.ModelRejectedIDs = append(trace.ModelRejectedIDs, id)
			}
		}
	}
	recordOnly := func() {
		trace.OnlyIDs = trace.OnlyIDs[:0]
		for _, ids := range [][]string{basic.IDs, added} {
			for _, id := range ids {
				if only[id] {
					trace.OnlyIDs = append(trace.OnlyIDs, id)
				}
			}
		}
	}
	recordOnly()
	d := basic
	changed := len(added) > 0
	for _, id := range basic.IDs {
		changed = changed || !only[id]
	}
	if changed {
		chosen := dr
		chosen.Only = only
		// Go renders the final set again (a basis quoted by a record left
		// out makes a line longer, a fact alone carries its event's
		// protection): when an addition chosen first does not fit while a
		// later one does, the later one is taken back
		for round := 0; ; round++ {
			var err error
			if d, err = db.Deliver(scope, chosen); err != nil {
				return fail("final_delivery_failed", err)
			}
			if round == 3 || !removeLowerPriorityAdditions(d, added, only, wide.SecretIDs) {
				break
			}
			recordOnly()
		}
	}
	if !epochsCurrent() {
		// Deliver may have refreshed after the digest check. Use the Go
		// delivery when the ranked choice and render no longer share an epoch.
		return fail("memory_changed", nil)
	}
	// what was left out and added, from the delivery sent
	sent := map[string]bool{}
	for _, id := range d.IDs {
		sent[id] = true
	}
	inBasic := map[string]bool{}
	for _, id := range originalBasic.IDs {
		inBasic[id] = true
		if !sent[id] {
			rec.Removed++
		}
	}
	for _, id := range d.IDs {
		if !inBasic[id] {
			rec.Added++
		}
	}
	// the answers go with the delivery's trace (C21); the AI was asked of
	// the basic delivery's lines only
	for i := range d.Trace {
		id := d.Trace[i].ID
		if v, ok := p0[id]; ok {
			v := v
			d.Trace[i].Unrelated = &v
		}
		_, wasBasic := basicLines[id]
		_, freshJudgment := digests[id]
		if ai != nil && wasBasic && freshJudgment {
			u := ai[id]
			d.Trace[i].AIUnrelated = &u
		}
	}
	return d, rec
}
