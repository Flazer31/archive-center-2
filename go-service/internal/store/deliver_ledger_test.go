package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func ledgerEvent(id string, turn int, body string, effects ...memory.Effect) memory.KnownMemory {
	return memory.KnownMemory{ID: id, Turn: turn, Job: int64(turn), Memory: memory.Memory{Kind: "event", Body: body, Effects: effects}}
}

func hiddenFrom(target, who string, turn int) memory.KnownAwareness {
	return memory.KnownAwareness{Target: target, Kind: "hide_from", Turn: turn, Knows: memory.Knows{Who: who}}
}

// ledgerOf reads the ledger of a chat in which 세아 is called. Turns from cut
// (a scope place) on are in the request, whose text is shown.
func ledgerOf(k memory.Known, cut int, shown string, holds map[string]string) []ledgerEntry {
	if len(k.Names) == 0 {
		k.Names = []memory.KnownName{{ID: "N1", Name: "세아", Type: "person"}, {ID: "N2", Name: "지우", Type: "person"}, {ID: "N3", Name: "민재", Type: "person"}}
	}
	place, names := map[int64]int{}, map[string]string{}
	for _, m := range k.Memories {
		place[m.Job] = m.Turn - 1
	}
	for _, nm := range k.Names {
		names[nm.ID] = nm.Name
	}
	bodies := deliveryBasisBodies(k, memory.StandingTargets(k), holds)
	book, nameProtection, _, _ := deliveryAwarenessBook(k, names, func(ref string) string { return bodies[ref] })
	sup := memory.Superseded(k)
	replaced := supersededForAudience(k, replacedValues{sup: sup}, book, func(m *memory.KnownMemory) RecordProtection {
		p, _ := recordProtectionWithNames(m, book, nameProtection, AwarenessPlacement{})
		return p
	})
	anchors := sceneAnchors{resolve: func(id string, _ int) string { return id }, called: map[string]bool{"N1": true}, said: []string{shown}}
	return changeLedger(ledgerSource{
		k: k, place: place, cut: cut, n: 100, shown: []string{shown}, sup: sup, publicSup: replaced.line(nil, false).sup, holds: holds,
		anchors: anchors, publicAnchors: anchors, publicWhoKey: book.whoKey,
		book: book, names: names, nameProtection: nameProtection,
	})
}

func TestChangeLedgerNumericThousandsBoundary(t *testing.T) {
	for _, tc := range []struct {
		text, before string
		want         bool
	}{
		{"balance, 420", "420", true},
		{"1,420", "420", false},
		{"잔액 12,500원", "12", false},
		{"잔액 12, 내일", "12", true},
		{"420 만 원", "420만 원", true},
		{"1,420", "1", false},
		{"잔액 12,500원", "잔액 12", false},
		{"잔액 12, 내일", "잔액 12", true},
		{"balance -$410", "$410", false},
		{"balance +$410", "$410", false},
		{"balance - $410", "$410", true},
		{"balance −$410", "$410", false},
		{"balance －$410", "$410", false},
		{"balance ＋$410", "$410", false},
		{"balance − $410", "$410", true},
		{"balance $0.410", "410", false},
		{"balance $410.50", "$410", false},
		{"balance 410.5", "410", false},
		{"잔액 $410. 5일 뒤 정산", "$410", true},
		{"잔액 $410.", "$410", true},
		{"잔액 $410.다음 주 정산", "$410", true},
		{"balance -410", "-410", true},
	} {
		source := ledgerSource{shown: []string{tc.text}}
		if got := source.shows(tc.before); got != tc.want {
			t.Errorf("shows %q in %q = %t, want %t", tc.before, tc.text, got, tc.want)
		}
	}
}

func TestChangeLedgerText(t *testing.T) {
	fee := func(id string, turn int, before, value, delta string, was ...string) memory.KnownMemory {
		return ledgerEvent(id, turn, "고료를 정했다", memory.Effect{About: "N1", Slot: "고료", Before: before, Value: value, Delta: delta, Was: was})
	}
	first := fee("M1", 10, "", "420만 원", "")
	for _, tc := range []struct {
		name  string
		cut   int
		shown string
		mems  []memory.KnownMemory
		want  string
	}{
		{"value and delta", 50, "", []memory.KnownMemory{first, fee("M2", 12, "", "380만 원", "-40만 원", "M1.1")},
			"- (T12) 세아 고료: 380만 원 (formerly T10: 420만 원; -40만 원)"},
		{"its own earlier value", 50, "", []memory.KnownMemory{fee("M2", 12, "420만 원", "380만 원", "")},
			"- (T12) 세아 고료: 380만 원 (formerly: 420만 원)"},
		{"only a delta: no total is made up", 50, "", []memory.KnownMemory{first, fee("M2", 12, "", "", "-40만 원", "M1.1")},
			"- (T12) 세아 고료: -40만 원 (총액 미상; formerly T10: 420만 원)"},
		{"nothing changed", 50, "", []memory.KnownMemory{first}, ""},
		{"stated again", 50, "", []memory.KnownMemory{first, fee("M2", 12, "", "420만 원", "", "M1.1")}, ""},
		{"the change is in the request", 11, "사십만 원을 깎았다", []memory.KnownMemory{first, fee("M2", 12, "", "", "-40만 원", "M1.1")},
			"- (T10) 세아 고료: 420만 원 [T10 이후 변화: -40만 원, 최근 대화]"},
		{"the request does not say the new value", 11, "사십만 원을 깎았다", []memory.KnownMemory{first, fee("M2", 12, "", "380만 원", "-40만 원", "M1.1")},
			"- (T10) 세아 고료: 420만 원 [T10 이후 변화: 380만 원 (-40만 원), 최근 대화]"},
		{"the request says the new value", 11, "이제 380만원이다", []memory.KnownMemory{first, fee("M2", 12, "", "380만 원", "-40만 원", "M1.1")}, ""},
		{"a longer number is not the value", 11, "총 1,380만 원이다", []memory.KnownMemory{first, fee("M2", 12, "", "380만 원", "", "M1.1")},
			"- (T10) 세아 고료: 420만 원 [T10 이후 변화: 380만 원, 최근 대화]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ledgerOf(memory.Known{Memories: tc.mems}, tc.cut, tc.shown, nil)
			line := ""
			if len(got) == 1 {
				line = got[0].line(false, nil)
			}
			if len(got) > 1 || line != tc.want || len(got) == 1 && got[0].secret {
				t.Fatalf("got %+v\nwant %q", got, tc.want)
			}
		})
	}
}

// Only a subject of the scene has a line, and an older value never stands in
// for a latest one that cannot be shown.
func TestChangeLedgerEligibility(t *testing.T) {
	first := ledgerEvent("M1", 10, "정했다", memory.Effect{About: "N1", Slot: "고료", Value: "420만 원"})
	second := ledgerEvent("M2", 12, "바꿨다", memory.Effect{About: "N1", Slot: "고료", Value: "380만 원", Was: memory.Refs{"M1.1"}})
	fact := memory.KnownMemory{ID: "M3", Turn: 13, Job: 13, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "고료", Body: "고료는 350만 원이다", Was: memory.Refs{"M2.1"}}}
	other := first
	other.Effects = []memory.Effect{{About: "N2", Slot: "고료", Before: "1", Value: "2"}}
	plan := second
	plan.Scope = "계획"
	for name, got := range map[string][]ledgerEntry{
		"latest stated by a fact":  ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, second, fact}}, 50, "", nil),
		"latest muted":             ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, second}}, 50, "", map[string]string{"M2": HoldMute}),
		"a person not in the call": ledgerOf(memory.Known{Memories: []memory.KnownMemory{other}}, 50, "", nil),
		"a value of a plan":        ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, plan}}, 50, "", nil),
	} {
		if len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	got := ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, second}}, 50, "", map[string]string{"M1": HoldMute})
	if len(got) != 0 {
		t.Errorf("a muted earlier value was quoted: %+v", got)
	}
}

// One protected change makes the whole entry secret, and a value only reaches
// a line of its own audience.
func TestChangeLedgerSecrecy(t *testing.T) {
	first := ledgerEvent("M1", 10, "정했다", memory.Effect{About: "N1", Slot: "고료", Value: "420만 원"})
	second := ledgerEvent("M2", 12, "바꿨다", memory.Effect{About: "N1", Slot: "고료", Before: "420만 원", Value: "380만 원", Delta: "-40만 원", Was: memory.Refs{"M1.1"}})
	for _, tc := range []struct {
		name     string
		cut      int
		aware    []memory.KnownAwareness
		want     int
		formerly bool
	}{
		{"latest secret", 50, []memory.KnownAwareness{hiddenFrom("M2", "N2", 12)}, 1, false},
		{"latest value secret", 50, []memory.KnownAwareness{hiddenFrom("M2.1", "N2", 12)}, 1, false},
		{"both of one audience", 50, []memory.KnownAwareness{hiddenFrom("M1", "N2", 10), hiddenFrom("M2", "N2", 12)}, 1, true},
		{"kept from different people", 50, []memory.KnownAwareness{hiddenFrom("M1", "N2", 10), hiddenFrom("M2", "N3", 12)}, 1, false},
		{"a secret change in the request, a public value before it", 11, []memory.KnownAwareness{hiddenFrom("M2", "N2", 12)}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, second}, Awareness: tc.aware}, tc.cut, "", nil)
			if len(got) != tc.want {
				t.Fatalf("entries: %+v", got)
			}
			for _, e := range got {
				line := e.line(false, map[string]string{"N2": "지우", "N3": "민재"})
				if !e.secret || !strings.Contains(line, "hide from") {
					t.Errorf("not kept as secret: %q", line)
				}
				if strings.Contains(line, "420만 원") != tc.formerly {
					t.Errorf("earlier value: %q", line)
				}
			}
		})
	}
	// A replacement carries the awareness of the earlier value it names.
	got := ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, second}, Awareness: []memory.KnownAwareness{hiddenFrom("M1", "N2", 10)}}, 50, "", nil)
	for _, e := range got {
		if !e.secret {
			t.Errorf("a public running value over a secret one: %+v", e)
		}
	}

	third := ledgerEvent("M3", 13, "인출했다", memory.Effect{About: "N1", Slot: "고료", Value: "290만 원", Was: memory.Refs{"M2.1"}})
	public := ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, second}}, 50, "고료", nil)
	withSecret := ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, second, third}, Awareness: []memory.KnownAwareness{hiddenFrom("M3", "N2", 13)}}, 50, "고료", nil)
	if len(public) != 1 || len(withSecret) != 2 || withSecret[0].latest != "M3" || !withSecret[0].secret ||
		withSecret[1].secret || withSecret[1].line(false, nil) != public[0].line(false, nil) {
		t.Fatalf("public ledger %+v, with a protected change %+v", public, withSecret)
	}
	if line := withSecret[0].line(false, map[string]string{"N2": "지우"}); !strings.Contains(line, "290만 원") || !strings.Contains(line, "hide from: 지우") {
		t.Fatalf("protected ledger lost its value or audience: %s", line)
	}
}

func TestLedgerWanted(t *testing.T) {
	e := ledgerEntry{latest: "M2", base: "M1"}
	said, bridge := e, e
	said.mentioned, bridge.bridge = true, true
	none := map[string]bool{}
	for _, tc := range []struct {
		name      string
		entry     ledgerEntry
		delivered map[string]bool
		result    string
		kept      map[string]bool
		chosen    bool
		want      bool
	}{
		{"its record is delivered", said, map[string]bool{"M2": true}, "taken", none, false, false},
		{"unmentioned record did not fit", e, none, "over_ceiling", none, false, false},
		{"mentioned record did not fit", said, none, "over_ceiling", none, false, true},
		{"the contrast took it", said, none, "contrast_removed", none, false, false},
		{"a chosen set left it out", said, none, "not_chosen", none, true, false},
		{"never considered", e, none, "", none, false, false},
		{"never considered but named", said, none, "", none, false, true},
		{"named, with a chosen set", said, none, "", none, true, false},
		{"bridge", bridge, none, "", none, false, true},
		{"bridge from a delivered value", bridge, map[string]bool{"M1": true}, "", none, false, false},
		{"bridge from an event without its values", bridge, map[string]bool{"M1": true}, "", map[string]bool{"M1": true}, false, true},
	} {
		results := map[string]string{}
		if tc.result != "" {
			results["M2"] = tc.result
		}
		var only map[string]bool
		if tc.chosen {
			only = none
		}
		if got := tc.entry.wanted(tc.delivered, results, tc.kept, only, nil); got != tc.want {
			t.Errorf("%s: %t", tc.name, got)
		}
	}
}

func TestDeliverBridgeLedgerHonorsOnly(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "fact", About: "N1", Slot: "고료", Scene: "S1", Body: "420만 원"},
		{Kind: "event", Scene: "S1", Body: "돈을 보냈다", Effects: []memory.Effect{{About: "N1", Slot: "고료", Delta: "-40만 이체", Was: memory.Refs{"M1"}}}},
	}
	scope := ledgerScope(2)
	for _, tc := range []struct {
		name         string
		only         map[string]bool
		pinned, want bool
	}{
		{"unrestricted", nil, false, true},
		{"only the recent change", map[string]bool{"M2": true}, false, false},
		{"chosen baseline", map[string]bool{"M1": true}, false, true},
		{"pinned baseline", map[string]bool{}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &contrastFixture{memories: mems, jobs: []int64{1, 2}}
			if tc.pinned {
				f.holds = map[int64]string{1: HoldPin}
			}
			request := DeliveryRequest{Input: "대상, 고료는?", Payload: printsOf(scope[1].Source), Chars: 2000, Only: tc.only}
			out := bundleDelivery(t, fixtureDB(t, f), scope, request)
			if out.Window != 1 || len(out.SecretLedger) != 0 || len(out.Ledger) > 1 || (len(out.Ledger) == 1) != tc.want {
				t.Fatalf("window %d, ledger %v, secret ledger %v; want bridge %t", out.Window, out.Ledger, out.SecretLedger, tc.want)
			}
			if tc.want && !strings.Contains(out.Ledger[0], "420만 원 [T1 이후 변화: -40만 이체, 최근 대화]") {
				t.Fatalf("unexpected bridge: %q", out.Ledger)
			}
		})
	}
}

func TestDeliverBridgeLedgerExplicitWas(t *testing.T) {
	for _, tc := range []struct {
		name      string
		effectWas memory.Refs
		recordWas memory.Refs
	}{
		{name: "effect replacement", effectWas: memory.Refs{"M1.1"}},
		{name: "extra effect reference", effectWas: memory.Refs{"M1.1", "M40"}},
		{name: "extra record reference", recordWas: memory.Refs{"M1.1", "M40"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := ledgerEvent("M1", 1, "정했다", memory.Effect{About: "N1", Slot: "고료", Value: "450만 원"})
			latest := ledgerEvent("M2", 2, "송금했다", memory.Effect{About: "N1", Slot: "고료", Value: "410만 원", Delta: "-40만 원", Was: tc.effectWas})
			latest.Was = tc.recordWas
			entries := ledgerOf(memory.Known{Memories: []memory.KnownMemory{first, latest}}, 1, "송금했다.", nil)
			if len(entries) != 1 || !entries[0].bridge || entries[0].missingResult {
				t.Fatalf("want one ordinary bridge, got %+v", entries)
			}
			e := entries[0]
			r := deliveryRendering{contrasted: true, removed: func(id string) bool { return id == first.ID }}
			if !e.wanted(nil, nil, nil, nil, nil) ||
				e.wanted(nil, map[string]string{first.ID: "contrast_removed"}, nil, nil, nil) ||
				r.ledgerWanted(e, DeliveryRequest{}, nil, nil, nil) {
				t.Fatalf("only the contrast should suppress the bridge: %+v", e)
			}
		})
	}
}

func TestNonBridgeLedgerHonorsOnly(t *testing.T) {
	e := ledgerEntry{latest: "M2", base: "M1", mentioned: true}
	results := map[string]string{"M2": "over_ceiling"}
	if e.wanted(nil, results, nil, map[string]bool{"M1": true}, nil) {
		t.Fatal("a chosen baseline does not allow its unchosen latest change")
	}
	if !e.wanted(nil, results, nil, map[string]bool{"M2": true}, nil) {
		t.Fatal("the chosen latest change can use the ledger when its record does not fit")
	}
}

func TestInheritPins(t *testing.T) {
	fact := func(id string, turn int, was ...string) memory.KnownMemory {
		return memory.KnownMemory{ID: id, Turn: turn, Job: int64(turn), Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "거처", Body: "거처 " + id, Was: was}}
	}
	chain := []memory.KnownMemory{fact("M1", 1), fact("M2", 2, "M1"), fact("M3", 3, "M2")}
	for _, tc := range []struct {
		name  string
		aware []memory.KnownAwareness
		mute  string
		cut   int
		want  bool
	}{
		{"along the chain", nil, "", 9, true},
		{"one audience", []memory.KnownAwareness{hiddenFrom("M1", "N2", 1), hiddenFrom("M2", "N2", 2), hiddenFrom("M3", "N2", 3)}, "", 9, true},
		{"the replacement is secret", []memory.KnownAwareness{hiddenFrom("M3", "N2", 3)}, "", 9, false},
		{"the replacement is muted", nil, "M3", 9, false},
		{"a mute on the way", nil, "M2", 9, false},
		{"the request holds the replacement", nil, "", 2, false},
	} {
		k := memory.Known{Names: []memory.KnownName{{ID: "N1", Name: "세아", Type: "person"}, {ID: "N2", Name: "지우", Type: "person"}}, Memories: chain, Awareness: tc.aware}
		holds := map[string]string{"M1": HoldPin}
		if tc.mute != "" {
			holds[tc.mute] = HoldMute
		}
		book := NewAwarenessBook(k)
		replaced := pinReplacements(k, book, nil)
		inheritPins(k, map[int64]int{1: 0, 2: 1, 3: 2}, tc.cut, memory.Superseded(k), holds, book, nil, replaced)
		if got := holds["M3"] == HoldPin; got != tc.want {
			t.Errorf("%s: %v", tc.name, holds)
		}
		if tc.mute != "" && holds[tc.mute] != HoldMute {
			t.Errorf("%s: the mute was lost: %v", tc.name, holds)
		}
	}
}

func TestInheritPinsKeepsPublicSuccessor(t *testing.T) {
	k := memory.Known{
		Memories: []memory.KnownMemory{
			ledgerEvent("M1", 1, "Old plans"),
			ledgerEvent("M2", 2, "Public plans"),
			ledgerEvent("M3", 3, "Private plans"),
		},
		Awareness: []memory.KnownAwareness{hiddenFrom("M3", "visitor", 3)},
	}
	k.Memories[1].Was, k.Memories[2].Was = memory.Refs{"M1"}, memory.Refs{"M1"}
	holds := map[string]string{"M1": HoldPin}
	book := NewAwarenessBook(k)
	replaced := pinReplacements(k, book, nil)
	inheritPins(k, map[int64]int{1: 0, 2: 1, 3: 2}, 3, memory.Superseded(k), holds, book, nil, replaced)
	if holds["M2"] != HoldPin || holds["M3"] != "" {
		t.Fatalf("public pin did not follow its public successor: %v", holds)
	}
}

func TestInheritPinsSecretSameAsDoesNotMovePublicPin(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "Ara", Type: "person"}, {ID: "N2", Name: "Mina", Type: "person"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "Original plan"}},
			{ID: "M2", Job: 2, Turn: 2, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "Revised plan", Was: memory.Refs{"M1"}}},
			{ID: "M3", Job: 3, Turn: 3, Memory: memory.Memory{Kind: "fact", About: "N2", Body: "Another plan", Was: memory.Refs{"M1"}}},
		},
		Relations: []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N1", Turn: 3}},
		Awareness: []memory.KnownAwareness{hiddenFrom("R1", "visitor", 3)},
	}
	book := NewAwarenessBook(k)
	if !slices.Contains(book.wasIDs(&k.Memories[2]), "M1") {
		t.Fatal("the full projection must allow Mina's was edge for this fixture")
	}
	replaced := pinReplacements(k, book, nil)
	holds := map[string]string{"M1": HoldPin}
	inheritPins(k, map[int64]int{1: 0, 2: 1, 3: 2}, 3, replaced.whole(), holds, book, nil, replaced)
	if holds["M2"] != HoldPin || holds["M3"] != "" {
		t.Fatalf("public pin must follow Ara's successor: %v", holds)
	}
}

func TestInheritPinsConcealedSameAsKeepsPublicEdge(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "fact", About: "N1", Body: "Original plan"},
		{Kind: "fact", About: "N2", Body: "Revised plan", Was: memory.Refs{"M1"}},
	}
	scope := ledgerScope(2)
	req := DeliveryRequest{Input: "What is the plan?", Chars: 3000}
	fixture := castConnector{
		contrastConnector: contrastConnector{&contrastFixture{memories: mems, jobs: []int64{1, 2}, holds: map[int64]string{1: HoldPin}}},
		cast:              []string{"Courier", "Mina"},
		nameTypes:         map[string]string{"Courier": ""},
	}
	assertPin := func(d Delivery) {
		t.Helper()
		if !slices.ContainsFunc(d.Trace, func(row TraceRow) bool {
			return row.ID == "M2" && row.Hold == HoldPin && row.Result == "taken" && !row.Secret
		}) || !strings.Contains(d.PDFBlock, "Revised plan") || slices.Contains(d.IDs, "M1") {
			t.Fatalf("pin did not follow the public successor: block %q, trace %+v", d.PDFBlock, d.Trace)
		}
	}
	before := bundleDelivery(t, castFixtureDB(t, fixture), scope, req)
	assertPin(before)

	fixture.relations = []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 2}}
	fixture.nameAwareness = []memory.KnownAwareness{hiddenFrom("R1", "visitor", 2)}
	db := castFixtureDB(t, fixture)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	if !memory.OtherPeopleWas(k)["M2"]["M1"] {
		t.Fatal("fixture must reject the edge when the full projection reads the concealed identity")
	}
	after := bundleDelivery(t, db, scope, req)
	assertPin(after)
	if after.PDFBlock != before.PDFBlock {
		t.Fatalf("concealed identity changed the public block: before %q, after %q", before.PDFBlock, after.PDFBlock)
	}
}

func TestInheritPinsConcealedSameAsKeepsRetainedEdge(t *testing.T) {
	scope := ledgerScope(2)
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", About: "N1", Body: "Original plan"},
				{Kind: "fact", About: "N2", Body: "Revised plan", Was: memory.Refs{"M1"}},
			},
			jobs:  []int64{1, 2},
			holds: map[int64]string{1: HoldPin},
		}},
		cast:      []string{"Courier", "Mina"},
		nameTypes: map[string]string{"Courier": ""},
		relations: []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 2}},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("M1", "guard", 1), hiddenFrom("M2", "guard", 2), hiddenFrom("R1", "visitor", 2),
		},
	})
	k, place, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	book := NewAwarenessBook(k)
	replaced := pinReplacements(k, book, nil)
	guard := replaced.line([]string{"guard"}, true)
	if replaced.all.sup["M1"] || !guard.sup["M1"] || guard.invalidWas["M2"]["M1"] {
		t.Fatal("fixture must replace M1 only when the concealed relation is absent")
	}
	if !replaced.whole()["M1"] {
		t.Error("whole delivery still considers M1 current")
	}
	holds := map[string]string{"M1": HoldPin}
	inheritPins(k, place, 2, replaced.all.sup, holds, book, nil, replaced)
	if holds["M2"] != HoldPin {
		t.Errorf("retained successor did not inherit the pin: %v", holds)
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{Input: "What is the plan?", Chars: 3000, Secret: 3000})
	if !slices.ContainsFunc(d.Trace, func(row TraceRow) bool {
		return row.ID == "M2" && row.Hold == HoldPin && row.Result == "taken" && row.Secret
	}) || !strings.Contains(d.RetainedBlock, "Revised plan") || slices.Contains(d.IDs, "M1") {
		t.Fatalf("expected only the retained successor as pinned: public %q, retained %q, trace %+v", d.PDFBlock, d.RetainedBlock, d.Trace)
	}
}

func TestProtectWasIgnoresConcealedSameAs(t *testing.T) {
	const revised = "The instructions changed."
	scope := ledgerScope(2)
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", About: "N1", Body: "The original instructions."},
				{Kind: "fact", About: "N2", Body: revised, Scene: "S1", Q: revised, Was: memory.Refs{"M1"}},
			},
			jobs:  []int64{1, 2},
			holds: map[int64]string{2: HoldPin},
		}},
		firstName:     "Mina",
		cast:          []string{"Courier", "Other"},
		nameTypes:     map[string]string{"Courier": ""},
		relations:     []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 2}},
		nameAwareness: []memory.KnownAwareness{hiddenFrom("M1", "guard", 1), hiddenFrom("R1", "visitor", 2)},
	})
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	if full := NewAwarenessBook(k); !full.otherWas["M2"]["M1"] {
		t.Fatal("the full awareness book must reject the cross-person edge")
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{Input: "What are the instructions?", Chars: 3000, Secret: 3000})
	if line := lineWith(d.RetainedBlock, revised); strings.Contains(d.PDFBlock, revised) || !strings.Contains(line, "hide from: guard") {
		t.Fatalf("M2 must inherit the guard boundary: public %q, retained %q", d.PDFBlock, d.RetainedBlock)
	}
	p := indexedScope{jobs: []int64{1, 2}, turn: map[int64]int{1: 1, 2: 2}}
	marks := map[int64][]indexedSceneMark{2: {{id: 1, job: 2, ref: "S1", change: "open", quote: revised}}}
	if scenes := projectScenes(p, marks, k); len(scenes) != 1 || scenes[0].Visibility != "secret" || scenes[0].TitleMemoryID != "M2" {
		t.Fatalf("M2 must only open a retained scene: %+v", scenes)
	}
}

func TestDualBookUnionDoesNotReaddConflictingKnows(t *testing.T) {
	const detail = "The ledger is in the locked drawer."
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", At: "M2", Body: detail, Awareness: memory.Awareness{
					HideFrom: memory.Who{"N2"}, Knows: []memory.Knows{{Who: "N3", Extent: "full"}},
				}},
				{Kind: "event", Body: "The meeting ended.", Awareness: memory.Awareness{
					Knows: []memory.Knows{{Who: "N2", Extent: "full"}},
				}},
			},
			holds: map[int64]string{1: HoldPin},
		}},
		cast:      []string{"N2", "N3", "Raven"},
		relations: []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1}},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("N4", "visitor", 1),
			{Target: "R1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N3", Via: "message from Raven"}},
		},
	})
	scope := ledgerScope(1)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	book, _, _, _ := deliveryAwarenessBook(k, awarenessNames(k), nil)
	if book.full == nil || book.whoKey("N2") == book.whoKey("N3") || book.full.whoKey("N2") != book.full.whoKey("N3") {
		t.Fatal("fixture must split the concealed alias in the delivery book")
	}
	parentKnows := func(a memory.KnownAwareness) bool {
		return a.Kind == "knows" && a.Target == "M2" && a.Who == "N2"
	}
	if !slices.ContainsFunc(book.full.RecordAwarenessRows("M1"), parentKnows) || slices.ContainsFunc(book.RecordAwarenessRows("M1"), parentKnows) {
		t.Fatal("fixture must inherit N2's knowledge of the parent event only in the full book")
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{
		Input: "Where is the ledger?", Chars: 3000, Secret: 3000, Only: map[string]bool{"M1": true},
	})
	line := lineWith(d.RetainedBlock, detail)
	if !d.SecretIDs["M1"] || !strings.Contains(line, "hide from: N2") || !strings.Contains(line, "knows: N3") || strings.Contains(line, "knows: N2") {
		t.Fatalf("M1 must retain N2's boundary and N3's knowledge: %q", d.RetainedBlock)
	}
}

func TestDualBookUnionDropsConflictingKnowsFromFilteredBook(t *testing.T) {
	const detail = "The ledger was moved to the locked drawer."
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "view", Owner: "N3", About: "N4", At: "M2", Body: detail},
				{Kind: "event", Body: "The meeting ended.", Awareness: memory.Awareness{
					Knows: []memory.Knows{{Who: "N4", Extent: "full"}, {Who: "N5", Extent: "full"}},
				}},
				{Kind: "fact", About: "N2", Body: "The relocation was private.", Awareness: memory.Awareness{
					HideFrom: memory.Who{"N4"},
				}},
			},
			holds: map[int64]string{1: HoldPin},
		}},
		cast:      []string{"N2", "N3", "N4", "N5", "Raven"},
		relations: []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1}},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("N6", "visitor", 1),
			{Target: "R1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N3", Via: "message from Raven"}},
		},
	})
	scope := ledgerScope(1)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	book, _, _, _ := deliveryAwarenessBook(k, awarenessNames(k), nil)
	if book.full == nil || book.whoKey("N2") == book.whoKey("N3") || book.full.whoKey("N2") != book.full.whoKey("N3") {
		t.Fatal("fixture must split the concealed alias in the delivery book")
	}
	placement := AwarenessPlacement{Pinned: true}
	conflicting := func(a memory.KnownAwareness) bool {
		return a.Kind == "knows" && a.Target == "M2" && a.Who == "N4"
	}
	boundary := func(a memory.KnownAwareness) bool {
		return a.Kind == "hide_from" && a.Target == "M1" && a.Who == "N4"
	}
	filtered := book.resolveRecordAwareness("M1", placement)
	if book.secret["M2"] || !slices.ContainsFunc(filtered.rows, conflicting) || !slices.ContainsFunc(filtered.beforeWas, conflicting) || book.recordProtection("M1", placement, filtered).Protected() {
		t.Fatalf("filtered book must carry N4's public knowledge without a boundary: %+v", filtered)
	}
	if fullP := book.full.RecordProtection("M1", placement); !slices.ContainsFunc(fullP.Unresolved, boundary) {
		t.Fatalf("full book must supply N4's unresolved boundary through the alias: %+v", fullP)
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{
		Input: "Where is the ledger?", Chars: 3000, Secret: 3000, Only: map[string]bool{"M1": true},
	})
	line := lineWith(d.RetainedBlock, detail)
	if !d.SecretIDs["M1"] || !strings.Contains(line, "hide from: N4") || !strings.Contains(line, "knows: N5") || strings.Contains(line, "knows: N4") {
		t.Fatalf("M1 must retain N4's boundary and only N5's knowledge: %q", d.RetainedBlock)
	}
	_, merged := book.deliveryRecordProtection("M1", placement)
	if slices.ContainsFunc(merged.beforeWas, conflicting) {
		t.Fatalf("N4's conflicting knowledge also survived in beforeWas: %+v", merged.beforeWas)
	}
}

func TestProtectWasKeepsConcealedDisguiseAlias(t *testing.T) {
	const revised = "The instructions changed."
	scope := ledgerScope(2)
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", About: "N1", Body: "The original instructions."},
				{Kind: "fact", About: "N2", Body: revised, Was: memory.Refs{"M1"}},
			},
			jobs:  []int64{1, 2},
			holds: map[int64]string{2: HoldPin},
		}},
		firstName:     "Mina",
		cast:          []string{"Courier"},
		relations:     []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N1", How: "alias", Turn: 2}},
		nameAwareness: []memory.KnownAwareness{hiddenFrom("M1", "guard", 1), hiddenFrom("R1", "visitor", 2)},
	})
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	withoutAlias := k
	withoutAlias.Relations = nil
	if !memory.Superseded(k)["M1"] || !memory.OtherPeopleWas(withoutAlias)["M2"]["M1"] {
		t.Fatal("the full projection must supersede M1 and the filtered projection must reject the cross-person edge")
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{Input: "What are the instructions?", Chars: 3000, Secret: 3000})
	if line := lineWith(d.RetainedBlock, revised); strings.Contains(d.PDFBlock, revised) || !strings.Contains(line, "hide from: guard") {
		t.Fatalf("M2 must inherit the guard boundary: public %q, retained %q", d.PDFBlock, d.RetainedBlock)
	}
}

func TestProtectWasIgnoresResolvedRetainedSameAs(t *testing.T) {
	const revised = "The instructions changed."
	scope := ledgerScope(2)
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", About: "N1", Body: "The original instructions."},
				{Kind: "fact", About: "N2", Body: revised, Was: memory.Refs{"M1"}},
			},
			jobs:  []int64{1, 2},
			holds: map[int64]string{2: HoldPin},
		}},
		firstName: "Mina",
		cast:      []string{"Courier", "Other"},
		nameTypes: map[string]string{"Courier": ""},
		relations: []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 2}},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("M1", "guard", 1), hiddenFrom("R1", "visitor", 2),
			{Target: "R1", Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "visitor", Extent: "full"}},
		},
	})
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	full := NewAwarenessBook(k)
	if p := full.RecordProtection("R1", AwarenessPlacement{}); !p.Retained || p.Protected() || !full.otherWas["M2"]["M1"] {
		t.Fatalf("the full book must keep the resolved relation and reject the cross-person edge: %+v", p)
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{Input: "What are the instructions?", Chars: 3000, Secret: 3000})
	if line := lineWith(d.RetainedBlock, revised); strings.Contains(d.PDFBlock, revised) || !strings.Contains(line, "hide from: guard") {
		t.Fatalf("M2 must inherit the guard boundary: public %q, retained %q", d.PDFBlock, d.RetainedBlock)
	}
}

func pinReplacements(k memory.Known, book *AwarenessBook, names nameProtector) *audienceReplaced {
	all := replacedValues{sup: memory.Superseded(k), invalidWas: book.otherWas, invalidDirectWas: book.invalidDirectWas}
	return supersededForAudience(k, all, book, func(m *memory.KnownMemory) RecordProtection {
		p, _ := recordProtectionWithNames(m, book, names, AwarenessPlacement{})
		return p
	})
}

func TestFormerlyDifferentBoundaryKeepsWholeSupersession(t *testing.T) {
	k := memory.Known{
		Memories: []memory.KnownMemory{
			{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "Original plan"}},
			{ID: "M2", Job: 2, Turn: 2, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "Revised plan", Was: memory.Refs{"M1"}}},
		},
		Awareness: []memory.KnownAwareness{hiddenFrom("M1", "visitor", 1), hiddenFrom("M2", "guard", 2)},
	}
	replaced := pinReplacements(k, NewAwarenessBook(k), nil)
	if !replaced.all.sup["M1"] || replaced.line(replaced.hidden["M1"], true).sup["M1"] {
		t.Fatal("fixture must supersede M1 only in the full projection")
	}
	if !replaced.whole()["M1"] {
		t.Fatal("whole delivery still considers M1 current")
	}
}

func TestInheritPinsSecretSameAsEffectWasDoesNotMovePublicPin(t *testing.T) {
	for _, tc := range []struct {
		name, ref string
		retained  bool
	}{
		{"public effect edge", "M1", false},
		{"public dotted effect edge", "M1.1", false},
		{"retained dotted effect edge", "M1.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{
				Names: []memory.KnownName{{ID: "N1", Name: "Ara", Type: "person"}, {ID: "N2", Name: "Mina", Type: "person"}},
				Memories: []memory.KnownMemory{
					{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "Original plan",
						Effects: []memory.Effect{{About: "N1", Slot: "plan", Value: "original"}}}},
					{ID: "M2", Job: 2, Turn: 2, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "Revised plan", Was: memory.Refs{"M1"}}},
					ledgerEvent("M3", 3, "Another plan", memory.Effect{About: "N2", Slot: "plan", Value: "another", Was: memory.Refs{tc.ref}}),
				},
				Relations: []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N1", Turn: 3}},
				Awareness: []memory.KnownAwareness{hiddenFrom("R1", "visitor", 3)},
			}
			if tc.retained {
				for _, m := range k.Memories {
					k.Awareness = append(k.Awareness, hiddenFrom(m.ID, "guard", m.Turn))
				}
			}
			book := NewAwarenessBook(k)
			if !slices.Contains(book.wasIDs(&k.Memories[2]), "M1") {
				t.Fatal("fixture must allow Mina's effect edge with the full identity relation")
			}
			replaced := pinReplacements(k, book, nil)
			holds := map[string]string{"M1": HoldPin}
			inheritPins(k, map[int64]int{1: 0, 2: 1, 3: 2}, 3, replaced.whole(), holds, book, nil, replaced)
			if holds["M2"] != HoldPin || holds["M3"] != "" {
				t.Fatalf("pin must follow Ara's successor: %v", holds)
			}
		})
	}
}

func TestBlendedQuery(t *testing.T) {
	req := DeliveryRequest{Input: "그거 어떻게 됐어?", Query: []float32{2, 0}, RecentQuery: []float32{0, 5}}
	same := func(name string, r DeliveryRequest) {
		t.Helper()
		if got := blendedQuery(r); !slices.Equal(got, r.Query) {
			t.Errorf("%s: %v", name, got)
		}
	}
	same("off by default", req)
	req.BlendRecent = true
	if got := blendedQuery(req); !slices.Equal(got, []float32{1, 1}) {
		t.Errorf("short input: %v", got)
	}
	long := req
	long.Input = strings.Repeat("가", deicticRunes+1)
	same("long input", long)
	for name, recent := range map[string][]float32{"none": nil, "another size": {1}, "zero": {0, 0}, "opposite": {-3, 0}, "not a number": {float32(math.NaN()), 0}} {
		r := req
		r.RecentQuery = recent
		same(name, r)
	}
}

func TestTouches(t *testing.T) {
	a := sceneAnchors{resolve: func(id string, _ int) string { return id }, called: map[string]bool{"N1": true}}
	e := ledgerEvent("M1", 1, "정했다", memory.Effect{About: "N1", Slot: "고료", Value: "420만 원"})
	if !a.touches(&e, nil) {
		t.Error("an event that set a called person's value was not reached")
	}
	if a.touches(&e, map[string]bool{"M1.1": true}) {
		t.Error("a replaced value still reaches the event")
	}
	seen := memory.KnownMemory{ID: "M2", Memory: memory.Memory{Kind: "event", Body: "문이 닫혔다", SeenBy: memory.Who{"N1"}}}
	if a.touches(&seen, nil) {
		t.Error("having seen an event reached it by the name alone")
	}
	if got := a.entitiesOf(&e); len(got) != 0 {
		t.Errorf("an effect's subject joined the record's own entities: %v", got)
	}
}

func TestPastStates(t *testing.T) {
	m := ledgerEvent("M1", 1, "움직였다",
		memory.Effect{About: "N1", Slot: "지금/위치", Value: "항구"}, memory.Effect{About: "N1", Slot: "지금/위치", Value: "시장"}, memory.Effect{About: "N1", Slot: "지금/몸", Value: "지침"})
	got := pastStates(m, map[string]bool{"M1.1": true, "M1.3": true})
	if got.Effects[0].Slot != "그때 위치" || got.Effects[1].Slot != "지금/위치" || got.Effects[2].Slot != "지금/몸" {
		t.Fatalf("slots: %+v", got.Effects)
	}
	if m.Effects[0].Slot != "지금/위치" {
		t.Fatal("the stored record was changed")
	}
	for now, then := range pastSlots {
		if !strings.HasPrefix(now, "now") && len([]rune(now)) != len([]rune(then)) {
			t.Errorf("%q -> %q changes the length the selection counted", now, then)
		}
	}
}

func TestEffectNotes(t *testing.T) {
	goal := memory.KnownMemory{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N1", Aspect: "goal", Body: "대본을 금요일까지 넘긴다"}}
	closing := memory.Effect{About: "M1", Status: "fulfilled", How: "우편으로 보냈다"}
	event := ledgerEvent("M2", 2, "봉투를 부쳤다", closing, memory.Effect{About: "N1", Slot: "고료", Before: "420만 원", Value: "380만 원", Delta: "-40만 원"},
		memory.Effect{About: "N1", Slot: "HP", Value: "52"})
	names := map[string]string{"N1": "세아", "N2": "지우"}
	notes := func(aware []memory.KnownAwareness, holds map[string]string, carried []memory.KnownAwareness, protected bool) []string {
		k := memory.Known{Names: []memory.KnownName{{ID: "N1", Name: "세아", Type: "person"}, {ID: "N2", Name: "지우", Type: "person"}},
			Memories: []memory.KnownMemory{goal, event}, Awareness: aware}
		r := deliveryRendering{k: k, book: NewAwarenessBook(k), holds: holds, names: names,
			nameProtection: func(*memory.KnownMemory, []memory.KnownAwareness) []memory.KnownAwareness {
				if protected {
					return []memory.KnownAwareness{hiddenFrom("N1", "N2", 1)}
				}
				return nil
			}}
		out, _, _ := r.effectNotes(renderedRecord{memory: &event, carried: carried, replaced: map[string]bool{"M2.3": true}}, nil)
		return out
	}
	want := []string{"끝남: 대본을 금요일까지 넘긴다 (우편으로 보냈다)", "(-40만 원)", "(지난 값)"}
	if got := notes(nil, nil, nil, false); !slices.Equal(got, want) {
		t.Fatalf("notes %q, want %q", got, want)
	}
	secret := []memory.KnownAwareness{hiddenFrom("M1", "N2", 1)}
	for name, got := range map[string][]string{
		"a secret target on a public line": notes(secret, nil, nil, false),
		"a public target on a secret line": notes(nil, nil, []memory.KnownAwareness{hiddenFrom("M2", "N2", 2)}, false),
		"a muted target":                   notes(nil, map[string]string{"M1": HoldMute}, nil, false),
		"a protected name in it":           notes(nil, nil, nil, true),
	} {
		if len(got) != 3 || got[0] != "fulfilled" {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := notes(secret, nil, []memory.KnownAwareness{hiddenFrom("M2", "N2", 2)}, false); got[0] != want[0] {
		t.Errorf("one audience: %q", got)
	}
}

func TestCauseTurns(t *testing.T) {
	line := func(id string, turn int, carried ...memory.KnownAwareness) renderedRecord {
		m := ledgerEvent(id, turn, "일 "+id)
		return renderedRecord{memory: &m, carried: carried}
	}
	links := []memory.KnownLink{
		{ID: "L1", From: "M1", Rel: "causes", To: "M3"}, {ID: "L2", From: "M2", Rel: "condition_of", To: "M3.1"},
		{ID: "L3", From: "M2", Rel: "same_fact", To: "M1"}, {ID: "L4", From: "M9", Rel: "causes", To: "M1"},
	}
	turns := func(secret map[string]bool, aware []memory.KnownAwareness, rows ...renderedRecord) map[int][]int {
		k := memory.Known{Links: links, Awareness: aware}
		book := NewAwarenessBook(k)
		r := deliveryRendering{replaced: pinReplacements(k, book, nil)}
		return r.causeTurns(rows, secret)
	}
	got := turns(nil, nil, line("M1", 5), line("M2", 2), line("M3", 8))
	if len(got) != 1 || !slices.Equal(got[2], []int{2, 5}) {
		t.Fatalf("causes: %v", got)
	}
	hidden := hiddenFrom("M1", "N2", 5)
	if got := turns(map[string]bool{"M1": true}, nil, line("M1", 5, hidden), line("M3", 8)); len(got) != 0 {
		t.Errorf("a secret cause on a public line: %v", got)
	}
	if got := turns(map[string]bool{"M1": true, "M3": true}, nil, line("M1", 5, hidden), line("M3", 8, hiddenFrom("M3", "N3", 8))); len(got) != 0 {
		t.Errorf("a cause kept from somebody else: %v", got)
	}
	if got := turns(nil, []memory.KnownAwareness{hiddenFrom("L1", "N2", 5)}, line("M1", 5), line("M3", 8)); len(got) != 0 {
		t.Errorf("a secret link: %v", got)
	}
	if got := turns(nil, nil, line("M1", 8), line("M3", 8)); len(got) != 0 {
		t.Errorf("two records of one turn: %v", got)
	}
}

// Missing from an event's observers proves nothing; being at another place on
// the same turn does.
func TestAttendanceAbsent(t *testing.T) {
	at := func(id string, turn int, place string, who ...string) memory.KnownMemory {
		m := ledgerEvent(id, turn, "모였다")
		m.Roles = &memory.Roles{Actor: who, Place: []string{place}}
		return m
	}
	names := []memory.KnownName{{ID: "N1", Name: "지우", Type: "person"}, {ID: "N2", Name: "민재", Type: "person"}, {ID: "N3", Name: "세아", Type: "person"},
		{ID: "N4", Name: "Raven", Type: "person"},
		{ID: "P1", Name: "회의실", Type: "place"}, {ID: "P2", Name: "항구", Type: "place"},
		{ID: "P3", Name: "숙소", Type: "place"}, {ID: "P4", Name: "숙소 거실", Type: "place"}, {ID: "P5", Name: "커피숍", Type: "place"}, {ID: "P6", Name: "거실", Type: "place"}}
	meeting, elsewhere := at("M1", 4, "P1", "N1", "N2"), at("M2", 4, "P2", "N3")
	plan, both, nested := elsewhere, elsewhere, elsewhere
	plan.Scope = "계획"
	both.SeenBy = memory.Who{"N1"}
	nested.Roles = &memory.Roles{Actor: []string{"N3"}, Place: []string{"P1"}}
	told := memory.KnownAwareness{Target: "M1", Kind: "knows", Turn: 5, Knows: memory.Knows{Who: "N3", Extent: "부분"}}
	for _, tc := range []struct {
		name  string
		mems  []memory.KnownMemory
		aware []memory.KnownAwareness
		holds map[string]string
		want  string
	}{
		{"elsewhere on that turn", []memory.KnownMemory{meeting, elsewhere}, nil, nil, "세아"},
		{"only not listed", []memory.KnownMemory{meeting}, nil, nil, ""},
		{"elsewhere on another turn", []memory.KnownMemory{meeting, at("M2", 5, "P2", "N3")}, nil, nil, ""},
		{"told some of it", []memory.KnownMemory{meeting, elsewhere}, []memory.KnownAwareness{told}, nil, ""},
		{"the other event is secret", []memory.KnownMemory{meeting, elsewhere}, []memory.KnownAwareness{hiddenFrom("M2", "N1", 4)}, nil, ""},
		{"the other event has a protected actor", []memory.KnownMemory{meeting, at("M2", 4, "P2", "N3", "N4")}, []memory.KnownAwareness{hiddenFrom("N4", "visitor", 4)}, nil, ""},
		{"the other event is muted", []memory.KnownMemory{meeting, elsewhere}, nil, map[string]string{"M2": HoldMute}, ""},
		{"a planned event", []memory.KnownMemory{meeting, plan}, nil, nil, ""},
		{"somebody was at both", []memory.KnownMemory{meeting, both}, nil, nil, ""},
		{"the same place", []memory.KnownMemory{meeting, nested}, nil, nil, ""},
		{"a venue and a room of it", []memory.KnownMemory{at("M1", 4, "P3", "N1", "N2"), at("M2", 4, "P4", "N3")}, nil, nil, ""},
		{"a room and its venue", []memory.KnownMemory{at("M1", 4, "P4", "N1", "N2"), at("M2", 4, "P3", "N3")}, nil, nil, ""},
		{"a room of one venue and another venue", []memory.KnownMemory{at("M1", 4, "P4", "N1", "N2"), at("M2", 4, "P5", "N3")}, nil, nil, "세아"},
		{"a room of no named venue", []memory.KnownMemory{at("M1", 4, "P6", "N1", "N2"), at("M2", 4, "P5", "N3")}, nil, nil, ""},
		{"a room written as text", []memory.KnownMemory{at("M1", 4, "P3", "N1", "N2"), at("M2", 4, "숙소 부엌", "N3")}, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{Names: names, Memories: tc.mems, Awareness: tc.aware}
			shown, kind := map[string]string{}, map[string]string{}
			for _, nm := range names {
				shown[nm.ID], kind[nm.ID] = nm.Name, nm.Type
			}
			anchors := sceneAnchors{resolve: func(id string, _ int) string { return id }, kind: kind, inputs: []string{"N3"}, roster: map[string]bool{"N1": true}}
			book := NewAwarenessBook(k)
			nameProtection := protectedNameLookup(k, book, shown, nil)
			present, absent := newAttendance(k, book, anchors, shown, tc.holds, nameProtection).absent(&k.Memories[0])
			if got := strings.Join(absent, ", "); got != tc.want {
				t.Fatalf("absent %q, want %q", got, tc.want)
			}
			if !slices.Equal(present, []string{"지우", "민재"}) {
				t.Fatalf("present %q", present)
			}
		})
	}
}

func TestPlacesApart(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"숙소", "숙소 거실", false},
		{"작업실", "작업실 안쪽", false},
		{"집", "집거실", false},
		{"The Inn", "inn hallway", false},
		{"숙소 거실", "커피숍", true},
		{"숙소 거실", "숙소 부엌", true},
		{"회의실", "항구", true},
		{"거실", "커피숍", false},
		{"숙소 거실", "부엌", false},
		{"거실", "부엌", true},
		{"부엌", "kitchen", false},
		{"방", "거실", false},
		{"", "항구", false},
	} {
		if placesApart(tc.a, tc.b) != tc.want || placesApart(tc.b, tc.a) != tc.want {
			t.Errorf("%q and %q: want %t", tc.a, tc.b, tc.want)
		}
	}
}

func TestDeliverPlainPositiveAttendance(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		seenBy, told      bool
	}{
		{"positive observers", "세아와 대상은 회의를 떠올렸다", " | 참석: 대상, 지우", true, false},
		{"observer role was stripped", "세아와 대상은 회의를 떠올렸다", " | 참석: 대상", false, false},
		{"the third person was told", "세아와 대상은 회의를 떠올렸다", "", true, true},
		{"no uninvolved person in the scene", "대상과 지우는 회의를 떠올렸다", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := memory.Memory{Kind: "event", Scene: "S1", Body: "대상은 자료를 펼쳤다", Roles: &memory.Roles{Actor: []string{"N1"}}}
			if tc.seenBy {
				m.SeenBy = memory.Who{"N2"}
			}
			if tc.told {
				m.Knows = []memory.Knows{{Who: "N3", Extent: "부분"}}
			}
			f := &contrastFixture{memories: []memory.Memory{m}, jobs: []int64{1}}
			conn := sql.OpenDB(castConnector{contrastConnector: contrastConnector{f}, cast: []string{"지우", "세아"}})
			t.Cleanup(func() { conn.Close() })
			out := bundleDelivery(t, &DB{sql: conn}, ledgerScope(2), DeliveryRequest{Input: tc.input, Chars: 2000})
			if !slices.Contains(out.IDs, "M1") || strings.Contains(out.PDFBlock, "부재") {
				t.Fatalf("public attendance: %q, IDs %v", out.PDFBlock, out.IDs)
			}
			if tc.want == "" && strings.Contains(out.PDFBlock, " | 참석:") || tc.want != "" && !strings.Contains(out.PDFBlock, tc.want) {
				t.Fatalf("want attendance %q in %q", tc.want, out.PDFBlock)
			}
		})
	}
}

// A replaced value reads as replaced only on a line kept from everybody the
// record that replaced it is kept from.
func TestSupersededForAudience(t *testing.T) {
	place := func(id string, turn int, v string) memory.KnownMemory {
		return ledgerEvent(id, turn, "움직였다", memory.Effect{About: "N1", Slot: "지금/위치", Value: v})
	}
	names := []memory.KnownName{{ID: "N1", Name: "세아", Type: "person"}, {ID: "N2", Name: "지우", Type: "person"}, {ID: "N3", Name: "민재", Type: "person"}}
	read := func(k memory.Known) (*audienceReplaced, *AwarenessBook) {
		book := NewAwarenessBook(k)
		return supersededForAudience(k, replacedValues{sup: memory.Superseded(k), kept: memory.KeptEvents(k)}, book, func(m *memory.KnownMemory) RecordProtection {
			return book.RecordProtection(m.ID, AwarenessPlacement{})
		}), book
	}
	first, second := place("M1", 1, "항구"), place("M2", 2, "시장")
	told := memory.KnownAwareness{Target: "M2", Kind: "knows", Turn: 3, Knows: memory.Knows{Who: "N2"}}
	for _, tc := range []struct {
		name  string
		aware []memory.KnownAwareness
		want  bool
	}{
		{"both public", nil, true},
		{"a secret update of a public value", []memory.KnownAwareness{hiddenFrom("M2", "N2", 2)}, false},
		{"a secret update told since", []memory.KnownAwareness{hiddenFrom("M2", "N2", 2), told}, false},
		{"a public update of a secret value", []memory.KnownAwareness{hiddenFrom("M1", "N2", 1)}, true},
		{"one audience", []memory.KnownAwareness{hiddenFrom("M1", "N2", 1), hiddenFrom("M2", "N2", 2)}, true},
		{"an update kept from fewer people", []memory.KnownAwareness{hiddenFrom("M1", "N2", 1), hiddenFrom("M1", "N3", 1), hiddenFrom("M2", "N2", 2)}, true},
		{"an update kept from somebody else", []memory.KnownAwareness{hiddenFrom("M1", "N2", 1), hiddenFrom("M2", "N3", 2)}, false},
	} {
		r, book := read(memory.Known{Names: names, Memories: []memory.KnownMemory{first, second}, Awareness: tc.aware})
		p := book.RecordProtection("M1", AwarenessPlacement{})
		if got := r.line(book.Hidden(p), p.Retained).sup["M1.1"]; got != tc.want {
			t.Errorf("%s: replaced %t", tc.name, got)
		}
	}
	// a public update beside the secret one still counts
	r, _ := read(memory.Known{Names: names, Memories: []memory.KnownMemory{first, second, place("M3", 3, "별장")},
		Awareness: []memory.KnownAwareness{hiddenFrom("M3", "N2", 3)}})
	if sup := r.line(nil, false).sup; !sup["M1.1"] || sup["M2.1"] || !r.all.sup["M2.1"] {
		t.Errorf("a public update and a secret one: %v", sup)
	}
	if sup := r.general(r.whole()); !sup["M1.1"] || sup["M2.1"] {
		t.Errorf("as the general lane reads it: %v", sup)
	}
	// a secret fact does not take a public event's values off its line either
	home := memory.KnownMemory{ID: "M2", Turn: 2, Job: 2, Memory: memory.Memory{Kind: "fact", About: "N1", Slot: "거처", Body: "별장에 산다", Was: memory.Refs{"M1"}}}
	r, _ = read(memory.Known{Names: names, Memories: []memory.KnownMemory{first, home}, Awareness: []memory.KnownAwareness{hiddenFrom("M2", "N2", 2)}})
	if !r.all.kept["M1"] || r.line(nil, false).kept["M1"] {
		t.Errorf("kept events: %v, on a public line %v", r.all.kept, r.line(nil, false).kept)
	}
}

// Two histories with the same public records, one with a secret move and a
// secret withdrawal besides: what is public is the same text.
func TestSupersededForAudienceReusesPublicProjection(t *testing.T) {
	k := memory.Known{
		Memories: []memory.KnownMemory{
			ledgerEvent("M1", 1, "Went to the harbour.", memory.Effect{About: "N1", Slot: "지금/위치", Value: "harbour"}),
			ledgerEvent("M2", 2, "Went to the market.", memory.Effect{About: "N1", Slot: "지금/위치", Value: "market"}),
			ledgerEvent("M3", 3, "Went to the safe house.", memory.Effect{About: "N1", Slot: "지금/위치", Value: "safe house"}),
		},
		Awareness: []memory.KnownAwareness{hiddenFrom("M3", "N2", 3)},
	}
	book := NewAwarenessBook(k)
	r := supersededForAudience(k, replacedValues{sup: memory.Superseded(k)}, book, func(m *memory.KnownMemory) RecordProtection {
		return book.RecordProtection(m.ID, AwarenessPlacement{})
	})
	if !r.hasPublicProjection || len(r.public.Memories) != 2 {
		t.Fatalf("expected a public projection over two records, got %t over %d", r.hasPublicProjection, len(r.public.Memories))
	}
	if fresh := memory.ProjectKnown(r.public, r.publicClosed); !reflect.DeepEqual(r.publicProjection, fresh) {
		t.Fatalf("stored public projection differs from a fresh projection: got %+v, want %+v", r.publicProjection, fresh)
	}
}

func TestDeliverSecretUpdateLeavesPublicBlock(t *testing.T) {
	t.Run("public and protected ledger", func(t *testing.T) {
		change := func(body, value, delta string, was ...string) memory.Memory {
			return memory.Memory{Kind: "event", Scene: "S1", Body: body, Effects: []memory.Effect{
				{About: "N1", Slot: "고료", Value: value, Delta: delta, Was: was},
			}}
		}
		public := []memory.Memory{
			change("계약서를 썼다", "420만 원", ""),
			change(strings.Repeat("긴 협상이 이어졌다. ", 100), "380만 원", "", "M1.1"),
		}
		hidden := change(strings.Repeat("비공개 거래가 이어졌다. ", 100), "290만 원", "-90만 원", "M2.1")
		hidden.HideFrom = memory.Who{"예린"}
		for _, secret := range []int{0, 400} {
			req := DeliveryRequest{Input: "대상 고료", Chars: 400, Secret: secret}
			before := bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: public, jobs: []int64{1, 2}}), ledgerScope(3), req)
			after := bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: append(slices.Clone(public), hidden), jobs: []int64{1, 2, 3}}), ledgerScope(3), req)
			if len(before.Ledger) != 1 || !strings.Contains(before.Ledger[0], "380만 원 (formerly T1: 420만 원)") ||
				before.PDFBlock != after.PDFBlock || !slices.Equal(before.Ledger, after.Ledger) {
				t.Fatalf("secret=%d: baseline %q, public %q, ledgers %v / %v", secret, before.PDFBlock, after.PDFBlock, before.Ledger, after.Ledger)
			}
			if strings.Contains(after.PDFBlock, "290만 원") ||
				(secret > 0) != (len(after.SecretLedger) == 1 && strings.Contains(after.RetainedBlock, "290만 원") && strings.Contains(after.RetainedBlock, "hide from: 예린")) {
				t.Fatalf("secret=%d: protected ledger %q, retained %q", secret, after.SecretLedger, after.RetainedBlock)
			}
			if secret == 0 && (len(after.SecretLedger) != 0 || after.RetainedBlock != "") {
				t.Fatalf("secret=0: protected content reached delivery: %+v", after)
			}
		}
	})
	effect := func(slot, value, delta string, was ...string) []memory.Effect {
		return []memory.Effect{{About: "N1", Slot: slot, Value: value, Delta: delta, Was: was}}
	}
	// S0 is not the open scene: only the values they set reach those events
	for _, scene := range []string{"S1", "S0"} {
		t.Run(scene, func(t *testing.T) {
			public := []memory.Memory{
				{Kind: "event", Scene: "S1", Body: "문이 열렸다"},
				{Kind: "event", Scene: scene, Body: "배에서 내렸다", Effects: effect("지금/위치", "항구", "")},
				{Kind: "event", Scene: scene, Body: "통장을 정리했다", Effects: effect("운영비 통장", "380만 원", "")},
			}
			updates := []memory.Memory{
				{Kind: "event", Scene: scene, Body: "짐을 옮겼다", Effects: effect("지금/위치", "별장", "")},
				{Kind: "event", Scene: scene, Body: "돈을 뺐다", Effects: effect("운영비 통장", "290만 원", "-90만 원", "M3.1")},
			}
			jobs := []int64{1, 1, 2, 3, 3}
			deliver := func(mems []memory.Memory) Delivery {
				req := syntheticRequest()
				req.Query = nil
				return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, jobs: jobs[:len(mems)]}), ledgerScope(3), req)
			}
			publicLines := func(d Delivery) []string {
				var out []string
				for i, id := range d.IDs {
					if !d.SecretIDs[id] {
						out = append(out, d.Lines[i])
					}
				}
				return out
			}
			open := deliver(slices.Concat(public, updates))
			for i := range updates {
				updates[i].HideFrom = memory.Who{"예린"}
			}
			without, with := deliver(public), deliver(slices.Concat(public, updates))
			if with.PDFBlock != without.PDFBlock || !slices.Equal(publicLines(with), publicLines(without)) || with.Chars != without.Chars {
				t.Fatalf("a secret update changed what is public:\n%s\nwithout it:\n%s", with.PDFBlock, without.PDFBlock)
			}
			for _, part := range []string{"지금/위치 -> 항구", "운영비 통장 -> 380만 원"} {
				if !strings.Contains(with.PDFBlock, part) {
					t.Errorf("missing %q:\n%s", part, with.PDFBlock)
				}
			}
			for _, hint := range []string{"그때", "(지난 값)", "별장", "290만 원"} {
				if strings.Contains(with.PDFBlock, hint) {
					t.Errorf("%q in the public block:\n%s", hint, with.PDFBlock)
				}
			}
			if scene != "S1" {
				return
			}
			if !strings.Contains(with.RetainedBlock, "별장") || !strings.Contains(with.RetainedBlock, "290만 원") {
				t.Errorf("fixture: the secret updates were not delivered:\n%s", with.RetainedBlock)
			}
			// the same updates made in the open do date the earlier values
			for _, part := range []string{"그때 위치 -> 항구", "(지난 값)"} {
				if !strings.Contains(open.PDFBlock, part) {
					t.Errorf("missing %q after a public update:\n%s", part, open.PDFBlock)
				}
			}
		})
	}
}

func TestDeliverDeltaDoesNotExposeProtectedName(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:delta-protected-name", "Mina receives her balance")
	u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Mina","type":"person"},{"id":"n2","name":"Raven","type":"person","hide_from":["visitor"]}],
		"scenes":[{"id":"s1","change":"open"}],"memories":[{"id":"m1","kind":"event","scene":"s1","body":"The balance changed.",
		"effects":[{"about":"n1","slot":"balance","value":"90","delta":"-10 to Raven"},{"about":"n1","slot":"fees","value":"5","delta":"+2"}]}]}`)
	got := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "Mina balance fees", Chars: 3000})
	if len(got.Lines) == 0 || !strings.Contains(got.PDFBlock, "90") || !strings.Contains(got.PDFBlock, "+2") {
		t.Fatalf("fixture must deliver the public event and safe delta: %q, %v", got.PDFBlock, got.Lines)
	}
	if strings.Contains(got.PDFBlock+"\n"+strings.Join(got.Lines, "\n"), "Raven") {
		t.Fatalf("protected name escaped in a delta: %q, %v", got.PDFBlock, got.Lines)
	}
}

func TestChangeLedgerProtectedDeltaStaysRetained(t *testing.T) {
	const delta = "-10 to Raven"
	f := &contrastFixture{memories: []memory.Memory{{
		Kind: "event", Scene: "S1", Body: strings.Repeat("The lengthy negotiations continued. ", 40),
		Effects: []memory.Effect{
			{About: "N1", Slot: "balance", Value: "90", Delta: delta},
			{About: "N1", Slot: "fees", Value: "5", Delta: "+2"},
		},
	}}}
	conn := sql.OpenDB(castConnector{
		contrastConnector: contrastConnector{f},
		cast:              []string{"Raven"},
		nameAwareness:     []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
	})
	t.Cleanup(func() { conn.Close() })
	db := &DB{sql: conn}
	for _, secret := range []int{0, 400} {
		t.Run(fmt.Sprintf("secret=%d", secret), func(t *testing.T) {
			req := DeliveryRequest{Input: "대상 balance fees", Chars: 400, Secret: secret}
			got := bundleDelivery(t, db, ledgerScope(1), req)
			if !slices.ContainsFunc(got.Trace, func(row TraceRow) bool {
				return row.ID == "M1" && row.Result == "over_ceiling" && !row.Secret
			}) {
				t.Fatalf("fixture must leave the public event over its ceiling: %+v", got.Trace)
			}
			if strings.Contains(got.PDFBlock, "Raven") || len(got.Ledger) != 1 ||
				!strings.Contains(got.Ledger[0], "fees: 5 (+2)") || strings.Contains(got.Ledger[0], "Raven") {
				t.Fatalf("public ledger %q, PDF %q", got.Ledger, got.PDFBlock)
			}
			if secret == 0 {
				if len(got.SecretLedger) != 0 || got.RetainedBlock != "" {
					t.Fatalf("retained ledger %q, block %q without a secret budget", got.SecretLedger, got.RetainedBlock)
				}
			} else if len(got.SecretLedger) != 1 || !strings.Contains(got.SecretLedger[0], delta) ||
				!strings.Contains(got.RetainedBlock, got.SecretLedger[0]) {
				t.Fatalf("protected delta missing from retained ledger %q or block %q", got.SecretLedger, got.RetainedBlock)
			}
		})
	}
}

func TestChangeLedgerTransitiveProtectedNameBoundary(t *testing.T) {
	const delta = "-10 to Raven"
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{memories: []memory.Memory{{
			Kind: "event", Scene: "S1", Body: strings.Repeat("The lengthy negotiations continued. ", 40),
			Effects: []memory.Effect{{About: "N1", Slot: "balance", Value: "90", Delta: delta}},
		}}}},
		cast: []string{"Raven", "Mina", "Guard"},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("N2", "N3", 1), hiddenFrom("N3", "N4", 1),
		},
	})
	d := bundleDelivery(t, db, ledgerScope(1), DeliveryRequest{Input: "대상 balance", Chars: 400, Secret: 400})
	if !slices.ContainsFunc(d.Trace, func(row TraceRow) bool {
		return row.ID == "M1" && row.Result == "over_ceiling" && !row.Secret
	}) {
		t.Fatalf("fixture must leave the public event over its ceiling: %+v", d.Trace)
	}
	if len(d.Ledger) != 0 || strings.Contains(d.PDFBlock, "Raven") ||
		strings.Contains(d.PDFBlock, "Mina") || strings.Contains(d.PDFBlock, "Guard") {
		t.Fatalf("public ledger %q or PDF %q exposed protected data", d.Ledger, d.PDFBlock)
	}
	if len(d.SecretLedger) != 1 || !strings.Contains(d.SecretLedger[0], delta) ||
		!strings.Contains(d.SecretLedger[0], "hide from: Mina") || !strings.Contains(d.SecretLedger[0], "hide from: Guard") ||
		!strings.Contains(d.RetainedBlock, d.SecretLedger[0]) {
		t.Fatalf("the retained ledger must carry the delta and both boundaries: %q, block %q", d.SecretLedger, d.RetainedBlock)
	}
}

// Simulate the canonical digest query for an empty session.
type emptySceneRevisionDB struct{ cleanupFixture }

func (f *emptySceneRevisionDB) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (*emptySceneRevisionDB) Driver() driver.Driver                          { return contrastDriver{} }

func (*emptySceneRevisionDB) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.HasPrefix(q, "SELECT (SELECT CONCAT(COUNT(*)") {
		return nil, fmt.Errorf("unexpected revision query: %s", q)
	}
	row := make([]driver.Value, len(args))
	for i := range row {
		row[i] = "0:0"
	}
	return &contrastRows{cols: make([]string, len(row)), rows: [][]driver.Value{row}}, nil
}

func TestProtectedSceneIndexRevisionInvalidatesV2(t *testing.T) {
	db := sql.OpenDB(&emptySceneRevisionDB{})
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const session = "chat:old-scene-index"
	got, err := ltmCanonicalRevision(t.Context(), tx, session, indexedScope{})
	if err != nil {
		t.Fatal(err)
	}
	digest := func(version string) string {
		input := fmt.Sprintf("%s\n%q\n%q %s\n", version, "", []string{session}, strings.TrimSpace(strings.Repeat("0:0 ", 11)))
		return fmt.Sprintf("%x", sha256.Sum256([]byte(input)))
	}
	if got == digest("scene-index-v2") || got != digest("scene-index-v3") {
		t.Fatalf("canonical revision %s must match the v3 digest and invalidate the v2 digest", got)
	}
}

func TestChangeLedgerClippedProtectedDeltaStaysRetained(t *testing.T) {
	for _, tc := range []struct {
		name, delta, want string
	}{
		{"above limit", strings.Repeat("x", 30) + " Raven Vale", ""},
		{"within limit", "-10 to Raven Vale", "-10 to Raven Vale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := clipRunes(tc.delta); got != tc.want {
				t.Fatalf("clipRunes(%q) = %q, want %q", tc.delta, got, tc.want)
			}
			db := castFixtureDB(t, castConnector{
				contrastConnector: contrastConnector{&contrastFixture{memories: []memory.Memory{{
					Kind: "event", Scene: "S1", Body: strings.Repeat("The lengthy negotiations continued. ", 40),
					Effects: []memory.Effect{{About: "N1", Slot: "balance", Value: "90", Delta: tc.delta}},
				}}}},
				cast:          []string{"Raven Vale"},
				nameAwareness: []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
			})
			for _, secret := range []int{0, 400} {
				req := DeliveryRequest{Input: "대상 balance", Chars: 400, Secret: secret}
				d := bundleDelivery(t, db, ledgerScope(1), req)
				if !slices.ContainsFunc(d.Trace, func(row TraceRow) bool {
					return row.ID == "M1" && row.Result == "over_ceiling" && !row.Secret
				}) {
					t.Fatalf("fixture must leave the public event over its ceiling: %+v", d.Trace)
				}
				if strings.Contains(d.PDFBlock+strings.Join(d.Ledger, "\n"), "Raven") {
					t.Errorf("secret=%d exposed the name in the public ledger %q or PDF %q", secret, d.Ledger, d.PDFBlock)
				}
				if tc.name == "above limit" && (len(d.Ledger) != 0 || len(d.SecretLedger) != 0) {
					t.Errorf("secret=%d: overlong protected delta generated ledger rows: %q / %q", secret, d.Ledger, d.SecretLedger)
				}
				if secret == 0 || tc.want == "" {
					if strings.Contains(d.RetainedBlock+strings.Join(d.SecretLedger, "\n"), "Raven") {
						t.Errorf("secret=%d exposed the name in the retained ledger %q or block %q", secret, d.SecretLedger, d.RetainedBlock)
					}
				} else if len(d.SecretLedger) != 1 || !strings.Contains(d.SecretLedger[0], tc.want) ||
					!strings.Contains(d.RetainedBlock, d.SecretLedger[0]) {
					t.Errorf("secret=%d: want the complete delta in retained ledger %q and block %q", secret, d.SecretLedger, d.RetainedBlock)
				}
			}
		})
	}
}

func TestChangeLedgerWhitespaceInProtectedDelta(t *testing.T) {
	f := &contrastFixture{memories: []memory.Memory{
		{Kind: "event", Body: "The balance changed.", Effects: []memory.Effect{
			{About: "N1", Slot: "balance", Value: "90", Delta: "-10 to Raven  Vale"},
			{About: "N1", Slot: "fees", Value: "5", Delta: "+2"},
		}},
	}}
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{f},
		cast:              []string{"Raven Vale"},
		nameAwareness:     []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
	})
	got := bundleDelivery(t, db, ledgerScope(1), DeliveryRequest{Input: "balance fees", Chars: 3000})
	if !strings.Contains(got.PDFBlock, f.memories[0].Body) || !strings.Contains(got.PDFBlock, "+2") ||
		strings.Contains(got.PDFBlock, "Raven Vale") || strings.Contains(got.PDFBlock, "Raven  Vale") {
		t.Fatalf("public event lost the safe delta or exposed the protected name: %q", got.PDFBlock)
	}

	k := memory.Known{
		Names:     []memory.KnownName{{ID: "N2", Name: "Raven Vale"}},
		Awareness: []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
	}
	protect := protectedNameLookup(k, NewAwarenessBook(k), map[string]string{"N2": "Raven Vale"}, nil)
	m := memory.KnownMemory{Memory: memory.Memory{Kind: "fact", Body: "Raven\nVale signed the receipt."}}
	if got := protect.boundaries(&m, nil); !sameBoundary(got, k.Awareness) {
		t.Fatalf("whitespace-normalized name lost its boundary: %+v", got)
	}
}

func TestDeliverSecretLedgerKeepsPublicLanguage(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:secret-ledger-language", "opening", "balance changed", "later")
	u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Mina","type":"person"}],
		"scenes":[{"id":"s1","change":"open"}],"memories":[{"id":"m1","kind":"event","scene":"s1","body":"The shop opened."}]}`)
	u2Save(t, db, s, 1, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","scene":"S1","body":%q,
		"effects":[{"about":"N1","slot":"balance","delta":"-40"}]}]}`, strings.Repeat("The lengthy negotiations continued. ", 100)))
	req := DeliveryRequest{Input: "Mina balance", Chars: 400, Secret: 400}
	before := bundleDelivery(t, db, memory.ScopeOf(s), req)
	u2Save(t, db, s, 2, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","scene":"S1","body":%q,"hide_from":["visitor"],
		"effects":[{"about":"N1","slot":"balance","value":"290","delta":"-90 원"}]}]}`, strings.Repeat("A private negotiation continued. ", 100)))
	after := bundleDelivery(t, db, memory.ScopeOf(s), req)
	if !strings.Contains(before.PDFBlock, "total unknown") || !strings.Contains(after.RetainedBlock, "290") ||
		before.PDFBlock != after.PDFBlock || !slices.Equal(before.Ledger, after.Ledger) {
		t.Fatalf("protected change affected public language: public before %q, after %q, protected %q", before.PDFBlock, after.PDFBlock, after.RetainedBlock)
	}
}

func TestProtectedActorDoesNotEnterPublicLedgerOrInheritPins(t *testing.T) {
	k := memory.Known{
		Names:     []memory.KnownName{{ID: "N1", Name: "Mina"}, {ID: "N9", Name: "Raven"}},
		Awareness: []memory.KnownAwareness{hiddenFrom("N9", "visitor", 1)},
		Memories: []memory.KnownMemory{
			ledgerEvent("M1", 1, "Opening balance", memory.Effect{About: "N1", Slot: "balance", Value: "100"}),
			ledgerEvent("M2", 2, "The balance changed", memory.Effect{About: "N1", Slot: "balance", Value: "90", Delta: "-10", Was: memory.Refs{"M1.1"}}),
		},
	}
	k.Memories[1].Roles = &memory.Roles{Actor: memory.Refs{"N9"}}
	k.Memories[1].Was = memory.Refs{"M1"}
	got := ledgerOf(k, 10, "balance", nil)
	if len(got) != 1 || !got[0].secret || !strings.Contains(got[0].line(true, nil), "90") {
		t.Fatalf("protected balance is absent or reached the public ledger: %+v", got)
	}
	k.Memories = append(k.Memories, ledgerEvent("M3", 3, "A successor"))
	k.Memories[2].Was = memory.Refs{"M2"}
	for _, end := range []int{2, 3} {
		k.Memories = k.Memories[:end]
		holds := map[string]string{"M1": HoldPin}
		book := NewAwarenessBook(k)
		names := protectedNameLookup(k, book, awarenessNames(k), nil)
		sup := memory.Superseded(k)
		if !sup["M1"] || end == 3 && !sup["M2"] {
			t.Fatalf("the pin fixture needs whole replacements: %v", sup)
		}
		inheritPins(k, map[int64]int{1: 0, 2: 1, 3: 2}, 3, sup, holds, book, names, pinReplacements(k, book, names))
		if len(holds) != 1 || holds["M1"] != HoldPin {
			t.Fatalf("public pin inherited onto or through protected M2: %v", holds)
		}
	}
}

func TestDeliverSecretSameAsDoesNotRelabelPublicLocation(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:protected-same-as", "미나가 항구로 갔다", "아라가 시장으로 갔다")
	u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"미나","type":"person"},{"id":"n2","name":"아라","type":"person"}],
		"scenes":[{"id":"s1","change":"open"}],"memories":[{"id":"m1","scene":"s1","kind":"event","body":"항구에 도착했다.",
		"effects":[{"about":"n1","slot":"지금/위치","value":"항구"}]}]}`)
	job, _ := u2Save(t, db, s, 1, `{"memories":[{"id":"m1","scene":"S1","kind":"event","body":"시장에 도착했다.",
		"effects":[{"about":"N2","slot":"지금/위치","value":"시장"}]}]}`)
	req := DeliveryRequest{Input: "미나와 아라의 위치", Chars: 3000}
	plain := bundleDelivery(t, db, memory.ScopeOf(s), req)
	if !strings.Contains(plain.PDFBlock, "지금/위치 -> 항구") || !strings.Contains(plain.PDFBlock, "지금/위치 -> 시장") {
		t.Fatalf("fixture did not deliver both current positions: %q", plain.PDFBlock)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO name_relations(session_key,job_id,name_ref,same_as,how,q) VALUES (?,?,'N2','N1','alias','')`, s.Key, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.saveAwareness(tx, job, "R1", memory.Awareness{HideFrom: memory.Who{"예린"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	got := bundleDelivery(t, db, memory.ScopeOf(s), req)
	if got.PDFBlock != plain.PDFBlock || strings.Contains(got.PDFBlock, "그때 위치") {
		t.Fatalf("secret relation changed public location: %q, want %q", got.PDFBlock, plain.PDFBlock)
	}
}

func TestDeliverFormerlySecretSameAsDoesNotExposeOtherSubjectsPriorValue(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:formerly-alias", "first", "second", "third")
	u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Ara"},{"id":"n2","name":"Mina"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","slot":"occupation","body":"harbor pilot"}]}`)
	u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","about":"N2","slot":"occupation","body":"museum curator","was":"M1"}]}`)
	job, _ := u2Save(t, db, s, 2, `{"memories":[{"id":"m1","kind":"fact","about":"N1","slot":"occupation","body":"shipwright","was":"M1"}]}`)
	req := DeliveryRequest{Input: "Ara and Mina occupation", Chars: 3000}
	before := bundleDelivery(t, db, memory.ScopeOf(s), req)
	if !strings.Contains(lineWith(before.PDFBlock, "shipwright"), "formerly T1: harbor pilot") || !strings.Contains(before.PDFBlock, "museum curator") {
		t.Fatalf("fixture did not deliver both subjects with Ara's predecessor: %q", before.PDFBlock)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO name_relations(session_key,job_id,name_ref,same_as,how,q) VALUES (?,?,'N2','N1','alias','')`, s.Key, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.saveAwareness(tx, job, "R1", memory.Awareness{HideFrom: memory.Who{"observer"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	if after := bundleDelivery(t, db, memory.ScopeOf(s), req); after.PDFBlock != before.PDFBlock {
		t.Fatalf("secret alias changed public formerly text:\n%s\nwant:\n%s", after.PDFBlock, before.PDFBlock)
	}
}

func TestDeliverKnowsPartProtectedNameStaysSecret(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:protected-part", "vault inspection")
	_, items := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Raven","hide_from":["n2"]},{"id":"n2","name":"Mina"},{"id":"n3","name":"Ara"}],
		"memories":[{"id":"m1","kind":"event","body":"The vault opened","knows":[{"who":"n3","extent":"partial","part":"Raven opened the vault"}]}]}`)
	got := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "The vault opened", Chars: 3000, Secret: 3000})
	if !got.SecretIDs[items.Memories[0].ID] || strings.Contains(got.PDFBlock, "Raven") || !strings.Contains(got.RetainedBlock, "Raven opened the vault") {
		t.Fatalf("protected knows.part was not confined to retained output: PDF %q, retained %q", got.PDFBlock, got.RetainedBlock)
	}
}

func TestDeliverKnowsViaAndLiteralWhoProtectedNameStaysSecret(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct{ field, row string }{
		{"via", `{"who":"n3","via":"message from Raven"}`},
		{"extent", `{"who":"n3","extent":"Raven told only part"}`},
		{"who", `{"who":"Raven"}`},
		{"from", `{"who":"n3","from":"Raven"}`},
	} {
		t.Run(tc.field, func(t *testing.T) {
			s := u2Session(t, db, "chat:protected-knows-"+tc.field, "vault inspection")
			_, items := u2Save(t, db, s, 0, fmt.Sprintf(`{"entities":[{"id":"n1","name":"Raven","hide_from":["n2"]},{"id":"n2","name":"Mina"},{"id":"n3","name":"Ara"}],
				"memories":[{"id":"m1","kind":"event","body":"The vault opened","knows":[%s]}]}`, tc.row))
			got := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "The vault opened", Chars: 3000, Secret: 3000})
			if !got.SecretIDs[items.Memories[0].ID] || strings.Contains(got.PDFBlock, "Raven") || !strings.Contains(got.RetainedBlock, "Raven") {
				t.Fatalf("protected knows.%s: PDF %q, retained %q", tc.field, got.PDFBlock, got.RetainedBlock)
			}
		})
	}
}

func TestDeliverProtectedLinkDoesNotPullOldPublicEvent(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:protected-link", "opening", "later")
	_, old := u2Save(t, db, s, 0, `{"scenes":[{"id":"s1","change":"open"}],
		"memories":[{"id":"m1","kind":"event","scene":"s1","body":"A charter fell into the harbor"}]}`)
	job, now := u2Save(t, db, s, 1, fmt.Sprintf(`{"scenes":[{"id":"s1","change":"open"}],
		"memories":[{"id":"m1","kind":"event","scene":"s1","body":"Checkpoint inspection began"}],
		"links":[{"id":"l1","from":"m1","rel":"causes","to":%q}]}`, old.Memories[0].ID))
	deliver := func() Delivery {
		return bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "Checkpoint inspection", Chars: 3000})
	}
	if before := deliver(); !has(before.IDs, old.Memories[0].ID) || !has(before.IDs, now.Memories[0].ID) {
		t.Fatalf("public link fixture did not select both events: %v", before.IDs)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := db.saveAwareness(tx, job, now.Links[0].ID, memory.Awareness{HideFrom: memory.Who{"visitor"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	if after := deliver(); has(after.IDs, old.Memories[0].ID) || !has(after.IDs, now.Memories[0].ID) {
		t.Fatalf("protected link changed public reach: IDs %v, PDF %q", after.IDs, after.PDFBlock)
	}
}

func TestDeliverSecretActiveEffectDoesNotPullPublicGoal(t *testing.T) {
	goal := memory.Memory{Kind: "view", Owner: "N1", Aspect: "goal", Body: "Recover the charter", Scene: "S0"}
	change := memory.Memory{Kind: "event", Body: "Checkpoint inspection", Scene: "S1",
		Effects: []memory.Effect{{About: "M2", Status: "active"}}}
	assertSecretReferenceDoesNotPullPublic(t, goal, change)
}

func TestDeliverSecretViewBasisDoesNotPullPublicEvent(t *testing.T) {
	event := memory.Memory{Kind: "event", Body: "A charter fell into the harbor", Scene: "S0"}
	view := memory.Memory{Kind: "view", Owner: "N1", Aspect: "belief", Body: "Checkpoint inspection will be difficult", Scene: "S1",
		Basis: &memory.Basis{Ref: "M2"}}
	assertSecretReferenceDoesNotPullPublic(t, event, view)
}

func assertSecretReferenceDoesNotPullPublic(t *testing.T, old, current memory.Memory) {
	t.Helper()
	req := DeliveryRequest{Input: "Checkpoint inspection", Chars: 3000}
	anchor := memory.Memory{Kind: "event", Body: "Checkpoint inspection began", Scene: "S1"}
	deliver := func(extra ...memory.Memory) Delivery {
		mems := append([]memory.Memory{anchor, old}, extra...)
		return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{2, 1, 3}[:len(mems)]}), ledgerScope(3), req)
	}
	before, open := deliver(), deliver(current)
	if has(before.IDs, "M2") || !has(open.IDs, "M2") {
		t.Fatalf("fixture did not isolate the selection edge: before %v, public reference %v", before.IDs, open.IDs)
	}
	current.HideFrom = memory.Who{"observer"}
	if after := deliver(current); has(after.IDs, "M2") || after.PDFBlock != before.PDFBlock {
		t.Fatalf("secret reference pulled %s into public output: IDs %v, PDF %q", old.Body, after.IDs, after.PDFBlock)
	}
}

func TestDeliverSecretWasOnPublicEventDoesNotAddPublicBridgeLedger(t *testing.T) {
	base := memory.Memory{Kind: "event", Body: "The balance was recorded", Scene: "S1",
		Effects: []memory.Effect{{About: "N1", Slot: "balance", Value: "100"}}}
	view := memory.Memory{Kind: "view", Owner: "N1", Body: "Private recollection", Was: memory.Refs{"M1"}, Awareness: memory.Awareness{HideFrom: memory.Who{"observer"}}}
	change := memory.Memory{Kind: "event", Body: "A withdrawal was made", Scene: "S1",
		Effects: []memory.Effect{{About: "N1", Slot: "balance", Value: "90", Was: memory.Refs{"M1.1"}}}}
	scope := ledgerScope(3)
	req := DeliveryRequest{Input: "대상 balance", Payload: printsOf(scope[2].Source), Chars: 3000}
	deliver := func(view memory.Memory) Delivery {
		return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: []memory.Memory{base, view, change}, jobs: []int64{1, 2, 3},
			holds: map[int64]string{1: HoldPin}}), scope, req)
	}
	without := view
	without.Was = nil
	before, after := deliver(without), deliver(view)
	if before.Window != 1 || !has(before.IDs, "M1") || len(before.Ledger) != 0 {
		t.Fatalf("fixture did not deliver the public bridge base: %v, window %d, ledger %v", before.IDs, before.Window, before.Ledger)
	}
	if after.PDFBlock != before.PDFBlock || after.Chars != before.Chars || len(after.Ledger) != 0 {
		t.Fatalf("secret was added a public bridge: %q, ledger %v, charges %d vs %d", after.PDFBlock, after.Ledger, after.Chars, before.Chars)
	}
}

func TestDeliverSecretViewBasisDoesNotStripPublicEventDelta(t *testing.T) {
	event := memory.Memory{Kind: "event", Body: "The account balance was reviewed after the withdrawal", Scene: "S1",
		Effects: []memory.Effect{{About: "N1", Slot: "balance", Before: "100", Value: "90", Delta: "-10"}}}
	view := memory.Memory{Kind: "view", Owner: "N1", Body: "Private interpretation of the withdrawal", Scene: "S1",
		Basis: &memory.Basis{Ref: "M1"}, Awareness: memory.Awareness{HideFrom: memory.Who{"observer"}}}
	req := DeliveryRequest{Input: "대상 account balance", Chars: 3000, Secret: 3000}
	deliver := func(mems ...memory.Memory) Delivery {
		return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, holds: map[int64]string{1: HoldPin}}), syntheticScope(), req)
	}
	before, after := deliver(event), deliver(event, view)
	if !strings.Contains(lineWith(before.PDFBlock, event.Body), "(-10)") || !strings.Contains(after.RetainedBlock, view.Body) {
		t.Fatalf("fixture did not deliver the public delta and secret view: %q / %q", before.PDFBlock, after.RetainedBlock)
	}
	if after.PDFBlock != before.PDFBlock || after.Chars != before.Chars {
		t.Fatalf("secret view changed public delta:\n%s\nwant:\n%s", after.PDFBlock, before.PDFBlock)
	}
}

func TestDeliverPinnedGoalIgnoresInheritedSecretClosure(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "view", Scene: "S1", Owner: "N1", Aspect: "goal", Body: "계약을 마무리할 생각이다"},
		{Kind: "event", Scene: "S1", Body: "비밀 서류를 숨겼다", Awareness: memory.Awareness{HideFrom: memory.Who{"예린"}}},
		{Kind: "event", Scene: "S1", At: "M2", Body: "서명했다", Effects: []memory.Effect{{About: "M1", Status: "fulfilled"}}},
	}
	req := DeliveryRequest{Input: "대상 계약", Chars: 3000}
	deliver := func() Delivery {
		return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2, 3}, holds: map[int64]string{1: HoldPin}}), ledgerScope(3), req)
	}
	got := deliver()
	if !strings.Contains(got.PDFBlock, mems[0].Body) || strings.Contains(got.PDFBlock, "fulfilled") {
		t.Fatalf("public goal gained a protected status or disappeared: %q", got.PDFBlock)
	}
	mems[2].At = ""
	if public := deliver(); !strings.Contains(public.PDFBlock, "fulfilled") {
		t.Fatalf("fixture did not deliver a public closure: %q", public.PDFBlock)
	}
}

func TestDeliverSecretReplacementDoesNotChangePublicFact(t *testing.T) {
	base := memory.Memory{Kind: "fact", Scene: "S1", About: "N1", Slot: "계약", Body: "고료는 420만 원, 마감은 금요일이다"}
	fee := memory.Memory{Kind: "event", Scene: "S1", Body: "고료를 바꿨다", Effects: []memory.Effect{
		{About: "N1", Slot: "고료", Before: "420만 원", Value: "380만 원", Was: memory.Refs{"M1"}},
	}}
	deadline := memory.Memory{Kind: "event", Scene: "S1", Body: "마감을 바꿨다", Effects: []memory.Effect{
		{About: "N1", Slot: "마감", Before: "금요일", Value: "토요일", Was: memory.Refs{"M1"}},
	}}
	deadline.HideFrom = memory.Who{"예린"}
	replacement := memory.Memory{Kind: "fact", Scene: "S1", About: "N1", Slot: "계약", Body: "새 계약으로 바꿨다", Was: memory.Refs{"M1"}}
	deliver := func(mems ...memory.Memory) Delivery {
		t.Helper()
		jobs := []int64{1, 2, 3}
		return bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, jobs: jobs[:len(mems)]}), ledgerScope(4),
			DeliveryRequest{Input: "대상 계약은?", Chars: 3000, Secret: 3000})
	}
	public := deliver(base, fee)
	if !strings.Contains(public.PDFBlock, "changed later: 고료") {
		t.Fatalf("public clause change missing: %q", public.PDFBlock)
	}
	if got := deliver(base, fee, deadline); got.PDFBlock != public.PDFBlock || !strings.Contains(got.RetainedBlock, "토요일") {
		t.Fatalf("secret clause change altered public text: got %q want %q, retained %q", got.PDFBlock, public.PDFBlock, got.RetainedBlock)
	}
	baseline := deliver(base)
	if got := deliver(base, replacement); slices.Contains(got.IDs, "M1") {
		t.Fatalf("a public replacement left the prior fact eligible: %v", got.IDs)
	}
	replacement.HideFrom = memory.Who{"예린"}
	if got := deliver(base, replacement); got.PDFBlock != baseline.PDFBlock || !slices.Contains(got.IDs, "M1") || !got.SecretIDs["M2"] {
		t.Fatalf("secret whole replacement altered public text: got %q want %q, IDs %v", got.PDFBlock, baseline.PDFBlock, got.IDs)
	}
}

// castConn adds names, identity relations and awareness to the contrast fixture.
type castConn struct {
	contrastConn
	firstName     string   // optional N1 label
	cast          []string // N2, N3, ...
	nameAwareness []memory.KnownAwareness
	nameTypes     map[string]string
	relations     []memory.KnownRelation
	scenes        []memory.KnownScene
}

type castConnector struct {
	contrastConnector
	firstName     string
	cast          []string
	nameAwareness []memory.KnownAwareness
	nameTypes     map[string]string
	relations     []memory.KnownRelation
	scenes        []memory.KnownScene
}

func (c castConnector) Connect(context.Context) (driver.Conn, error) {
	return castConn{contrastConn{c.f}, c.firstName, c.cast, c.nameAwareness, c.nameTypes, c.relations, c.scenes}, nil
}

func castFixtureDB(t testing.TB, c castConnector) *DB {
	t.Helper()
	conn := sql.OpenDB(c)
	t.Cleanup(func() { conn.Close() })
	return &DB{sql: conn}
}

func (c castConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.contrastConn.QueryContext(ctx, q, args)
	if r, ok := rows.(*contrastRows); ok {
		switch {
		case strings.HasPrefix(q, "SELECT id, job_id, name, type, q, person_uid FROM names"):
			if c.firstName != "" {
				r.rows[0][2] = c.firstName
			}
			for i, name := range c.cast {
				kind, uid := "person", fmt.Sprintf("P-%d", i+2)
				if override, ok := c.nameTypes[name]; ok {
					kind, uid = override, ""
				}
				r.rows = append(r.rows, []driver.Value{int64(i + 2), int64(1), name, kind, "", uid})
			}
		case strings.HasPrefix(q, "SELECT id, job_id, name_ref, same_as, how, q FROM name_relations"):
			for i, rel := range c.relations {
				r.rows = append(r.rows, []driver.Value{int64(i + 1), int64(rel.Turn), rel.Name, rel.SameAs, rel.How, rel.Q})
			}
		case len(c.scenes) > 0 && strings.Contains(q, " FROM scene_marks "):
			r.rows = nil
			for _, sc := range c.scenes {
				r.rows = append(r.rows, []driver.Value{int64(sc.Turn), sc.ID, sc.Change, ""})
			}
		case strings.HasPrefix(q, "SELECT job_id, target, kind, who,"):
			for _, a := range c.nameAwareness {
				r.rows = append(r.rows, []driver.Value{int64(a.Turn), a.Target, a.Kind, a.Who, a.Via, a.From, a.Extent, a.Part, a.Ref, a.Q})
			}
		}
	}
	return rows, err
}

// In a full lane the lines the scene asks for (a change the request holds of a
// value it does not, and a value the input names) are said all the same,
// within the ceiling, and nobody else's.
func TestDeliverHoldsRoomForAskedLedgerLines(t *testing.T) {
	const turns = 34
	long := strings.Repeat("긴 회의가 이어졌다. ", 250) // over either ceiling
	type change struct {
		who, slot, value, delta string
		was                     int // the turn whose value it changed
	}
	bodies := map[int]string{4: "적금을 들었다", 8: long, 10: long, 22: "통장을 만들었다", 26: long, 34: "돈을 보냈다"}
	changes := map[int]change{
		4:  {"N2", "저축", "100만 원", "", 0},
		8:  {"N2", "저축", "70만 원", "-30만 원", 4},
		10: {"N1", "고료", "420만 원", "", 0},
		22: {"N1", "운영비 통장", "380만 원", "", 0},
		26: {"N1", "운영비 통장", "290만 원", "-90만 원", 22},
		34: {"N1", "고료", "", "-40만 이체", 10},
	}
	history := func(changed, secret bool) (mems []memory.Memory, jobs []int64) {
		ref := map[int]string{}
		add := func(turn int, body string, effects ...memory.Effect) {
			m := memory.Memory{Kind: "event", Scene: "S1", Body: body, Effects: effects}
			if secret {
				m.HideFrom = memory.Who{"N2"}
			}
			mems, jobs = append(mems, m), append(jobs, int64(turn))
			ref[turn] = fmt.Sprintf("M%d.1", len(mems))
		}
		for turn := 1; turn <= turns; turn++ {
			if turn < turns {
				add(turn, fmt.Sprintf("%02d번째 손님이 왔다 ", turn)+strings.Repeat("수다 ", 18)+"끝")
				add(turn, fmt.Sprintf("%02d번째 짐을 풀었다", turn))
			}
			body, ok := bodies[turn]
			if !ok {
				continue
			}
			if !changed {
				add(turn, body)
				continue
			}
			c := changes[turn]
			e := memory.Effect{About: c.who, Slot: c.slot, Value: c.value, Delta: c.delta}
			if c.was > 0 {
				e.Was = memory.Refs{ref[c.was]}
			}
			add(turn, body, e)
		}
		return mems, jobs
	}
	scope := ledgerScope(turns)
	deliver := func(t *testing.T, chars int, changed, secret bool) Delivery {
		t.Helper()
		mems, jobs := history(changed, secret)
		conn := sql.OpenDB(castConnector{
			contrastConnector: contrastConnector{&contrastFixture{memories: mems, jobs: jobs}},
			cast:              []string{"미라"},
		})
		t.Cleanup(func() { conn.Close() })
		d := bundleDelivery(t, &DB{sql: conn}, scope, DeliveryRequest{Input: "대상, 운영비 통장 잔액은?", Model: "synthetic",
			Payload: printsOf(scope[turns-1].Source), Chars: chars, Secret: chars})
		if d.Window != 1 {
			t.Fatalf("fixture: the request holds %d turns", d.Window)
		}
		return d
	}
	want := []string{
		"- (T10) 대상 고료: 420만 원 [T10 이후 변화: -40만 이체, 최근 대화]",
		"- (T26) 대상 운영비 통장: 290만 원 (formerly T22: 380만 원; -90만 원)",
	}
	for _, chars := range []int{1200, 2400} {
		t.Run(fmt.Sprint(chars), func(t *testing.T) {
			plain := deliver(t, chars, false, false)
			if room := chars - plain.Chars; room >= 40 || len(plain.Ledger) != 0 {
				t.Fatalf("fixture: %d chars left without the changes, ledger %q", room, plain.Ledger)
			}
			d := deliver(t, chars, true, false)
			if !slices.Equal(d.Ledger, want) || len(d.SecretLedger) != 0 {
				t.Errorf("ledger %q, secret %q", d.Ledger, d.SecretLedger)
			}
			if d.Chars > chars {
				t.Errorf("over the ceiling: %d", d.Chars)
			}
			if !strings.Contains(d.PDFBlock, "통장을 만들었다") || len(d.IDs) < 10 {
				t.Errorf("records gave way: %v", d.IDs)
			}
			s := deliver(t, chars, true, true)
			if len(s.Ledger) != 0 || len(s.SecretLedger) != len(want) || s.SecretChars > chars {
				t.Fatalf("secret lane: ledger %q, secret %q, %d chars", s.Ledger, s.SecretLedger, s.SecretChars)
			}
			for i, line := range s.SecretLedger {
				if !strings.HasPrefix(line, want[i]) || strings.Contains(s.PDFBlock, want[i]) {
					t.Errorf("secret line %q, want %q", line, want[i])
				}
			}
		})
	}
}

// A ledger line never takes the place of a record longer than all the room a
// ledger may hold.
func TestDeliverLedgerLineKeepsLongRecord(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "event", Scene: "S1", Body: "계약서를 썼다", Effects: []memory.Effect{{About: "N1", Slot: "고료", Value: "420만 원"}}},
		{Kind: "event", Scene: "S1", Body: strings.Repeat("긴 협상이 이어졌다. ", 250),
			Effects: []memory.Effect{{About: "N1", Slot: "고료", Value: "380만 원", Delta: "-40만 원", Was: memory.Refs{"M1.1"}}}},
		{Kind: "event", Scene: "S1", Body: strings.Repeat("밤새 이야기를 나눴다. ", 25)},
	}
	db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2, 3}})
	req := syntheticRequest()
	req.Input, req.Query = "대상, 고료는?", nil
	wide := bundleDelivery(t, db, ledgerScope(3), req)
	if len(wide.Ledger) != 1 || !slices.Contains(wide.IDs, "M3") || has(wide.IDs, "M2") {
		t.Fatalf("fixture: ledger %q, records %v", wide.Ledger, wide.IDs)
	}
	req.Chars = 10
	for _, row := range wide.Trace {
		if row.Result == "taken" {
			req.Chars += row.Size
		}
	}
	if d := bundleDelivery(t, db, ledgerScope(3), req); !slices.Equal(d.IDs, wide.IDs) || len(d.Ledger) != 0 {
		t.Fatalf("records %v, want %v; ledger %q", d.IDs, wide.IDs, d.Ledger)
	}
}

// ledgerScope is a chat of answered turns; memories are made by jobs numbered
// as the turns.
func ledgerScope(turns int) []memory.ScopedTurn {
	var scope []memory.ScopedTurn
	for i := range turns {
		scope = append(scope, memory.ScopedTurn{Confirmed: true, Source: memory.Source{Session: "synthetic", Turn: i + 1,
			Members:   []memory.SourceMember{{Data: fmt.Sprintf("입력 %d", i+1)}},
			Responses: []memory.SourceResponse{{Data: fmt.Sprintf("답변 %d", i+1)}}}})
	}
	return scope
}

// Through the production Deliver: a change whose event does not fit is said in
// one line in the room left, and never at a record's cost.
func TestDeliverLedgerInLeftoverRoom(t *testing.T) {
	fee := memory.Effect{About: "N1", Slot: "고료", Value: "420만 원"}
	cut := memory.Effect{About: "N1", Slot: "고료", Value: "380만 원", Delta: "-40만 원", Was: memory.Refs{"M1.1"}}
	mems := []memory.Memory{
		{Kind: "event", Scene: "S1", Body: "계약서를 썼다", Effects: []memory.Effect{fee}},
		{Kind: "event", Scene: "S1", Body: strings.Repeat("긴 협상이 이어졌다. ", 40), Effects: []memory.Effect{cut}},
	}
	const want = "- (T2) 대상 고료: 380만 원 (formerly T1: 420만 원; -40만 원)"
	for _, secret := range []bool{false, true} {
		t.Run(fmt.Sprintf("secret=%t", secret), func(t *testing.T) {
			mems := slices.Clone(mems)
			if secret {
				mems[0].HideFrom, mems[1].HideFrom = memory.Who{"N1"}, memory.Who{"N1"}
			}
			db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2}})
			req := syntheticRequest()
			req.Query, req.Chars, req.Secret = nil, 400, 400 // the long event alone is over it
			unmentioned := bundleDelivery(t, db, ledgerScope(2), req)
			if len(unmentioned.Ledger)+len(unmentioned.SecretLedger) != 0 ||
				!slices.ContainsFunc(unmentioned.Trace, func(row TraceRow) bool { return row.ID == "M2" && row.Result == "over_ceiling" }) {
				t.Fatalf("an unmentioned over-ceiling event reached the ledger or was never considered: %+v", unmentioned)
			}
			req.Input += " 고료"
			d := bundleDelivery(t, db, ledgerScope(2), req)
			if has(d.IDs, "M2") {
				t.Fatalf("fixture: the long event fits: %+v", d.Trace)
			}
			lines, other := d.Ledger, d.SecretLedger
			if secret {
				lines, other = other, lines
			}
			if len(lines) != 1 || len(other) != 0 || !strings.HasPrefix(lines[0], want) {
				t.Fatalf("ledger %q, secret %q\n%+v", d.Ledger, d.SecretLedger, d.Trace)
			}
			if strings.Contains(d.PDFBlock, want) == secret || strings.Contains(d.RetainedBlock, want) != secret {
				t.Fatalf("lane: general %q\nretained %q", d.PDFBlock, d.RetainedBlock)
			}
			if d.Chars > req.Chars || d.SecretChars > req.Secret {
				t.Fatalf("over a ceiling: %d %d", d.Chars, d.SecretChars)
			}
			tight := req
			if secret {
				tight.Secret = d.SecretChars - 1
			} else {
				tight.Chars = d.Chars - 1
			}
			if got := bundleDelivery(t, db, ledgerScope(2), tight); !slices.Equal(got.IDs, d.IDs) {
				t.Fatalf("a line of the ledger took a record's room: %v, want %v", got.IDs, d.IDs)
			}
		})
	}
}

func TestDeliverRelabelsAndClosesInPlace(t *testing.T) {
	place := func(v string) memory.Effect { return memory.Effect{About: "N1", Slot: "지금/위치", Value: v} }
	mems := []memory.Memory{
		{Kind: "event", Scene: "S1", Body: "배에서 내렸다", Effects: []memory.Effect{place("항구")}},
		{Kind: "fact", Scene: "S0", About: "N1", Mode: "의무", Body: "대본을 넘긴다"},
		{Kind: "event", Scene: "S1", Body: "길을 걸었다", Effects: []memory.Effect{place("시장"), {About: "M2", Status: "fulfilled", How: "우편"}}},
	}
	db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 1, 2}})
	req := syntheticRequest()
	req.Query = nil
	d := bundleDelivery(t, db, ledgerScope(2), req)
	for _, part := range []string{"그때 위치 -> 항구", "지금/위치 -> 시장", "[끝남: 대본을 넘긴다 (우편)]"} {
		if !strings.Contains(d.PDFBlock, part) {
			t.Errorf("missing %q:\n%s", part, d.PDFBlock)
		}
	}
	for i := range d.IDs {
		if d.WholeLine(i) != d.Lines[i] {
			t.Errorf("whole line differs:\n%s\n%s", d.WholeLine(i), d.Lines[i])
		}
	}
	req.Chars = d.Chars - 1
	tight := bundleDelivery(t, db, ledgerScope(2), req)
	if !slices.Equal(tight.IDs, d.IDs) || !strings.Contains(tight.PDFBlock, "[fulfilled]") {
		t.Errorf("without the room the line stays as it was: %v\n%s", tight.IDs, tight.PDFBlock)
	}
}

func TestDeliverClosedTargetChecksFullNameProtection(t *testing.T) {
	const body = "Transfer the documents"
	const closing = "The courier filed the papers."
	for _, tc := range []struct {
		name, target, terms string
	}{
		{"terms", body, "never tell Raven"},
		{"unclipped body", body + strings.Repeat(" before dawn", 5) + " to Raven", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := castConnector{
				contrastConnector: contrastConnector{&contrastFixture{
					memories: []memory.Memory{
						{Kind: "fact", Mode: "의무", Body: tc.target, Terms: tc.terms},
						{Kind: "event", Body: closing, Effects: []memory.Effect{{About: "M1", Status: "fulfilled"}}},
					},
					jobs:  []int64{1, 2},
					holds: map[int64]string{2: HoldPin},
				}},
				cast: []string{"Raven"},
			}
			req := DeliveryRequest{Input: "Were the papers filed?", Chars: 3000, Secret: 3000}
			scope := ledgerScope(2)
			before := bundleDelivery(t, castFixtureDB(t, fixture), scope, req)
			line, target := lineWith(before.PDFBlock, closing), clipRunes(tc.target)
			if tc.name == "unclipped body" {
				if target != "" || !strings.Contains(line, "[fulfilled]") || strings.Contains(line, "Raven") {
					t.Fatalf("overlong target must produce a bare closing status: %q", line)
				}
			} else if target == "" || !strings.Contains(line, target) {
				t.Fatalf("control must quote the target on the closing event: %q", before.PDFBlock)
			}
			fixture.nameAwareness = []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)}
			d := bundleDelivery(t, castFixtureDB(t, fixture), scope, req)
			if strings.Contains(d.PDFBlock, body) || !strings.Contains(lineWith(d.PDFBlock, closing), "[fulfilled]") {
				t.Fatalf("public event did not keep its bare closing status: %q", d.PDFBlock)
			}
		})
	}
}

// A fact of the event's own turn that rests on it comes right after it; one of
// another turn does not.
func TestDeliverTiedFactFollowsItsEvent(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "event", Scene: "S1", Body: "문이 잠겼다"},
		{Kind: "fact", Scene: "S0", About: "N8", Slot: "열쇠", Body: "열쇠가 필요하다", Basis: &memory.Basis{Ref: "M1"}},
		{Kind: "fact", Scene: "S0", About: "N9", Slot: "창문", Body: "창문은 열려 있다", Basis: &memory.Basis{Ref: "M1"}},
		{Kind: "fact", Scene: "S0", About: "N9", Slot: "굴뚝", Body: "굴뚝은 막혔다"},
	}
	req := syntheticRequest()
	req.Query = nil
	d := bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 1, 2, 1}}), ledgerScope(2), req)
	if !slices.Equal(d.IDs, []string{"M1", "M2"}) {
		t.Fatalf("delivered %v\n%+v", d.IDs, d.Trace)
	}
	if row := d.Trace[1]; row.Parent != "M1" || row.Why != WhyWithEvent {
		t.Fatalf("trace: %+v", row)
	}
}
