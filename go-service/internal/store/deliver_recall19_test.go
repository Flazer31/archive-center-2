package store

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

func TestRecall19LaneCompetition(t *testing.T) {
	lanes := map[int][]candidate{}
	for _, row := range []struct {
		id   string
		lane int
	}{
		{"event1", laneEvent}, {"view1", laneView}, {"event2", laneEvent},
		{"fact1", laneFact}, {"fact2", laneFact}, {"rule1", laneRule}, {"rule2", laneRule},
		{"open1", laneOpen}, {"open2", laneOpen}, {"rule3", laneRule}, {"open3", laneOpen},
	} {
		c := candidate{id: row.id}
		lanes[row.lane] = append(lanes[row.lane], c)
	}
	absent := map[int][]candidate{
		laneFact: {{id: "absentFact1"}, {id: "absentFact2"}, {id: "absentFact3"}},
		laneView: {{id: "absentView"}},
	}
	pick := candidate{id: "pick"}
	why := map[string]string{"pick": WhyInputFact, "rule1": WhyHere, "rule2": WhyHere, "rule3": WhyHere}
	current := map[string]bool{"open1": true, "open2": true, "open3": true}
	sim := map[string]float64{"event1": .54, "view1": .5, "event2": .48, "fact1": .36, "fact2": .31, "rule1": .26, "rule2": .24, "rule3": .21, "open1": .19, "open2": .17, "open3": .1}
	tests := []struct {
		name      string
		active    bool
		baseCount int
		want      []string
	}{
		{"active", true, 3, []string{"pick", "absentFact1", "absentFact2", "absentView", "absentFact3",
			"open1", "event1", "view1", "rule1", "open2", "rule2", "fact1", "fact2", "open3", "event2", "rule3"}},
		{"no_scene", false, 3, []string{"pick", "event1", "view1", "fact1", "fact2", "open1", "event2", "rule1",
			"open2", "rule2", "open3", "rule3"}},
		{"no_baseline", false, 0, []string{"pick", "event1", "view1", "event2", "fact1", "fact2", "rule1",
			"rule2", "open1", "rule3", "open2", "open3"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var first map[int][]candidate
			if tc.active {
				first = absent
			}
			got := relevanceLaneOrder([]candidate{pick}, first, lanes, map[string]bool{"pick": true},
				why, current, sim, .5, tc.baseCount, tc.active)
			if ids := recall19IDs(got); !slices.Equal(ids, tc.want) || why["pick"] != WhyInputFact {
				t.Fatalf("order %v, want %v; reasons %v", ids, tc.want, why)
			}
		})
	}
}

func TestRecall19RelevanceBand(t *testing.T) {
	tests := []struct {
		name  string
		lanes map[int][]candidate
		sim   map[string]float64
		want  []string
	}{
		{
			name: "close_facts_get_both_slots",
			lanes: map[int][]candidate{
				laneFact: {{id: "fact1"}, {id: "fact2"}},
				laneRule: {{id: "rule1"}, {id: "rule2"}, {id: "rule3"}, {id: "rule4"}, {id: "rule5"}},
			},
			// rule .50 vs fact .48: gap .02 <= band, so the general round interleaves
			sim:  map[string]float64{"fact1": .48, "fact2": .48, "rule1": .50, "rule2": .50, "rule3": .49, "rule4": .49, "rule5": .48},
			want: []string{"fact1", "fact2", "rule1", "rule2", "rule3", "rule4", "rule5"},
		},
		{
			name: "fact_beyond_band_waits",
			lanes: map[int][]candidate{
				laneFact: {{id: "fact"}},
				laneRule: {{id: "rule1"}, {id: "rule2"}},
			},
			// rule .50 vs fact .47: gap .03 > band
			sim:  map[string]float64{"fact": .47, "rule1": .50, "rule2": .46},
			want: []string{"rule1", "fact", "rule2"},
		},
		{
			name: "stronger_event_outranks_fact",
			lanes: map[int][]candidate{
				laneFact:  {{id: "fact"}},
				laneEvent: {{id: "event1"}, {id: "event2"}},
			},
			// event .50 vs fact .45: gap .05 > band
			sim:  map[string]float64{"fact": .45, "event1": .50, "event2": .44},
			want: []string{"event1", "fact", "event2"},
		},
		{
			name: "weak_heads_yield_across_rounds",
			lanes: map[int][]candidate{
				laneFact:  {{id: "fact"}},
				laneOpen:  {{id: "open"}},
				laneEvent: {{id: "event1"}, {id: "event2"}, {id: "event3"}},
				laneRule:  {{id: "rule"}},
			},
			sim:  map[string]float64{"fact": .33, "open": .25, "event1": .52, "event2": .49, "event3": .47, "rule": .27},
			want: []string{"event1", "event2", "event3", "fact", "open", "rule"},
		},
		{
			name: "emission_opens_band_for_next_slot",
			lanes: map[int][]candidate{
				laneFact:  {{id: "fact"}},
				laneEvent: {{id: "event1"}, {id: "event2"}},
				laneView:  {{id: "view"}},
			},
			sim:  map[string]float64{"fact": .41, "event1": .52, "event2": .43, "view": .42},
			want: []string{"event1", "view", "fact", "event2"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := relevanceLaneOrder(nil, nil, tc.lanes, map[string]bool{}, nil, nil, tc.sim, .2, 1, false)
			if ids := recall19IDs(got); !slices.Equal(ids, tc.want) {
				t.Fatalf("order %v, want %v", ids, tc.want)
			}
		})
	}
}

func recall19IDs(order []candidate) []string {
	ids := make([]string, 0, len(order))
	for _, c := range order {
		ids = append(ids, c.id)
	}
	return ids
}

func TestRecall19RecencyAndLegacyOrder(t *testing.T) {
	const n = 25
	k := memory.Known{Memories: []memory.KnownMemory{
		open19Mem("early", "fact", "The first project draft", nil),
		open19Mem("recent", "fact", "The latest project state", nil),
		open19Mem("event", "event", "An unrelated event", nil),
		open19Mem("view", "view", "An unrelated opinion", nil),
	}}
	k.Memories[1].Job, k.Memories[1].Turn = 2, n
	all := map[string]bool{"early": true, "recent": true, "event": true, "view": true}
	for _, tc := range []struct {
		name string
		sim  map[string]float64
		want []string
	}{
		{"exact_match", map[string]float64{"early": .54, "recent": .46, "event": .25, "view": .2}, []string{"early", "recent", "event", "view"}},
		{"near_tie", map[string]float64{"early": .54, "recent": .52, "event": .25, "view": .2}, []string{"recent", "early", "event", "view"}},
		{"updated_state", map[string]float64{"early": .54, "recent": .50, "event": .25, "view": .2}, []string{"recent", "early", "event", "view"}},
		// sim gap .05 outweighs the 0.06 recency weight (would lose at 0.08)
		{"beyond_recency", map[string]float64{"early": .54, "recent": .49, "event": .25, "view": .2}, []string{"early", "recent", "event", "view"}},
		{"legacy", nil, []string{"recent", "early", "event", "view"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			sum := []float64{1.25, 2.5}
			read := func(ids []string) (map[string]float64, []float64, int, error) {
				calls++
				if !slices.Equal(ids, recall19IDsFromKnown(k)) {
					t.Fatalf("similarity population %v", ids)
				}
				return tc.sim, sum, len(tc.sim), nil
			}
			got, _, _, _, center, _, err := generalOrder(k, map[int64]int{1: 0, 2: n - 1}, nil, n, n,
				"compare", nil, nil, all, all, func(*memory.KnownMemory) bool { return false }, read)
			if err != nil || !slices.Equal(recall19IDs(got), tc.want) || calls != 1 ||
				center.count != len(tc.sim) || !slices.Equal(center.sum, sum) {
				t.Fatalf("order %v, want %v; reads %d, center %+v, err %v", recall19IDs(got), tc.want, calls, center, err)
			}
		})
	}
}

func recall19IDsFromKnown(k memory.Known) []string {
	var ids []string
	for _, m := range k.Memories {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestRecall19CompositeAnchors(t *testing.T) {
	names := []memory.KnownName{{ID: "N1", Name: "Evan", Type: "person"}, {ID: "N2", Name: "Port Hall", Type: "place"}}
	k := memory.Known{Names: names, Memories: []memory.KnownMemory{
		open19Mem("rules", "fact", "No running inside", func(m *memory.Memory) { m.About, m.Mode = "N1,N2", "세계 규칙" }),
		open19Mem("shown", "event", "A door opened", func(m *memory.Memory) { m.Roles = &memory.Roles{Place: []string{"N2"}} }),
	}}
	k.Memories[1].Job, k.Memories[1].Turn = 2, 2
	place := map[int64]int{1: 0, 2: 1}
	scope := make([]memory.ScopedTurn, 2)
	a := newSceneAnchors(k, place, scope, 1, 2, "", nil, nil)
	rule := &k.Memories[0]
	if !reflect.DeepEqual(a.entitiesOf(rule), map[string]bool{"N1": true, "N2": true}) ||
		!a.reaches(rule, 0) || a.why(rule, 0, false) != WhyHere || a.byNameOnly(rule, 0) {
		t.Fatalf("rule missed its place anchor: %+v", a.entities)
	}
	a.absent = map[string][]string{"N1": {"Evan"}}
	if !a.refersToAbsent(rule) {
		t.Fatal("fact missed its absent subject")
	}
	view := *rule
	view.Kind = "view"
	if !a.refersToAbsent(&view) {
		t.Fatal("view missed its absent subject")
	}
	for _, invalid := range []string{"N1,unknown", "Seoul, South Korea", "N1,"} {
		view.About = invalid
		if a.refersToAbsent(&view) || !reflect.DeepEqual(a.entitiesOf(&view), map[string]bool{invalid: true}) {
			t.Errorf("split invalid subject %q", invalid)
		}
	}
	order, _, why := open19Order(t, k, "Evan", nil, nil)
	if !slices.Equal(recall19IDs(order), []string{"rules"}) || why["rules"] != WhyInputFact || rule.About != "N1,N2" {
		t.Fatalf("input pick %v, reasons %v, stored subject %q", recall19IDs(order), why, rule.About)
	}
	for _, tc := range []struct {
		name  string
		names []memory.KnownName
		want  []string
	}{
		{"blank_name", []memory.KnownName{{ID: "N1", Name: " ", Type: "person"}, {ID: "N2", Name: "Alice", Type: "person"}}, []string{"N1,N2"}},
		{"blank_type", []memory.KnownName{{ID: "N1", Name: "Sam", Type: "person"}, {ID: "N2", Name: "Alice"}}, []string{"N1", "N2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newSceneAnchors(memory.Known{Names: tc.names}, place, scope, 1, 2, "", nil, nil)
			if got := a.aboutEntityIDs("N1,N2"); !slices.Equal(got, tc.want) {
				t.Fatalf("aboutEntityIDs(N1,N2) = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecall19CompositeAbout(t *testing.T) {
	names := map[string]string{"N1": "Sam", "N2": "Evan", "N3": " "}
	for _, about := range []string{"N1,,N2", ",N1,N2", "N1,N2,", "N1, ,N2", "N1,unknown", "N1,N3"} {
		m := memory.KnownMemory{Memory: memory.Memory{Kind: "fact", About: about, Body: "A witness arrived"}}
		for _, english := range []bool{false, true} {
			_, doc := deliveryDocRecord(calDay(2023, 10, 13), m, names, english)
			if doc.About != about {
				t.Errorf("about %q, English %t: got %q, want raw subject", about, english, doc.About)
			}
		}
	}
}

func TestRecall19EnglishDoc(t *testing.T) {
	today := calDay(2023, 10, 13)
	names := map[string]string{"N1": "Sam", "N2": "Evan", "N3": "가람"}
	for _, tc := range []struct {
		name, about, slot, body, when, want string
	}{
		{"slash_space", "N1", "", "  Sam is ready ", " 2023/10/13 ", "Sam is ready"},
		{"hyphen_punctuation", "N1", "", "Sam, ready", "2023-10-13", "Sam, ready"},
		{"unicode_space", "N1", "", "Sam\u2003is ready", "", "Sam\u2003is ready"},
		{"longer_name", "N1", "", "Samantha is ready", "", "Sam Samantha is ready"},
		{"digit", "N1", "", "Sam2 is ready", "", "Sam Sam2 is ready"},
		// A subject that opens the body (including a possessive) is not repeated.
		{"possessive", "N2", "", "Evan's son is ready", "", "Evan's son is ready"},
		{"curly_possessive", "N2", "", "Evan’s son is ready", "", "Evan’s son is ready"},
		{"whole_body", "N1", "", "Sam", "", "Sam"},
		{"slot", "N1", "state", "Sam is ready", "", "state: Sam is ready"},
		{"inside", "N2", "", "The son of Evan is ready", "", "Evan The son of Evan is ready"},
		{"prefix_only", "N1", "", "Samuel met Evan", "", "Sam Samuel met Evan"},
		{"record_id", "M4", "", "M4 is ready", "", "M4 is ready"},
		{"relative", "N1", "", "Sam was ready", "yesterday", "Sam was ready time yesterday (2023/10/12)"},
		{"relative_with_date", "N1", "", "Sam was ready", "yesterday (2023/10/13)", "Sam was ready time yesterday (2023/10/13)"},
		{"week", "N1", "", "Sam was ready", "last week", "Sam was ready time last week (week before 2023/10/13)"},
		{"different", "N1", "", "Sam was ready", "2023/10/12", "Sam was ready time 2023/10/12"},
		{"partial", "N1", "", "Sam was ready", "2023/10", "Sam was ready time 2023/10"},
		{"composite", "N1, N2", "", "Sam and Evan are ready", "", "Sam and Evan are ready"},
		{"composite_partly_named", "N1, N2", "", "Sam is ready", "", "Sam, Evan Sam is ready"},
		{"unknown", "N1,unknown", "", "A witness arrived", "", "N1,unknown A witness arrived"},
		{"comma_name", "Seoul, South Korea", "", "A witness arrived", "", "Seoul, South Korea A witness arrived"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := memory.KnownMemory{Turn: 3, Date: "date = 2023/10/13", Memory: memory.Memory{
				Kind: "fact", About: tc.about, Slot: tc.slot, Body: tc.body, Time: tc.when,
			}}
			embedding, origin := memory.DocText(m, names), originKey(m.Memory)
			if got := deliveryLineOn(today, m, names, "", nil, true); got != "- (T3, 2023/10/13, today) fact "+tc.want {
				t.Fatalf("line %q, want %q", got, tc.want)
			}
			if m.About != tc.about || m.Time != tc.when || memory.DocText(m, names) != embedding || originKey(m.Memory) != origin {
				t.Fatalf("stored record changed: %+v", m)
			}
		})
	}
	m := memory.KnownMemory{Turn: 3, Date: "2023/10/13", Memory: memory.Memory{Kind: "fact", About: "N1", Body: "Sam is ready", Time: "2023/10/13"}}
	// 1.11: Korean drops the echoed subject and the record's own day as well
	if got := deliveryLineOn(today, m, names, "", nil, false); got != "- (T3, 2023/10/13, 오늘) fact Sam is ready" {
		t.Fatalf("Korean rendering changed: %q", got)
	}
	m.About = "N1,N3"
	if english, hangul := englishDelivery("Inspect", []renderedRecord{{memory: &m}}, names, nil, Delivery{}, nil); english || !hangul {
		t.Fatal("a resolved Hangul subject must keep the Korean rendering")
	}
	if got := deliveryLineOn(today, m, names, "", nil, false); !strings.Contains(got, "fact Sam, 가람 Sam is ready") {
		t.Fatalf("Korean composite unresolved: %q", got)
	}
}

// A fact slot that only repeats its mode is dropped from the line, so it must
// not keep the subject in front of a body that already starts with it.
func TestRecall19ModeSlotSubjectEcho(t *testing.T) {
	today := calDay(2023, 10, 13)
	names := map[string]string{"N1": "Sam", "N2": "Evan"}
	for _, tc := range []struct {
		name, about, mode, slot, body, want string
	}{
		{"shared_goal", "N2", "공동 목표", "공동 목표", "Evan and N38 plan to ski", "fact/shared goal Evan and N38 plan to ski"},
		// decorative modes (habit, state) are left out of the delivery copy
		{"habit", "N1", "습관", "습관", "Sam expresses himself through music", "fact Sam expresses himself through music"},
		{"habit_spaced", "N1", "습관", " 습관 ", "Sam expresses himself through music", "fact Sam expresses himself through music"},
		// 1.11: the subject the body names goes with or without a slot
		{"other_slot", "N1", "상태", "일", "Sam is ready", "fact 일: Sam is ready"},
		{"controlled_slot", "N1", "상태", "위치", "Sam is at the gate", "fact location: Sam is at the gate"},
		{"unnamed_subject", "N1", "상태", "위치", "The gate is open", "fact Sam location: The gate is open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := memory.KnownMemory{ID: "M1", Turn: 3, Date: "2023/10/13", Memory: memory.Memory{
				Kind: "fact", About: tc.about, Mode: tc.mode, Slot: tc.slot, Body: tc.body,
			}}
			stored := m
			const stamp = "- (T3, 2023/10/13, today) "
			line := deliveryLineOn(today, m, names, "", nil, true)
			if line != stamp+tc.want {
				t.Fatalf("line %q, want %q", line, stamp+tc.want)
			}
			// the formerly suffix re-renders the same record and must find its line
			prefix, doc := deliveryDocRecord(today, m, names, true)
			if prefix != stamp || !strings.HasPrefix(line, prefix+memory.DocText(doc, names)) {
				t.Fatalf("formerly rerender %q does not lead %q", prefix+memory.DocText(doc, names), line)
			}
			if !reflect.DeepEqual(m, stored) {
				t.Fatalf("stored record changed: %+v", m)
			}
			// the shared body keeps the same subject decision
			view := memory.KnownMemory{ID: "M2", Turn: 4, Memory: memory.Memory{
				Kind: "view", Body: "It seemed sincere", Basis: &memory.Basis{Ref: "M1", Via: "추론"},
			}}
			basis := `based on B1 "` + tc.body + `"`
			records := []renderedRecord{{memory: &m, today: today, english: true}, {memory: &view, basis: basis, english: true}}
			lines := []string{line, deliveryLineOn(today, view, names, basis, nil, true)}
			shareDeliveryBasis(lines, []string{"M1", "M2"}, records, map[string]string{"M1": "B1"}, names, nil, nil)
			head, _, _ := strings.Cut(tc.want, tc.body)
			if want := stamp + head + `[text B1="` + tc.body + `"]`; lines[0] != want {
				t.Fatalf("shared line %q, want %q", lines[0], want)
			}
		})
	}
	// 1.11: Korean delivery drops the echoed subject too; one the body does
	// not name stays.
	m := memory.KnownMemory{Turn: 3, Date: "2023/10/13", Memory: memory.Memory{Kind: "fact", About: "N1", Mode: "습관", Slot: "습관", Body: "Sam sings"}}
	if got := deliveryLineOn(today, m, names, "", nil, false); got != "- (T3, 2023/10/13, 오늘) fact Sam sings" {
		t.Fatalf("Korean rendering changed: %q", got)
	}
	m.Body = "노래를 부른다"
	if got := deliveryLineOn(today, m, names, "", nil, false); got != "- (T3, 2023/10/13, 오늘) fact Sam 노래를 부른다" {
		t.Fatalf("Korean subject not named by the body: %q", got)
	}
}

func TestRecall19MariaDBModeSlotFormerly(t *testing.T) {
	db := testDB(t)
	src := memory.Source{Session: "chat:recall19slot", Turn: 1, Dates: map[string]string{"clock": "2023/10/12"},
		Responses: []memory.SourceResponse{{Seq: 1, Data: "They spoke."}}}
	_, prior, _ := a24Save(t, db, src, `{
		"entities":[{"id":"n1","name":"Sam","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","mode":"습관","slot":"습관","body":"Sam hums"}]}`)
	second := src
	second.Turn, second.Dates = 2, map[string]string{"clock": "2023/10/13"}
	_, current, _ := a24Save(t, db, second, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","mode":"습관","slot":"습관","about":%q,"body":"Sam expresses himself through music","was":[%q]}
	]}`, prior.Names[0].ID, prior.Memories[0].ID))
	id := current.Memories[0].ID
	scope := []memory.ScopedTurn{{Source: src}, {Source: second}}
	got := bundleDelivery(t, db, scope, DeliveryRequest{Input: "How does Sam express himself?", Chars: 1000, Only: map[string]bool{id: true}})
	const want = "- (T2, 2023/10/13, today) fact Sam expresses himself through music (formerly T1, 2023/10/12: Sam hums)"
	const dateLine = "Current date: 2023/10/13"
	if lineOf(got, id) != want || got.Chars != lineSize(want)+lineSize(dateLine) || !strings.Contains(got.Block, dateLine) {
		t.Fatalf("delivery %q (%d chars), want record %q and date header %q", got.Block, got.Chars, want, dateLine)
	}
}

func TestRecall19BasisRewrite(t *testing.T) {
	today := calDay(2023, 10, 13)
	names := map[string]string{"N1": "Évan"}
	source := memory.KnownMemory{ID: "M1", Turn: 1, Date: "2023/10/13", Memory: memory.Memory{
		Kind: "event", About: "N1", Body: "Évan found the missing letter beside the gate", Time: "2023-10-13",
	}}
	view := memory.KnownMemory{ID: "M2", Turn: 2, Memory: memory.Memory{
		Kind: "view", Body: "The letter seemed important", Basis: &memory.Basis{Ref: "M1", Via: "추론"},
	}}
	basis := `based on B1 "` + source.Body + `"`
	records := []renderedRecord{{memory: &source, today: today, english: true}, {memory: &view, basis: basis, english: true}}
	whole := []string{deliveryLineOn(today, source, names, "", nil, true), deliveryLineOn(today, view, names, basis, nil, true)}
	lines := slices.Clone(whole)
	shareDeliveryBasis(lines, []string{"M1", "M2"}, records, map[string]string{"M1": "B1"}, names, nil, nil)
	want := []string{`- (T1, 2023/10/13, today) event [text B1="` + source.Body + `"]`,
		"- (T2) view The letter seemed important | basis inference, based on B1"}
	if !slices.Equal(lines, want) || !strings.Contains(whole[0], "event Évan found") ||
		lineSize(lines[0])+lineSize(lines[1]) > lineSize(whole[0])+lineSize(whole[1]) ||
		records[0].textMark != "B1" || !records[1].basisShared {
		t.Fatalf("basis rewrite charged %q, displayed %q, want %q", whole, lines, want)
	}
}

func TestRecall19ContrastReplay(t *testing.T) {
	f := &contrastFixture{
		memories: []memory.Memory{
			{Kind: "fact", About: "N1", Scene: "S1", Body: "The guard waited by the entrance"},
			{Kind: "event", About: "Evan", Scene: "S1", Body: "found a letter"},
			{Kind: "event", About: "Evan", Scene: "S1", Body: "rang the bell"},
		},
		vectors: map[int64][]float32{1: {-1, 0}, 2: {1, 0}, 3: {.8, .6}},
	}
	db := fixtureDB(t, f)
	scope, req := shownSubjectRequest()
	// A named, visible subject puts the removable fact before the event lanes.
	scope[1].Source.Members[0].Data = "대상 and the watch arrived"
	req.Input, req.Payload = "대상 entrance", printsOf(scope[1].Source)
	wide := bundleDelivery(t, db, scope, req)
	sizes := map[string]int{}
	for _, row := range wide.Trace {
		sizes[row.ID] = row.Size
	}
	if !slices.Equal(wide.IDs, []string{"M2", "M3"}) || sizes["M1"] < sizes["M3"] || sizes["M3"] == 0 ||
		!slices.ContainsFunc(wide.Trace, func(row TraceRow) bool { return row.ID == "M1" && row.Why == WhyInputFact }) {
		t.Fatalf("wide contrast fixture %+v", wide)
	}
	f.queries, f.vectorReads = nil, 0
	req.Chars = sizes["M1"] + sizes["M2"]
	tight := bundleDelivery(t, db, scope, req)
	results := map[string]string{}
	for _, row := range tight.Trace {
		results[row.ID] = row.Result
	}
	const want = "- (T1) event Evan found a letter"
	if !slices.Equal(tight.IDs, []string{"M2"}) || lineOf(tight, "M2") != want ||
		!slices.Equal(tight.Whole, []string{want}) || tight.Chars != lineSize(want) ||
		results["M1"] != "contrast_removed" || results["M3"] != "over_ceiling" {
		t.Fatalf("contrast replay refilled or repriced the wrong record: %+v", tight)
	}
	// Similarity and contrast reads happen outside both locale passes.
	simReads := 0
	for _, query := range f.queries {
		if strings.HasPrefix(query, "SELECT m.id, e.`vector`") {
			simReads++
		}
	}
	if simReads != 2 || f.vectorReads != 2 {
		t.Fatalf("request performed %d similarity and %d contrast reads", simReads, f.vectorReads)
	}
}

func TestRecall19MariaDBFormerlyAndSecret(t *testing.T) {
	db := testDB(t)
	src := memory.Source{Session: "chat:recall19", Turn: 1, Dates: map[string]string{"clock": "2023/10/12"},
		Responses: []memory.SourceResponse{{Seq: 1, Data: "They spoke."}}}
	_, prior, _ := a24Save(t, db, src, `{
		"entities":[{"id":"n1","name":"Évan","type":"person"},{"id":"n2","name":"Sam","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","mode":"정체","body":"A courier"}]}`)
	second := src
	second.Turn, second.Dates = 2, map[string]string{"clock": "2023/10/13"}
	evan, sam := prior.Names[0].ID, prior.Names[1].ID
	composite := evan + "," + sam
	job, current, _ := a24Save(t, db, second, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","mode":"정체","about":%q,"time":"2023-10-13","body":"Évan archives letters","was":[%q]},
		{"id":"m2","kind":"fact","mode":"상태","about":%q,"time":"2023/10/13","body":"Private rendezvous","hide_from":[%q]}
	]}`, evan, prior.Memories[0].ID, composite, sam))
	public, secret := current.Memories[0].ID, current.Memories[1].ID
	hash := TextHash("stored embedding document")
	if err := db.SetDocHashes(map[string]string{secret: hash}); err != nil {
		t.Fatal(err)
	}
	scope := []memory.ScopedTurn{{Source: src}, {Source: second}}
	req := DeliveryRequest{Input: "Where is Évan's private rendezvous?", Chars: 1000, Secret: 1000, Only: map[string]bool{public: true, secret: true}}
	got := bundleDelivery(t, db, scope, req)
	const base = "- (T2, 2023/10/13, today) fact Évan archives letters"
	const formerly = " (formerly T1, 2023/10/12: A courier)"
	const dateLine = "Current date: 2023/10/13"
	dateSize := lineSize(dateLine)
	if !slices.Equal(got.IDs, []string{public, secret}) || lineOf(got, public) != base+formerly ||
		got.Whole[0] != base+formerly || got.Chars != lineSize(base+formerly)+dateSize ||
		!got.SecretIDs[secret] || got.SecretIDs[public] || got.SecretChars < lineSize(lineOf(got, secret)) ||
		!strings.Contains(got.PDFBlock, base+formerly) || strings.Contains(got.PDFBlock, "Private rendezvous") ||
		!strings.Contains(got.RetainedBlock, "fact Évan, Sam Private rendezvous") ||
		strings.Contains(got.RetainedBlock, "time 2023/10/13") {
		t.Fatalf("delivery %+v", got)
	}
	for _, tc := range []struct {
		chars    int
		want     string
		wantDate bool
	}{
		{lineSize(base+formerly) + dateSize, base + formerly, true},
		{lineSize(base) + dateSize, base, true},
		{lineSize(base) + dateSize - 1, base, false},
		{lineSize(base), base, false},
		{lineSize(base) - 1, "", false},
	} {
		req.Chars, req.Secret = tc.chars, 0
		fit := bundleDelivery(t, db, scope, req)
		wantChars := 0
		if tc.want != "" {
			wantChars = lineSize(tc.want)
		}
		if tc.wantDate {
			wantChars += dateSize
		}
		if lineOf(fit, public) != tc.want || fit.Chars != wantChars || fit.SecretChars != 0 || has(fit.IDs, secret) ||
			strings.Contains(fit.Block, dateLine) != tc.wantDate ||
			tc.want != "" && (len(fit.Whole) != 1 || fit.Whole[0] != tc.want) {
			t.Fatalf("ceiling %d, want %q (%d runes), got %+v", tc.chars, tc.want, wantChars, fit)
		}
	}
	saved, err := db.ItemsOf([]int64{job.ID})
	if err != nil || !reflect.DeepEqual(saved.Memories, current.Memories) || saved.Memories[1].About != composite {
		t.Fatalf("stored records changed: %+v, err %v", saved.Memories, err)
	}
	var savedHash string
	if err := db.sql.QueryRow("SELECT doc_hash FROM memories WHERE id=?", memoryRowNumber(secret)).Scan(&savedHash); err != nil || savedHash != hash {
		t.Fatalf("stored hash %q, want %q, err %v", savedHash, hash, err)
	}
}

func TestRecall19MariaDBCompositeAboutInheritsSecretObject(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name, kind, label string
		compositeBoundary bool
	}{
		{"hide_from", "hide_from", "hide from: Nora", false},
		{"unaware", "unaware", "unaware: Nora", false},
		{"composite_boundary", "hide_from", "hide from: Nora", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := memory.Source{Session: "chat:recall19ledger:" + tc.name, Turn: 1,
				Responses: []memory.SourceResponse{{Seq: 1, Data: "Alice spoke to Nora."}}}
			_, seed, _ := a24Save(t, db, src, `{"entities":[
				{"id":"n1","name":"Black Ledger","type":"object"},
				{"id":"n2","name":"Alice","type":"person"},
				{"id":"n3","name":"Nora","type":"person"}]}`)
			ledger, alice, nora := seed.Names[0].ID, seed.Names[1].ID, seed.Names[2].ID
			second := src
			second.Turn = 2
			const body = "Was transferred yesterday"
			composite := ledger + "," + alice
			boundaryAbout := ledger
			if tc.compositeBoundary {
				boundaryAbout = alice + "," + ledger
			}
			job, items, _ := a24Save(t, db, second, fmt.Sprintf(`{"memories":[
				{"id":"m1","kind":"fact","about":%q,"body":"Kept under lock",%q:[%q]},
				{"id":"m2","kind":"fact","about":%q,"body":%q}
			]}`, boundaryAbout, tc.kind, nora, composite, body))
			m1, m2 := items.Memories[0], items.Memories[1]
			if m1.About != boundaryAbout || m2.About != composite || m1.Job != job.ID || m2.Job != job.ID ||
				len(items.Awareness) != 1 || items.Awareness[0].Target != m1.ID ||
				items.Awareness[0].Kind != tc.kind || items.Awareness[0].Who != nora {
				t.Fatalf("want two same-job facts with awareness only on the ledger fact, got %+v", items)
			}
			scope := []memory.ScopedTurn{{Source: src}, {Source: second}}
			req := DeliveryRequest{Input: "Nora asks Alice whether it was transferred yesterday.", Chars: 1000, Secret: 1000,
				Only: map[string]bool{m2.ID: true}}
			got := bundleDelivery(t, db, scope, req)
			const subjectAndBody = "Black Ledger, Alice " + body
			line := lineOf(got, m2.ID)
			if !slices.Equal(got.IDs, []string{m2.ID}) || !got.SecretIDs[m2.ID] ||
				!strings.Contains(line, subjectAndBody) || !strings.Contains(line, tc.label) ||
				!strings.Contains(got.RetainedBlock, subjectAndBody) || !strings.Contains(got.RetainedBlock, tc.label) ||
				strings.Contains(got.PDFBlock, "Black Ledger") || strings.Contains(got.PDFBlock, body) {
				t.Fatalf("want a protected transfer carrying %q, got %+v", tc.label, got)
			}
			req.Secret = 0
			general := bundleDelivery(t, db, scope, req)
			if has(general.IDs, m2.ID) || strings.Contains(general.Block, "Black Ledger") || strings.Contains(general.Block, body) ||
				strings.Contains(general.PDFBlock, "Black Ledger") || strings.Contains(general.PDFBlock, body) {
				t.Fatalf("general budget exposed the protected transfer: %+v", general)
			}
		})
	}
}

func TestRecall19MariaDBCompositeBoundaryOwnerAndReverse(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name, input, protectedBody string
		memories                   func(ledger, alice, nora string) string
	}{
		{
			name: "owner_view", protectedBody: "She must never discover the transfer",
			input: "Nora asks Alice what she might discover about the transfer.",
			memories: func(ledger, alice, nora string) string {
				return fmt.Sprintf(`{"memories":[
					{"id":"m1","kind":"fact","about":%q,"body":"Kept under lock","hide_from":[%q]},
					{"id":"m2","kind":"view","owner":%q,"about":%q,"body":"She must never discover the transfer"}
				]}`, alice+","+ledger, nora, alice, nora)
			},
		},
		{
			name: "reverse_mention", protectedBody: "Moved at dawn",
			input: "Nora asks Alice what moved at dawn.",
			memories: func(ledger, alice, nora string) string {
				return fmt.Sprintf(`{"memories":[
					{"id":"m1","kind":"fact","about":%q,"body":"Hidden Black Ledger inside the vault","hide_from":[%q]},
					{"id":"m2","kind":"fact","about":%q,"body":"Moved at dawn"}
				]}`, alice, nora, ledger+","+alice)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := memory.Source{Session: "chat:recall19boundary:" + tc.name, Turn: 1,
				Responses: []memory.SourceResponse{{Seq: 1, Data: "Alice spoke to Nora."}}}
			_, seed, _ := a24Save(t, db, src, `{"entities":[
				{"id":"n1","name":"Black Ledger","type":"object"},
				{"id":"n2","name":"Alice","type":"person"},
				{"id":"n3","name":"Nora","type":"person"}]}`)
			ledger, alice, nora := seed.Names[0].ID, seed.Names[1].ID, seed.Names[2].ID
			second := src
			second.Turn = 2
			job, items, _ := a24Save(t, db, second, tc.memories(ledger, alice, nora))
			m1, m2 := items.Memories[0], items.Memories[1]
			if m1.Job != job.ID || m2.Job != job.ID || len(items.Awareness) != 1 ||
				items.Awareness[0].Target != m1.ID || items.Awareness[0].Kind != "hide_from" || items.Awareness[0].Who != nora {
				t.Fatalf("want same-job records with hide_from only on the boundary fact, got %+v", items)
			}
			scope := []memory.ScopedTurn{{Source: src}, {Source: second}}
			req := DeliveryRequest{Input: tc.input, Chars: 1000, Secret: 1000,
				Only: map[string]bool{m2.ID: true}}
			got := bundleDelivery(t, db, scope, req)
			line := lineOf(got, m2.ID)
			if !slices.Equal(got.IDs, []string{m2.ID}) || !got.SecretIDs[m2.ID] ||
				!strings.Contains(line, tc.protectedBody) || !strings.Contains(line, "hide from: Nora") ||
				!strings.Contains(got.RetainedBlock, line) || strings.Contains(got.PDFBlock, tc.protectedBody) {
				t.Fatalf("want protected record %s in retained delivery with hide from: Nora, got %+v", m2.ID, got)
			}
			req.Secret = 0
			general := bundleDelivery(t, db, scope, req)
			if has(general.IDs, m2.ID) || strings.Contains(general.Block, tc.protectedBody) ||
				strings.Contains(general.RetainedBlock, tc.protectedBody) || strings.Contains(general.PDFBlock, tc.protectedBody) {
				t.Fatalf("delivery without a secret budget exposed %s: %+v", m2.ID, general)
			}
		})
	}
}

func TestRecall19MariaDBLocaleFallback(t *testing.T) {
	db := testDB(t)
	src := memory.Source{Session: "chat:recall19fallback", Turn: 1, Dates: map[string]string{"clock": "2023/10/13"},
		Responses: []memory.SourceResponse{{Seq: 1, Data: "The witnesses spoke."}}}
	_, saved, _ := a24Save(t, db, src, `{"entities":[
		{"id":"n1","name":"Anastasia","type":"person"},{"id":"n2","name":"가람","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","mode":"상태","about":"n1","time":"2023/10/13","body":"Anastasia saw the gate"},
		            {"id":"m2","kind":"fact","mode":"상태","body":"A witness"}]}`)
	first, second := saved.Memories[0].ID, saved.Memories[1].ID
	// The fixture stores historical composite IDs, as opposed to temporary IDs.
	composite := saved.Names[0].ID + "," + saved.Names[1].ID
	next := src
	next.Turn = 2
	_, later, _ := a24Save(t, db, next, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","mode":"상태","about":%q,"body":"A witness","was":[%q]}
	]}`, composite, second))
	mixed := later.Memories[0].ID
	if _, err := db.SetMemoryHold(src.Session, first, HoldPin); err != nil {
		t.Fatal(err)
	}
	scope := []memory.ScopedTurn{{Source: src}, {Source: next}}
	req := DeliveryRequest{Input: "Did Anastasia see the gate?", Chars: 1000, Only: map[string]bool{first: true, mixed: true}}
	kr := bundleDelivery(t, db, scope, req)
	// 1.11: the Korean line drops the subject its body names and the
	// record's own day, as English does
	const koreanFirst = "- (T1, 2023/10/13, 오늘) fact Anastasia saw the gate"
	if !slices.Equal(kr.IDs, []string{first, mixed}) || !strings.Contains(lineOf(kr, mixed), "Anastasia, 가람") ||
		lineOf(kr, first) != koreanFirst {
		t.Fatalf("Korean fixture: %+v", kr)
	}
	// Room for the first Korean line and its date only: the second record
	// (with its Hangul name) does not fit in either locale. English no longer
	// shortens the first record below its Korean line, so the selection
	// without Hangul is delivered in English, within the ceiling.
	const dateLine = "현재 날짜: 2023/10/13"
	// Both records show the same date, so the second is charged its line
	// less what sharing one date header saves (len(date)+1).
	const sharedDate = "2023/10/13, 오늘"
	req.Chars = lineSize(koreanFirst) + lineSize(dateLine) + lineSize(lineOf(kr, mixed)) - (utf8.RuneCountInString(sharedDate) + 1) - 1
	fallback := bundleDelivery(t, db, scope, req)
	const englishFirst = "- (T1, 2023/10/13, today) fact Anastasia saw the gate"
	const englishDate = "Current date: 2023/10/13"
	if !slices.Equal(fallback.IDs, []string{first}) || lineOf(fallback, first) != englishFirst ||
		fallback.Chars != lineSize(englishFirst)+lineSize(englishDate) || fallback.Chars > req.Chars ||
		!strings.Contains(fallback.Block, englishDate) || strings.Contains(fallback.Block, "가람") {
		t.Fatalf("English selection without Hangul: %+v", fallback)
	}
}
