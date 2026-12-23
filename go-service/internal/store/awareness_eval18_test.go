package store

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

func TestR3PersonAwarenessPerTarget(t *testing.T) {
	partial := memory.KnownAwareness{Target: "M1", Kind: "knows", Knows: memory.Knows{Who: "N2", Extent: "partial"}}
	full := memory.KnownAwareness{Target: "M1", Kind: "knows", Knows: memory.Knows{Who: "N2"}}
	child := full
	child.Target = "M1.1"
	boundary := memory.KnownAwareness{Target: "M1", Kind: "unaware", Knows: memory.Knows{Who: "N3"}}
	k := memory.Known{Memories: []memory.KnownMemory{{ID: "M1", Memory: memory.Memory{Effects: []memory.Effect{{}}}}}}
	book := NewAwarenessBook(k)
	protection := RecordProtection{Unresolved: []memory.KnownAwareness{boundary}}
	for _, tc := range []struct {
		name string
		rows []memory.KnownAwareness
		want string
	}{
		{"partial then child", []memory.KnownAwareness{partial, child}, "partial"},
		{"child then partial", []memory.KnownAwareness{child, partial}, "partial"},
		{"same target", []memory.KnownAwareness{partial, full}, "full"},
		{"same target reversed", []memory.KnownAwareness{full, partial}, "full"},
		{"protected child only", []memory.KnownAwareness{child}, "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := book.PersonAwareness("M1", []string{"N2", "N3"}, nil, protection, tc.rows)
			if got["N2"] != tc.want || got["N3"] != "absent" {
				t.Fatal(got)
			}
		})
	}
}

func TestAwarenessEval18SynonymTable(t *testing.T) {
	for _, via := range []string{"추측", "추정", "짐작", "의심", "guess", "guessed", "speculation", "suspect", "suspected", "inferred", "rumor", "rumour", "소문"} {
		t.Run("via/"+via, func(t *testing.T) {
			if IsFullKnowledge(memory.KnownAwareness{Kind: "knows", Knows: memory.Knows{Via: " " + strings.ToUpper(via) + "\t"}}) {
				t.Fatal("speculation resolved a boundary")
			}
		})
	}
	for _, extent := range []string{"부분", "일부", "부분적", "partial", "partially", "incomplete", "fragment", "vague"} {
		t.Run("extent/"+extent, func(t *testing.T) {
			if IsFullKnowledge(memory.KnownAwareness{Kind: "knows", Knows: memory.Knows{Extent: " " + strings.ToUpper(extent) + "\t"}}) {
				t.Fatal("partial knowledge resolved a boundary")
			}
		})
	}
	for _, a := range []memory.KnownAwareness{
		{Kind: "knows"},
		{Kind: "knows", Knows: memory.Knows{Via: " direct ", Extent: "full"}},
	} {
		if !IsFullKnowledge(a) {
			t.Fatalf("full knowledge was lost: %+v", a)
		}
	}
	if IsFullKnowledge(memory.KnownAwareness{Kind: "unaware"}) {
		t.Fatal("unaware was treated as knowledge")
	}
}

func TestAwarenessEval18DirectOrdering(t *testing.T) {
	k := memory.Known{
		Names:     []memory.KnownName{{ID: "N1", Name: "Mina"}, {ID: "N2", Name: "Rin"}},
		Relations: []memory.KnownRelation{{ID: "R1", Name: "N1", SameAs: "N2", How: "alias"}},
		Memories:  []memory.KnownMemory{{ID: "M1", Memory: memory.Memory{Effects: []memory.Effect{{}, {}}}}},
	}
	hide := memory.KnownAwareness{Target: "M1.1", Kind: "unaware", Turn: 4, Knows: memory.Knows{Who: "N1"}}
	learn := memory.KnownAwareness{Target: "M1.1", Kind: "knows", Turn: 4, Knows: memory.Knows{Who: "Rin"}}
	for _, tc := range []struct {
		name        string
		target      string
		turn        int
		via, extent string
		want        EpistemicStatus
	}{
		{"earlier", "M1.1", 3, "", "", HiddenOrUnaware},
		{"same turn", "M1.1", 4, "", "", Known},
		{"later", "M1.1", 5, "", "", Known},
		{"guess", "M1.1", 5, " GUESS ", "", HiddenOrUnaware},
		{"unknown Korean extent", "M1.1", 5, "", "일부만", HiddenOrUnaware},
		{"unknown English extent", "M1.1", 5, "", "partial knowledge", HiddenOrUnaware},
		{"another effect", "M1.2", 5, "", "", HiddenOrUnaware},
	} {
		t.Run(tc.name, func(t *testing.T) {
			learn.Target, learn.Turn, learn.Via, learn.Extent = tc.target, tc.turn, tc.via, tc.extent
			k.Awareness = []memory.KnownAwareness{learn, hide}
			book := NewAwarenessBook(k)
			for _, who := range []string{"N1", "N2", "Mina", " Rin "} {
				result := book.PersonKnowsRecord(who, "M1", AwarenessPlacement{})
				if result.Status != tc.want || (len(result.Unresolved) != 0) != (tc.want == HiddenOrUnaware) {
					t.Fatalf("%s: %+v, want %s", who, result, tc.want)
				}
			}
			if got := book.PersonKnowsRecord("N2", "M1.1", AwarenessPlacement{}); got.Status != tc.want {
				t.Fatalf("effect: %+v", got)
			}
			if got := book.PersonKnowsRecord("Another", "M1", AwarenessPlacement{}); got.Status != PublicDefault {
				t.Fatalf("default: %+v", got)
			}
		})
	}
	k.Awareness = []memory.KnownAwareness{{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N1", Extent: "일부"}}}
	if got := NewAwarenessBook(k).PersonKnowsRecord("Rin", "M1", AwarenessPlacement{}); got.Status != PartialOrGuess || got.Secret {
		t.Fatalf("unrestricted partial knowledge: %+v", got)
	}
}

func TestR2UnknownExtentPreservesHideFrom(t *testing.T) {
	for _, extent := range []string{"일부만", "partial knowledge"} {
		k := memory.Known{
			Memories: []memory.KnownMemory{{ID: "M1", Turn: 1}},
			Awareness: []memory.KnownAwareness{
				{Target: "M1", Kind: "hide_from", Turn: 1, Knows: memory.Knows{Who: "N1"}},
				{Target: "M1", Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "N1", Extent: extent}},
			},
		}
		book := NewAwarenessBook(k)
		if got := book.RecordProtection("M1", AwarenessPlacement{}); !got.Protected() {
			t.Fatalf("%q lifted hide_from", extent)
		}
		if got := book.RecordAwarenessRows("M1"); !slices.ContainsFunc(got, func(a memory.KnownAwareness) bool {
			return a.Kind == "knows" && a.Extent == extent && !IsFullKnowledge(a)
		}) {
			t.Fatalf("%q was lost: %+v", extent, got)
		}
	}
}

func TestAwarenessEval18Group(t *testing.T) {
	rows := []memory.KnownAwareness{
		{Target: "M1", Kind: "unaware", Turn: 2, Knows: memory.Knows{Who: "N1"}},
		{Target: "M1", Kind: "knows", Turn: 3, Knows: memory.Knows{Who: "Mina", Via: " GUESS "}},
	}
	names := map[string]string{"N1": "Mina"}
	key := awarenessWhoKey(map[string]string{"N1": "Mina"}, nil)
	if got := knowledgeBoundary(rows, names, key).suffix; strings.Contains(got, " at T") || !strings.Contains(got, "unaware: Mina") {
		t.Fatalf("guess changed the boundary: %q", got)
	}
	rows[1].Via = ""
	if got := knowledgeBoundary(rows, names, key).suffix; !strings.Contains(got, "unaware at T2") || !strings.Contains(got, "knows at T3") {
		t.Fatalf("full knowledge failed to date the boundary: %q", got)
	}
}

func TestAwarenessEval18Delivery(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name, edge, via, extent string
		reveal, merged          bool
		want                    EpistemicStatus
	}{
		{"direct", "direct", "", "", false, false, HiddenOrUnaware},
		{"merge", "direct", "", "", false, true, HiddenOrUnaware},
		{"direct disclosed, history retained", "direct", "", "", true, false, Known},
		{"basis", "basis", "", "", false, false, HiddenOrUnaware},
		{"was chain", "was", "", "", false, false, HiddenOrUnaware},
		{"was Korean guess", "was", "추정", "", true, false, HiddenOrUnaware},
		{"was English guess", "was", " GUESS ", "", true, true, HiddenOrUnaware},
		{"was Korean partial", "was", "", "일부", true, false, HiddenOrUnaware},
		{"was English partial", "was", "", " PaRTiAL ", true, false, HiddenOrUnaware},
		{"was resolved", "was", "", "", true, true, Known},
		{"forward guess", "forward", "guess", "", true, false, HiddenOrUnaware},
		{"forward resolved", "forward", "", "", true, false, Known},
		{"forward source guessed", "forward source", "speculation", "", true, false, HiddenOrUnaware},
		{"forward source disclosed", "forward source", "", "", true, false, PublicDefault},
		{"reverse partial", "reverse", "", "partial", true, false, HiddenOrUnaware},
		{"reverse resolved", "reverse", "", "", true, false, Known},
		{"reverse source partial", "reverse source", "", "fragment", true, false, HiddenOrUnaware},
		{"reverse source disclosed", "reverse source", "", "", true, false, PublicDefault},
		{"event inherits child", "below", "", "", false, false, HiddenOrUnaware},
		{"child inherits event", "at", "", "", false, false, HiddenOrUnaware},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, place, id := awareness18Scene(t, db, tc.edge, tc.via, tc.extent, tc.reveal, tc.merged)
			k, _, err := db.knownScope(scope, true)
			if err != nil {
				t.Fatal(err)
			}
			book := NewAwarenessBook(k)
			p := AwarenessPlacement{}
			if tc.edge == "at" {
				p.Pinned = true
			}
			got := book.PersonKnowsRecord("도윤", id, p)
			unresolved := tc.want == HiddenOrUnaware
			secret := unresolved || tc.edge == "direct"
			if got.Status != tc.want || got.Secret != secret || (len(got.Unresolved) > 0) != unresolved {
				t.Fatalf("query: %+v, want %s", got, tc.want)
			}
			for _, budget := range []int{4000, 0} {
				req := DeliveryRequest{Input: "은열쇠와 창고의 상태는?", Payload: printsOf(place), Chars: 4000, Secret: budget}
				d, err := db.Deliver(scope, req)
				if err != nil {
					t.Fatal(err)
				}
				shown := slices.Contains(d.IDs, id)
				if shown != (!got.SecretLane || budget > 0) || (shown && got.Secret != d.SecretIDs[id]) {
					t.Fatalf("budget %d: shown=%t, query=%+v\n%s", budget, shown, got, d.Block)
				}
			}
		})
	}
}

func TestAwarenessEval18BasisObject(t *testing.T) {
	db := testDB(t)
	const quote = "은열쇠는 창고 바닥에 보관한다"
	const view = "이안은 보관 장소를 바꿔야 한다고 본다"
	s := chatOf(t, [][2]string{{"첫 장면", "첫 대답"}, {"둘째 장면", "둘째 대답"}}, "보관 장소를 알려줘")
	_, first, _ := a24Save(t, db, turnSource(s, 0), fmt.Sprintf(`{"entities":[{"id":"n1","name":"은열쇠","type":"object"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","body":"은열쇠를 몰래 보관한다","hide_from":["도윤"]},
		{"id":"m2","kind":"fact","about":"이안","body":%q}]}`, quote))
	basisID := first.Memories[1].ID
	_, second, _ := a24Save(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":"이안","body":%q,"basis":{"ref":%q}}]}`, view, basisID))
	id := second.Memories[0].ID
	scope := memory.ScopeOf(s)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	book := NewAwarenessBook(k)
	for _, ref := range []string{basisID, id} {
		if len(book.aware[ref]) != 0 {
			t.Fatalf("%s unexpectedly has direct awareness: %+v", ref, book.aware[ref])
		}
		got := book.PersonKnowsRecord("도윤", ref, AwarenessPlacement{})
		if got.Status != HiddenOrUnaware || !got.SecretLane || len(got.Unresolved) != 1 || got.Unresolved[0].Target != basisID {
			t.Errorf("%s query: %+v", ref, got)
		}
	}
	for _, budget := range []int{4000, 0} {
		out, err := db.Deliver(scope, DeliveryRequest{
			Input: quote + "\n" + view, Payload: printsOf(turnSource(s, 2)), Chars: 4000, Secret: budget,
		})
		if err != nil {
			t.Fatal(err)
		}
		if budget > 0 {
			at := slices.Index(out.IDs, id)
			if at < 0 || !out.SecretIDs[id] || !strings.Contains(out.Lines[at], quote) {
				t.Errorf("protected view did not show the quoted basis: %+v\n%s", out.IDs, out.Block)
			}
		} else if slices.Contains(out.IDs, id) || strings.Contains(out.Block, quote) || strings.Contains(out.Block, view) || out.SecretChars != 0 {
			t.Errorf("secret budget 0 leaked basis or view:\n%s", out.Block)
		}
	}
}

func TestAwarenessEval18OwnerView(t *testing.T) {
	db := testDB(t)
	const hiddenView = "대장간 빚이 남았고 마음 정리가 필요하므로, 테오에게 임신 사실을 아직 알리지 않기를 원함"
	const publicView = "마르타에게 대장간 빚을 갚을 방법을 묻고 싶다"
	s := chatOf(t, [][2]string{{"첫 장면", "첫 대답"}, {"둘째 장면", "둘째 대답"}}, "무슨 계획이 있어?")
	_, items, _ := a24Save(t, db, turnSource(s, 0), fmt.Sprintf(`{
		"entities":[{"id":"n1","name":"이솔","type":"person"},{"id":"n2","name":"테오","type":"person"},{"id":"n3","name":"마르타","type":"person"}],
		"memories":[
			{"id":"m39","kind":"fact","about":"n1","body":"이솔의 임신 (약 7주)","knows":[{"who":"n1"},{"who":"n3"}],"unaware":["n2"],"hide_from":["n2"],"secret":true},
			{"id":"m36","kind":"view","aspect":"goal","owner":"n1","about":"n2","body":%q},
			{"id":"m37","kind":"view","aspect":"goal","owner":"이솔","about":"마르타","body":%q}
		]}`, hiddenView, publicView))
	fact, hidden, public := items.Memories[0].ID, items.Memories[1].ID, items.Memories[2].ID
	_, people := p17Names(items)
	scope := memory.ScopeOf(s)
	for _, phase := range []struct {
		name     string
		disclose bool
		budget   int
	}{
		{"protected", false, 4000},
		{"zero secret budget", false, 0},
		{"after disclosure", true, 0},
	} {
		t.Run(phase.name, func(t *testing.T) {
			if phase.disclose {
				a24Save(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]}]}`, fact, people["테오"]))
			}
			out, err := db.Deliver(scope, DeliveryRequest{
				Input: hiddenView + "\n" + publicView, Chars: 4000, Secret: phase.budget,
			})
			if err != nil {
				t.Fatal(err)
			}
			if line := lineOf(out, public); !strings.Contains(line, publicView) || out.SecretIDs[public] ||
				strings.Contains(line, "hide from:") || !strings.Contains(out.PDFBlock, publicView) {
				t.Errorf("unrelated view should be public:\n%s", out.Block)
			}
			line := lineOf(out, hidden)
			switch {
			case phase.disclose:
				if !strings.Contains(line, hiddenView) || out.SecretIDs[hidden] || strings.Contains(line, "hide from:") ||
					!strings.Contains(out.PDFBlock, hiddenView) {
					t.Errorf("view should be public after disclosure:\n%s", out.Block)
				}
			case phase.budget == 0:
				if slices.Contains(out.IDs, hidden) || strings.Contains(out.Block, hiddenView) || out.SecretChars != 0 {
					t.Errorf("zero secret budget leaked the view:\n%s", out.Block)
				}
			default:
				if !strings.Contains(line, hiddenView) || !strings.Contains(line, "hide from: 테오") || !out.SecretIDs[hidden] ||
					strings.Contains(out.PDFBlock, hiddenView) || !strings.Contains(out.RetainedBlock, hiddenView) {
					t.Errorf("view should be delivered only with Theo's boundary:\n%s", out.Block)
				}
			}
		})
	}
}

func TestAwarenessEval18AliasOwnerView(t *testing.T) {
	db := testDB(t)
	const fact = "이솔의 임신 사실"
	const martaView = "마르타에게 대장간 빚을 갚을 방법을 묻고 싶다"
	for _, tc := range []struct {
		name, alias, relation, view string
		literal, protected          bool
	}{
		{"public alias", "은솔", `,"same_as":"n1","how":"alias"`, "테오에게 임신 사실을 아직 알리고 싶지 않다", false, true},
		{"padded literal references", "은솔", `,"same_as":"n1","how":"alias"`, "테오에게 임신 사실을 아직 알리고 싶지 않다", true, true},
		{"distinct same-name person", "이솔", "", "테오에게 대장간 문을 열어 달라고 하고 싶다", false, false},
		{"hidden alias", "은솔", `,"same_as":"n1","how":"disguise","unaware":["n2"]`, "테오에게 대장간 문을 열어 달라고 하고 싶다", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := tc.alias + " " + tc.view + "\n" + martaView
			s := chatOf(t, [][2]string{{"첫 장면", "첫 대답"}, {"둘째 장면", "둘째 대답"}}, input)
			s.Key = "chat:aw18/alias-owner/" + t.Name()
			_, items, _ := a24Save(t, db, turnSource(s, 0), fmt.Sprintf(`{
				"entities":[{"id":"n1","name":"이솔","type":"person"},{"id":"n2","name":"테오","type":"person"},
					{"id":"n3","name":"마르타","type":"person"},{"id":"n4","name":%q,"type":"person"%s}],
				"memories":[
					{"id":"m1","kind":"fact","about":"n1","body":%q,"hide_from":["n2"]},
					{"id":"m2","kind":"view","owner":"n4","about":"n2","body":%q},
					{"id":"m3","kind":"view","owner":"n4","about":"n3","body":%q}
				]}`, tc.alias, tc.relation, fact, tc.view, martaView))
			factID, theoID, martaID := items.Memories[0].ID, items.Memories[1].ID, items.Memories[2].ID
			if items.Memories[0].About == items.Memories[1].Owner {
				t.Fatal("fixture must store distinct subject and owner IDs")
			}
			if tc.literal {
				// Exercise the read path for stored literal references.
				for _, edit := range []struct{ id, field, value string }{
					{factID, "about", "  이솔 "}, {theoID, "owner", " 은솔  "},
				} {
					if _, err := db.sql.Exec("UPDATE memories SET "+edit.field+"=?, detail=JSON_SET(detail, ?, ?) WHERE id=?",
						edit.value, "$."+edit.field, edit.value, strings.TrimPrefix(edit.id, "M")); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, budget := range []int{4000, 0} {
				out, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: input, Chars: 4000, Secret: budget})
				if err != nil {
					t.Fatal(err)
				}
				if line := lineOf(out, martaID); !strings.Contains(line, martaView) || out.SecretIDs[martaID] ||
					strings.Contains(line, "hide from:") || !strings.Contains(out.PDFBlock, martaView) {
					t.Errorf("budget %d: Marta's view should stay public:\n%s", budget, out.Block)
				}
				line := lineOf(out, theoID)
				switch {
				case !tc.protected:
					if !strings.Contains(line, tc.view) || out.SecretIDs[theoID] ||
						strings.Contains(line, "hide from:") || !strings.Contains(out.PDFBlock, tc.view) {
						t.Errorf("budget %d: independent view should stay public:\n%s", budget, out.Block)
					}
				case budget == 0:
					if slices.Contains(out.IDs, theoID) || strings.Contains(out.Block, tc.view) || strings.Contains(out.PDFBlock, tc.view) {
						t.Errorf("zero secret budget leaked Theo's view:\n%s", out.Block)
					}
				default:
					if !strings.Contains(line, tc.view) || !strings.Contains(line, "hide from: 테오") ||
						!out.SecretIDs[theoID] || strings.Contains(out.PDFBlock, tc.view) {
						t.Errorf("Theo's view should carry the secret boundary:\n%s", out.Block)
					}
				}
				if tc.name == "hidden alias" {
					const link = "은솔 = 이솔"
					if strings.Contains(out.PDFBlock, link) || strings.Contains(out.Block, link) != (budget > 0) {
						t.Errorf("budget %d: hidden alias link should stay in the secret lane:\n%s", budget, out.Block)
					}
				}
				if budget == 0 && (slices.Contains(out.IDs, factID) || strings.Contains(out.Block, fact) || out.SecretChars != 0) {
					t.Errorf("zero secret budget leaked the fact:\n%s", out.Block)
				}
			}
		})
	}
}

func TestAwarenessEval18SameNameViewers(t *testing.T) {
	db := testDB(t)
	const view = "테오에게 임신 사실을 아직 알리고 싶지 않다"
	s := chatOf(t, [][2]string{{"첫 장면", "첫 대답"}, {"둘째 장면", "둘째 대답"}}, view)
	_, items, _ := a24Save(t, db, turnSource(s, 0), fmt.Sprintf(`{
		"entities":[{"id":"n1","name":"이솔","type":"person"},{"id":"n2","name":"테오","type":"person"},{"id":"n3","name":"테오","type":"person"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","body":"이솔의 임신 사실","hide_from":["n2"]},
			{"id":"m2","kind":"view","owner":"n1","about":"n2","body":%q}
		]}`, view))
	fact, hidden := items.Memories[0].ID, items.Memories[1].ID
	viewer := items.Memories[1].About
	var informed string
	for _, n := range items.Names {
		if n.Name == "테오" && n.ID != viewer {
			informed = n.ID
		}
	}
	if informed == "" {
		t.Fatal("fixture must store two distinct viewers named 테오")
	}
	a24Save(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"reveal"}]}]}`, fact, informed))
	scope := memory.ScopeOf(s)
	k, err := db.CurrentKnown(s)
	if err != nil {
		t.Fatal(err)
	}
	book := NewAwarenessBook(k)
	for _, tc := range []struct {
		who, record string
		want        EpistemicStatus
	}{
		{viewer, fact, HiddenOrUnaware},
		{viewer, hidden, HiddenOrUnaware},
		{informed, fact, Known},
		{"테오", fact, PublicDefault}, // An ambiguous literal does not identify either viewer.
	} {
		if got := book.PersonKnowsRecord(tc.who, tc.record, AwarenessPlacement{}).Status; got != tc.want {
			t.Errorf("%s on %s = %s, want %s", tc.who, tc.record, got, tc.want)
		}
	}
	for _, budget := range []int{0, 4000} {
		out, err := db.Deliver(scope, DeliveryRequest{Input: view, Chars: 4000, Secret: budget})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.PDFBlock, view) {
			t.Errorf("budget %d exposed the view in the public block:\n%s", budget, out.PDFBlock)
		}
		if budget == 0 {
			if slices.Contains(out.IDs, hidden) || strings.Contains(out.Block, view) || out.SecretChars != 0 {
				t.Errorf("zero secret budget leaked the view:\n%s", out.Block)
			}
		} else if !out.SecretIDs[hidden] || !strings.Contains(out.RetainedBlock, view) {
			t.Errorf("view missing from protected delivery:\n%s", out.Block)
		}
	}
}

func TestAwarenessEval18Body(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	t1 := p17Turn("chat:aw18-body", 1, "2026/03/01")
	t2 := p17Turn(t1.Session, 2, "2026/03/02")
	t3 := p17Turn(t1.Session, 3, "2026/03/03")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"소연"},{"id":"n2","name":"도윤"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"소연의 회임","hide_from":["n2"],"q":"장면"}],"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","q":"장면"}]}`)
	names, ids := p17Names(it)
	a24Save(t, db, t2, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"extent":" PARTIAL "}],"q":"장면"}]}`, it.Memories[0].ID, ids["도윤"]))
	_, partial := p17Lines(t, db, names, t1, t2)
	if !strings.Contains(partial, "hide from: 도윤") || strings.Contains(partial, "knows: 도윤") {
		t.Fatalf("body disclosed partial knowledge: %s", partial)
	}
	a24Save(t, db, t3, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}],"q":"장면"}]}`, it.Memories[0].ID, ids["도윤"]))
	_, full := p17Lines(t, db, names, t1, t2, t3)
	if strings.Contains(full, "hide from") || !strings.Contains(full, "knows: 도윤") {
		t.Fatalf("body lost full knowledge: %s", full)
	}
}

func TestAwarenessEval18RP7Views(t *testing.T) {
	db := testDB(t)
	const gemma = `
		{"id":"m269","kind":"event","body":"마르타가 이솔의 진맥을 마친 후, 임신 7주 차임을 알린다."},
		{"id":"m270","kind":"fact","about":"n1","at":"m269","body":"이솔은 임신 7주 차다.","hide_from":["n2"]},
		{"id":"m271","kind":"event","body":"이솔이 대장간 빚을 확인한다."},
		{"id":"m273","kind":"view","aspect":"emotion","owner":"n1","about":"m269","body":"임신 소식에 놀라며 과거 피임 실패 사건을 떠올린다."},
		{"id":"m274","kind":"view","aspect":"motive","owner":"n1","about":"m271","body":"대장간 빚이 남아 있고 마음 정리가 되지 않아 테오에게 알리는 것을 미루고 싶어 한다."}`
	const deepSeek = `
		{"id":"m333","kind":"event","body":"마르타가 이솔을 진찰한다."},
		{"id":"m334","kind":"fact","about":"n3","at":"m333","body":"마르타가 이솔의 임신을 확인했다.","hide_from":["n2"]},
		{"id":"m335","kind":"view","aspect":"memory","owner":"n1","about":"n2","body":"임신 소식을 듣자 그날 밤 찢어진 콘돔과 등잔불이 떠오른다."},
		{"id":"m336","kind":"view","aspect":"goal","owner":"n1","about":"n1","body":"대장간 빚도 남아 있고 마음 정리가 될 때까지는 테오에게 임신을 말하지 않으려 한다."}`
	const controls = `,
		{"id":"m90","kind":"view","aspect":"goal","owner":"n1","about":"n1","body":"봄철 약초 장부를 정리해야겠다."},
		{"id":"m91","kind":"view","aspect":"goal","owner":"n1","about":"n3","body":"마르타에게 따뜻한 보리차를 대접하고 싶다."},
		{"id":"m92","kind":"view","aspect":"goal","owner":"n1","about":"n1","body":"return Theo's hammer"},
		{"id":"m93","kind":"view","aspect":"goal","owner":"n1","about":"n1","body":"테오의 망치를 돌려주려 한다."}`
	for _, tc := range []struct {
		name, memories, bodyEvents string
		viewStart                  int
	}{
		{"Gemma", gemma, "", 3},
		{"DeepSeekBody", deepSeek, `,"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","hide_from":["n2"],"knows":[{"who":"n1"},{"who":"n3"}]}]`, 2},
		{"DeepSeekFact", deepSeek, `,"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","unaware":["n2"]}]`, 2},
		{"DeepSeekPublic", deepSeek, `,"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","hide_from":["n2"]}]`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pairs [][2]string
			for turn := 1; turn <= 7; turn++ {
				pairs = append(pairs, [2]string{fmt.Sprintf("장면 %d", turn), fmt.Sprintf("대답 %d", turn)})
			}
			s := chatOf(t, pairs, "테오가 이야기를 묻는다.")
			s.Key = "chat:aw18-rp7-" + tc.name
			_, items, notes := a24Save(t, db, turnSource(s, 4), `{"entities":[{"id":"n1","name":"이솔","type":"person"},{"id":"n2","name":"테오","type":"person"},{"id":"n3","name":"마르타","type":"person"},{"id":"n4","name":"Theo","same_as":"n2","how":"alias"}],"memories":[`+tc.memories+controls+`]`+tc.bodyEvents+`}`)
			if len(items.Memories) != tc.viewStart+6 {
				t.Fatalf("turn 5 saved %d memories: %v", len(items.Memories), notes)
			}
			_, people := p17Names(items)
			views := items.Memories[tc.viewStart:]
			label := "hide from: 테오"
			if tc.name == "DeepSeekFact" {
				label = "unaware: 테오"
			}
			var terms []string
			for _, m := range views {
				terms = append(terms, m.Body)
			}
			scope := memory.ScopeOf(s)
			assertDelivery := func(disclosed bool, budget int) {
				t.Helper()
				k, _, err := db.knownScope(scope, true)
				if err != nil {
					t.Fatal(err)
				}
				book := NewAwarenessBook(k)
				out, err := db.Deliver(scope, DeliveryRequest{Input: strings.Join(terms, "\n"), Chars: 4000, Secret: budget})
				if err != nil {
					t.Fatal(err)
				}
				for i, m := range views {
					protected := (i == 0 || (i == 1 && tc.name != "Gemma")) && !disclosed
					want := PublicDefault
					if protected {
						want = HiddenOrUnaware
					}
					got := book.PersonKnowsRecord(people["테오"], m.ID, AwarenessPlacement{})
					if got.Status != want || got.SecretLane != protected || (len(got.Unresolved) != 0) != protected {
						t.Errorf("disclosed=%t, %s awareness: %+v, want %s", disclosed, m.ID, got, want)
					}
					line := lineOf(out, m.ID)
					switch {
					case protected && budget == 0:
						if slices.Contains(out.IDs, m.ID) || strings.Contains(out.Block, m.Body) {
							t.Errorf("%s leaked with zero secret budget:\n%s", m.ID, out.Block)
						}
					case protected:
						if !out.SecretIDs[m.ID] || !strings.Contains(line, m.Body) ||
							!strings.Contains(line, label) ||
							strings.Contains(out.PDFBlock, m.Body) || !strings.Contains(out.RetainedBlock, m.Body) {
							t.Errorf("%s missing its protected delivery:\n%s", m.ID, out.Block)
						}
					default:
						if out.SecretIDs[m.ID] || !strings.Contains(line, m.Body) || strings.Contains(line, "hide from:") ||
							strings.Contains(line, "unaware:") || !strings.Contains(out.PDFBlock, m.Body) {
							t.Errorf("%s missing its public delivery:\n%s", m.ID, out.Block)
						}
					}
				}
			}
			assertDelivery(false, 0)
			assertDelivery(false, 4000)
			_, clinic, _ := a24Save(t, db, turnSource(s, 5), fmt.Sprintf(`{"memories":[
				{"id":"m1","kind":"fact","about":%q,"body":"Isol works at a pregnancy clinic","knows":[{"who":%q}]},
				{"id":"m2","kind":"fact","about":%q,"body":"이솔의 임신 소식.","unaware":[%q],"knows":[{"who":%q,"extent":"partial"}]}]}`,
				people["이솔"], people["테오"], people["이솔"], people["테오"], people["테오"]))
			assertDelivery(false, 4000)
			var disclosure string
			switch tc.name {
			case "Gemma":
				disclosure = fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]}]}`, items.Memories[1].ID, people["테오"])
			case "DeepSeekBody":
				disclosure = fmt.Sprintf(`{"body_events":[{"kind":"pregnancy_confirmed","who":%q,"knows":[{"who":%q}]}]}`, people["이솔"], people["테오"])
			case "DeepSeekFact":
				disclosure = fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]}]}`, clinic.Memories[1].ID, people["테오"])
			case "DeepSeekPublic":
				disclosure = fmt.Sprintf(`{"body_events":[{"kind":"pregnancy_confirmed","who":%q,"visibility":"public"}]}`, people["이솔"])
			}
			a24Save(t, db, turnSource(s, 6), disclosure)
			assertDelivery(true, 0)
		})
	}
}

func TestAwarenessEval18RP7PublicBasisKnowledge(t *testing.T) {
	const source, fact, view = "M4", "M5", "M6"
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "이솔"}, {ID: "N2", Name: "테오"}},
		Memories: []memory.KnownMemory{
			{ID: source, Turn: 4, Job: 4, Memory: memory.Memory{Kind: "event", Body: "그날 밤 콘돔이 찢어졌다."}},
			{ID: fact, Turn: 5, Job: 5, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "이솔은 임신 7주 차다."}},
			{ID: view, Turn: 5, Job: 5, Memory: memory.Memory{Kind: "view", Aspect: "memory", Owner: "N1", About: fact,
				Body: "임신 소식을 듣자 그날 밤 찢어진 콘돔이 떠오른다.", Basis: &memory.Basis{Ref: source}}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: source, Turn: 4, Kind: "knows", Knows: memory.Knows{Who: "N1"}},
			{Target: source, Turn: 4, Kind: "knows", Knows: memory.Knows{Who: "테오"}},
			{Target: fact, Turn: 5, Kind: "unaware", Knows: memory.Knows{Who: "N2"}},
			{Target: fact, Turn: 5, Kind: "hide_from", Knows: memory.Knows{Who: "N2"}},
		},
	}
	label := func(book *AwarenessBook, id string) boundaryLabel {
		rows := book.resolveRecordAwareness(id, AwarenessPlacement{}).rows
		return namedBoundary(renderedRecord{memory: book.byID[id], carried: rows},
			map[string]string{"N1": "이솔", "N2": "테오"}, book.secret,
			map[string]string{fact: book.byID[fact].Body}, book.whoKey)
	}
	book := NewAwarenessBook(k)
	if got := label(book, view).compact; got != "unaware, hide from: 테오 (what: 이솔은 임신 7주 차다.) | knows: 이솔" {
		t.Errorf("T5 view awareness: %q", got)
	}
	k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: fact, Turn: 7, Kind: "knows", Knows: memory.Knows{Who: "N2"}})
	book = NewAwarenessBook(k)
	if got := book.PersonKnowsRecord("N2", fact, AwarenessPlacement{}); got.Status != Known || len(got.Unresolved) != 0 {
		t.Errorf("T7 fact awareness: %+v", got)
	}
	// 1.11 F2: one secret subject's own clauses are bound by "; "
	if got := label(book, fact).suffix; !strings.Contains(got, "unaware at T5: 테오; knows at T7: 테오") {
		t.Errorf("T7 fact history: %q", got)
	}
	if got := book.PersonKnowsRecord("N2", view, AwarenessPlacement{}); got.SecretLane || len(got.Unresolved) != 0 {
		t.Errorf("T7 view awareness: %+v", got)
	}
	if got := label(book, view).compact; got != "knows: 이솔, 테오" {
		t.Errorf("T7 view label: %q", got)
	}
}

func TestRetiredBasisFrom(t *testing.T) {
	const retired, replacement, view, who = "M1", "M2", "M3", "N2"
	fact := memory.Memory{Kind: "fact", About: "N1", Slot: "location", Body: "The seal is in the cellar."}
	k := memory.Known{
		Memories: []memory.KnownMemory{
			{ID: replacement, Turn: 1, Job: 2, Memory: fact},
			{ID: view, Turn: 2, Job: 3, Memory: memory.Memory{Kind: "view", Aspect: "memory", Owner: "N1",
				Body: "I remember where we put the seal.", Basis: &memory.Basis{From: retired}}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: retiredBasisPrefix + retired, Turn: 1, Kind: retiredBasisKind, Knows: memory.Knows{Who: who, Part: basisSubjectKey(fact)}},
			{Target: replacement, Turn: 1, Kind: "unaware", Knows: memory.Knows{Who: who}},
		},
	}
	assertBoundary := func(hidden bool) {
		t.Helper()
		got := NewAwarenessBook(k).PersonKnowsRecord(who, view, AwarenessPlacement{})
		if hidden {
			if !got.SecretLane || got.Status != HiddenOrUnaware || len(got.Unresolved) != 1 ||
				got.Unresolved[0].Target != retired || got.Unresolved[0].Kind != "unaware" {
				t.Errorf("retired source boundary lost: %+v", got)
			}
		} else if got.SecretLane || got.Status != PublicDefault || len(got.Unresolved) != 0 {
			t.Errorf("disclosed retired source still protected: %+v", got)
		}
	}
	assertBoundary(true)
	k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: retired, Turn: 3, Kind: "knows", Knows: memory.Knows{Who: who, Extent: "partial"}})
	assertBoundary(true)
	k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: retired, Turn: 4, Kind: "knows", Knows: memory.Knows{Who: who}})
	assertBoundary(false)
}

func TestAwarenessEval18LegacyBytes(t *testing.T) {
	db := testDB(t)
	var blocks []string
	for _, tc := range []struct {
		edge, via, extent string
		reveal            bool
	}{
		{"direct", "", "", false},
		{"was", "추측", "", true},
		{"was", "", "부분", true},
		{"was", "", "", true},
		{"forward", "추측", "", true},
		{"reverse", "", "부분", true},
		{"basis", "", "", false},
		{"below", "", "", false},
		{"at", "", "", false},
	} {
		scope, place, _ := awareness18Scene(t, db, tc.edge, tc.via, tc.extent, tc.reveal, false)
		for _, budget := range []int{4000, 0} {
			d, err := db.Deliver(scope, DeliveryRequest{Input: "은열쇠와 창고의 상태는?", Payload: printsOf(place), Chars: 4000, Secret: budget})
			if err != nil {
				t.Fatal(err)
			}
			blocks = append(blocks, d.Block, d.RetainedBlock)
		}
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		t.Fatal(err)
	}
	// Measured with this same fixture on MariaDB 11.8.9 after the 1.11.0
	// Phase 2B lossless format update, which drops the echoed subject from
	// detail lines ("은열쇠 위치: 은열쇠는..." -> "위치: 은열쇠는...").
	// All 9 cases were inspected verbatim: no awareness or secret-lane change.
	// Previous value (adbe981): a8a8344e0dcdd82fc0076579b961cf7a04315a56cb30e0c4dd8a4624b35106cc
	const want = "021dbb763b4510a7b04b8285d91cc51d775902e41df1881543978d6b2f0776dc"
	if got := fmt.Sprintf("%x", sha256.Sum256(raw)); got != want {
		t.Fatalf("delivery blocks changed: sha256 %s, want %s\n%q", got, want, blocks)
	}
}

func TestAwarenessEval18ExactGraphDelivery(t *testing.T) {
	testAwarenessEval18ExactGraphDelivery(t, "slot")
}

func TestObligationModeAtEventDelivery(t *testing.T) {
	testAwarenessEval18ExactGraphDelivery(t, "mode")
}

func testAwarenessEval18ExactGraphDelivery(t *testing.T, obligationField string) {
	t.Helper()
	db := testDB(t)
	s := chatOf(t, [][2]string{
		{"첫 장면", "첫 대답"}, {"둘째 장면", "둘째 대답"}, {"셋째 장면", "셋째 대답"},
		{"넷째 장면", "공개한다"},
	}, "계획과 빚을 살핀다.")
	raw := `{
		"entities":[{"id":"n1","name":"토마스"},{"id":"n2","name":"레나"},{"id":"n3","name":"세라"},{"id":"n4","name":"이안"},{"id":"n5","name":"도윤"},{"id":"n6","name":"민호"}],
		"memories":[
			{"id":"m382","kind":"event","body":"토마스가 은밀히 편지를 펼친다."},
			{"id":"m383","kind":"fact","at":"m382","about":"n1","body":"편지에 적힌 밀약","hide_from":["n2"]},
			{"id":"m384","kind":"fact","at":"m382","about":"n1","body":"편지에 적힌 비밀 장소","hide_from":["n2"]},
			{"id":"m385","kind":"view","aspect":"goal","owner":"n1","about":"n2","basis":{"via":"경험","from":"m382"},"body":"레나에게 밀약을 숨기려는 계획"},
			{"id":"m35","kind":"event","body":"세라가 이안을 만난다."},
			{"id":"m37","kind":"fact","at":"m35","about":"n3","body":"두 사람의 은밀한 약정","knows":[{"who":"n4"},{"who":"n3"}],"hide_from":["n5"]},
			{"id":"m38","kind":"fact","at":"m35","about":"n3","to":"n4","slot":"의무","body":"세라는 이안에게 맡은 약속을 지켜야 한다."},
			{"id":"m39","kind":"fact","at":"m35","about":"n5","to":"n4","slot":"의무","body":"도윤은 이안에게 잔을 돌려줘야 한다."},
			{"id":"m40","kind":"fact","at":"m35","about":"n6","slot":"의무","body":"민호는 장작을 정리해야 한다."},
			{"id":"m67","kind":"event","body":"민호가 마을 사람들을 만난다."},
			{"id":"m69","kind":"fact","at":"m67","about":"n3","body":"세라의 발설 금지","knows":[{"who":"n3"}],"hide_from":["n6"]},
			{"id":"m70","kind":"fact","at":"m67","about":"n6","body":"올봄 빌린 볏값 걱정에 밤잠을 설치고 있다"}
		]}`
	_, items, _ := a24Save(t, db, turnSource(s, 1), strings.ReplaceAll(raw, `"slot":"의무"`, fmt.Sprintf(`%q:"의무"`, obligationField)))
	_, people := p17Names(items)
	mem := items.Memories
	view, obligation, debt := mem[3], mem[6], mem[11]
	if view.Basis == nil || view.Basis.From != mem[0].ID {
		t.Fatalf("basis.from was not stored as the event ID: %+v", view.Basis)
	}
	scope := memory.ScopeOf(s)
	assertDelivery := func(released bool, budget int) {
		t.Helper()
		k, _, err := db.knownScope(scope, true)
		if err != nil {
			t.Fatal(err)
		}
		book := NewAwarenessBook(k)
		req := DeliveryRequest{Input: view.Body + obligation.Body + debt.Body, Chars: 4000, Secret: budget}
		got, err := db.Deliver(scope, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct {
			id, body, viewer string
			protected        bool
		}{
			{view.ID, view.Body, "레나", !released},
			{obligation.ID, obligation.Body, "도윤", !released},
			{mem[7].ID, mem[7].Body, "도윤", false},
			{mem[8].ID, mem[8].Body, "도윤", false},
			{debt.ID, debt.Body, "민호", false},
		} {
			aw := book.PersonKnowsRecord(people[row.viewer], row.id, AwarenessPlacement{AlongsideParent: true})
			if aw.SecretLane != row.protected || (aw.Status == HiddenOrUnaware) != row.protected {
				t.Errorf("%s after disclosure=%t: got %+v", row.id, released, aw)
			}
			line := lineOf(got, row.id)
			if row.protected && budget == 0 {
				if line != "" {
					t.Errorf("%s leaked at zero secret budget: %s", row.id, line)
				}
			} else if !strings.Contains(line, row.body) || got.SecretIDs[row.id] != row.protected ||
				(row.protected && !strings.Contains(line, "hide from: "+row.viewer)) {
				t.Errorf("%s after disclosure=%t, budget=%d: %q\n%s\ntrace: %+v", row.id, released, budget, line, got.Block, got.Trace)
			}
		}
	}
	assertDelivery(false, 0)
	assertDelivery(false, 4000)
	a24Save(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"guess"}]},{"ref":%q,"knows":[{"who":%q,"extent":"partial"}]}]}`,
		mem[1].ID, people["레나"], mem[5].ID, people["도윤"]))
	assertDelivery(false, 0)
	a24Save(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]},{"ref":%q,"knows":[{"who":%q}]},{"ref":%q,"knows":[{"who":%q}]}]}`,
		mem[1].ID, people["레나"], mem[2].ID, people["레나"], mem[5].ID, people["도윤"]))
	assertDelivery(true, 0)
}

const obligationSecretQuote = "방금 창고에서 있었던 일은 둘만의 비밀로 무덤까지 가져가기로 하자."

func obligationSecretScene() memory.Known {
	return memory.Known{
		Names: []memory.KnownName{
			{ID: "N1", Name: "세라", Type: "person"},
			{ID: "N2", Name: "이안", Type: "person"},
			{ID: "N3", Name: "도윤", Type: "person"},
		},
		Memories: []memory.KnownMemory{
			{ID: "M101", Job: 424, Turn: 15, Memory: memory.Memory{
				Kind: "fact", Mode: "의무", About: "N1", To: memory.Who{"N2"}, Status: "active", Q: obligationSecretQuote,
			}},
			{ID: "M102", Job: 424, Turn: 15, Memory: memory.Memory{
				Kind: "fact", Mode: "정체", About: "N1", Q: obligationSecretQuote,
			}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M102", Turn: 15, Kind: "unaware", Knows: memory.Knows{Who: "N3"}},
			{Target: "M102", Turn: 15, Kind: "knows", Knows: memory.Knows{Who: "N1"}},
			{Target: "M102", Turn: 15, Kind: "knows", Knows: memory.Knows{Who: "N2"}},
		},
	}
}

func TestObligationSameJobQuote(t *testing.T) {
	assert := func(t *testing.T, k memory.Known, hidden bool) {
		t.Helper()
		book := NewAwarenessBook(k)
		got := book.PersonKnowsRecord("도윤", "M101", AwarenessPlacement{})
		if hidden {
			if got.Status != HiddenOrUnaware || !got.SecretLane || !slices.Equal(got.Unresolved, k.Awareness[:1]) {
				t.Fatalf("expected the source's unresolved boundary, got %+v", got)
			}
			line := book.resolveRecordAwareness("M101", AwarenessPlacement{})
			label := namedBoundary(renderedRecord{memory: &k.Memories[0], carried: line.rows},
				map[string]string{"N3": "도윤"}, book.secret, nil, book.whoKey)
			if !strings.Contains(label.suffix, "unaware: 도윤") {
				t.Fatalf("missing delivery label: %q", label.suffix)
			}
		} else if got.Status != PublicDefault || got.SecretLane || len(got.Unresolved) != 0 {
			t.Fatalf("expected a public obligation, got %+v", got)
		}
	}
	for _, tc := range []struct {
		name   string
		edit   func(*memory.Known)
		hidden bool
	}{
		{"same job and quote", func(k *memory.Known) {}, true},
		{"trimmed quote", func(k *memory.Known) { k.Memories[0].Q += " \t" }, true},
		{"job takes precedence over turn", func(k *memory.Known) { k.Memories[0].Turn++ }, true},
		{"same turn without jobs", func(k *memory.Known) { k.Memories[0].Job, k.Memories[1].Job = 0, 0 }, true},
		{"different turns without jobs", func(k *memory.Known) {
			k.Memories[0].Job, k.Memories[1].Job = 0, 0
			k.Memories[0].Turn++
		}, false},
		{"no job or turn", func(k *memory.Known) {
			k.Memories[0].Job, k.Memories[1].Job = 0, 0
			k.Memories[0].Turn, k.Memories[1].Turn = 0, 0
		}, false},
		{"same subject without knows", func(k *memory.Known) { k.Awareness = k.Awareness[:1] }, true},
		{"different quote", func(k *memory.Known) { k.Memories[0].Q += "!" }, false},
		{"empty quotes", func(k *memory.Known) { k.Memories[0].Q, k.Memories[1].Q = "", " \t" }, false},
		{"non-obligation", func(k *memory.Known) { k.Memories[0].Mode = "상태" }, false},
		{"non-holder", func(k *memory.Known) { k.Memories[0].About, k.Memories[0].To = "N_other", nil }, false},
		{"different job on same turn", func(k *memory.Known) { k.Memories[0].Job++ }, false},
		{"viewer is subject", func(k *memory.Known) { k.Memories[0].About = "N3" }, false},
		{"disclosure on obligation", func(k *memory.Known) {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{
				Target: "M101", Turn: 16, Kind: "knows", Knows: memory.Knows{Who: "N3"},
			})
		}, true},
		{"disclosure on source", func(k *memory.Known) {
			k.Awareness = append(k.Awareness, memory.KnownAwareness{
				Target: "M102", Turn: 16, Kind: "knows", Knows: memory.Knows{Who: "N3"},
			})
		}, false},
		{"source disclosed without holder knows", func(k *memory.Known) {
			k.Awareness = append(k.Awareness[:1], memory.KnownAwareness{
				Target: "M102", Turn: 16, Kind: "knows", Knows: memory.Knows{Who: "N3"},
			})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := obligationSecretScene()
			tc.edit(&k)
			assert(t, k, tc.hidden)
		})
	}
}

func TestObligationSameJobQuoteDirectAtBoundary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		targetAt  string
		parentAt  string
		disclosed bool
		status    EpistemicStatus
		general   bool // labelled, but paid from the general budget
	}{
		{name: "direct event boundary", status: HiddenOrUnaware},
		{name: "event disclosure", disclosed: true, status: PublicDefault},
		// Shown alongside its secret event, the line keeps the event's boundary.
		{name: "shared event alongside parent", targetAt: "M103", status: HiddenOrUnaware, general: true},
		{name: "ancestor event boundary", parentAt: "M104", status: HiddenOrUnaware},
		{name: "ancestor event disclosure", parentAt: "M104", disclosed: true, status: PublicDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := obligationSecretScene()
			k.Memories[0].At, k.Memories[1].At = tc.targetAt, "M103"
			k.Memories = append(k.Memories, memory.KnownMemory{ID: "M103", Turn: 15, Memory: memory.Memory{
				Kind: "event", At: tc.parentAt,
			}})
			event := "M103"
			if tc.parentAt != "" {
				event = tc.parentAt
				k.Memories = append(k.Memories, memory.KnownMemory{ID: event, Turn: 14, Memory: memory.Memory{Kind: "event"}})
			}
			boundary := memory.KnownAwareness{Target: event, Turn: 15, Kind: "hide_from", Knows: memory.Knows{Who: "N3"}}
			k.Awareness = []memory.KnownAwareness{boundary}
			if tc.disclosed {
				k.Awareness = append(k.Awareness, memory.KnownAwareness{
					Target: event, Turn: 16, Kind: "knows", Knows: memory.Knows{Who: "N3"},
				})
			}
			placement := AwarenessPlacement{AlongsideParent: tc.targetAt != ""}
			got := NewAwarenessBook(k).PersonKnowsRecord("N3", "M101", placement)
			var unresolved []memory.KnownAwareness
			hidden := tc.status == HiddenOrUnaware
			if hidden {
				unresolved = []memory.KnownAwareness{boundary}
			}
			lane := hidden && !tc.general
			if got.Status != tc.status || got.SecretLane != lane || !slices.Equal(got.Unresolved, unresolved) || (hidden && !got.Secret) {
				t.Fatalf("expected status=%v, secret lane=%t, unresolved=%+v, got %+v", tc.status, lane, unresolved, got)
			}
		})
	}
}

func TestObligationModeAtEvent(t *testing.T) {
	k := obligationSecretScene()
	k.Memories[0].At, k.Memories[1].At = "M103", "M103"
	k.Memories[0].Q = ""
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M103", Memory: memory.Memory{Kind: "event"}})
	k.Awareness[0].Kind = "hide_from"
	for _, tc := range []struct {
		name   string
		about  string
		to     memory.Who
		reveal bool
		hidden bool
	}{
		{"holder through to", "N_other", memory.Who{"N2"}, false, true},
		{"non-holder", "N_other", nil, false, false},
		{"viewer is subject", "N3", memory.Who{"N2"}, false, false},
		{"source disclosed", "N1", nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := k
			k.Memories = slices.Clone(k.Memories)
			k.Memories[0].About, k.Memories[0].To = tc.about, tc.to
			if tc.reveal {
				k.Awareness = append(slices.Clone(k.Awareness), memory.KnownAwareness{
					Target: "M102", Turn: 16, Kind: "knows", Knows: memory.Knows{Who: "N3"},
				})
			}
			got := NewAwarenessBook(k).PersonKnowsRecord("N3", "M101", AwarenessPlacement{AlongsideParent: true})
			if got.SecretLane != tc.hidden || (got.Status == HiddenOrUnaware) != tc.hidden {
				t.Fatalf("protected=%t, got %+v", tc.hidden, got)
			}
		})
	}
}

func TestObligationSameSubjectIndirectBoundary(t *testing.T) {
	for _, field := range []string{"was", "basis", "object", "at"} {
		t.Run(field, func(t *testing.T) {
			k := obligationSecretScene()
			k.Awareness = []memory.KnownAwareness{
				{Target: "M100", Turn: 14, Kind: "hide_from", Knows: memory.Knows{Who: "N3"}},
			}
			k.Memories = append(k.Memories, memory.KnownMemory{ID: "M100", Turn: 14, Memory: memory.Memory{Kind: "fact"}})
			source := &k.Memories[1]
			want := k.Awareness[0]
			switch field {
			case "was":
				source.Was = []string{"M100"}
				want.Target = source.ID
			case "basis":
				source.Basis = &memory.Basis{Ref: "M100"}
			case "object":
				k.Names = append(k.Names, memory.KnownName{ID: "N4", Name: "황동 열쇠", Type: "object"})
				secret := &k.Memories[2]
				secret.About, secret.Job = "N4", source.Job
				source.Body = "세라가 황동 열쇠를 맡았다."
				want.Target = source.ID
			case "at":
				source.At = "M103"
				k.Memories = append(k.Memories, memory.KnownMemory{ID: "M103", Turn: 15, Memory: memory.Memory{
					Kind: "event", Basis: &memory.Basis{Ref: "M100"},
				}})
			}
			got := NewAwarenessBook(k).PersonKnowsRecord("N3", "M101", AwarenessPlacement{})
			if got.Status != HiddenOrUnaware || !got.SecretLane || !slices.Equal(got.Unresolved, []memory.KnownAwareness{want}) {
				t.Fatalf("expected the exact inherited boundary %+v, got %+v", want, got)
			}
			k.Awareness = nil
			got = NewAwarenessBook(k).PersonKnowsRecord("N3", "M101", AwarenessPlacement{})
			if got.Status != PublicDefault || got.SecretLane || len(got.Unresolved) != 0 {
				t.Fatalf("expected a public obligation without the boundary, got %+v", got)
			}
		})
	}
}

func TestObligationCompositeAbout(t *testing.T) {
	for _, gate := range []string{"knows", "same subject"} {
		t.Run(gate, func(t *testing.T) {
			k := obligationSecretScene()
			target, source := &k.Memories[0], &k.Memories[1]
			target.About, target.To = "N1,N2", nil
			k.Awareness[0].Kind = "hide_from"
			k.Awareness = k.Awareness[:1]
			if gate == "knows" {
				target.At, source.At, target.Q = "M103", "M103", ""
				k.Awareness = append(k.Awareness, memory.KnownAwareness{
					Target: source.ID, Turn: 15, Kind: "knows", Knows: memory.Knows{Who: "세라"},
				})
				k.Memories = append(k.Memories, memory.KnownMemory{ID: "M103", Memory: memory.Memory{Kind: "event"}})
			} else {
				k.Awareness = append(k.Awareness, memory.KnownAwareness{
					Target: source.ID, Turn: 15, Kind: "hide_from", Knows: memory.Knows{Who: "세라"},
				})
			}
			k.Awareness = append(k.Awareness, memory.KnownAwareness{
				Target: source.ID, Turn: 15, Kind: "hide_from", Knows: memory.Knows{Who: "이안"},
			})
			book := NewAwarenessBook(k)
			placement := AwarenessPlacement{AlongsideParent: true}
			for _, viewer := range []string{"N1", "N2", "N3"} {
				got := book.PersonKnowsRecord(viewer, target.ID, placement)
				want := PublicDefault
				if viewer == "N3" {
					want = HiddenOrUnaware
				}
				if got.Status != want || !got.SecretLane || !slices.Equal(got.Unresolved, k.Awareness[:1]) {
					t.Fatalf("viewer %s: expected %s with only N3's boundary, got %+v", viewer, want, got)
				}
			}
		})
	}
}

func TestObligationDenseSiblings(t *testing.T) {
	for _, group := range []string{"quote", "event"} {
		t.Run(group, func(t *testing.T) {
			k := obligationSecretScene()
			if group == "event" {
				for i := range k.Memories {
					k.Memories[i].At, k.Memories[i].Q = "M103", ""
				}
				k.Memories = append(k.Memories, memory.KnownMemory{ID: "M103", Memory: memory.Memory{Kind: "event"}})
			}
			target := k.Memories[0]
			k.Awareness[0].Kind = "hide_from"
			k.Awareness = append(k.Awareness, k.Awareness[0])
			for i := 0; i < 10; i++ {
				sibling := target
				sibling.ID = fmt.Sprintf("M%d", 110+i)
				k.Memories = append(k.Memories, sibling)
				k.Awareness = append(k.Awareness, memory.KnownAwareness{
					Target: sibling.ID, Turn: sibling.Turn, Kind: "knows", Knows: memory.Knows{Who: "N1"},
				})
			}
			book := NewAwarenessBook(k)
			path := awarenessPath{target.ID: true, "M199": true}
			start := time.Now()
			rows := book.obligationProtection(book.byID[target.ID], path)
			t.Logf("resolved %s siblings in %v", group, time.Since(start))
			if !slices.Equal(rows, k.Awareness[:1]) || len(path) != 2 || !path[target.ID] || !path["M199"] {
				t.Fatalf("expected one boundary and the original path, got rows=%+v path=%v", rows, path)
			}
			got := book.PersonKnowsRecord("N3", target.ID, AwarenessPlacement{AlongsideParent: true})
			if got.Status != HiddenOrUnaware || !got.SecretLane || !slices.Equal(got.Unresolved, k.Awareness[:1]) {
				t.Fatalf("expected the exact secret lane boundary, got %+v", got)
			}
		})
	}
}

func TestObligationRecipientFailsClosed(t *testing.T) {
	k := obligationSecretScene()
	k.Memories[0].To = memory.Who{"N3"}
	k.Awareness = k.Awareness[:1]
	k.Awareness[0].Kind = "hide_from"
	// Addressing N3 does not disclose the sibling fact to N3.
	got := NewAwarenessBook(k).PersonKnowsRecord("N3", "M101", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !got.SecretLane || !slices.Equal(got.Unresolved, k.Awareness) {
		t.Fatalf("expected the recipient to remain in the secret lane, got %+v", got)
	}
}

func TestObligationSiblingCycle(t *testing.T) {
	k := obligationSecretScene()
	first, second := &k.Memories[0], &k.Memories[1]
	second.Mode = "의무"
	// Both siblings qualify through full knowledge and the same event and quote.
	k.Awareness = append(k.Awareness, memory.KnownAwareness{
		Target: first.ID, Turn: 15, Kind: "knows", Knows: memory.Knows{Who: "N1"},
	})
	first.At, second.At = "M103", "M103"
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M103", Memory: memory.Memory{Kind: "event"}})
	book := NewAwarenessBook(k)
	want := k.Awareness[:1]
	if got := book.PersonKnowsRecord("N3", first.ID, AwarenessPlacement{}); !got.SecretLane || !slices.Equal(got.Unresolved, want) {
		t.Fatalf("cycle or duplicate inheritance: %+v", got)
	}
	rows, secret := book.formerlyProtection(first.ID)
	if !secret || !slices.Equal(book.appendUnresolved(nil, rows), want) {
		t.Fatalf("formerly lost the sibling boundary: secret=%t, rows=%+v", secret, rows)
	}
	path := awarenessPath{"dependent": true}
	rows, secret = book.basisSource(first.ID, 16, path)
	if !secret || !slices.Equal(book.appendUnresolved(nil, rows), want) || len(path) != 1 || !path["dependent"] {
		t.Fatalf("basis lost the sibling boundary or retained a cycle marker: secret=%t, rows=%+v, path=%v", secret, rows, path)
	}
}

func TestObligationQuoteDelivery(t *testing.T) {
	db := testDB(t)
	for _, holderKnows := range []bool{true, false} {
		s := chatOf(t, [][2]string{
			{"창고에서 무슨 일이 있었어?", obligationSecretQuote},
			{"도윤에게 말했어?", "아직 말하지 않았어."},
			{"이제 도윤에게 말하자.", "창고에서 있었던 일을 도윤에게 공개했다."},
		}, "창고에서 있었던 일을 기억해?")
		s.Key = fmt.Sprintf("chat:obligation-quote/%t", holderKnows)
		const obligation = "창고에서 있었던 일을 비밀로 유지해야 한다."
		knows := ""
		if holderKnows {
			knows = `,"knows":[{"who":"n1"},{"who":"n2"}]`
		}
		job, items, _ := a24Save(t, db, turnSource(s, 0), fmt.Sprintf(`{
			"entities":[{"id":"n1","name":"세라","type":"person"},{"id":"n2","name":"이안","type":"person"},{"id":"n3","name":"도윤","type":"person"}],
			"memories":[
				{"id":"m101","kind":"fact","mode":"의무","about":"n1","to":["n2"],"status":"active","body":%q,"q":%q},
				{"id":"m102","kind":"fact","mode":"정체","about":"n1","body":"창고에서 있었던 일은 둘만의 비밀이다.","q":%q,"unaware":["n3"]%s}
			]}`, obligation, obligationSecretQuote, obligationSecretQuote, knows))
		_, people := p17Names(items)
		target, source := items.Memories[0].ID, items.Memories[1].ID
		scope := memory.ScopeOf(s)
		assertDelivery := func(hidden bool) {
			t.Helper()
			k, _, err := db.knownScope(scope, true)
			if err != nil {
				t.Fatal(err)
			}
			book := NewAwarenessBook(k)
			m := book.byID[target]
			if m == nil || m.Mode != "의무" || m.Slot != "" || m.At != "" || m.Job != job.ID || m.Q != obligationSecretQuote {
				t.Fatalf("obligation fixture did not round-trip: %+v", m)
			}
			aw := book.PersonKnowsRecord(people["도윤"], target, AwarenessPlacement{})
			if aw.SecretLane != hidden || (aw.Status == HiddenOrUnaware) != hidden || (len(aw.Unresolved) > 0) != hidden {
				t.Fatalf("holder knows=%t, protected=%t, got %+v", holderKnows, hidden, aw)
			}
			for _, budget := range []int{0, 4000} {
				d, err := db.Deliver(scope, DeliveryRequest{Input: obligation, Chars: 4000, Secret: budget})
				if err != nil {
					t.Fatal(err)
				}
				if line := lineOf(d, target); hidden && budget == 0 {
					if line != "" {
						t.Fatalf("obligation leaked into general delivery: %s", line)
					}
				} else if !strings.Contains(line, obligation) || d.SecretIDs[target] != hidden ||
					strings.Contains(line, "unaware: 도윤") != hidden {
					t.Fatalf("holder knows=%t, protected=%t, budget=%d, line=%q\n%s", holderKnows, hidden, budget, line, d.Block)
				}
			}
		}
		assertDelivery(true)
		a24Save(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]}]}`, target, people["도윤"]))
		assertDelivery(true)
		a24Save(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]}]}`, source, people["도윤"]))
		assertDelivery(false)
	}
}

func TestAwarenessEval18SuffixDedupKeepsSubjects(t *testing.T) {
	var rows []memory.KnownAwareness
	secrets := map[string]bool{}
	for _, target := range []string{"M1", "M2", "M3", "M4"} {
		secrets[target] = true
		for _, item := range [][2]string{{"knows", "이솔"}, {"knows", "마르타"}, {"unaware", "테오"}, {"hide_from", "테오"}} {
			rows = append(rows, memory.KnownAwareness{Target: target, Kind: item[0], Knows: memory.Knows{Who: item[1]}})
		}
	}
	label := namedBoundary(renderedRecord{memory: &memory.KnownMemory{ID: "M5"}, carried: rows}, nil, secrets,
		map[string]string{"M3": "첫 사실", "M4": "둘째 사실"})
	// 1.11 F2: each subject's clauses are bound by "; ", subjects by " | "
	const clause = "knows: 이솔, 마르타; unaware, hide from: 테오"
	want := clause + " | " + clause + " (what: 첫 사실) | " + clause + " (what: 둘째 사실)"
	for _, got := range []string{label.compact, label.groupHeader(nil)} {
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func awareness18Scene(t *testing.T, db *DB, edge, via, extent string, reveal, merged bool) ([]memory.ScopedTurn, memory.Source, string) {
	t.Helper()
	var pairs [][2]string
	for i := range 12 {
		pairs = append(pairs, [2]string{fmt.Sprintf("장면 %d", i), fmt.Sprintf("대답 %d", i)})
	}
	s := chatOf(t, pairs, "은열쇠와 창고의 상태는?")
	s.Key = fmt.Sprintf("chat:aw18/%s/%s/%s/%t/%t", edge, via, extent, reveal, merged)
	const names = `"entities":[{"id":"n1","name":"은열쇠","type":"object"},{"id":"n2","name":"도윤","type":"person"},{"id":"n3","name":"이안","type":"person"},{"id":"n4","name":"윤","type":"person"}]`
	const hidden = `,"hide_from":["n2"]`
	const publicFact = `{"id":"m2","kind":"fact","about":"이안","slot":"소지","body":"은열쇠는 창고에 보관한다"}`
	const secretFact = `{"id":"m1","kind":"fact","about":"n1","slot":"위치","body":"은열쇠는 비밀 창고에 있다"` + hidden + `}`
	var id, revealRef, who string
	switch edge {
	case "direct":
		_, it, _ := a24Save(t, db, turnSource(s, 1), `{`+names+`,"memories":[`+secretFact+`]}`)
		_, people := p17Names(it)
		who = people["도윤"]
		id = it.Memories[0].ID
		if merged {
			_, ids := p17Names(it)
			if _, err := db.MergeNames(s.Key, ids["윤"], ids["도윤"]); err != nil {
				t.Fatal(err)
			}
		}
	case "was", "basis":
		_, it, _ := a24Save(t, db, turnSource(s, 1), `{`+names+`,"memories":[`+secretFact+`]}`)
		_, people := p17Names(it)
		who = people["도윤"]
		prior := it.Memories[0].ID
		if edge == "was" {
			_, mid, _ := a24Save(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"은열쇠","slot":"위치","body":"은열쇠는 북쪽 창고에 있다","was":[%q]}]}`, prior))
			_, now, _ := a24Save(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"은열쇠","slot":"위치","body":"은열쇠는 남쪽 창고에 있다","was":[%q]}]}`, mid.Memories[0].ID))
			id = now.Memories[0].ID
			if merged {
				_, ids := p17Names(it)
				if _, err := db.MergeNames(s.Key, ids["윤"], ids["도윤"]); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			_, now, _ := a24Save(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":"이안","about":"은열쇠","body":"은열쇠와 창고는 위험하다고 본다","basis":{"via":"추론","ref":%q}}]}`, prior))
			id = now.Memories[0].ID
		}
	case "forward", "reverse", "forward source", "reverse source":
		first, second := secretFact, publicFact
		if strings.HasPrefix(edge, "reverse") {
			first = `{"id":"m1","kind":"fact","about":"n3","slot":"소지","body":"이안은 은열쇠를 숨겼다"` + hidden + `}`
			second = `{"id":"m2","kind":"fact","about":"n1","slot":"용도","body":"은열쇠는 창고를 연다"}`
		}
		_, it, _ := a24Save(t, db, turnSource(s, 1), `{`+names+`,"memories":[`+first+`,`+second+`]}`)
		_, people := p17Names(it)
		who = people["도윤"]
		id = it.Memories[1].ID
		if strings.HasSuffix(edge, " source") {
			revealRef = it.Memories[0].ID
		}
	case "below", "at":
		eventExtra, childExtra := "", hidden
		if edge == "at" {
			eventExtra, childExtra = hidden, ""
		}
		_, it, _ := a24Save(t, db, turnSource(s, 1), `{`+names+`,"memories":[{"id":"m1","kind":"event","body":"이안은 은열쇠를 창고에 맡겼다"`+eventExtra+`},{"id":"m2","kind":"fact","about":"n1","slot":"위치","body":"은열쇠는 창고 안에 있다","at":"m1"`+childExtra+`}]}`)
		id = it.Memories[0].ID
		if edge == "at" {
			id = it.Memories[1].ID
			if _, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil {
				t.Fatal(err)
			}
		}
	default:
		t.Fatalf("unknown fixture edge %s", edge)
	}
	if reveal {
		if revealRef == "" {
			revealRef = id
		}
		if merged {
			who = "윤"
		}
		a24Save(t, db, turnSource(s, 5), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":%q,"extent":%q}]}]}`, revealRef, who, via, extent))
	}
	return memory.ScopeOf(s), turnSource(s, 11), id
}
