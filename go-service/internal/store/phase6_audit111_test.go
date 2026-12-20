package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func TestPhase6BodyOnlyPregnancy(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	src := turnSource(s, 0)
	job, items, _ := a24Save(t, db, src, `{"entities":[{"id":"n1","name":"소율","type":"person"},{"id":"n2","name":"다인","type":"person"},{"id":"n3","name":"시안","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","mode":"의무","about":"n2","to":["n1"],"body":"시안에게 아기가 생겼다는 이야기를 하지 않기로 했다"}],
		"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","hide_from":["n3"]}]}`)
	k, err := db.KnownOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	id := items.Memories[0].ID
	got := NewAwarenessBook(k).PersonKnowsRecord("시안", id, AwarenessPlacement{})
	if len(k.BodyBoundaries) != 1 || got.Status != HiddenOrUnaware || !got.SecretLane {
		t.Fatalf("body-only pregnancy leaked: %+v, boundaries %+v", got, k.BodyBoundaries)
	}
	for _, ceiling := range []int{0, 4000} {
		out := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "다인의 약속", Chars: 4000, Secret: ceiling, Only: map[string]bool{id: true}})
		if has(out.IDs, id) != (ceiling > 0) || ceiling > 0 && !out.SecretIDs[id] {
			t.Fatalf("secret ceiling %d: %+v", ceiling, out)
		}
	}
}

func TestPhase6SlotOnlyPregnancy(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	job, items, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"소율","type":"person"},{"id":"n2","name":"다인","type":"person"},{"id":"n3","name":"시안","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","mode":"","slot":"의무","about":"n2","to":["n1"],"body":"시안에게 임신 사실을 말하지 않기로 했다"}],
		"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","hide_from":["n3"]}]}`)
	k, err := db.KnownOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Memories) != 1 || k.Memories[0].Kind != "fact" || k.Memories[0].Mode != "" || k.Memories[0].Slot != "의무" {
		t.Fatalf("slot-only fixture: %+v", k.Memories)
	}
	got := NewAwarenessBook(k).PersonKnowsRecord("시안", items.Memories[0].ID, AwarenessPlacement{})
	if len(k.BodyBoundaries) != 1 || got.Status != HiddenOrUnaware || !got.SecretLane {
		t.Fatalf("slot-only obligation leaked: %+v, boundaries %+v", got, k.BodyBoundaries)
	}
	// A legacy English obligation slot must follow the same read and evaluation path.
	if _, err := db.sql.Exec(`UPDATE memories SET detail=JSON_SET(detail,'$.slot','obligation') WHERE job_id=?`, job.ID); err != nil {
		t.Fatal(err)
	}
	k, err = db.KnownOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	got = NewAwarenessBook(k).PersonKnowsRecord("시안", items.Memories[0].ID, AwarenessPlacement{})
	if len(k.BodyBoundaries) != 1 || got.Status != HiddenOrUnaware || !got.SecretLane {
		t.Fatalf("English slot-only obligation leaked: %+v, boundaries %+v", got, k.BodyBoundaries)
	}
}

func TestPhase6InheritanceDoesNotDisclosePregnancy(t *testing.T) {
	if pregnancyTopic("소율은 할아버지의 유산을 상속받았다") {
		t.Fatal("inheritance matched pregnancy topic")
	}
	k := crossSubjectObligationScene("시안에게 임신 사실을 말하지 않기로 했다", true)
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M585", Job: 344, Turn: 41, Memory: memory.Memory{
		Kind: "fact", About: "N81", Body: "소율은 할아버지의 유산을 상속받았다",
	}})
	k.Awareness = append(k.Awareness,
		memory.KnownAwareness{Target: "M585", Turn: 41, Kind: "knows", Knows: memory.Knows{Who: "N85"}},
		memory.KnownAwareness{Target: "M585", Turn: 41, Kind: "hide_from", Knows: memory.Knows{Who: "N84"}},
	)
	got := NewAwarenessBook(k).PersonKnowsRecord("시안", "M582", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !got.SecretLane {
		t.Fatalf("inheritance released pregnancy boundary: %+v", got)
	}
}

func TestPhase6ObligationSecretContent(t *testing.T) {
	for _, body := range []bool{false, true} {
		for _, promise := range []string{
			"시안에게 아기가 생겼다는 이야기를 하지 않기로 했다",
			"소율의 유산 위험 때문에 진료에 동행하기로 했다",
		} {
			k := crossSubjectObligationScene(promise, body)
			if got := NewAwarenessBook(k).PersonKnowsRecord("시안", "M582", AwarenessPlacement{}); got.Status != HiddenOrUnaware || !got.SecretLane {
				t.Fatalf("%q not protected (body=%v): %+v", promise, body, got)
			}
		}
	}
	for _, tc := range []struct {
		promise string
		hidden  bool
	}{
		{"병원 열쇠를 돌려주기로 약속했다", false},
		{"병원에는 병원에서 받은 열쇠를 돌려주기로 약속했다", false},
		{"병원 방문을 시안에게 말하지 않기로 했다", true},
		{"병원 방문 기록을 보관하기로 했다", true},
	} {
		k := crossSubjectObligationScene(tc.promise, false)
		k.Memories[2].Body, k.Memories[2].Q = "병원 방문 기록", ""
		got := NewAwarenessBook(k).PersonKnowsRecord("시안", "M582", AwarenessPlacement{})
		if (got.Status == HiddenOrUnaware && got.SecretLane) != tc.hidden {
			t.Fatalf("%q: %+v", tc.promise, got)
		}
	}
}

func TestPhase6ConcealmentCues(t *testing.T) {
	for _, tc := range []struct {
		promise string
		hidden  bool
	}{
		{"시안에게 새 생명을 품었다는 사실을 말하지 않기로 했다", true},
		{"병원 열쇠를 돌려주기로 약속했다", false},
	} {
		for _, body := range []bool{false, true} {
			k := crossSubjectObligationScene(tc.promise, body)
			k.Memories[1].To = nil // The concealed audience is named in the promise itself.
			got := NewAwarenessBook(k).PersonKnowsRecord("시안", "M582", AwarenessPlacement{})
			if (got.Status == HiddenOrUnaware && got.SecretLane) != tc.hidden || !tc.hidden && got.Status != PublicDefault {
				t.Fatalf("%q (body=%v): %+v", tc.promise, body, got)
			}
		}
	}
	for _, promise := range []string{
		"Mention the meeting to Bob",
		"Reveal the meeting to Bob",
		"Disclose the meeting to Bob",
		"Divulge the meeting to Bob",
	} {
		for _, body := range []bool{false, true} {
			k := crossSubjectObligationScene(promise, body)
			k.Names[2].Name = "Bob"
			k.Memories[1].To = nil
			if got := NewAwarenessBook(k).PersonKnowsRecord("Bob", "M582", AwarenessPlacement{}); got.Status != PublicDefault || got.SecretLane {
				t.Fatalf("%q protected (body=%v): %+v", promise, body, got)
			}
		}
	}
	for _, promise := range []string{
		"Never reveal 847291 to Bob",
		"Keep the vault code 847291 from Bob",
		"Don’t reveal 847291 to Bob",
	} {
		k := crossSubjectObligationScene(promise, false)
		k.Names[2].Name = "Bob"
		k.Memories[1].To = nil
		k.Memories[2].Body, k.Memories[2].Q = "Vault code 847291", ""
		if got := NewAwarenessBook(k).PersonKnowsRecord("Bob", "M582", AwarenessPlacement{}); got.Status != HiddenOrUnaware || !got.SecretLane {
			t.Fatalf("%q vault code obligation leaked: %+v", promise, got)
		}
	}
}

func TestPhase6FoldPropositionAudience(t *testing.T) {
	out, _ := memory.Parse(`{"memories":[{"id":"m1","kind":"event","at":"M9","body":"Two propositions were discussed."}],
		"boundaries":[{"on":"m1","what":"Proposition X","knows":["Bob"]},{"on":"m1","what":"Proposition Y","hide_from":["Bob"]}]}`)
	folded, _ := memory.Fold(out, memory.Known{})
	if len(folded.Memories) != 3 || len(folded.Memories[0].Knows) != 0 || len(folded.Memories[1].Knows) != 1 || len(folded.Memories[2].HideFrom) != 1 {
		t.Fatalf("folded: %+v", folded.Memories)
	}
	var k memory.Known
	for i, m := range folded.Memories {
		id := fmt.Sprintf("M%d", i+1)
		k.Memories = append(k.Memories, memory.KnownMemory{ID: id, Turn: 1, Memory: m})
		for _, knows := range m.Knows {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: id, Turn: 1, Kind: "knows", Knows: knows})
		}
		for _, who := range m.HideFrom {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: id, Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: who}})
		}
	}
	book := NewAwarenessBook(k)
	for _, id := range []string{"M1", "M3"} {
		if got := book.PersonKnowsRecord("Bob", id, AwarenessPlacement{}); got.Status != HiddenOrUnaware {
			t.Fatalf("%s leaked: %+v", id, got)
		}
	}
}

func TestPhase6RetiredCanonicalSlot(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"first", "first reply"}, {"second", "second reply"}}, "Where is Alice?")
	detailSaveSession(t, db, s)
	src := turnSource(s, 0)
	old, items := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"fact","mode":"상태","slot":"지금/위치","about":"Alice","body":"Alice is in the cellar","hide_from":["Bob"]}]}`)
	id := items.Memories[0].ID
	// Recreate the detail of a row written before the English slot normalizer.
	if _, err := db.sql.Exec(`UPDATE memories SET detail=JSON_SET(detail,'$.slot','now/location','$.mode','state') WHERE job_id=?`, old.ID); err != nil {
		t.Fatal(err)
	}
	later, derived := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":"Carol","body":"Carol recalls Alice's whereabouts","basis":{"from":%q}}]}`, id))
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	remade, regenerated := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"fact","mode":"상태","slot":"지금/위치","about":"Alice","body":"Alice is in the attic","hide_from":["Bob"]}]}`)
	if regenerated.Memories[0].ID == id {
		t.Fatal("old secret preserved instead of retired")
	}
	var part string
	if err := db.sql.QueryRow(`SELECT part FROM awareness WHERE job_id=? AND target=? AND kind=?`, remade.ID, retiredBasisPrefix+id, retiredBasisKind).Scan(&part); err != nil || part != basisSubjectKey(regenerated.Memories[0].Memory) {
		t.Fatalf("retired coordinate %q: %v", part, err)
	}
	k, err := db.KnownOf([]int64{remade.ID, later.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := NewAwarenessBook(k).PersonKnowsRecord("Bob", derived.Memories[0].ID, AwarenessPlacement{}); got.Status != HiddenOrUnaware {
		t.Fatalf("retired boundary lost: %+v", got)
	}
}

func TestPhase6RetiredSubjectCoordinate(t *testing.T) {
	legacy := memory.Memory{Kind: "fact", About: "N1", Mode: "state", Slot: "now/location"}
	regenerated := memory.Memory{Kind: "fact", About: "N1", Mode: "상태", Slot: "지금/위치"}
	if basisSubjectKey(legacy) != basisSubjectKey(regenerated) {
		t.Fatal("English and Korean subject coordinates differ")
	}
}

func TestPhase6InvalidWasEdges(t *testing.T) {
	for _, tc := range []string{"effect", "effect-to-effect", "scoped"} {
		t.Run(tc, func(t *testing.T) {
			k := phase3bWasKnown("N2")
			target := "M1"
			if tc == "effect" || tc == "effect-to-effect" {
				k.Memories[0].Kind = "event"
				k.Memories[0].Effects = []memory.Effect{{About: "N1", Slot: "job", Value: "guild"}}
				target = "M1.1"
				k.Memories[1].Was = memory.Refs{target}
				if tc == "effect-to-effect" {
					k.Memories[1].Kind = "event"
					k.Memories[1].Was = nil
					k.Memories[1].Effects = []memory.Effect{{About: "N2", Slot: "job", Value: "bakery", Was: memory.Refs{target}}}
				}
			} else {
				k.Memories[0].Mode = "상태"
				k.Memories[1].About, k.Memories[1].Mode, k.Memories[1].Scope = "N1", "상태", "flashback"
			}
			if memory.Superseded(k)[target] {
				t.Fatalf("invalid edge superseded %s", target)
			}
			book := NewAwarenessBook(k)
			if got := book.PersonKnowsRecord("N3", "M2", AwarenessPlacement{}); got.SecretLane || got.Status == HiddenOrUnaware {
				t.Fatalf("invalid edge inherited secret: %+v", got)
			}
		})
	}
	k := phase3bWasKnown("N2")
	k.Awareness = nil
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M3", Turn: 3, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "job", Body: "works elsewhere", Was: memory.Refs{"M1"}}})
	sup := memory.Superseded(k)
	book := NewAwarenessBook(k)
	if !sup["M1"] {
		t.Fatal("valid Alice update did not supersede M1")
	}
	if got := formerlyText(k.Memories[1], nil, book.byID, sup, nil, book.formerlyProtection, book.invalidDirectWas["M2"]); got != "" {
		t.Fatalf("Bob displayed Alice's value: %q", got)
	}
	// A valid same-subject effect can name the same source without making
	// Bob's separate direct predecessor valid.
	k.Memories[1].Effects = []memory.Effect{{About: "N1", Slot: "job", Value: "another job", Was: memory.Refs{"M1"}}}
	book = NewAwarenessBook(k)
	if got := formerlyText(k.Memories[1], nil, book.byID, memory.Superseded(k), nil, book.formerlyProtection, book.invalidDirectWas["M2"]); got != "" {
		t.Fatalf("valid effect licensed invalid formerly: %q", got)
	}
}

func TestPhase6InvalidKindRoundTrip(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	job, items, _ := a24Save(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"","mode":"의무","body":"Valid promise"},
		{"id":"m2","kind":"bogus","mode":"의무","body":"Invalid promise"}]}`)
	k, err := db.KnownOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Memories) != 2 || k.Memories[0].Kind != "fact" || k.Memories[1].Kind != "" || !k.Memories[1].InvalidKind {
		t.Fatalf("kind round-trip: %+v", k.Memories)
	}
	if items.Memories[1].Kind != "" || slices.ContainsFunc(memory.CurrentFacts(k), func(m memory.KnownMemory) bool { return m.ID == items.Memories[1].ID }) {
		t.Fatalf("invalid kind resurrected: %+v", items.Memories)
	}
	parsed, _ := memory.Parse(`{"memories":[{"id":"m1","kind":"bogus","mode":"의무","body":"Invalid parsed promise"},{"id":"m2","mode":"의무","body":"Valid parsed promise"}]}`)
	parsedJob, err := db.JobFor(turnSource(s, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveGeneration(parsedJob, Generation{Output: parsed}); err != nil {
		t.Fatal(err)
	}
	parsedItems, err := db.ItemsOf([]int64{parsedJob.ID})
	if err != nil || len(parsedItems.Memories) != 2 || parsedItems.Memories[0].Kind != "" || !parsedItems.Memories[0].InvalidKind || parsedItems.Memories[1].Kind != "fact" {
		t.Fatalf("parsed kind round-trip: %+v, %v", parsedItems, err)
	}
	for _, id := range []string{items.Memories[1].ID, parsedItems.Memories[0].ID} {
		if _, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil {
			t.Fatal(err)
		}
		out := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "Invalid promise", Chars: 4000, Secret: 4000, Only: map[string]bool{id: true}})
		if has(out.IDs, id) || strings.Contains(out.Block, "Invalid") {
			t.Fatalf("invalid kind delivered: %+v", out)
		}
	}
}

func TestPhase6SceneClockOOC(t *testing.T) {
	made := map[int]string{1: "2025/04/23"}
	for _, tc := range []struct {
		text       string
		stale      bool
		day        int
		transition bool
	}{
		{`그녀는 "(OOC: 4/30 아침)"이라고 읽었다.`, false, 23, false},
		{"그녀는 \"첫 줄\n(OOC: 4/30 아침)\n끝 줄\"이라고 읽었다.", false, 23, false},
		{"“첫 줄\nOOC: 4/30 아침\n끝 줄”", false, 23, false},
		{"‘첫 줄\n(OOC: 4/30 아침)\n끝 줄’", false, 23, false},
		{"'첫 줄\n(OOC: 4/30 아침)\n끝 줄'", false, 23, false},
		{"「첫 줄\n(OOC: 4/30 아침)\n끝 줄」", false, 23, false},
		{"『첫 줄\n(OOC: 4/30 아침)\n끝 줄』", false, 23, false},
		{"(OOC: 수위는 8/10 정도로)", false, 23, false},
		{"(OOC: 검토 결과 8/10)", false, 23, false},
		{"(OOC: 8/10 수위로 써줘)", false, 23, false},
		{"(OOC: 강도를 8/10으로 낮춰줘)", false, 23, false},
		{"[OOC: 수위는 8/10 정도로]", false, 23, false},
		{"(OOC: 4/24 아침부터)", false, 24, false},
		{"(OOC: 4/24로 이동)", false, 24, false},
		{"(OOC: 4/24부터 시작)", false, 24, false},
		{"(OOC: 4/25 아침으로 이동)", false, 25, false},
		{"(OOC: 4/25 밤이 되었다)", false, 25, false},
		{"(OOC: 수위는 8/10부터 시작)", false, 23, false},
		{"(OOC: 강도는 8/10부터 시작)", false, 23, false},
		{"(OOC: intensity is 8/10부터 시작)", false, 23, false},
		{"(OOC: 4/24 09:00)", false, 24, false},
		{"(OOC: 4/24 목요일)", false, 24, false},
		{"(OOC: 날짜: 4/24)", false, 24, false},
		{"[4/24]\n'생각...'", false, 24, false},
		{"[4/24]\n'생각...' [4/25]", false, 23, false},
		{"(OOC: 4/24 목요일 아침)", false, 24, false},
		{"(OOC: 4/27 아침부터)", true, 27, false},
		{"다음날 아침, 미나가 일어났다.", true, 23, true},
	} {
		scope := p2bScope(tc.text)
		if tc.stale {
			scope[2].Source.Dates = map[string]string{"clock": "2025/04/23"}
		}
		got := sceneClockFromJobs(scope, 0, made)
		if !got.day.Equal(time.Date(2025, 4, tc.day, 0, 0, 0, 0, time.UTC)) || got.transitioned != tc.transition {
			t.Errorf("%q stale=%v: %+v", tc.text, tc.stale, got)
		}
	}
}

func TestPhase6EchoSemantics(t *testing.T) {
	names := map[string]string{"N1": "Mina", "N2": "Bob"}
	for _, tc := range []struct {
		m    memory.Memory
		want string
	}{
		{memory.Memory{Kind: "event", Body: "Bob struck Mina", SeenBy: memory.Who{"N1"}}, "seen by Mina"},
		{memory.Memory{Kind: "fact", Mode: "의무", Body: "Promised to return Bob's key", To: memory.Who{"N2"}}, "to Bob"},
		{memory.Memory{Kind: "fact", About: "N1", Body: "Lost the key to Mina's flat"}, "Mina Lost the key"},
	} {
		line := deliveryLineOn(time.Time{}, memory.KnownMemory{Turn: 1, Memory: tc.m}, names, "", nil, true)
		if !strings.Contains(line, tc.want) {
			t.Errorf("missing %q in %q", tc.want, line)
		}
	}
}

func TestPhase6MultiTargetCeiling(t *testing.T) {
	db := fixtureDB(t, &contrastFixture{memories: []memory.Memory{
		{Kind: "event", Body: "The meeting took place"},
		{Kind: "fact", At: "M1", Body: "The northern vault holds gold", Awareness: memory.Awareness{HideFrom: memory.Who{"Bob"}}},
		{Kind: "fact", At: "M1", Body: "The southern tower holds silver", Awareness: memory.Awareness{HideFrom: memory.Who{"Carol"}}},
	}})
	id := "M1"
	scope := syntheticScope()
	req := DeliveryRequest{Input: "What happened at the meeting?", Chars: 4000, Secret: 4000, Only: map[string]bool{id: true}}
	wide := bundleDelivery(t, db, scope, req)
	if !has(wide.IDs, id) || strings.Count(wide.Block, "(what:") != 2 {
		t.Fatalf("fixture missing separated targets: %+v", wide)
	}
	for _, delta := range []int{-1, 0, 1} {
		req.Secret = wide.SecretChars + delta
		got := bundleDelivery(t, db, scope, req)
		if has(got.IDs, id) != (delta >= 0) || delta >= 0 && got.Block != wide.Block || got.SecretChars > req.Secret {
			t.Fatalf("delta %d: %+v", delta, got)
		}
	}
}

func TestPhase6CombinedDeliveryBudget(t *testing.T) {
	db := fixtureDB(t, &contrastFixture{holds: map[int64]string{2: HoldPin}, memories: []memory.Memory{
		{Kind: "fact", About: "Alice", Mode: "상태", Slot: "지금/위치", Body: "The old manor"},
		{Kind: "fact", About: "Alice", Mode: "상태", Slot: "지금/위치", Body: "The new manor", Was: memory.Refs{"M1"}},
		{Kind: "event", Body: "The meeting disclosed a long confidential plan for the northern vault", Awareness: memory.Awareness{HideFrom: memory.Who{"Robert Montgomery"}}},
		{Kind: "view", Owner: "Alice", At: "M3", Body: "The plan seems risky"},
		{Kind: "view", Owner: "Alice", At: "M3", Body: "The plan needs revisions"},
		{Kind: "view", Owner: "Alice", At: "M3", Body: "The plan needs another witness"},
	}})
	scope := append(syntheticScope(), memory.ScopedTurn{Source: memory.Source{Session: "synthetic", Turn: 2, Dates: map[string]string{"clock": "2025/04/24"}}})
	req := DeliveryRequest{Input: "Where is Alice and what is the plan?", Chars: 4000, Secret: 4000, Only: map[string]bool{"M2": true, "M4": true, "M5": true, "M6": true}}
	wide := bundleDelivery(t, db, scope, req)
	for _, fragment := range []string{"Current date:", "formerly", "[for the lines below]", "now/location"} {
		if !strings.Contains(wide.Block, fragment) {
			t.Fatalf("fixture missing %q: %s", fragment, wide.Block)
		}
	}
	for _, delta := range []int{-1, 0, 1} {
		req.Chars, req.Secret = wide.Chars+delta, wide.SecretChars+delta
		got := bundleDelivery(t, db, scope, req)
		if got.Chars > req.Chars || got.SecretChars > req.Secret || delta >= 0 && got.Block != wide.Block || delta < 0 && got.Block == wide.Block {
			t.Fatalf("combined ceiling delta %d: %+v", delta, got)
		}
	}
}
