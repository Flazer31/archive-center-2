package store

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

func TestDeliverRender19Metadata(t *testing.T) {
	m := memory.KnownMemory{Turn: 2, Date: "date = 2024/04/12", Memory: memory.Memory{
		Kind: "fact", Mode: "정체", Slot: " 정체 ", About: "n1", Status: "active",
		Body: `A-402호 said "상태 and 정체:"`, Basis: &memory.Basis{Via: "전언"},
		Affect: &memory.Affect{Persistence: "남음"}, Expressed: "속으로만",
	}}
	names := map[string]string{"n1": "이름"}
	doc := memory.DocText(m, names)
	line := deliveryLineOn(calDay(2024, 4, 13), m, names, "", nil, true)
	// the decorative identity mode is left out of the delivery copy
	want := `- (T2, 2024/04/12, 1d ago) fact 이름 A-402호 said "상태 and 정체:" | basis hearsay | feeling lingering | expressed inward`
	if line != want || memory.DocText(m, names) != doc || m.Basis.Via != "전언" || m.Affect.Persistence != "남음" {
		t.Fatalf("line %q, doc %q", line, memory.DocText(m, names))
	}
	m.Mode, m.Slot = "상태", "지금/위치"
	for _, status := range []string{"fulfilled", "partial", "paused", "resumed", "cancelled", "missed", "impossible", "refused", "changed", "resolved"} {
		m.Status = status
		got := deliveryLineOn(calDay(2024, 4, 15), m, names, "", nil, true)
		// 1.11: "now/..." already says the fact is a state
		for _, part := range []string{"3d ago", "fact 이름 now/location:", "status " + status} {
			if !strings.Contains(got, part) {
				t.Errorf("want %q in %q", part, got)
			}
		}
	}
	for mode, head := range map[string]string{"identité": "fact/identité", "정체": "fact", "世界設定": "fact/世界設定"} {
		m.Mode, m.Slot = mode, mode
		if got := deliveryLine(m, names, "", nil); !strings.Contains(got, head+" 이름 "+m.Body) {
			t.Errorf("duplicate label in %q", got)
		}
	}
}

func TestDeliverRender19ControlledSlots(t *testing.T) {
	for _, tc := range []struct {
		name, mode, slot, want string
	}{
		{"world_rule", "", " 세계 규칙 ", "fact Mina world rule:"},
		{"identity", "", "정체", "fact Mina identity:"},
		{"relation", "", "관계", "fact Mina relation:"},
		{"shared_goal", "공동 목표", "정체", "fact/shared goal Mina identity:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := []string{"지금/위치", "정체"}
			effects := []memory.Effect{
				{About: "Mina", Slot: "지금/몸", Value: "rested"},
				{About: "Mina", Slot: "관계", Value: "allied"},
			}
			m := memory.KnownMemory{Turn: 2, Date: "date = 2024/04/12", Changed: slices.Clone(changed), Memory: memory.Memory{
				Kind: "fact", Mode: tc.mode, Slot: tc.slot, About: "Mina",
				Body: "The plan changed", Effects: slices.Clone(effects),
			}}
			records := []renderedRecord{{memory: &m}}
			english, hangul := englishDelivery("What changed?", records, nil, nil, Delivery{}, nil)
			if !english || hangul {
				t.Fatalf("locale: english=%v, hangul=%v", english, hangul)
			}
			for _, stamp := range []struct {
				day int
				age string
			}{{12, "today"}, {13, "1d ago"}} {
				line := deliveryLineOn(calDay(2024, 4, stamp.day), m, nil, "", nil, english)
				for _, want := range []string{
					"2024/04/12, " + stamp.age, tc.want, "[Mina now/body -> rested]",
					"[Mina relation -> allied]", "changed later: now/location, identity",
				} {
					if !strings.Contains(line, want) {
						t.Errorf("missing %q in %q", want, line)
					}
				}
				if strings.ContainsFunc(line, func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) {
					t.Errorf("English delivery contains Hangul: %q", line)
				}
				if !slices.Equal(m.Changed, changed) || !reflect.DeepEqual(m.Effects, effects) {
					t.Fatalf("delivery modified input slices: changed=%v, effects=%+v", m.Changed, m.Effects)
				}
			}
		})
	}
}

func TestDeliverRender19NowSlot(t *testing.T) {
	for _, tc := range []struct {
		slot, want string
		english    bool
	}{
		// 1.11: the state mode is not repeated before a "지금/" slot
		{"지금/상태", "- (T2, 2024/04/12, today) fact Mina now/state: Resting", true},
		{"지금/ 관계 ", "- (T2, 2024/04/12, today) fact Mina now/relation: Resting", true},
		{"지금/별명", "- (T2, 2024/04/12, 오늘) fact Mina 지금/별명: Resting", false},
	} {
		t.Run(tc.slot, func(t *testing.T) {
			m := memory.KnownMemory{Turn: 2, Date: "date = 2024/04/12", Memory: memory.Memory{
				Kind: "fact", Mode: "상태", Slot: tc.slot, About: "Mina", Body: "Resting",
			}}
			english, hangul := englishDelivery("What changed?", []renderedRecord{{memory: &m}}, nil, nil, Delivery{}, nil)
			if english != tc.english || hangul != !tc.english {
				t.Fatalf("locale: english=%v, hangul=%v", english, hangul)
			}
			if line := deliveryLineOn(calDay(2024, 4, 12), m, nil, "", nil, english); line != tc.want {
				t.Fatalf("line %q, want %q", line, tc.want)
			}
		})
	}
}

func TestDeliverRender19CustomKoreanSlot(t *testing.T) {
	m := memory.KnownMemory{Turn: 2, Date: "date = 2024/04/12", Changed: []string{"지금/위치"}, Memory: memory.Memory{
		Kind: "fact", Mode: "정체", Slot: "직업", About: "Mina", Body: "An archivist", Status: "active",
		Effects: []memory.Effect{{About: "Mina", Slot: "지금/몸", Value: "rested"}},
	}}
	english, hangul := englishDelivery("What changed?", []renderedRecord{{memory: &m}}, nil, nil, Delivery{}, nil)
	if english || !hangul {
		t.Fatalf("locale: english=%v, hangul=%v", english, hangul)
	}
	line := deliveryLineOn(calDay(2024, 4, 12), m, nil, "", nil, english)
	// 1.11: the default status active is not written in Korean either
	want := "- (T2, 2024/04/12, 오늘) fact Mina 직업: An archivist [Mina 지금/몸 -> rested] | changed later: 지금/위치"
	if line != want {
		t.Fatalf("line %q, want %q", line, want)
	}
}

func TestDeliverRender19LanguageAndBasis(t *testing.T) {
	for _, tc := range []struct {
		input, body string
		english     bool
	}{
		{"?", "!", false}, {"", "雨が降った", true}, {"Help", "고양이", false}, {"지금?", "Cat", false},
		{"2035/01/01", "🐱", false}, {"Inspect", "The cat is asleep", true},
	} {
		records := []renderedRecord{{memory: &memory.KnownMemory{Memory: memory.Memory{Body: tc.body}}}}
		if got, _ := englishDelivery(tc.input, records, nil, nil, Delivery{}, nil); got != tc.english {
			t.Errorf("locale (%q, %q) = %v", tc.input, tc.body, got)
		}
	}
	for _, english := range []bool{false, true} {
		today := calDay(2024, 4, 12)
		fact := memory.KnownMemory{ID: "M1", Turn: 2, Date: "date = 2024/04/12", Memory: memory.Memory{
			Kind: "fact", Mode: "정체", Slot: "정체", Status: "active", Body: "A very long witness statement from Monday",
		}}
		view := memory.KnownMemory{ID: "M2", Turn: 3, Memory: memory.Memory{Kind: "view", Body: "Her assumption", Basis: &memory.Basis{Ref: fact.ID, Via: "추론"}}}
		basis := `based on B1 "` + fact.Body + `"`
		records := []renderedRecord{{memory: &fact, today: today, english: english}, {memory: &view, basis: basis, english: english}}
		lines := []string{deliveryLineOn(today, fact, nil, "", nil, english), deliveryLineOn(today, view, nil, basis, nil, english)}
		whole := slices.Clone(lines)
		shareDeliveryBasis(lines, []string{fact.ID, view.ID}, records, map[string]string{fact.ID: "B1"}, nil, nil, nil)
		wantAge, wantVia := "오늘", "추론"
		if english {
			wantAge, wantVia = "today", "inference"
		}
		if !strings.Contains(lines[0], wantAge) || !strings.Contains(lines[0], `[text B1="`+fact.Body+`"]`) ||
			!strings.HasSuffix(lines[1], "basis "+wantVia+", based on B1") || lineSize(lines[0])+lineSize(lines[1]) > lineSize(whole[0])+lineSize(whole[1]) {
			t.Fatalf("english %v: whole %q, shared %q", english, whole, lines)
		}
	}
}

func TestDeliverRender19BlockRunes(t *testing.T) {
	db := testDB(t)
	for _, lines := range [][]string{nil, {"📅 한국어"}} {
		d, err := db.Deliver(nil, DeliveryRequest{Body: lines})
		if err != nil || d.BlockChars != utf8.RuneCountInString(d.Block) || (d.BodyChars > 0) != (len(lines) > 0) {
			t.Fatalf("delivery %+v, err %v", d, err)
		}
	}
}

func TestDeliverRender19LocalizedFormerly(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"Who is Mina?", "She is a witness."}, {"What changed?", "Mina is an archivist."}}, "Who is Mina now?")
	_, prior, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Mina","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","mode":"정체","slot":"정체","body":"A witness"}]}`)
	_, current, _ := a24Save(t, db, turnSource(s, 1), `{"memories":[{"id":"m1","kind":"fact","about":"`+prior.Names[0].ID+`","mode":"정체","slot":"정체","body":"An archivist","status":"active","was":["`+prior.Memories[0].ID+`"]}]}`)
	req := DeliveryRequest{Input: "Who is Mina now?", Payload: []TextPrint{{Role: "user"}}, Chars: 300}
	scope := memory.ScopeOf(s)
	d, err := db.Deliver(scope, req)
	const suffix = " (formerly T1: A witness)"
	if err != nil || !slices.Equal(d.IDs, []string{current.Memories[0].ID}) ||
		!strings.Contains(d.Block, "fact Mina An archivist"+suffix) || !strings.Contains(d.Whole[0], suffix) || d.Chars > req.Chars {
		t.Fatalf("delivery IDs %v, block %q, err %v", d.IDs, d.Block, err)
	}
	req.Chars = d.Chars - 1
	tight, err := db.Deliver(scope, req)
	if err != nil || !slices.Equal(tight.IDs, d.IDs) || strings.Contains(tight.Block, suffix) || tight.Chars > req.Chars {
		t.Fatalf("tight delivery %+v, err %v", tight, err)
	}
}

func TestDeliverRender19MixedFreeText(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name, entity, prior, want string
		view                      bool
	}{
		{name: "unselected_basis", entity: "Mina", prior: "철문은 이미 열려 있었다.", want: "basis 추론", view: true},
		{name: "about_name", entity: "가람", prior: "A witness", want: "fact 가람 An archivist"},
		{name: "formerly", entity: "Mina", prior: "목격자", want: "(formerly T1: 목격자)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := memory.Source{Session: "chat:" + tc.name, Turn: 1,
				Responses: []memory.SourceResponse{{Seq: 1, Data: "The witness spoke."}}}
			second := memory.Source{Session: first.Session, Turn: 2, Dates: map[string]string{"clock": "2024/04/12"},
				Responses: []memory.SourceResponse{{Seq: 1, Data: "The witness reconsidered."}}}
			kind := "fact"
			if tc.view {
				kind = "event"
			}
			_, prior, _ := a24Save(t, db, first, fmt.Sprintf(`{"entities":[{"id":"n1","name":%q}],
				"memories":[{"id":"m1","kind":%q,"about":"n1","mode":"정체","slot":"정체","body":%q}]}`, tc.entity, kind, tc.prior))
			var raw string
			if tc.view {
				raw = fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":%q,"aspect":"belief","body":"Someone left the gate open","basis":{"via":"추론","ref":%q}}]}`,
					prior.Names[0].ID, prior.Memories[0].ID)
			} else {
				raw = fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":%q,"mode":"정체","slot":"정체","body":"An archivist","was":[%q]}]}`,
					prior.Names[0].ID, prior.Memories[0].ID)
			}
			_, current, _ := a24Save(t, db, second, raw)
			id := current.Memories[0].ID
			if _, err := db.SetMemoryHold(first.Session, id, HoldPin); err != nil {
				t.Fatal(err)
			}
			d, err := db.Deliver([]memory.ScopedTurn{{Source: first}, {Source: second}}, DeliveryRequest{
				Input: "What did Mina say?", Chars: 1000, Only: map[string]bool{id: true},
			})
			if err != nil || !slices.Equal(d.IDs, []string{id}) || !strings.Contains(d.Block, tc.want) ||
				!strings.Contains(d.Block, "오늘") || tc.view && !strings.Contains(d.Block, tc.prior) {
				t.Fatalf("delivery IDs %v, block %q, err %v", d.IDs, d.Block, err)
			}
		})
	}
}

func TestDeliverRender19EnglishCeilingRefill(t *testing.T) {
	db := testDB(t)
	var scope []memory.ScopedTurn
	var ids []string
	for i, text := range []string{"At home", "Waiting at the north station by the entrance", ""} {
		src := memory.Source{Session: "chat:budget", Turn: i + 1, Dates: map[string]string{"clock": "2024/04/12"},
			Responses: []memory.SourceResponse{{Seq: 1, Data: "A record was made."}}}
		if text == "" {
			src.Dates["clock"] = "2024/04/15"
			a24Save(t, db, src, `{"memories":[]}`)
		} else {
			_, items, _ := a24Save(t, db, src, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","mode":"상태","slot":"지금/위치","body":%q}]}`, text))
			id := items.Memories[0].ID
			ids = append(ids, id)
			if _, err := db.SetMemoryHold(src.Session, id, HoldPin); err != nil {
				t.Fatal(err)
			}
		}
		scope = append(scope, memory.ScopedTurn{Source: src})
	}
	req := DeliveryRequest{Input: "Check their location", Chars: 1000}
	full, err := db.Deliver(scope, req)
	if err != nil || !slices.Equal(full.IDs, []string{ids[1], ids[0]}) || !strings.Contains(full.Block, "now/location:") ||
		!strings.Contains(full.Block, "3d ago") {
		t.Fatalf("full delivery %+v, err %v", full, err)
	}
	req.Chars = lineSize(full.Lines[0]) - 1
	legacyReq := req
	legacyReq.Input = "위치를 확인한다"
	legacyReq.Chars += lineSize("현재 날짜: 2024/04/15")
	legacy, err := db.Deliver(scope, legacyReq)
	if err != nil || !slices.Equal(legacy.IDs, []string{ids[1]}) {
		t.Fatalf("fixture must fit only the long Korean line: %+v, err %v", legacy, err)
	}
	tight, err := db.Deliver(scope, req)
	const dateLine = "Current date: 2024/04/15"
	if err != nil || !slices.Equal(tight.IDs, []string{ids[0]}) || !slices.Equal(tight.Lines, full.Lines[1:]) ||
		tight.Chars != lineSize(full.Lines[1])+lineSize(dateLine) || !strings.Contains(tight.Block, dateLine) ||
		tight.Chars > req.Chars || tight.SecretChars > req.Secret {
		t.Fatalf("tight delivery %+v, err %v", tight, err)
	}
	if _, err := db.SetMemoryHold(scope[0].Source.Session, ids[0], HoldMute); err != nil {
		t.Fatal(err)
	}
	empty, err := db.Deliver(scope, req)
	if err != nil || len(empty.IDs) != 0 || empty.Chars != 0 || len(empty.Trace) != 1 || empty.Trace[0].Size != lineSize(full.Lines[0]) {
		t.Fatalf("empty English delivery %+v, err %v", empty, err)
	}
}

func TestDeliverRender19AcceptedAliases(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name, canonical, audience, how, want string
		tight                                bool
	}{
		// the decorative identity mode is not written in either locale
		{name: "general_alias", canonical: "가람", how: "alias", want: "fact A witness", tight: true},
		{name: "secret_alias", canonical: "가람", audience: "Jon", how: "alias", want: "fact A witness"},
		{name: "secret_audience", canonical: "Garam", audience: "도윤", how: "alias", want: "fact A witness"},
		{name: "controlled_true_name_label", canonical: "Garam", how: "true_name", want: "fact A witness"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const input = "What did Mina say?"
			src := memory.Source{Session: "chat:" + tc.name, Turn: 1,
				Responses: []memory.SourceResponse{{Seq: 1, Data: "The witness spoke."}}}
			audience := ""
			if tc.audience != "" {
				audience = `,"unaware":["n3"]},{"id":"n3","name":` + fmt.Sprintf("%q", tc.audience)
			}
			_, saved, _ := a24Save(t, db, src, fmt.Sprintf(`{"entities":[{"id":"n1","name":%q},
				{"id":"n2","name":"Mina","same_as":"n1","how":%q%s}],
				"memories":[{"id":"m1","kind":"fact","mode":"정체","body":"A witness"}]}`,
				tc.canonical, tc.how, audience))
			id := saved.Memories[0].ID
			if _, err := db.SetMemoryHold(src.Session, id, HoldPin); err != nil {
				t.Fatal(err)
			}
			scope := []memory.ScopedTurn{{Source: src}}
			req := DeliveryRequest{Input: input, Chars: 1000, Secret: 1000}
			delivered, err := db.Deliver(scope, req)
			lane, other := delivered.Names, delivered.SecretNames
			if tc.audience != "" {
				lane, other = other, lane
			}
			if err != nil || !slices.Equal(delivered.IDs, []string{id}) || len(lane) != 1 || len(other) != 0 ||
				!strings.Contains(delivered.Block, tc.want) || !strings.Contains(lane[0], "Mina = "+tc.canonical) ||
				tc.audience != "" && !strings.Contains(lane[0], "unaware: "+tc.audience) {
				t.Fatalf("alias delivery %+v, err %v", delivered, err)
			}
			if tc.tight {
				req.Chars = delivered.Chars - 1
				tight, err := db.Deliver(scope, req)
				if err != nil || !slices.Equal(tight.IDs, delivered.IDs) || len(tight.Names) != 0 ||
					strings.Contains(tight.Block, tc.canonical) || !strings.Contains(tight.Block, "fact A witness") {
					t.Fatalf("over-budget alias delivery %+v, err %v", tight, err)
				}
			}
		})
	}
}

func TestDeliverRender19BudgetedAwarenessSubject(t *testing.T) {
	db := testDB(t)
	const input = "What happened at the gate?"
	const body = "철문은 이미 열려 있었다."
	src := memory.Source{Session: "chat:subject", Turn: 1, Dates: map[string]string{"clock": "2024/04/12"},
		Responses: []memory.SourceResponse{{Seq: 1, Data: "The watch came to the gate."}}}
	_, saved, _ := a24Save(t, db, src, `{"entities":[{"id":"n1","name":"Jon"}],"memories":[
		{"id":"m1","kind":"event","body":"The watch checked the gate"},
		{"id":"m2","kind":"fact","mode":"상태","at":"m1","body":"`+body+`","hide_from":["n1"]}]}`)
	id := saved.Memories[0].ID
	if _, err := db.SetMemoryHold(src.Session, id, HoldPin); err != nil {
		t.Fatal(err)
	}
	scope := []memory.ScopedTurn{{Source: src}}
	subject := " (what: " + body + ")"
	wide := bundleDelivery(t, db, scope, DeliveryRequest{Input: input, Chars: 1000, Secret: 4000, Only: map[string]bool{id: true}})
	base := 0
	for _, row := range wide.Trace {
		if row.ID == id {
			base = row.Size
		}
	}
	if base == 0 {
		t.Fatal("missing protected pin charge")
	}
	for _, tc := range []struct {
		name, age string
		budget    int
		want      bool
	}{
		{name: "subject_fits", budget: base + utf8.RuneCountInString(subject), age: "오늘", want: true},
		{name: "subject_does_not_fit", budget: base + utf8.RuneCountInString(subject) - 1, age: "today"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := db.Deliver(scope, DeliveryRequest{Input: input, Chars: 1000, Secret: tc.budget, Only: map[string]bool{id: true}})
			if err != nil || !slices.Equal(d.IDs, []string{id}) || !d.SecretIDs[id] ||
				!strings.Contains(d.RetainedBlock, "hide from: Jon") || !strings.Contains(d.RetainedBlock, tc.age) ||
				strings.Contains(d.RetainedBlock, subject) != tc.want || strings.Contains(d.Block, body) != tc.want {
				t.Fatalf("subject delivery %+v, err %v", d, err)
			}
		})
	}
}

func TestDeliverRender19FreeTextFields(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*memory.Memory)
	}{
		{"owner", func(m *memory.Memory) { m.Owner = "N2" }},
		{"target", func(m *memory.Memory) { m.Roles = &memory.Roles{Target: []string{"N2"}} }},
		{"time", func(m *memory.Memory) { m.Time = "어제" }},
		{"setting", func(m *memory.Memory) { m.Setting = "로비" }},
		{"scope", func(m *memory.Memory) { m.Scope = "철문 근처" }},
		{"terms", func(m *memory.Memory) { m.Terms = "문을 닫으면" }},
		{"outcome", func(m *memory.Memory) { m.Outcome = "철문을 닫음" }},
		{"custom_slot", func(m *memory.Memory) { m.Slot = "별명" }},
		{"effect_about", func(m *memory.Memory) { m.Effects = []memory.Effect{{About: "N2"}} }},
		{"effect_value", func(m *memory.Memory) { m.Effects = []memory.Effect{{Value: "닫힘"}} }},
		{"effect_previous_value", func(m *memory.Memory) { m.Effects = []memory.Effect{{Before: "열림", Value: "Closed"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := memory.KnownMemory{Memory: memory.Memory{Kind: "fact", Body: "The gate", Mode: "상태", Slot: "지금/위치",
				Basis: &memory.Basis{Via: "추론"}, Affect: &memory.Affect{Persistence: "남음"}, Expressed: "속으로만"}}
			records := []renderedRecord{{memory: &m}}
			names := map[string]string{"N2": "가람"}
			if english, _ := englishDelivery("Inspect", records, names, nil, Delivery{}, nil); !english {
				t.Fatal("controlled metadata affected the locale")
			}
			tc.set(&m.Memory)
			if english, _ := englishDelivery("Inspect", records, names, nil, Delivery{}, nil); english {
				t.Fatal("rendered free text did not affect the locale")
			}
		})
	}
}
