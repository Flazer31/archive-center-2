package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func TestWave0PreprocessCapAndStale(t *testing.T) {
	setPrepRestCaps(t, 2, 100)
	basic := store.Delivery{IDs: []string{"M1"}, Whole: []string{"before"}}
	wide := store.Delivery{
		IDs: []string{"M1", "M4", "M2", "M3"}, Whole: []string{"before", "public", "secret", "capped"},
		SecretIDs: map[string]bool{"M2": true},
	}
	rec := &store.PreprocessRecord{Trace: &store.PreprocessTrace{BasicIDs: basic.IDs, WideIDs: wide.IDs}}
	rest := readWidePrepRest(t.Context(), nil, nil, basic, wide, rec)
	if !slices.Equal(rest.ids[0], []string{"M4"}) || !slices.Equal(rest.ids[1], []string{"M2"}) ||
		!slices.Equal(rec.Trace.CappedIDs, []string{"M3"}) || rec.CappedRest != 1 ||
		rec.Trace.SceneGap.PrioritizationReason != "scene_priority_unobserved" {
		t.Fatalf("capped wide rest: %+v, trace %+v", rest, rec.Trace)
	}
	lines := wholeLines(basic)
	digests := map[string]decisionDigest{}
	prepDigests(basic, lines, digests)
	prepDigests(wide, rest.lines, digests)
	j := map[string]float64{"M1": .9, "M2": .9, "M4": .9}
	a := map[string]bool{"M1": true}
	basic.Whole = []string{"edited"}
	wide.SecretIDs = nil
	rejectStalePrep(basic, wide, lines, digests, j, a, rec)
	if !slices.Equal(rec.Trace.StaleIDs, []string{"M1", "M2"}) ||
		rec.StaleRejected != 2 || len(j) != 1 || j["M4"] != .9 || len(a) != 0 || len(digests) != 1 {
		t.Fatalf("stale judgments: %+v, JEV %v, AI %v", rec.Trace, j, a)
	}
}

type wave0Decider struct {
	t     *testing.T
	calls [][]string
}

func (d *wave0Decider) Model() string { return d.t.Name() }

func (d *wave0Decider) Connection() (string, string, string) {
	return "wave0-fixture", "local", d.Model()
}

func (d *wave0Decider) Ask(_ context.Context, _ string, questions []provider.Question) (provider.Answers, error) {
	ids := make([]string, 0, len(questions))
	answer := provider.Answers{Yes: map[string]float64{}, Calls: 1}
	for _, q := range questions {
		ids = append(ids, q.ID)
		answer.Yes[q.ID] = .1
	}
	d.calls = append(d.calls, ids)
	return answer, nil
}

func TestWave0PreprocessAskedAndReused(t *testing.T) {
	dec := &wave0Decider{t: t}
	lines := map[string]string{"M1": "public one", "M2": "a private line", "M3": "public three"}
	call := func(ids []string) *store.PreprocessRecord {
		t.Helper()
		rec := &store.PreprocessRecord{Trace: &store.PreprocessTrace{}}
		got, err := askUnrelatedWithLanes(t.Context(), newPrepSlots(), dec, t.Name(), ids,
			func(id string) string { return lines[id] }, map[string]bool{"M2": true}, rec)
		if err != nil || len(got) != len(ids) {
			t.Fatalf("decision boundary: %v (%v)", got, err)
		}
		return rec
	}
	call([]string{"M2"})
	rec := call([]string{"M3", "M2", "M1"})
	if !slices.Equal(rec.Trace.DecisionAskedIDs, []string{"M3", "M1"}) ||
		!slices.Equal(rec.Trace.ReusedIDs, []string{"M2"}) || len(dec.calls) != 2 ||
		!slices.Equal(dec.calls[0], []string{"M2"}) || !slices.Equal(dec.calls[1], []string{"M3", "M1"}) {
		t.Fatalf("cache and actual calls: %+v, %v", rec.Trace, dec.calls)
	}
}

type wave0FailedAI struct{ calls int }

func (ai *wave0FailedAI) Chat(_ context.Context, prompt string) (provider.Result, error) {
	ai.calls++
	if !strings.Contains(prompt, "L1 private fixture") {
		return provider.Result{}, errors.New("unexpected prompt")
	}
	return provider.Result{}, errors.New("fixture unavailable")
}

func TestWave0PreprocessFallback(t *testing.T) {
	ai := &wave0FailedAI{}
	basic := store.Delivery{Block: "original", RetainedBlock: "retained", IDs: []string{"M1"}, Whole: []string{"private fixture"}}
	got, rec := preprocess(t.Context(), &prepDeps{mode: store.PreprocessAI, ai: ai}, &store.DB{}, nil, store.DeliveryRequest{}, basic, "input")
	tr := rec.Trace
	if got.Block != basic.Block || got.RetainedBlock != basic.RetainedBlock ||
		!slices.Equal(tr.BasicIDs, basic.IDs) || !slices.Equal(tr.AskedIDs, basic.IDs) || !slices.Equal(tr.FinalIDs, basic.IDs) ||
		len(tr.OnlyIDs)+len(tr.ModelRejectedIDs)+len(tr.StaleIDs) != 0 || tr.Digest == "" ||
		tr.FallbackReason != "ai_failed" || tr.SceneGap.UnobservedReason != "no_scope" ||
		rec.Error != "fixture unavailable" || ai.calls != 1 {
		t.Fatalf("fallback linkage: %+v, gap %+v, calls %d", tr, tr.SceneGap, ai.calls)
	}
	const connectionDetail = "could not parse private model configuration"
	_, rec = preprocess(t.Context(), &prepDeps{mode: store.PreprocessAI, aiProblem: connectionDetail}, &store.DB{}, nil, store.DeliveryRequest{}, basic, "input")
	if rec.Fallback != connectionDetail || rec.Trace.FallbackReason != "preprocess_connection_error" ||
		len(rec.Trace.AskedIDs) != 0 || !slices.Equal(rec.Trace.FinalIDs, basic.IDs) {
		t.Fatalf("fallback must preserve the old detail and record a reason tag in the new trace: %+v", rec.Trace)
	}
}

func TestWave0PreprocessTraceMariaDB(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "wave0-trace"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{
		"scenes":[{"id":"s1","change":"open","q":"응답 0"},{"id":"s2","change":"open","q":"응답 0"}],
		"memories":[
			{"id":"m1","kind":"event","scene":"s1","q":"응답 0","body":"리나의 공개 기록"},
			{"id":"m2","kind":"event","scene":"s2","q":"응답 0","body":"리나의 비밀 기록","hide_from":["방문자"]},
			{"id":"m3","kind":"event","body":"리나의 장면 식별자 없는 기록"}
		]}`)
	srv := observe.NewServer(store.RawSink{DB: h.db})
	srv.After = h.pipe
	injectionRequest(t, srv, h, chat)
	off := lastTrace(t, h, chat).Summary
	if off.Preprocess != nil || len(off.LineMap) == 0 || off.LineStats == nil || off.OutcomeBreakdown == nil {
		t.Fatalf("Go-only trace: %+v", off)
	}
	setPrepRestCaps(t, 1, 1000)
	dr := r18Request()
	dr.Chars, dr.Secret = 0, 0
	dr.Snapshot = &store.DeliverySnapshot{}
	basic, err := h.db.Deliver(scope, dr)
	if err != nil || len(basic.IDs) != 0 {
		t.Fatalf("zero-budget base: %v (%v)", basic.IDs, err)
	}
	dec := &wave2Decider{name: t.Name(), err: errors.New("decision unavailable")}
	got, rec := preprocess(t.Context(), &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
	tr := rec.Trace
	if len(tr.WideIDs) != 3 || len(tr.AskedIDs) != 1 || len(tr.CappedIDs) != 2 || tr.ScopeDigest != dr.Snapshot.ScopeDigest() || tr.ScopeDigest == "" ||
		tr.FallbackReason != "decision_failed" || len(tr.ModelRejectedIDs) != 0 ||
		!slices.Equal(tr.FinalIDs, basic.IDs) || got.Block != basic.Block {
		t.Fatalf("overflow fallback: %+v", tr)
	}
	gap := tr.SceneGap
	if gap.SegmentsCount != 2 || gap.UnobservedReason != "missing_memory_scene_id" || gap.MarksCount != 2 ||
		len(gap.PrioritizedScenes) != 1 || !slices.Equal(gap.PrioritizedIDs, tr.WideIDs) || gap.PrioritizationReason != "prioritized" {
		t.Fatalf("scene linkage: %+v", gap)
	}
	diag, err := h.db.DiagnoseSceneGapForScope(t.Context(), scope)
	if err != nil || diag.MarksCount != 2 || diag.SegmentsCount != 2 || diag.SecretOnlyScenes != 1 ||
		!slices.Equal(diag.MissingSceneIDMemories, []string{ids["memories/2"]}) {
		t.Fatalf("explicit scene diagnosis: %+v (%v)", diag, err)
	}

	setPrepRestCaps(t, 4, 1000)
	_, rec = preprocess(t.Context(), &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
	gap = rec.Trace.SceneGap
	if gap.SegmentsCount != 0 || gap.UnobservedReason != "within_read_budget" || gap.MarksCount != 0 ||
		len(gap.PrioritizedScenes) != 0 || gap.PrioritizationReason != "within_read_budget" {
		t.Fatalf("scene observation within read budget: %+v", gap)
	}
}

func TestWave0PreprocessSceneGapMariaDB(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "wave0-no-public-scenes")
	ids := injectionSave(t, h.db, scope[0].Source, `{"memories":[
		{"id":"m1","kind":"event","body":"First unmarked fixture"},
		{"id":"m2","kind":"event","body":"Second unmarked fixture"}]}`)
	dr := r18Request()
	dr.Input = "unmarked fixture"
	dr.Chars, dr.Secret = 0, 0
	dr.Snapshot = &store.DeliverySnapshot{}
	basic, err := h.db.Deliver(scope, dr)
	if err != nil || len(basic.IDs) != 0 {
		t.Fatalf("zero-budget basic delivery: %v (%v)", basic.IDs, err)
	}
	setPrepRestCaps(t, 1, 1000)
	dec := &wave2Decider{name: t.Name(), err: errors.New("decision unavailable")}
	_, rec := preprocess(t.Context(), &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
	gap := rec.Trace.SceneGap
	if len(rec.Trace.WideIDs) != 2 || gap.SegmentsCount != 0 || gap.UnobservedReason != "no_scene_marks" ||
		gap.MemoriesMissingScene != 2 || !slices.Equal(gap.MissingSceneIDMemories, []string{ids["memories/0"], ids["memories/1"]}) {
		t.Fatalf("scene diagnosis without public segments: %+v, wide IDs %v", gap, rec.Trace.WideIDs)
	}
}
