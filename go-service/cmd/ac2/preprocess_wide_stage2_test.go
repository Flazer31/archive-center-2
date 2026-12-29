package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func setPrepRestCaps(t *testing.T, candidates, chars int) {
	t.Helper()
	oldCandidates, oldChars := prepWideMaxRestCandidates, prepWideMaxRestChars
	prepWideMaxRestCandidates, prepWideMaxRestChars = candidates, chars
	t.Cleanup(func() { prepWideMaxRestCandidates, prepWideMaxRestChars = oldCandidates, oldChars })
}

func TestPreprocessWideStage2Off(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "wide-off")
	injectionSave(t, h.db, scope[0].Source, wave2Memories(6))
	srv := observe.NewServer(store.RawSink{DB: h.db})
	srv.After = h.pipe
	want := injectionRequest(t, srv, h, "wide-off")
	if len(prepIDs(want)) != 6 || want.V["preprocess"] != nil {
		t.Fatalf("default Go delivery: %s", want.Raw)
	}
	f := newPrepFakes(t)
	prepSet(t, h, f, store.PreprocessOff)
	got := injectionRequest(t, srv, h, "wide-off")
	if got.V["block"] != want.V["block"] || !slices.Equal(prepIDs(got), prepIDs(want)) ||
		got.V["preprocess"] != nil || f.decCalls != 0 || f.aiCalls != 0 {
		t.Fatalf("off with models configured: %s, calls %d/%d", got.Raw, f.decCalls, f.aiCalls)
	}
}

func TestPreprocessWideStage2ReadingAndWireIsolation(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "wide-pool")
	const count = 520
	records := make([]map[string]any, 0, count)
	for i := range count {
		record := map[string]any{
			"id": fmt.Sprintf("m%d", i+1), "kind": "fact", "about": "n1",
			"slot": fmt.Sprintf("s%03d", i), "body": fmt.Sprintf("리나의 기록 %03d %s", i, strings.Repeat("가", 110)),
		}
		if i >= count/2 {
			record["hide_from"] = []string{"n2"}
		}
		records = append(records, record)
	}
	raw, err := json.Marshal(map[string]any{
		"entities": []map[string]string{{"id": "n1", "name": "리나"}, {"id": "n2", "name": "아윤"}},
		"memories": records,
	})
	if err != nil {
		t.Fatal(err)
	}
	injectionSave(t, h.db, scope[0].Source, string(raw))
	dr := r18Request()
	dr.Snapshot = &store.DeliverySnapshot{}
	wr := dr
	wr.Chars, wr.Secret = prepWide, prepWide
	wide, err := h.db.Deliver(scope, wr)
	if err != nil || len(wide.IDs) != count || len(wide.SecretIDs) != count/2 {
		t.Fatalf("wide fixture: %d records, %d protected: %v", len(wide.IDs), len(wide.SecretIDs), err)
	}
	dr.Chars, dr.Secret = 0, 0
	for _, id := range wide.IDs {
		if wide.SecretIDs[id] {
			if dr.Secret == 0 {
				dr.Secret = r18Size(wide, id)
			}
		} else if dr.Chars == 0 {
			dr.Chars = r18Size(wide, id)
		}
	}
	basic, err := h.db.Deliver(scope, dr)
	if err != nil || len(basic.IDs) != 2 || len(basic.SecretIDs) != 1 {
		t.Fatalf("basic fixture: %v, secret %v: %v", basic.IDs, basic.SecretIDs, err)
	}
	for _, tc := range []struct {
		name                  string
		maxChars, wantBatches int
	}{
		{"candidate_ceiling", 64000, 3},
		{"rune_ceiling", 900, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPrepRestCaps(t, 192, tc.maxChars)
			var mu sync.Mutex
			var packets []map[string]string
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Questions map[string]struct{ Instructions string }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode decision packet: %v", err)
					http.Error(w, "bad packet", 400)
					return
				}
				packet := map[string]string{}
				answers := map[string]any{}
				for id, q := range body.Questions {
					packet[id] = q.Instructions
					answers[id] = map[string]float64{"noul": .1}
				}
				mu.Lock()
				packets = append(packets, packet)
				mu.Unlock()
				if err := json.NewEncoder(w).Encode(map[string]any{"answers": answers}); err != nil {
					t.Error(err)
				}
			}))
			defer endpoint.Close()
			dec, err := provider.NewDecider(provider.DecisionConfig{Provider: "ollama", URL: endpoint.URL})
			if err != nil {
				t.Fatal(err)
			}
			p := &prepDeps{mode: store.PreprocessJev, decider: dec}
			d, rec := preprocess(context.Background(), p, h.db, scope, dr, basic, dr.Input)
			mu.Lock()
			cold := slices.Clone(packets)
			mu.Unlock()
			wantBasic, wantWide := wholeLines(basic), wholeLines(wide)
			seen := map[string]bool{}
			readCandidates, readChars, basicBatches := 0, 0, 0
			var readLanes [2]int
			for _, packet := range cold {
				if len(packet) == 0 || len(packet) > 64 {
					t.Fatalf("question count: %d", len(packet))
				}
				var basicInPacket, public, secret int
				for id, question := range packet {
					if seen[id] {
						t.Fatalf("asked twice: %s", id)
					}
					seen[id] = true
					if line, ok := wantBasic[id]; ok {
						basicInPacket++
						if question != prepQuestion+line {
							t.Fatalf("basic whole line %s: %q", id, question)
						}
						continue
					}
					line, ok := wantWide[id]
					if !ok || question != prepQuestion+line {
						t.Fatalf("rest whole line %s: %q", id, question)
					}
					if wide.SecretIDs[id] {
						secret++
					} else {
						public++
					}
					readCandidates++
					readChars += utf8.RuneCountInString(line)
				}
				if basicInPacket != 0 {
					basicBatches++
					if basicInPacket != len(basic.IDs) || len(packet) != len(basic.IDs) {
						t.Fatal("basic questions shared a rest packet")
					}
				}
				if public != 0 && secret != 0 {
					t.Fatal("public and secret rest questions shared a packet")
				}
				readLanes[0] += public
				readLanes[1] += secret
			}
			if basicBatches != 1 || len(cold)-1 != tc.wantBatches || readLanes[0] == 0 || readLanes[1] == 0 {
				t.Fatalf("wire: %d packets, %d basic, rest lanes %v", len(cold), basicBatches, readLanes)
			}
			if rec.Ran != store.PreprocessJev || rec.Asked != len(seen) || rec.ReadCandidates != readCandidates ||
				rec.ReadChars != readChars || rec.WideBatches != tc.wantBatches || rec.CappedRest != count-len(basic.IDs)-readCandidates {
				t.Fatalf("diagnostics: %+v, wire rest %d records / %d runes", rec, readCandidates, readChars)
			}
			if readCandidates > 192 || readChars > tc.maxChars || rec.CappedRest <= 0 ||
				d.Block != basic.Block || d.Chars > dr.Chars || d.SecretChars > dr.Secret || readChars <= d.Chars+d.SecretChars {
				t.Fatalf("reading %d/%d capped %d, injected %d/%d", readCandidates, readChars, rec.CappedRest, d.Chars, d.SecretChars)
			}
			if tc.name == "candidate_ceiling" && readCandidates != 192 {
				t.Fatalf("candidate ceiling did not bind: %d", readCandidates)
			}
			if tc.name == "rune_ceiling" {
				for id, line := range wantWide {
					if !seen[id] && utf8.RuneCountInString(line) <= tc.maxChars-readChars {
						t.Fatalf("character cap had room for %s", id)
					}
				}
			}
			_, warm := preprocess(context.Background(), p, h.db, scope, dr, basic, dr.Input)
			if warm.Reused != rec.Asked || warm.DecisionCalls != 0 || warm.WideBatches != 0 || warm.ReadChars != rec.ReadChars {
				t.Fatalf("warm diagnostics: %+v, cold %+v", warm, rec)
			}
		})
	}
}

func TestPreprocessWideStage2RestPriority(t *testing.T) {
	setPrepRestCaps(t, 3, 8)
	d := store.Delivery{
		IDs:       []string{"old", "recent", "recent-next", "long-secret", "short-secret", "oversize"},
		Whole:     []string{"옛일", "최근", "다음", "길어진비밀이야기", "비밀", "누가 읽어도 상한보다 긴 원문"},
		SecretIDs: map[string]bool{"long-secret": true, "short-secret": true},
		Trace: []store.TraceRow{
			{ID: "old", Turn: 1}, {ID: "recent", Turn: 3}, {ID: "recent-next", Turn: 2},
			{ID: "long-secret", Turn: 1}, {ID: "short-secret", Turn: 2}, {ID: "oversize", Turn: 3},
		},
	}
	var rec store.PreprocessRecord
	pure := readWidePrepRest(context.Background(), nil, nil, store.Delivery{}, d, &rec)
	if !slices.Equal(pure.ids[0], []string{"old", "recent"}) || !slices.Equal(pure.ids[1], []string{"short-secret"}) || rec.ReadChars != 6 {
		t.Fatalf("ranked fallback: %+v, %+v", pure, rec)
	}
	order := prioritizePrepScenes(d, []int{0, 1, 2, 3, 4, 5}, []store.SceneSegment{{StartTurn: 2, EndTurn: 3}})
	recent := readPrepRest(d, order)
	if !slices.Equal(recent.ids[0], []string{"recent", "recent-next"}) || !slices.Equal(recent.ids[1], []string{"short-secret"}) {
		t.Fatalf("scene priority or lane reservation: %+v", recent)
	}
	setPrepRestCaps(t, 3, 0)
	if empty := readPrepRest(d, order); len(empty.lines) != 0 || empty.chars != 0 {
		t.Fatalf("zero cap: %+v", empty)
	}
}

func TestPreprocessWideStage2UsesIndexedScenes(t *testing.T) {
	setPrepRestCaps(t, 1, 100)
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "wide-scenes")
	injectionSave(t, h.db, scope[0].Source, `{
		"scenes":[{"id":"s1","change":"open","q":"응답 0"}],
		"memories":[{"id":"m1","kind":"event","scene":"s1","q":"응답 0","body":"공개 장면 시작"}]
	}`)
	wide := store.Delivery{
		IDs:   []string{"first-in-go", "in-public-scene"},
		Whole: []string{"장면 밖", "장면 안"},
		Trace: []store.TraceRow{{ID: "first-in-go", Turn: 2}, {ID: "in-public-scene", Turn: 1}},
	}
	var rec store.PreprocessRecord
	reading := readWidePrepRest(context.Background(), h.db, scope, store.Delivery{}, wide, &rec)
	if !slices.Equal(reading.ids[0], []string{"in-public-scene"}) || rec.ReadCandidates != 1 || rec.CappedRest != 1 {
		t.Fatalf("indexed scene priority: %+v, %+v", reading, rec)
	}
	// An unavailable reader leaves the ranked fallback usable.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reading = readWidePrepRest(ctx, h.db, scope, store.Delivery{}, wide, &rec)
	if !slices.Equal(reading.ids[0], []string{"first-in-go"}) {
		t.Fatalf("unavailable scene reader: %+v", reading)
	}
}

func TestPreprocessWideStage2DigestInvalidatesBothJudgments(t *testing.T) {
	before := store.Delivery{
		IDs:   []string{"edited", "protected", "stable"},
		Whole: []string{"old body", "same body", "first\r\nsecond"},
	}
	after := store.Delivery{
		IDs: before.IDs, Whole: []string{"new body", "same body", "first\nsecond"},
		SecretIDs: map[string]bool{"protected": true},
	}
	lines := wholeLines(before)
	digests := map[string]decisionDigest{}
	prepDigests(before, lines, digests)
	jev := map[string]float64{"edited": .9, "protected": .9, "stable": .9}
	ai := map[string]bool{"edited": true, "protected": true, "stable": true}
	var rec store.PreprocessRecord
	rejectStalePrep(after, store.Delivery{}, lines, digests, jev, ai, &rec)
	if rec.StaleRejected != 2 || len(digests) != 1 || len(jev) != 1 || jev["stable"] != .9 || len(ai) != 1 || !ai["stable"] {
		t.Fatalf("stale JEV/AI decisions: %+v, JEV %v, AI %v", rec, jev, ai)
	}
}

func TestPreprocessWideStage2CacheRespectsBoundary(t *testing.T) {
	dec := &wave2Decider{name: t.Name()}
	for _, tc := range []struct {
		id     string
		secret bool
		reused int
	}{{"public", false, 0}, {"protected", true, 0}, {"rekeyed", true, 1}} {
		var rec store.PreprocessRecord
		got, err := askUnrelatedWithLanes(context.Background(), newPrepSlots(), dec, "scene", []string{tc.id},
			func(string) string { return "same whole line" }, map[string]bool{tc.id: tc.secret}, &rec)
		if err != nil || got[tc.id] != .1 || rec.Reused != tc.reused {
			t.Fatalf("lane reuse for %s: %+v %v %v", tc.id, rec, got, err)
		}
	}
}

func TestPreprocessWideStage2RejectsMidFlightEdits(t *testing.T) {
	h := hudFixture(t, "", 0)
	chat := "wide-change"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{
		"entities":[{"id":"n1","name":"리나"},{"id":"n2","name":"아윤"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","slot":"a","body":"리나의 변경 전 기록"},
			{"id":"m2","kind":"fact","about":"n1","slot":"b","body":"리나가 숨길 기록"},
			{"id":"m3","kind":"fact","about":"n1","slot":"c","body":"리나의 무관한 기록"},
			{"id":"m4","kind":"fact","about":"n1","slot":"d","body":"리나의 큰 기록 `+strings.Repeat("가", 160)+`"}
		]}`)
	edited, protected, unrelated, rest := ids["memories/0"], ids["memories/1"], ids["memories/2"], ids["memories/3"]
	dr := r18Request()
	dr.Snapshot = &store.DeliverySnapshot{}
	deliver := func() store.Delivery {
		t.Helper()
		d, err := h.db.Deliver(scope, dr)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	wide := deliver()
	dr.Chars = r18Size(wide, edited) + r18Size(wide, protected) + r18Size(wide, unrelated)
	basic := deliver()
	if len(basic.IDs) != 3 || slices.Contains(basic.IDs, rest) || len(basic.SecretIDs) != 0 {
		t.Fatalf("mutation fixture: %v, secret %v", basic.IDs, basic.SecretIDs)
	}
	before := dr.Snapshot.Reads()
	dec := &wave2Decider{name: t.Name(), unrelated: []string{"변경 전", "숨길", "무관한"}, before: func() {
		body := "리나의 변경 후 기록"
		if err := h.db.EditMemory("chat:"+chat, edited, &body, nil); err != nil {
			t.Error(err)
		}
		_, err := h.db.EditMemoryAwareness("chat:"+chat, protected, nil, nil, store.MemoryPatch{}, []store.AwarenessOp{
			{Op: "add", Kind: "hide_from", PersonID: ids["entities/1"]},
		}, scope)
		if err != nil {
			t.Errorf("add secret boundary: %v", err)
		}
		body = "리나의 짧아진 기록"
		if err := h.db.EditMemory("chat:"+chat, rest, &body, nil); err != nil {
			t.Error(err)
		}
	}}
	d, rec := preprocess(context.Background(), &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
	if dr.Snapshot.Reads() != before+1 || rec.Ran != store.PreprocessJev || rec.StaleRejected != 3 ||
		!d.SecretIDs[protected] || slices.Contains(d.IDs, unrelated) ||
		!strings.Contains(d.Block, "변경 후") || !strings.Contains(d.Block, "짧아진 기록") || strings.Contains(d.Block, "변경 전") {
		t.Fatalf("fresh judgment: IDs %v, secret %v, reads %d, %+v\n%s", d.IDs, d.SecretIDs, dr.Snapshot.Reads()-before, rec, d.Block)
	}
	for _, row := range d.Trace {
		if row.ID == unrelated && (row.Unrelated == nil || *row.Unrelated != .9) {
			t.Fatalf("unchanged judgment was lost: %+v", row)
		}
		if slices.Contains([]string{edited, protected, rest}, row.ID) && row.Unrelated != nil {
			t.Fatalf("stale judgment attached to fresh record: %+v", row)
		}
	}
}

func TestPreprocessWideStage2BasicFailure(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "wide-failure")
	ids := injectionSave(t, h.db, scope[0].Source, `{
		"entities":[{"id":"n1","name":"리나"},{"id":"n2","name":"아윤"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","slot":"a","body":"공개 기억"},
			{"id":"m2","kind":"fact","about":"n1","slot":"b","body":"비공개 기억","hide_from":["n2"]}
		]}`)
	publicID, secretID := ids["memories/0"], ids["memories/1"]
	dr := r18Request()
	dr.Secret = 0
	basic, err := h.db.Deliver(scope, dr)
	if err != nil || !slices.Equal(basic.IDs, []string{publicID}) {
		t.Fatalf("basic fixture: %v %v", basic.IDs, err)
	}
	for _, tc := range []struct {
		name string
		code int
	}{{"http_failure", http.StatusServiceUnavailable}, {"timeout", http.StatusGatewayTimeout}} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Questions map[string]json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Questions) != 1 {
					t.Errorf("expected one isolated question, got %d: %v", len(body.Questions), err)
					http.Error(w, "bad packet", 400)
					return
				}
				if _, ok := body.Questions[publicID]; ok {
					http.Error(w, tc.name, tc.code)
					return
				}
				if _, ok := body.Questions[secretID]; !ok {
					t.Error("unexpected secret packet")
				}
				fmt.Fprintf(w, `{"answers":{%q:{"noul":0}}}`, secretID)
			}))
			defer endpoint.Close()
			dec, err := provider.NewDecider(provider.DecisionConfig{Provider: "ollama", URL: endpoint.URL})
			if err != nil {
				t.Fatal(err)
			}
			d, rec := preprocess(context.Background(), &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
			if rec.Fallback != "decision_failed" || rec.Ran != "go" || rec.WideBatches != 1 ||
				d.Block != basic.Block || !slices.Equal(d.IDs, basic.IDs) || d.SecretChars != 0 || strings.Contains(d.Block, "비공개 기억") {
				t.Fatalf("fallback: %+v, IDs %v, block %q", rec, d.IDs, d.Block)
			}
		})
	}
	t.Run("client_deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		f := newPrepFakes(t)
		dec, err := provider.NewDecider(provider.DecisionConfig{Provider: "ollama", URL: f.dec.URL})
		if err != nil {
			t.Fatal(err)
		}
		d, rec := preprocess(ctx, &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
		if rec.Fallback != "decision_failed" || !strings.Contains(rec.Error, "deadline exceeded") ||
			d.Block != basic.Block || d.SecretChars != 0 || f.decCalls != 0 {
			t.Fatalf("deadline fallback: %+v, block %q, HTTP calls %d", rec, d.Block, f.decCalls)
		}
	})
}

func TestV2BudgetPreprocessReadingExcluded(t *testing.T) {
	last := &injection{Chars: 22, SecretChars: 6, Preprocess: &store.PreprocessRecord{
		Ran: store.PreprocessJev, ReadCandidates: 192, ReadChars: 64000, WideBatches: 3,
	}}
	got := featureBudgetSummary(500, 200, 0, 0, false, store.NarrativeSettings{}, store.PreprocessJev, last)
	feature := got.Features[4]
	if got.TotalConfiguredInjectionChars != 700 || !feature.SharedCeiling || feature.ConfiguredChars != 700 ||
		feature.LastUsedChars == nil || *feature.LastUsedChars != 28 {
		t.Fatalf("reading counted as injected usage: %+v", got)
	}
}
