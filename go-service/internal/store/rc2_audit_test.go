package store

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestWave0RC6OpenSnapshotStillExcludesUnconfirmedLatestTurn(t *testing.T) {
	db := testDB(t)
	const chat = "chat:rc6-snapshot"
	confirmed := detailFixtureTurn(1, "confirmed")
	latest := detailFixtureTurn(2, "unconfirmed")
	latest.Confirmed = false
	s := lifecycle.Restore(chat, []*lifecycle.Turn{confirmed, latest}, nil)
	detailSaveSession(t, db, s)
	_, confirmedItems := detailSave(t, db, memory.SourceOf(chat, confirmed), `{"memories":[{"id":"m1","kind":"fact","body":"confirmed memory"}]}`)
	_, latestItems := detailSave(t, db, memory.SourceOf(chat, latest), `{"memories":[{"id":"m1","kind":"fact","body":"unconfirmed memory"}]}`)

	snap, err := db.OpenSnapshot(t.Context(), chat, Through(latest.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	known, err := snap.Known()
	if err != nil {
		t.Fatal(err)
	}
	want := confirmedItems.Memories[0].ID
	if len(known.Memories) != 1 || known.Memories[0].ID != want {
		t.Fatalf("snapshot memories = %+v, want only confirmed memory %s and exclude %s", known.Memories, want, latestItems.Memories[0].ID)
	}
}

func TestWave1RC2PastSlotDoesNotExposePriorValue(t *testing.T) {
	for _, mode := range []string{"secret", "muted"} {
		t.Run(mode, func(t *testing.T) {
			const slot = "지금/위치"
			mems := []memory.Memory{
				{Kind: "event", Body: "First move", Effects: []memory.Effect{{About: "N1", Slot: slot, Value: "Vault"}}},
				{Kind: "event", Body: "Second move", Effects: []memory.Effect{{About: "N1", Slot: slot, Before: "Vault", Delta: "from Vault", Value: "Hall"}}},
				{Kind: "event", Body: "Third move", Effects: []memory.Effect{{About: "N1", Slot: slot, Before: "Hall", Value: "Gate"}}},
			}
			holds := map[int64]string{2: HoldPin}
			if mode == "secret" {
				mems[0].HideFrom = memory.Who{"Visitor"}
			} else {
				holds[1] = HoldMute
			}
			db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2, 3}, holds: holds})
			req := syntheticRequest()
			req.Input += " 대상 위치"
			req.Query, req.Secret = nil, 0
			scope := ledgerScope(3)
			d := bundleDelivery(t, db, scope, req)
			i := slices.Index(d.IDs, "M2")
			if i < 0 || !strings.Contains(d.WholeLine(i), "그때 위치") ||
				!strings.Contains(d.WholeLine(i), "Hall") || !strings.Contains(d.PDFBlock, "Gate") {
				t.Fatalf("missing public historical/current effects: %v %s", d.IDs, d.Block)
			}
			for _, value := range []string{d.Block, d.WholeLine(i), strings.Join(d.Ledger, "\n")} {
				if strings.Contains(value, "Vault") {
					t.Fatalf("prior value leaked: %s", value)
				}
			}

			// Force the second event into the supplementary ledger path.
			holds = map[int64]string{}
			mems[1].Body = strings.Repeat("A long description of the move. ", 20)
			if mode == "muted" {
				holds[1] = HoldMute
			}
			db = fixtureDB(t, &contrastFixture{memories: mems[:2], jobs: []int64{1, 2}, holds: holds})
			req.Chars = 160
			d = bundleDelivery(t, db, scope[:2], req)
			if !slices.ContainsFunc(d.Trace, func(row TraceRow) bool { return row.ID == "M2" && row.Result == "over_ceiling" }) ||
				strings.Contains(d.Block+"\n"+strings.Join(d.Ledger, "\n"), "Vault") {
				t.Fatalf("over-ceiling ledger leaked or fixture was not exercised: %s %+v", d.Block, d.Trace)
			}
		})
	}
}

func TestWave3RC2PriorValueRequiresItsOwnRoleAccess(t *testing.T) {
	prior := ledgerEvent("M1", 1, "Stored balance", memory.Effect{About: "N1", Slot: "balance", Value: "EMBER42"})
	current := ledgerEvent("M2", 2, "Updated balance", memory.Effect{About: "N1", Slot: "balance", Before: "EMBER42", Value: "NEW43"})
	k := memory.Known{
		Memories: []memory.KnownMemory{prior, current},
		Names:    []memory.KnownName{{ID: "N1", Name: "Player", Type: "person"}, {ID: "N2", Name: "Guard", Type: "person"}},
		Awareness: []memory.KnownAwareness{hiddenFrom("M1", "N2", 1), hiddenFrom("M2", "N2", 2),
			{Target: "M2", Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "N1", Via: "direct", Extent: "whole"}}},
	}
	e := NewAwarenessEvaluator(k, nil)
	p, _ := e.evaluate(&current, AwarenessPlacement{})
	role := NewSpoilerRole(e, []string{"N1"})
	if !e.beforeAllowed(&current, current.Effects[0], p) || !role.Allows(current.ID) || role.Allows(prior.ID) {
		t.Fatal("fixture must allow the matching delivery audience and deny the role the prior value")
	}
	got, redacted := role.projectPriorEffects(current.ID, current.Effects)
	if !redacted || len(got) != 1 || got[0].Before != "" || got[0].Value != "NEW43" {
		t.Fatalf("role projection: %+v", got)
	}
}

func TestWave3RC3PriorValueSubjectAndSlot(t *testing.T) {
	for _, tc := range []struct {
		name, priorAbout, about, slot, secret, before, delta string
		redacted                                             bool
	}{
		{"before in another slot", "N1", "N1", "position", "EMBER42 VALUE", "old emBer42\t value (legacy)", "some movement", true},
		{"delta in another slot", "N1", "N1", "position", "EMBER42 VALUE", "some prior position", "from EMBER42  VALUE", true},
		{"delta only in same slot", "N1", "N1", "balance", "EMBER42 VALUE", "", "from EMBER42  VALUE", true},
		{"same slot with no literal match", "N1", "N1", "balance", "EMBER42 VALUE", "an old amount", "fell", true},
		{"same slot with different case", "N1", "N1", " Balance ", "1", "an old amount", "fell", true},
		{"subjectless same slot", "", "", "balance", "1", "an old amount", "fell", true},
		{"subjectless prior in another slot", "", "N1", "position", "EMBER42", "(EMBER42)", "", true},
		{"different subject", "N1", "N2", "balance", "EMBER42 VALUE", "EMBER42 value", "", false},
		{"different slot without matching text", "N1", "N1", "position", "EMBER42 VALUE", "a different value", "moved", false},
		{"unicode letter and digit neighbors", "N1", "N1", "position", "EMBER42", "한EMBER42", "EMBER42٢", false},
		{"bounded match after unbounded match", "N1", "N1", "position", "EMBER42", "한EMBER42 (EMBER42)", "", true},
		{"four rune literal", "N1", "N1", "position", "가나다라", "(가나다라)", "", true},
		{"three rune literal", "N1", "N1", "position", "가나다", "(가나다)", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prior := ledgerEvent("M1", 1, "Stored balance", memory.Effect{About: tc.priorAbout, Slot: "balance", Value: tc.secret})
			current := ledgerEvent("M2", 2, "Updated state", memory.Effect{
				About: tc.about, Slot: tc.slot, Before: tc.before, Delta: tc.delta, Value: "updated",
			})
			e := NewAwarenessEvaluator(memory.Known{
				Memories:  []memory.KnownMemory{prior, current},
				Names:     []memory.KnownName{{ID: "N1", Name: "Mina", Type: "person"}, {ID: "N2", Name: "Player", Type: "person"}},
				Awareness: []memory.KnownAwareness{hiddenFrom("M1", "N2", 1)},
			}, nil)
			role := NewSpoilerRole(e, []string{"N2"})
			audience, _ := e.evaluate(&current, AwarenessPlacement{})
			if allowed := e.beforeAllowed(&current, current.Effects[0], audience); allowed == tc.redacted {
				t.Fatalf("ordinary delivery allowed the prior fields: %t, want %t", allowed, !tc.redacted)
			}
			got, redacted := role.projectPriorEffects(current.ID, current.Effects)
			wantBefore, wantDelta := tc.before, tc.delta
			if tc.redacted {
				wantBefore, wantDelta = "", ""
			}
			if redacted != tc.redacted || got[0].Before != wantBefore || got[0].Delta != wantDelta || got[0].Value != "updated" {
				t.Fatalf("role projection: %+v, redacted %t", got, redacted)
			}
		})
	}
}

func TestWave3RC6CompositeSubjectEquivalentPriorMasked(t *testing.T) {
	for _, tc := range []struct {
		name, priorAbout, about, slot, value, before string
	}{
		{"comma same slot paraphrase", "N1+N3", "N1,N3", "balance", "EMBER42 VALUE", "a previously recorded amount"},
		{"reordered cross slot", "N1+N3", "N3+N1", "position", "EMBER42 VALUE", "from EMBER42 VALUE"},
		{"spaced same slot short literal", "N1+N3", "N1 + N3", " Balance ", "1", "from 1"},
		{"alias same slot paraphrase", "N1+N3", "N4,N3", "balance", "EMBER42 VALUE", "a previously recorded amount"},
		{"composite to member", "N1+N3", "N1", "position", "EMBER42 VALUE", "from EMBER42 VALUE"},
		{"member to composite", "N1", "N3+N1", "position", "EMBER42 VALUE", "from EMBER42 VALUE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prior := memory.Effect{About: tc.priorAbout, Slot: "balance", Value: tc.value}
			current := memory.Effect{About: tc.about, Slot: tc.slot, Before: tc.before, Value: "PUBLIC43"}
			assertRC6PriorProjection(t, prior, current, true)
		})
	}
}

func TestWave3RC6KoreanParticleCrossSlotPriorMasked(t *testing.T) {
	for _, tc := range []struct {
		value, before, delta string
		masked               bool
	}{
		{value: "EMBER42 VALUE", before: "EMBER42 VALUE에서 이동", masked: true},
		{value: "EMBER42 VALUE", before: "old position", delta: "EMBER42 VALUE로부터 변경", masked: true},
		{value: "EMBER42 VALUE", before: "旧EMBER42 VALUE에서 이동", masked: true},
		{value: "동쪽 금고 열쇠", before: "동쪽 금고 열쇠를 버림", masked: true},
		{value: "gold", before: "marigold"},
		{value: "1", before: "Platform 12"},
	} {
		t.Run(tc.before+tc.delta, func(t *testing.T) {
			prior := memory.Effect{About: "N1", Slot: "balance", Value: tc.value}
			current := memory.Effect{About: "N1", Slot: "position", Before: tc.before, Delta: tc.delta, Value: "PUBLIC43"}
			assertRC6PriorProjection(t, prior, current, tc.masked)
		})
	}
}

func assertRC6PriorProjection(t *testing.T, prior, current memory.Effect, masked bool) {
	t.Helper()
	const body = "Public position changed."
	hidden := hiddenFrom("M1", "N2", 1)
	relations := []memory.KnownRelation{{ID: "R1", Name: "N4", SameAs: "N1", How: "alias", Turn: 1}}
	memories := []memory.KnownMemory{
		ledgerEvent("M1", 1, "Stored balance.", prior),
		ledgerEvent("M2", 2, body, current),
	}
	memories[0].HideFrom = memory.Who{"N2"}
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{memories[0].Memory, memories[1].Memory},
			jobs:     []int64{1, 2}, holds: map[int64]string{2: HoldPin},
		}},
		cast: []string{"Observer", "Guard", "Alias"}, relations: relations,
	})
	d := bundleDelivery(t, db, ledgerScope(2), DeliveryRequest{Input: body, Chars: 2000})
	line := d.WholeLine(slices.Index(d.IDs, "M2"))
	for _, rendered := range []string{d.PDFBlock, line} {
		if !strings.Contains(rendered, current.Value) || strings.Contains(rendered, current.Before) == masked ||
			(current.Delta != "" && strings.Contains(rendered, current.Delta) == masked) {
			t.Fatalf("delivery should preserve the current value (masked %t): %q", masked, rendered)
		}
	}
	e := NewAwarenessEvaluator(memory.Known{
		Memories: memories, Awareness: []memory.KnownAwareness{hidden}, Relations: relations,
		Names: []memory.KnownName{{ID: "N1", Name: "Mina"}, {ID: "N2", Name: "Observer"},
			{ID: "N3", Name: "Guard"}, {ID: "N4", Name: "Alias"}},
	}, nil)
	role := NewSpoilerRole(e, []string{"N2"})
	want := current
	if masked {
		want.Before, want.Delta = "", ""
	}
	view, visible, redacted := role.ProjectMemoryView(ListedMemory{ID: "M2", Body: body, Effects: []memory.Effect{current}})
	if !visible || redacted != masked || len(view.Effects) != 1 || view.Effects[0].Before != want.Before ||
		view.Effects[0].Delta != want.Delta || view.Effects[0].Value != want.Value || role.RedactsPriorValues("M2") != masked {
		t.Fatalf("player_refs memory or trace projection (masked %t): %+v", masked, view)
	}
}

func TestWave1RC6NoTruncationAboveFortyRunes(t *testing.T) {
	for _, text := range []string{
		"Telecommunications-infrastructure collapsed",
		"Telecommunicationsinfrastructure collapsed．",
		"Telecommunicationsinfrastructure collapsed",
		strings.Repeat("x", 41),
	} {
		if got := clipRunes(text); got != "" {
			t.Errorf("clipRunes(%q) = %q, want omission", text, got)
		}
	}
	exact := strings.Repeat("가", 40)
	if got := clipRunes("\t" + exact + "\n"); got != exact {
		t.Errorf("clipRunes at 40 runes = %q, want %q", got, exact)
	}
}

func TestWave3RC6VisibleBaselineDoesNotAuthorizeShortHiddenValue(t *testing.T) {
	const slot = "position"
	prior := ledgerEvent("M1", 1, "Hidden destination", memory.Effect{About: "N1", Slot: slot, Value: "1"})
	visible := ledgerEvent("M2", 2, "Public destination", memory.Effect{About: "N1", Slot: slot, Value: "Platform 12"})
	current := ledgerEvent("M3", 3, "Destination changed", memory.Effect{About: "N1", Slot: slot, Before: "Platform 12", Value: "Platform 24"})
	e := NewAwarenessEvaluator(memory.Known{
		Memories:  []memory.KnownMemory{prior, visible, current},
		Awareness: []memory.KnownAwareness{hiddenFrom("M1", "observer", 1)},
	}, nil)
	if !e.beforeAllowed(&current, current.Effects[0], RecordProtection{}) {
		t.Fatal("the visible baseline should ground Platform 12")
	}
	leak := current.Effects[0]
	leak.Delta = "from platform 1"
	if e.beforeAllowed(&current, leak, RecordProtection{}) {
		t.Fatal("the visible baseline should not authorize the hidden value in Delta")
	}
}

func TestWave3RC7VisibleBaselineAndNumericPunctuation(t *testing.T) {
	for _, tc := range []struct {
		name, hidden, before, value, delta string
		masked                             bool
	}{
		{"prose delta", "700만 원", "450만 원", "410만 원", "기존 비밀 잔액 칠백만 원에서 변경", true},
		{"numeric delta", "700만 원", "450만 원", "410만 원", "-40만 원", false},
		{"wrong delta magnitude", "150", "100", "170", "+20", true},
		{"exact delta magnitude", "150", "100", "170", "+70", false},
		{"grouped digits", "1", "1,200", "1,201", "", false},
		{"fractional digits", "1", "1.50", "1.60", "", false},
		{"digit after decimal", "1", "0.1", "0.2", "", false},
		{"equal short literal", "1", "1", "2", "", true},
		{"short literal with suffix", "1", "1 (old)", "2", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const body = "Public balance changed."
			mems := []memory.KnownMemory{
				ledgerEvent("M1", 1, "Hidden balance.", memory.Effect{About: "N1", Slot: "balance", Value: tc.hidden}),
				ledgerEvent("M2", 2, "Public balance.", memory.Effect{About: "N1", Slot: "balance", Value: tc.before}),
				ledgerEvent("M3", 3, body, memory.Effect{About: "N1", Slot: "balance", Before: tc.before, Value: tc.value, Delta: tc.delta}),
			}
			mems[0].HideFrom = memory.Who{"N2"}
			db := castFixtureDB(t, castConnector{
				contrastConnector: contrastConnector{&contrastFixture{
					memories: []memory.Memory{mems[0].Memory, mems[1].Memory, mems[2].Memory},
					jobs:     []int64{1, 2, 3}, holds: map[int64]string{3: HoldPin},
				}},
				cast: []string{"Viewer"},
			})
			d := bundleDelivery(t, db, ledgerScope(3), DeliveryRequest{Input: body, Chars: 2000})
			line := d.WholeLine(slices.Index(d.IDs, "M3"))
			if !strings.Contains(line, tc.value) || strings.Contains(line, tc.before+" -> ") == tc.masked ||
				tc.delta != "" && strings.Contains(line, tc.delta) == tc.masked {
				t.Fatalf("delivery (masked %t): %q", tc.masked, line)
			}
			e := NewAwarenessEvaluator(memory.Known{
				Memories: mems, Names: []memory.KnownName{{ID: "N1", Name: "Owner"}, {ID: "N2", Name: "Viewer"}},
				Awareness: []memory.KnownAwareness{hiddenFrom("M1", "N2", 1)},
			}, nil)
			role := NewSpoilerRole(e, []string{"N2"})
			effects, masked := role.projectPriorEffects("M3", mems[2].Effects)
			want := mems[2].Effects[0]
			if tc.masked {
				want = withoutPriorEffect(want)
			}
			if masked != tc.masked || effects[0].Before != want.Before || effects[0].Delta != want.Delta || effects[0].Value != want.Value {
				t.Fatalf("role projection (masked %t): %+v", masked, effects[0])
			}
		})
	}
}

func TestWave3RC7LegacyFactSubjectCase(t *testing.T) {
	for _, subjects := range [][2]string{{"n1", "N1"}, {"n1+n3", "N1,N3"}} {
		for _, slot := range []string{"balance", "position"} {
			t.Run(subjects[0]+"/"+slot, func(t *testing.T) {
				const value = "EMBER42 VALUE"
				const body = "Public position changed."
				before := value
				if slot == "balance" {
					before = "a previously recorded amount"
				}
				prior := memory.KnownMemory{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{
					Kind: "fact", About: subjects[0], Slot: "balance", Body: value,
					Awareness: memory.Awareness{HideFrom: memory.Who{"N2"}},
				}}
				current := ledgerEvent("M2", 2, body, memory.Effect{About: subjects[1], Slot: slot, Before: before, Value: "PUBLIC43"})
				db := castFixtureDB(t, castConnector{
					contrastConnector: contrastConnector{&contrastFixture{
						memories: []memory.Memory{prior.Memory, current.Memory}, jobs: []int64{1, 2}, holds: map[int64]string{2: HoldPin},
					}},
					cast: []string{"Viewer", "Guard"},
				})
				d := bundleDelivery(t, db, ledgerScope(2), DeliveryRequest{Input: body, Chars: 2000})
				line := d.WholeLine(slices.Index(d.IDs, "M2"))
				if strings.Contains(line, before) || !strings.Contains(line, "PUBLIC43") {
					t.Fatalf("delivery exposed the historical field or lost the current value: %q", line)
				}
				e := NewAwarenessEvaluator(memory.Known{
					Memories:  []memory.KnownMemory{prior, current},
					Names:     []memory.KnownName{{ID: "N1", Name: "Mina"}, {ID: "N2", Name: "Viewer"}, {ID: "N3", Name: "Guard"}},
					Awareness: []memory.KnownAwareness{hiddenFrom("M1", "N2", 1)},
				}, nil)
				role := NewSpoilerRole(e, []string{"N2"})
				effects, masked := role.projectPriorEffects("M2", current.Effects)
				if !masked || effects[0].Before != "" || effects[0].Value != "PUBLIC43" {
					t.Fatalf("role projection: %+v", effects[0])
				}
			})
		}
	}
}

func TestWave1RC7SpeakerAndPossessiveRoleEcho(t *testing.T) {
	ko := memory.KnownMemory{Memory: memory.Memory{Kind: "event", Body: "도윤이 떠나자 경비가 암호를 말했다",
		Roles: &memory.Roles{Speaker: memory.Who{"N1"}}}}
	names := map[string]string{"N1": "도윤"}
	if got := deliveryEcholessWith(ko, names, nil); len(got.Roles.Speaker) != 1 {
		t.Fatalf("another subject spoke: %+v", got.Roles)
	}
	ko.Body = "도윤이 “서진은 배신자”라는 소문을 전했다."
	if got := deliveryEcholessWith(ko, names, nil); len(got.Roles.Speaker) != 0 {
		t.Fatalf("the subject in the quoted speech does not replace its speaker: %+v", got.Roles)
	}
	en := memory.KnownMemory{Memory: memory.Memory{Kind: "event", Body: "Mina's portrait was handed to Guard.",
		Roles: &memory.Roles{Actor: memory.Who{"N1"}, Target: memory.Who{"N2"}}}}
	names = map[string]string{"N1": "Mina", "N2": "Guard"}
	if got := deliveryEcholessWith(en, names, nil); len(got.Roles.Actor) != 1 || len(got.Roles.Target) != 1 {
		t.Fatalf("a possessive alone does not establish the actor: %+v", got.Roles)
	}
}

func TestWave1RC6KeepsReversedRolesAndQualifiedSpeech(t *testing.T) {
	names := map[string]string{"N1": "도윤", "N2": "리나", "N3": "은열쇠"}
	m := memory.KnownMemory{Memory: memory.Memory{
		Body:  "리나에게 도윤이 은열쇠를 건넸다",
		Roles: &memory.Roles{Actor: memory.Who{"N1"}, Target: memory.Who{"N2"}, Object: memory.Who{"N3"}},
	}}
	got := deliveryEcholessWith(m, names, nil).Roles
	if !slices.Equal(got.Actor, m.Roles.Actor) || !slices.Equal(got.Target, m.Roles.Target) || len(got.Object) != 0 {
		t.Fatalf("reversed actor and target should stay explicit: %+v", got)
	}
	m.Body = "도윤이 문이 열리면 소문을 전했다"
	m.Roles = &memory.Roles{Speaker: memory.Who{"N1"}, Listener: memory.Who{"N2"}}
	got = deliveryEcholessWith(m, names, nil).Roles
	if !slices.Equal(got.Speaker, m.Roles.Speaker) || !slices.Equal(got.Listener, m.Roles.Listener) {
		t.Fatalf("qualified speech should keep both roles: %+v", got)
	}
}

func TestWave1RC4LongPropositionNeverClippedMidSentence(t *testing.T) {
	const prior = "Mina may leave through the eastern gate solely under armed escort"
	for _, text := range []string{
		prior,
		"Telecommunications infrastructure collapsed.",
		"Telecommunications infrastructure collapsed",
		"Telecommunicationsinfrastructure collapsed.",
	} {
		if got := clipRunes(text); got != "" {
			t.Errorf("clipped %q to %q", text, got)
		}
	}
	d, _, _ := formerlyChat(t, prior, "", "The gate policy changed.", "", 2000, 4000)
	if strings.Contains(d.Block, "formerly T5:") || !strings.Contains(d.Block, "The gate policy changed.") {
		t.Fatalf("formerly quoted the proposition or lost the current fact: %s", d.Block)
	}
	for _, value := range []string{"Guarded exit", prior} {
		change := ledgerEvent("M1", 10, "Updated gate policy", memory.Effect{About: "N1", Slot: "policy", Before: "Closed", Value: value})
		entries := ledgerOf(memory.Known{Memories: []memory.KnownMemory{change}}, 50, "", nil)
		if value == prior && len(entries) != 0 || value != prior && (len(entries) != 1 || !strings.Contains(entries[0].line(false, nil), value)) {
			t.Fatalf("ledger for %q: %+v", value, entries)
		}
	}
}

func TestWave1RC2ConditionalSupplementAndSpeaker(t *testing.T) {
	prior := "출입 권한을 받으면 복도와 정원을 지나 동쪽 출입구를 나갈 수 있는 것으로 기록되어 있지만 관리자가 동행할 때만 가능하다"
	if strings.Index(string([]rune(prior)[:formerlyRunes]), "관리자가") >= 0 || clipRunes(prior) != "" {
		t.Fatalf("conditional permission was shortened: %q", clipRunes(prior))
	}
	d, _, _ := formerlyChat(t, prior, "", "출입 절차가 변경됨", "", 2000, 4000)
	if strings.Contains(d.Block, "formerly T5:") {
		t.Fatalf("conditional predecessor was quoted: %s", d.Block)
	}
	change := ledgerChange{m: &memory.KnownMemory{}, value: prior}
	if change.canSummarize() {
		t.Fatal("ledger accepted a condition beyond the clipping limit")
	}
	conditional := memory.KnownMemory{Memory: memory.Memory{
		Kind: "event", Body: "Mina can leave if the guard says so",
		Roles: &memory.Roles{Speaker: memory.Who{"N1"}},
	}}
	names := map[string]string{"N1": "Mina"}
	if got := deliveryEcholessWith(conditional, names, nil); got.Roles == nil || !slices.Equal(got.Roles.Speaker, memory.Who{"N1"}) {
		t.Fatalf("guard's speech removed Mina's speaker role: %+v", got.Roles)
	}
	conditional.Body = "Mina says the gate is open."
	if got := deliveryEcholessWith(conditional, names, nil); got.Roles != nil && len(got.Roles.Speaker) != 0 {
		t.Fatalf("direct speaker echo was retained: %+v", got.Roles)
	}
}

func TestWave1RC3RestrictiveSuffixNotTruncated(t *testing.T) {
	const prior = "Mina may leave through the eastern gate after receiving written approval"
	d, _, _ := formerlyChat(t, prior, "", "The gate policy changed.", "", 2000, 4000)
	if strings.Contains(d.Block, "Mina may leave through the eastern gate…") ||
		strings.Contains(d.Block, "formerly") && !strings.Contains(d.Block, prior) {
		t.Fatalf("formerly lost the approval restriction: %s", d.Block)
	}
	for _, restriction := range []string{
		"after speaking to Mina", "before sundown", "until sunrise", "without a key",
		"once Mina arrives", "while Mina leads", "when Mina nods", "upon signing",
		"provided Mina agrees", "pending review", "subject to review", "requiring a key",
		"requires a key", "must bring a key", "need a key", "needs a key",
		"with written approval", "with permission", "with consent", "unless it rains",
		"except on Monday", "only on Monday", "but stay nearby", "however briefly",
		"though it may rain", "although it may rain", "if Mina agrees",
		"입장 후 이동", "일몰 전 이동", "일몰까지 이동", "열쇠 없이 이동", "겨울일 때 이동",
		"문이 열리면 이동", "한 사람만 이동", "필요한 경우 이동", "단, 이동", "다만 사전 고지",
		"미성년자 제외", "관리자 허가", "관리자 승인", "관리자 동의", "동행 조건",
		"열쇠 필수", "반드시 동행", "무단입장 금지", "야간입장 불가",
	} {
		value := "Mina may leave through the eastern gate " + restriction
		if clipped := clipRunes(value); clipped != "" && clipped != value {
			t.Errorf("clipped %q to %q", value, clipped)
		}
		c := ledgerChange{m: &memory.KnownMemory{}, fact: true, value: value}
		if c.canSummarize() && c.shown() != value {
			t.Errorf("ledger would summarize %q as %q", value, c.shown())
		}
	}
}

func TestWave1RC2ConfirmedDedupRecountsDateGroup(t *testing.T) {
	const date = "4월 21일"
	parent := &memory.KnownMemory{ID: "M1", Memory: memory.Memory{Kind: "event"}}
	a := memory.KnownMemory{ID: "M2", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", At: parent.ID, About: "N1", Body: "중복 사실"}}
	duplicate := a
	duplicate.ID = "M3"
	b := a
	b.ID, b.Body = "M4", "독립 사실"
	byID := map[string]*memory.KnownMemory{parent.ID: parent, a.ID: &a, duplicate.ID: &duplicate, b.ID: &b}
	var lines []string
	var records []renderedRecord
	var out Delivery
	dates := dateGrouping{}
	for _, m := range []*memory.KnownMemory{&a, &duplicate, &b} {
		line := deliveryDatePrefix(m.Turn, date) + m.Body
		charge := lineSize(line) - dates.discount(date)
		dates.add(date)
		lines, records = append(lines, line), append(records, renderedRecord{memory: m, dateHdr: date, charge: charge})
		out.IDs = append(out.IDs, m.ID)
		out.Chars += charge
	}
	req := DeliveryRequest{Chars: out.Chars}
	lines, records = mergeConfirmedDelivery(&out, lines, records, byID, nil, nil)
	if !slices.Equal(out.IDs, []string{a.ID, b.ID}) {
		t.Fatalf("confirmed duplicate survived: %v", out.IDs)
	}
	dated := []datedLine{{date, 1}, {date, 1}}
	group := dateGroupedLines(lines, make([]boundaryLabel, 2), []int{0, 1}, dated)
	exact := utf8.RuneCountInString(strings.Join(group, "\n") + "\n")
	if out.Chars != exact || out.Chars != records[0].charge+records[1].charge {
		t.Fatalf("group %q costs %d runes, counted %d: %+v", group, exact, out.Chars, records)
	}
	// A supplemental line consumes exactly the newly available room.
	if size := req.Chars - exact - 1; size > 0 {
		extra := strings.Repeat("나", size)
		if extraCharge := lineSize(extra); out.Chars+extraCharge <= req.Chars {
			group = append(group, extra)
			out.Chars += extraCharge
		}
	}
	if written := utf8.RuneCountInString(strings.Join(group, "\n") + "\n"); written != out.Chars || written != req.Chars {
		t.Fatalf("tight ceiling %d: wrote %d runes, charged %d", req.Chars, written, out.Chars)
	}
}

func TestWave2RC2BranchParentRevisionDiffersFromChild(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	wave2SetPropsEnabled(t, db, true)
	parent, pt := wave2PropFixture(t, db, "chat:rc2-parent", 7)
	child, ct := wave2PropFixture(t, db, "chat:rc2-child", 23)
	pr := pt.Responses[0]
	pr.Revisions[0].Data = "The old reply"
	pr.Revisions = append(pr.Revisions, lifecycle.Revision{Seq: 2, GenerationID: pr.Gen, Data: wave2PropText})
	detailSaveSession(t, db, parent)
	frozen := memory.SourceOf(parent.Key, pt)
	job, _ := detailSave(t, db, frozen, wave2PropOutput)
	child.BranchOf = [2]string{parent.Key, pr.Key}
	wire, err := json.Marshal(frozen)
	if err != nil {
		t.Fatal(err)
	}
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{ct.ID: {
		Own: memory.WholeSourceOf(child.Key, ct).Key(), Source: string(wire),
	}})
	detailSaveSession(t, db, child)
	rows, err := db.PropTurnRows(ctx, child.Key, ct.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(row PropTurnRow) bool { return row.RowRole == "assistant" && row.RowKey == ct.Responses[0].Key })
	if i < 0 || !rows[i].Inherited || rows[i].JobID != job.ID || rows[i].SourceKey != frozen.Key() {
		t.Fatalf("frozen parent source missing: %+v", rows)
	}
	loc := wave2PropDraft(parent, pt, job, "assistant", "rune")
	loc.ChatID, loc.TurnID, loc.RowKey, loc.Inherited = child.Key, ct.ID, rows[i].RowKey, true
	sealed, status, err := db.LocateSourceSpan(ctx, child.Key, loc)
	if err != nil || status != SourceAvailable || !strings.HasPrefix(sealed.RevisionID, "1:") {
		t.Fatalf("child locator: %+v %s %v", sealed, status, err)
	}
	prop := wave2MakeProp(t, db, loc, "Copied reply", "", "", false)
	if prop.Locator != sealed {
		t.Fatalf("create sealed a different source: %+v != %+v", prop.Locator, sealed)
	}
	check := func(want SourceLocatorStatus, text string) {
		t.Helper()
		got, err := db.ResolveSourceLocator(ctx, child.Key, sealed)
		if err != nil || got != (SourceLocatorResult{Status: want, Text: text}) {
			t.Fatalf("resolve: %+v %v, want %s %q", got, err, want, text)
		}
	}
	check(SourceAvailable, "😀글")
	cr := ct.Responses[0]
	cr.Revisions = append(cr.Revisions, lifecycle.Revision{Seq: 2, GenerationID: cr.Gen, Data: "한😎글 edited child"})
	detailSaveSession(t, db, child)
	check(SourceRevised, "")
	if _, state, err := db.LocateSourceSpan(ctx, child.Key, loc); err != nil || state == SourceAvailable {
		t.Fatalf("edited child still accepted the frozen anchor: %s %v", state, err)
	}
	cr.State = lifecycle.Replaced
	detailSaveSession(t, db, child)
	check(SourceRerolled, "")
}
