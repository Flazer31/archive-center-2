package store

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"archivecenter2/goservice/internal/memory"
)

// 1.11 Phase 3B (PRECODE #4): a fact about one person that names another
// person's fact by was replaces nothing, so it neither hides that fact nor
// takes over its secret; the same was between two names of one person still
// carries the secret forward.
func phase3bWasKnown(about string) memory.Known {
	return memory.Known{
		Names:     append(hotfixPeople(), memory.KnownName{ID: "N4", Name: "Ali", Type: "person"}),
		Relations: []memory.KnownRelation{{ID: "R1", Name: "N4", SameAs: "N1", How: "alias"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "job", Body: "Alice secretly works for the guild."}},
			{ID: "M2", Turn: 2, Job: 2, Memory: memory.Memory{Kind: "fact", About: about, Slot: "job", Body: "works at the bakery.", Was: memory.Refs{"M1"}}},
		},
		Awareness: []memory.KnownAwareness{hotfix184Hide("M1", "N3", 1)},
	}
}

func TestPhase3BCrossPersonWasCarriesNoSecret111(t *testing.T) {
	k := phase3bWasKnown("N2")
	if memory.Superseded(k)["M1"] {
		t.Fatal("Bob's fact replaced Alice's")
	}
	book := NewAwarenessBook(k)
	if got := book.wasIDs(book.byID["M2"]); len(got) != 0 {
		t.Fatalf("was ids %v", got)
	}
	if got := book.PersonKnowsRecord("N3", "M2", AwarenessPlacement{}); got.Status == HiddenOrUnaware || got.SecretLane || len(got.Unresolved) != 0 {
		t.Fatalf("Bob's fact took over Alice's secret: %+v", got)
	}
	if line := book.resolveRecordAwareness("M2", AwarenessPlacement{}); line.secretLane || len(line.beforeWas) != 0 {
		t.Fatalf("Bob's line: %+v", line)
	}
	// Alice's own fact stays current and keeps its secret
	if got := book.PersonKnowsRecord("N3", "M1", AwarenessPlacement{}); got.Status != HiddenOrUnaware || !got.SecretLane {
		t.Fatalf("Alice's fact lost its secret: %+v", got)
	}
	// no formerly suffix from another person's fact (it is not replaced)
	byID := map[string]*memory.KnownMemory{"M1": &k.Memories[0], "M2": &k.Memories[1]}
	if s := formerlyText(k.Memories[1], nil, byID, memory.Superseded(k), nil, book.formerlyProtection, book.invalidDirectWas["M2"]); s != "" {
		t.Fatalf("formerly from another person's fact: %q", s)
	}
}

func TestPhase3BAliasWasCarriesSecret111(t *testing.T) {
	for _, about := range []string{"N1", "N4", "N1, N2"} {
		k := phase3bWasKnown(about)
		if !memory.Superseded(k)["M1"] {
			t.Fatalf("%s: not replaced", about)
		}
		got := NewAwarenessBook(k).PersonKnowsRecord("N3", "M2", AwarenessPlacement{})
		if got.Status != HiddenOrUnaware || !got.SecretLane || !slices.Contains(got.Unresolved, hotfix184Hide("M2", "N3", 1)) {
			t.Fatalf("%s: the replaced value's secret did not reach its replacement: %+v", about, got)
		}
	}
}

// 1.11 Phase 3D (BEAM 100K/1M): with no turn shown (window 0) a standalone
// question is not flooded by open obligations the contrast set aside, so
// an unrelated open obligation is trimmed like an ordinary fact; with turns
// shown (window > 0) a current open obligation keeps its place (1.9).
func TestPhase3DOpenLaneContrastByWindow111(t *testing.T) {
	for _, mode := range []string{"의무", "공동 목표", "질문·위험"} {
		for _, shown := range []bool{false, true} {
			mems := []memory.Memory{
				{Kind: "fact", Scene: "S1", About: "N1", Mode: mode, Status: "active", Body: "return the borrowed key"},
				{Kind: "fact", Scene: "S1", About: "N1", Mode: "상태", Body: "wears a silver ring"},
				{Kind: "event", Scene: "S1", Body: "a bell rings"},
			}
			db := fixtureDB(t, &contrastFixture{memories: mems,
				vectors: map[int64][]float32{1: {-1, 0}, 2: {-1, 0}, 3: {1, 0}}})
			scope, req := syntheticScope(), syntheticRequest()
			req.Input = ""
			if shown {
				scope, req = shownSubjectRequest()
			}
			baseline := req
			baseline.Query = nil
			if wide := bundleDelivery(t, db, scope, baseline); len(wide.IDs) != 3 {
				t.Fatalf("%s shown=%v: fixture must admit all records: %v", mode, shown, wide.Trace)
			}
			got := bundleDelivery(t, db, scope, req)
			results := map[string]string{}
			for _, r := range got.Trace {
				results[r.ID] = r.Result
			}
			if shown != (got.Window > 0) || results["M2"] != "contrast_removed" || slices.Contains(got.IDs, "M2") {
				t.Fatalf("%s window=%d: %v", mode, got.Window, got.Trace)
			}
			if shown && (results["M1"] != "taken" || !slices.Contains(got.IDs, "M1")) {
				t.Fatalf("%s window=%d: a current open obligation was trimmed: %v", mode, got.Window, got.Trace)
			}
			if !shown && (results["M1"] != "contrast_removed" || slices.Contains(got.IDs, "M1")) {
				t.Fatalf("%s window=0: an unrelated open obligation flooded the question: %v", mode, got.Trace)
			}
		}
	}
}

// 1.11 Phase 3D (LoCoMo conv_08): the controlled slot "지금/상태" is shown
// as "now/state" and does not turn an English delivery Korean.
func TestPhase3DNowStateSlotStaysEnglish111(t *testing.T) {
	if got, ok := deliverySlotLabel("지금/상태"); !ok || got != "now/state" {
		t.Fatalf("지금/상태 -> %q %v", got, ok)
	}
	m := memory.KnownMemory{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "The new Prius broke down",
		Effects: []memory.Effect{{About: "N1", Slot: "지금/상태", Value: "broke down"}}}}
	m.Slot = "지금/상태"
	names := map[string]string{"N1": "Evan"}
	english, hangul := englishDelivery("When did Evan's Prius break down?", []renderedRecord{{memory: &m}}, names, nil, Delivery{}, nil)
	if !english || hangul {
		t.Fatalf("english=%v hangul=%v", english, hangul)
	}
	if got := deliveryMetadata(m, true); got.Slot != "now/state" || got.Effects[0].Slot != "now/state" {
		t.Fatalf("translated slots: %q %+v", got.Slot, got.Effects)
	}
}

func TestPhase3DAffectAndConfidenceStayEnglish111(t *testing.T) {
	db := fixtureDB(t, &contrastFixture{memories: []memory.Memory{
		{Kind: "event", Body: "Alice felt uneasy.",
			Affect: &memory.Affect{Intensity: "중간", Persistence: "순간"},
			Basis:  &memory.Basis{Via: "경험", Confidence: "높음"}},
	}})
	scope := append(syntheticScope(), memory.ScopedTurn{Source: memory.Source{
		Session: "synthetic", Turn: 3, Dates: map[string]string{"clock": "2028-03-18"},
	}})
	req := DeliveryRequest{Input: "How did Alice feel?", Payload: []TextPrint{{Role: "user"}}, Chars: 1000}
	got := bundleDelivery(t, db, scope, req)
	if len(got.IDs) != 1 || !strings.Contains(got.Block, "Current date: 2028/03/18") ||
		!strings.Contains(got.Block, "feeling moderate brief") || !strings.Contains(got.Block, "confidence high") ||
		strings.ContainsFunc(got.Block, func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) {
		t.Fatalf("expected an English delivery with translated affect and confidence, got %+v", got)
	}
}

// 1.11 Phase 3C (lossless echo): a Korean RP body that calls a person by
// the given name ("서하가") already says who acted, so the roles that repeat
// the full name are left out of the delivery copy; a given name two people
// share is nobody's, and a line written without the delivery's aliases is
// as before.
func TestPhase3CKoreanGivenNameEcho111(t *testing.T) {
	people := []memory.KnownName{
		{ID: "N1", Name: "도서하", Type: "person"},
		{ID: "N2", Name: "윤채린", Type: "person"},
		{ID: "N3", Name: "은열쇠", Type: "object"},
	}
	names := map[string]string{}
	for _, nm := range people {
		names[nm.ID] = nm.Name
	}
	m := memory.KnownMemory{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Body: "서하가 채린에게 은열쇠를 건넸다",
		Roles: &memory.Roles{Actor: []string{"N1"}, Target: []string{"N2"}, Object: []string{"N3"}}}}
	echo := deliveryEchoAliases(memory.Known{Names: people}, nil)
	if got := echo.of("N1"); !slices.Equal(got, []string{"서하"}) {
		t.Fatalf("aliases of 도서하: %v (%v)", got, echo)
	}
	if got := echo.of("n2"); !slices.Equal(got, []string{"채린"}) {
		t.Fatalf("aliases of 윤채린 by a lower-case id: %v", got)
	}
	if len(echo.of("N3")) != 0 {
		t.Fatalf("an object has no given name: %v", echo)
	}
	line := deliveryLineWith(time.Time{}, m, names, echo, "", nil, false)
	if line != "- (T1) event 서하가 채린에게 은열쇠를 건넸다" {
		t.Fatalf("echoed roles kept: %q", line)
	}
	if old := deliveryLineOn(time.Time{}, m, names, "", nil); !strings.Contains(old, "actor 도서하") || !strings.Contains(old, "target 윤채린") || strings.Contains(old, "object") {
		t.Fatalf("a line without aliases changed: %q", old)
	}
	// a subject and a view's owner by the given name
	fact := memory.KnownMemory{ID: "M2", Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "서하는 기사단 소속이다"}}
	if got := deliveryLineWith(time.Time{}, fact, names, echo, "", nil, false); got != "- (T1) fact 서하는 기사단 소속이다" {
		t.Fatalf("subject by the given name: %q", got)
	}
	view := memory.KnownMemory{ID: "M3", Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N2", Body: "채린은 서하를 믿는다"}}
	if got := deliveryLineWith(time.Time{}, view, names, echo, "", nil, false); got != "- (T1) view 채린은 서하를 믿는다" {
		t.Fatalf("owner by the given name: %q", got)
	}
	// another person with the same given name: "서하" is not one person
	clash := append(slices.Clone(people), memory.KnownName{ID: "N4", Name: "이서하", Type: "person"})
	echo = deliveryEchoAliases(memory.Known{Names: clash}, nil)
	if len(echo.of("N1")) != 0 || len(echo.of("N4")) != 0 || !slices.Equal(echo.of("N2"), []string{"채린"}) {
		t.Fatalf("shared given name: %v", echo)
	}
	line = deliveryLineWith(time.Time{}, m, names, echo, "", nil, false)
	if !strings.Contains(line, "actor 도서하") || strings.Contains(line, "target") {
		t.Fatalf("an ambiguous given name dropped a role: %q", line)
	}
	// an entity called by the given name itself, unrelated: no alias either
	echo = deliveryEchoAliases(memory.Known{Names: append(slices.Clone(people), memory.KnownName{ID: "N5", Name: "서하", Type: "place"})}, nil)
	if len(echo.of("N1")) != 0 {
		t.Fatalf("an entity named 서하 left 도서하 the alias: %v", echo)
	}
}

// A registered alias is an echo alias only when it is a part of the name
// any reader takes for the same person, and only a relation that is no
// secret.
func TestPhase3CRegisteredAliasEcho111(t *testing.T) {
	people := []memory.KnownName{
		{ID: "N1", Name: "Caroline Smith", Type: "person"},
		{ID: "N2", Name: "Caroline", Type: "person"},
		{ID: "N3", Name: "Sunny", Type: "person"},
		{ID: "N4", Name: "도서하", Type: "person"},
		{ID: "N5", Name: "서하", Type: "person"},
	}
	k := memory.Known{Names: people, Relations: []memory.KnownRelation{
		{ID: "R1", Name: "N2", SameAs: "N1", How: "alias"},
		{ID: "R2", Name: "N3", SameAs: "N1", How: "alias"},
		{ID: "R3", Name: "N5", SameAs: "N4", How: "true_name"},
	}}
	echo := deliveryEchoAliases(k, nil)
	if !slices.Equal(echo.of("N1"), []string{"Caroline"}) || !slices.Equal(echo.of("N4"), []string{"서하"}) {
		t.Fatalf("derivable aliases: %v", echo)
	}
	if slices.Contains(echo.of("N1"), "Sunny") {
		t.Fatal("a nickname no reader can tie to the name became an echo alias")
	}
	if echo = deliveryEchoAliases(k, map[string]bool{"R1": true}); slices.Contains(echo.of("N1"), "Caroline") {
		t.Fatalf("a secret alias became an echo alias: %v", echo)
	}
	// "Caroline" stands for two people: nobody's alias
	k.Names = append(k.Names, memory.KnownName{ID: "N6", Name: "Caroline Jones", Type: "person"})
	if echo = deliveryEchoAliases(k, nil); len(echo.of("N1")) != 0 {
		t.Fatalf("an ambiguous alias: %v", echo)
	}
}

// A view's owner the body opens with is left out also when its subject is
// another record (the subject DocText does not write): "view/emotion
// Caroline: Caroline feels ..." said the owner twice.
func TestPhase3CViewOwnerOverRecordSubject111(t *testing.T) {
	names := map[string]string{"N1": "Caroline", "N2": "Melanie"}
	for _, about := range []string{"M12", "M12.1", ""} {
		m := memory.KnownMemory{ID: "M20", Turn: 3, Memory: memory.Memory{Kind: "view", Aspect: "emotion", Owner: "N1", About: about, Body: "Caroline feels uneasy about the trip"}}
		if got := deliveryLine(m, names, "", nil); got != "- (T3) view/emotion Caroline feels uneasy about the trip" {
			t.Fatalf("about %q: %q", about, got)
		}
	}
	// a named subject stands between the owner and the body: the owner stays
	m := memory.KnownMemory{ID: "M21", Turn: 3, Memory: memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "Caroline trusts her"}}
	if got := deliveryLine(m, names, "", nil); !strings.Contains(got, "view Caroline: Melanie Caroline trusts her") {
		t.Fatalf("owner before a named subject: %q", got)
	}
}

// The default outcome and a view's plain first-hand basis are not written
// (1.11, both languages); every other outcome and basis is.
func TestPhase3CDefaultOutcomeAndBasis111(t *testing.T) {
	event := func(outcome string) memory.KnownMemory {
		return memory.KnownMemory{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Body: "the door opened", Outcome: outcome}}
	}
	for _, o := range []string{"success", " Success ", "성공"} {
		if got := deliveryLine(event(o), nil, "", nil); got != "- (T1) event the door opened" {
			t.Fatalf("outcome %q: %q", o, got)
		}
	}
	for _, o := range []string{"failed", "partial", "attempt", "실패", "부분"} {
		if got := deliveryLine(event(o), nil, "", nil); !strings.HasSuffix(got, " outcome "+o) {
			t.Fatalf("outcome %q dropped: %q", o, got)
		}
	}
	view := func(b memory.Basis) memory.KnownMemory {
		return memory.KnownMemory{ID: "M2", Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N1", Body: "가람은 문이 열렸다고 믿는다", Basis: &b}}
	}
	names := map[string]string{"N1": "가람", "N2": "다온"}
	for _, english := range []bool{false, true} {
		if got := deliveryLineOn(time.Time{}, view(memory.Basis{Via: "경험"}), names, "", nil, english); strings.Contains(got, "basis") {
			t.Fatalf("english=%v: plain experience written: %q", english, got)
		}
		for _, tc := range []struct {
			b     memory.Basis
			basis string
		}{
			{memory.Basis{Via: "경험", From: "N2"}, ""},
			{memory.Basis{Via: "경험", Confidence: "확실"}, ""},
			{memory.Basis{Via: "경험"}, "based on B1"},
			{memory.Basis{Via: "추론"}, ""},
			{memory.Basis{Via: "소문"}, ""},
			{memory.Basis{Via: "전언"}, ""},
		} {
			if got := deliveryLineOn(time.Time{}, view(tc.b), names, tc.basis, nil, english); !strings.Contains(got, " | basis ") {
				t.Fatalf("english=%v %+v %q: basis dropped: %q", english, tc.b, tc.basis, got)
			}
		}
	}
	// a fact's basis is not a view's default
	fact := memory.KnownMemory{ID: "M3", Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N2", Body: "the gate is shut", Basis: &memory.Basis{Via: "경험"}}}
	if got := deliveryLine(fact, names, "", nil); !strings.HasSuffix(got, " | basis 경험") {
		t.Fatalf("a fact's basis: %q", got)
	}
}

// Adding an awareness row takes away the same person's opposite
// row also when it is kept under a name the user merged into theirs.
func TestPhase3CMergedAliasOppositeRow111(t *testing.T) {
	db := testDB(t)
	const chat = "chat:p3c-merge"
	const job = int64(77)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// N9 was merged into N1 by the user; N8 is another person
	if _, err := tx.Exec(`INSERT INTO name_relations (session_key,job_id,name_ref,same_as,how,q) VALUES (?,?,?,?,'user_alias','')`, chat, job, "N9", "N1"); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"N9", "N1", "N8"} {
		if _, err := tx.Exec(`INSERT INTO awareness (session_key,job_id,target,kind,who,part,q) VALUES (?,?,?,?,?,'','')`, chat, job, "M5", "unaware", who); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := samePersonIDs(tx, "N1"); err != nil || !slices.Equal(got, []string{"N1", "N9"}) {
		t.Fatalf("same person of N1: %v %v", got, err)
	}
	if got, err := samePersonIDs(tx, "N9"); err != nil || !slices.Equal(got, []string{"N9", "N1"}) {
		t.Fatalf("same person of N9: %v %v", got, err)
	}
	if err := setAwarenessRow(tx, chat, job, AwarenessOp{Op: "add", Target: "M5", Kind: "knows", PersonID: "N1"}); err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{}
	q, err := tx.Query(`SELECT kind, who FROM awareness WHERE session_key=? AND job_id=? AND target='M5'`, chat, job)
	if err != nil {
		t.Fatal(err)
	}
	for q.Next() {
		var kind, who string
		if err := q.Scan(&kind, &who); err != nil {
			t.Fatal(err)
		}
		rows[kind+" "+who] = true
	}
	q.Close()
	if len(rows) != 2 || !rows["knows N1"] || !rows["unaware N8"] {
		t.Fatalf("rows after the edit: %v, want knows N1 and unaware N8", rows)
	}
}
