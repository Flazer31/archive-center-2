package store

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

func hotfixPeople() []memory.KnownName {
	return []memory.KnownName{
		{ID: "N1", Name: "Alice", Type: "person"},
		{ID: "N2", Name: "Bob", Type: "person"},
		{ID: "N3", Name: "Carol", Type: "person"},
	}
}

// A completing fact shown alongside its secret event keeps the event's
// unresolved boundary and is delivered as a secret line, never bare.
func TestHotfixAlongsideParentKeepsSecretBoundary(t *testing.T) {
	boundary := memory.KnownAwareness{Target: "M1", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N2"}}
	k := memory.Known{
		Names: hotfixPeople(),
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "event", Body: "Alice opens a sealed letter."}},
			{ID: "M2", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", At: "M1", About: "N1", Body: "The letter names a meeting place."}},
		},
		Awareness: []memory.KnownAwareness{boundary},
	}
	book := NewAwarenessBook(k)
	for _, alongside := range []bool{false, true} {
		line := book.resolveRecordAwareness("M2", AwarenessPlacement{AlongsideParent: alongside})
		if !line.shownSecret || !slices.Contains(line.rows, boundary) {
			t.Fatalf("alongside=%t: expected the event boundary on a secret line, got %+v", alongside, line)
		}
		got := book.PersonKnowsRecord("N2", "M2", AwarenessPlacement{AlongsideParent: alongside})
		if got.Status != HiddenOrUnaware || !got.Secret || got.SecretLane || !slices.Equal(got.Unresolved, []memory.KnownAwareness{boundary}) {
			t.Fatalf("alongside=%t: got %+v", alongside, got)
		}
	}
	// A disclosed event leaves nothing to carry.
	k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: "M1", Turn: 2, Kind: "knows", Knows: memory.Knows{Who: "N2"}})
	if got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M2", AwarenessPlacement{AlongsideParent: true}); got.Status == HiddenOrUnaware || len(got.Unresolved) != 0 {
		t.Fatalf("disclosed event still hides the line: %+v", got)
	}

	// Through Deliver: the fact delivered with its secret event stays a
	// secret line with the event's boundary, counted in the secret lane,
	// and does not quote the event's body again (that charged the event
	// twice in the secret lane). Alone, it still names the event it hides.
	event := strings.Repeat("비밀 사건 ", 60)
	mem := []memory.Memory{
		{Kind: "event", Scene: "S1", Body: event, Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}},
		{Kind: "fact", Scene: "S2", About: "N2", Mode: "상태", At: "M1", Body: "장부의 위치"},
	}
	f := &contrastFixture{memories: mem, vectors: map[int64][]float32{1: {1, 0}, 2: {1, 0}}}
	db := fixtureDB(t, f)
	scope, req := shownSubjectRequest()
	req.Query = nil
	both, err := db.Deliver(scope, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(both.IDs) != 2 || !both.SecretIDs["M1"] || !both.SecretIDs["M2"] {
		t.Fatalf("fixture: both lines secret: %v %v %+v", both.IDs, both.SecretIDs, both.Trace)
	}
	quote := " (what: " + event + ")"
	fact := lineOf(both, "M2")
	if !strings.Contains(fact, "hide from: 대상") || strings.Contains(fact, quote) {
		t.Fatalf("fact beside its event: %q", fact)
	}
	if strings.Contains(both.PDFBlock, mem[1].Body) || !strings.Contains(both.RetainedBlock, mem[1].Body) {
		t.Fatalf("protected fact in the general part:\nPDF %q\nretained %q", both.PDFBlock, both.RetainedBlock)
	}
	if n := strings.Count(strings.Join(both.Lines, "\n"), event); n != 1 {
		t.Fatalf("the event body is written %d times: %q", n, both.Lines)
	}
	if both.Chars != 0 || both.SecretChars <= 0 || both.SecretChars >= 2*utf8.RuneCountInString(event) {
		t.Fatalf("lanes: general %d, secret %d (event %d runes)", both.Chars, both.SecretChars, utf8.RuneCountInString(event))
	}
	// The label itself: without its event delivered the fact names what it
	// hides; with the event delivered only the quote goes, and the grouping
	// header (shared with the event's line) is unchanged.
	r := renderedRecord{
		memory:  &memory.KnownMemory{ID: "M2", Memory: mem[1]},
		carried: []memory.KnownAwareness{{Target: "M1", Kind: "hide_from", Knows: memory.Knows{Who: "N1"}}},
	}
	names, secrets, bodies := map[string]string{"N1": "대상"}, map[string]bool{"M1": true}, map[string]string{"M1": event}
	alone := namedBoundary(r, names, secrets, bodies)
	r.parentShown = "M1"
	beside := namedBoundary(r, names, secrets, bodies)
	if !strings.Contains(alone.suffix, "hide from: 대상"+quote) || !strings.Contains(alone.compact, quote) {
		t.Fatalf("a fact without its event must name what it hides: %+v", alone)
	}
	if strings.Contains(beside.suffix, quote) || strings.Contains(beside.compact, quote) || !strings.Contains(beside.suffix, "hide from: 대상") {
		t.Fatalf("a fact beside its event: %+v", beside)
	}
	if beside.header != alone.header || !strings.Contains(beside.header, quote) || beside.targets != alone.targets || !slices.Equal(beside.subjects, alone.subjects) {
		t.Fatalf("grouping changed: %+v / %+v", beside, alone)
	}
}

// A two-step replacement through an effect keeps the first secret's
// boundary: M3 replaces effect M2.1, which replaced the secret M1.
func TestHotfixEffectWasTwoHop(t *testing.T) {
	k := memory.Known{
		Names: hotfixPeople(),
		Memories: []memory.KnownMemory{
			{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "plan", Body: "Alice plans to leave town."}},
			{ID: "M2", Job: 2, Turn: 2, Memory: memory.Memory{Kind: "event", Body: "Alice changes her mind.",
				Effects: []memory.Effect{{About: "N1", Slot: "plan", Before: "leave", Value: "stay", Was: []string{"M1"}}}}},
			{ID: "M3", Job: 3, Turn: 3, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "plan", Body: "Alice will stay for the winter.", Was: []string{"M2.1"}}},
		},
		Awareness: []memory.KnownAwareness{{Target: "M1", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N2"}}},
	}
	got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M3", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !got.SecretLane || len(got.Unresolved) == 0 {
		t.Fatalf("expected M1's boundary on M3 through M2.1, got %+v", got)
	}
	for _, a := range got.Unresolved {
		if a.Target != "M3" || a.Who != "N2" {
			t.Fatalf("boundary not carried to M3 for N2: %+v", got.Unresolved)
		}
	}
	// Without the effect's was, nothing secret is replaced.
	k.Memories[1].Effects[0].Was = nil
	if got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M3", AwarenessPlacement{}); got.Status != PublicDefault || got.SecretLane {
		t.Fatalf("a chain replacing nothing secret stays public, got %+v", got)
	}
	// A cycle through the effect terminates.
	k.Memories[1].Effects[0].Was = []string{"M3"}
	_ = NewAwarenessBook(k).PersonKnowsRecord("N2", "M3", AwarenessPlacement{})
}

// An obligation updated through was keeps its secret sibling's boundary.
func TestHotfixWasObligationKeepsBoundary(t *testing.T) {
	k := obligationSecretScene()
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M103", Job: 500, Turn: 16, Memory: memory.Memory{
		Kind: "fact", Mode: "의무", About: "N1", To: memory.Who{"N2"}, Status: "active", Was: []string{"M101"},
	}})
	got := NewAwarenessBook(k).PersonKnowsRecord("N3", "M103", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !got.SecretLane || len(got.Unresolved) != 1 || got.Unresolved[0].Target != "M103" {
		t.Fatalf("expected the replaced obligation's boundary on M103, got %+v", got)
	}
	k.Memories[2].Was = nil
	if got := NewAwarenessBook(k).PersonKnowsRecord("N3", "M103", AwarenessPlacement{}); got.Status != PublicDefault || got.SecretLane {
		t.Fatalf("without was the new obligation stays public, got %+v", got)
	}
}

// A secret fact about an object is matched by its resolved entity ID, whether
// either side wrote the object's ID or its literal name.
func TestHotfixSecretObjectResolvedAbout(t *testing.T) {
	for _, tc := range []struct{ secretAbout, lineAbout string }{
		{"Brass Key", "N4"}, {"N4", "Brass Key"}, {"Brass Key", "Brass Key"}, {"N4", "N4"},
	} {
		k := memory.Known{
			Names: append(hotfixPeople(), memory.KnownName{ID: "N4", Name: "Brass Key", Type: "object"}),
			Memories: []memory.KnownMemory{
				{ID: "M1", Job: 7, Turn: 1, Memory: memory.Memory{Kind: "fact", About: tc.secretAbout, Body: "A hidden compartment holds the map."}},
				{ID: "M2", Job: 7, Turn: 1, Memory: memory.Memory{Kind: "fact", About: tc.lineAbout, Body: "Alice polishes it every night."}},
			},
			Awareness: []memory.KnownAwareness{{Target: "M1", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N2"}}},
		}
		got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M2", AwarenessPlacement{})
		if got.Status != HiddenOrUnaware || !got.SecretLane {
			t.Fatalf("secret about %q, line about %q: got %+v", tc.secretAbout, tc.lineAbout, got)
		}
	}
}

// A view based on a secret identity relation inherits the relation's boundary.
func TestHotfixBasisRelationRef(t *testing.T) {
	k := memory.Known{
		Names:     append(hotfixPeople(), memory.KnownName{ID: "N5", Name: "Masked Rider", Type: "person"}),
		Relations: []memory.KnownRelation{{ID: "R2", Name: "N5", SameAs: "N1", How: "disguise", Turn: 1}},
		Memories: []memory.KnownMemory{
			{ID: "M5", Job: 2, Turn: 2, Memory: memory.Memory{Kind: "view", Owner: "N3", About: "N5", Body: "Carol trusts the rider.", Basis: &memory.Basis{Ref: "R2"}}},
		},
		Awareness: []memory.KnownAwareness{{Target: "R2", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N2"}}},
	}
	got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M5", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !got.Secret {
		t.Fatalf("expected the relation's boundary, got %+v", got)
	}
	k.Awareness = nil
	if got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M5", AwarenessPlacement{}); got.Status != PublicDefault || got.Secret {
		t.Fatalf("a public relation adds nothing, got %+v", got)
	}
}

// An effect that replaces a secret value carries that value's boundary.
func TestHotfixEffectWasKeepsBoundary(t *testing.T) {
	k := memory.Known{
		Names: hotfixPeople(),
		Memories: []memory.KnownMemory{
			{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "plan", Body: "Alice plans to leave town."}},
			{ID: "M2", Job: 2, Turn: 2, Memory: memory.Memory{Kind: "event", Body: "Alice changes her mind.",
				Effects: []memory.Effect{{About: "N1", Slot: "plan", Before: "leave", Value: "stay", Was: []string{"M1"}}}}},
		},
		Awareness: []memory.KnownAwareness{{Target: "M1", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N2"}}},
	}
	got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M2", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !got.SecretLane || len(got.Unresolved) != 1 || got.Unresolved[0].Target != "M2" {
		t.Fatalf("expected the replaced value's boundary on M2, got %+v", got)
	}
	k.Memories[1].Effects[0].Was = nil
	if got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M2", AwarenessPlacement{}); got.Status != PublicDefault || got.SecretLane {
		t.Fatalf("an effect replacing nothing stays public, got %+v", got)
	}
}

// A copied or materialized body event keeps its pregnancy audience mapped.
func TestHotfixBodyEventAudienceRemap(t *testing.T) {
	e := memory.BodyEvent{Kind: "pregnancy_confirmed", Who: "N1",
		Knows: []memory.Knows{{Who: "N2", From: "N3", Ref: "M5"}}, Unaware: memory.Who{"N3"}, HideFrom: memory.Who{"N2"}}
	b, _ := json.Marshal(e)
	refs := bodyEventRefs(string(b))
	for _, want := range []string{"N1", "N2", "N3", "M5"} {
		if !slices.Contains(refs, want) {
			t.Fatalf("refs %v miss %s", refs, want)
		}
	}
	if slices.Contains(refs, "") {
		t.Fatalf("refs carry an empty id: %v", refs)
	}
	r := &resolver{ids: map[string]string{"N1": "N11", "N2": "N12", "N3": "N13", "M5": "M15"}}
	var got memory.BodyEvent
	if err := json.Unmarshal([]byte(remapBodyEvent(string(b), r)), &got); err != nil {
		t.Fatal(err)
	}
	if got.Who != "N11" || len(got.Knows) != 1 || got.Knows[0] != (memory.Knows{Who: "N12", From: "N13", Ref: "M15"}) ||
		!slices.Equal(got.Unaware, memory.Who{"N13"}) || !slices.Equal(got.HideFrom, memory.Who{"N12"}) {
		t.Fatalf("audience not remapped: %+v", got)
	}
}

// A date written only inside a reply's reasoning is not the turn's date.
func TestHotfixBodyDateIgnoresReasoning(t *testing.T) {
	src := memory.Source{Session: "chat:A", Turn: 3,
		Members:   []memory.SourceMember{{Key: "u", Data: "Alice waits."}},
		Responses: []memory.SourceResponse{{Key: "a", Data: "<Thoughts>Back on 2020-01-01 she was sure.</Thoughts>Bob arrives at dusk."}}}
	if got := sourceWithBodyDate(src); len(got.Dates) != 0 {
		t.Fatalf("reasoning date recorded: %v", got.Dates)
	}
	src.Responses[0].Data += " It is 2024-05-06."
	got := sourceWithBodyDate(src)
	if got.Dates["body"] != "2024-05-06" {
		t.Fatalf("shown date not recorded: %v", got.Dates)
	}
	if got.Responses[0].Data != src.Responses[0].Data {
		t.Fatal("the stored source text changed")
	}
}

func TestHotfixChunkStrings(t *testing.T) {
	var xs []string
	for i := 0; i < 53; i++ {
		xs = append(xs, "N"+string(rune('a'+i%26)))
	}
	chunks := chunkStrings(xs, 25)
	if len(chunks) != 3 || len(chunks[0]) != 25 || len(chunks[2]) != 3 || len(chunkStrings(nil, 25)) != 0 {
		t.Fatalf("chunks %d", len(chunks))
	}
}
