package store

import (
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestWave2B2UnselectedBasisAndRetainedBudget(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "fact", About: "N1", Body: "Basis secret", Scene: "S1", Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}},
		{Kind: "view", Owner: "N1", Body: "Direct secret", Scene: "S1", Basis: &memory.Basis{Ref: "M1"}, Awareness: memory.Awareness{HideFrom: memory.Who{"N2"}}},
	}
	for _, muted := range []bool{false, true} {
		f := &contrastFixture{memories: mems}
		if muted {
			f.holds = map[int64]string{1: HoldMute}
		}
		db := fixtureDB(t, f)
		req := syntheticRequest()
		req.Query = nil
		req.Only = map[string]bool{"M2": true}
		req.Secret = 0
		zero := bundleDelivery(t, db, syntheticScope(), req)
		if strings.Contains(zero.Block, "Direct secret") || strings.Contains(zero.Block, "Basis secret") {
			t.Fatalf("muted=%v zero budget leaked: %+v", muted, zero)
		}
		req.Secret = 4000
		got := bundleDelivery(t, db, syntheticScope(), req)
		if !got.SecretIDs["M2"] || got.PDFBlock != "" || got.Chars != 0 || !strings.Contains(got.RetainedBlock, "hide from: 대상") || !strings.Contains(got.RetainedBlock, "hide from: N2") {
			t.Fatalf("muted=%v lost boundary or wrong budget: %+v", muted, got)
		}
		if muted && strings.Contains(got.RetainedBlock, "Basis secret") {
			t.Fatalf("muted basis leaked: %q", got.RetainedBlock)
		}
	}
}

func TestWave2B2QualifierAndDateTransport(t *testing.T) {
	names := map[string]string{"N1": "Alice", "N2": "Bob"}
	a := memory.KnownAwareness{Target: "M1", Kind: "knows", Knows: memory.Knows{Who: "N1", From: "N2", Via: "guess", Part: "the door"}}
	line := awarenessText([]memory.KnownAwareness{a}, names)
	for _, want := range []string{"guess", "from Bob", "the door"} {
		if !strings.Contains(line, want) {
			t.Fatalf("qualifier %q lost in %q", want, line)
		}
	}
	if strings.Contains(line, " partial") {
		t.Fatalf("synthetic qualifier added in %q", line)
	}
	if _, groupable := awarenessGroupSep([]memory.KnownAwareness{a}, names, " | "); groupable {
		t.Fatal("partial awareness was made groupable")
	}
	withExtent := memory.KnownAwareness{Target: "M1", Kind: "knows", Knows: memory.Knows{Who: "N1", Extent: "부분"}}
	if line := awarenessText([]memory.KnownAwareness{withExtent}, names); !strings.Contains(line, "부분") {
		t.Fatalf("extent lost in %q", line)
	}
	if _, groupable := awarenessGroupSep([]memory.KnownAwareness{withExtent}, names, " | "); groupable {
		t.Fatal("awareness with partial extent was made groupable")
	}
	records := []renderedRecord{
		{memory: &memory.KnownMemory{ID: "A", Turn: 1}, dateHdr: "D1"},
		{memory: &memory.KnownMemory{ID: "B", Turn: 2}, dateHdr: "D2"},
		{memory: &memory.KnownMemory{ID: "C", Turn: 3}, dateHdr: "D1"},
	}
	lines := []string{"- (T1, D1) event A", "- (T2, D2) event B", "- (T3, D1) event C"}
	labels := make([]boundaryLabel, len(lines))
	dated := []datedLine{{header: "D1", turn: 1}, {header: "D2", turn: 2}, {header: "D1", turn: 3}}
	order, keep := contradictionTransportOrder(records, []memory.KnownLink{{From: "A", To: "B", Rel: "contradicts"}}, nil, lines, labels)
	pos := transportPositions(lines, labels, order, dated, keep)
	if pos[0]+1 != pos[1] && pos[1]+1 != pos[0] {
		t.Fatalf("date grouping broke contradiction adjacency: %v", pos)
	}
}

func TestDeliverNamesInheritedSecrets(t *testing.T) {
	hidden := memory.Awareness{HideFrom: memory.Who{"N1"}}
	first, second := "열쇠는 푸른 상자 안에 있다", "편지는 다락에 있다 🌙"
	mems := []memory.Memory{
		{Kind: "event", Body: first, Awareness: hidden},
		{Kind: "event", Body: second, Awareness: hidden},
		{Kind: "view", Owner: "N1", At: "M1", Body: "첫 번째 생각"},
		{Kind: "view", Owner: "N1", At: "M2", Body: "두 번째 생각"},
		{Kind: "view", Owner: "N1", At: "M1", Body: "세 번째 생각"},
		{Kind: "view", Owner: "N1", At: "M2", Body: "네 번째 생각"},
		{Kind: "view", Owner: "N1", At: "M1", Basis: &memory.Basis{Ref: "M2"}, Body: "두 사건에 관한 생각"},
	}
	for i := range mems {
		mems[i].Scene = "S1"
	}
	db := fixtureDB(t, &contrastFixture{memories: mems})
	req := syntheticRequest()
	req.Query = nil
	req.Only = map[string]bool{"M3": true, "M4": true, "M5": true, "M6": true}
	deliver := func() Delivery {
		t.Helper()
		d, err := db.Deliver(syntheticScope(), req)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := deliver()
	if len(d.IDs) != len(req.Only) || d.PDFBlock != "" {
		t.Fatalf("inherited records: %v, PDF %q", d.IDs, d.PDFBlock)
	}
	for _, block := range []string{d.Block, d.RetainedBlock} {
		for i, record := range sentLines(block) {
			line := record.line
			want, other := first, second
			if strings.Contains(line, "두 번째") || strings.Contains(line, "네 번째") {
				want, other = second, first
			}
			if !strings.Contains(line, "what: "+want) || strings.Contains(line, other) {
				t.Errorf("line %d has the wrong secret: %s", i, line)
			}
		}
		if strings.Count(block, "[for the lines below]") != 2 {
			t.Errorf("expected a separate header per secret:\n%s", block)
		}
	}
	req.Secret = 0
	tight := deliver()
	if len(tight.IDs) != 0 || tight.Chars != 0 || tight.SecretChars != 0 || d.Chars != 0 {
		t.Fatalf("inherited protection must consume the retained lane budget: %+v / %+v", tight, d)
	}
	req.Secret = d.SecretChars - 1
	partial := deliver()
	if partial.Chars != 0 || partial.SecretChars > req.Secret || partial.PDFBlock != "" {
		t.Fatalf("tight secret ceiling charged the wrong lane: %+v", partial)
	}
	req.Secret = 4000
	req.Only = map[string]bool{"M7": true}
	single := deliver()
	if len(single.IDs) != 1 || !single.SecretIDs["M7"] || single.Chars != 0 {
		t.Fatalf("the view should still be selected under its basis's ceiling: %+v", single)
	}
	line := single.Lines[0]
	if !strings.Contains(line, "hide from: 대상 (what: "+first+")") ||
		!strings.Contains(line, "hide from: 대상 (what: "+second+")") ||
		!strings.Contains(line, `based on B1 "`+second+`"`) || !strings.Contains(single.Block, line) ||
		lineSize(line) > single.SecretChars {
		t.Errorf("different secrets carried on one line, counted %d: %s", single.SecretChars, line)
	}
	req.Only = nil
	all := deliver()
	for _, block := range []string{all.Block, all.RetainedBlock} {
		if strings.Count(block, "[for the lines below]") != 2 {
			t.Errorf("expected both source groups in the block:\n%s", block)
		}
		for _, line := range strings.Split(block, "\n") {
			if strings.Contains(line, "[for the lines below]") && strings.Contains(line, "(what: ") {
				t.Errorf("the group includes its source, but its header repeats the body: %s", line)
			}
		}
	}
	for i, id := range []string{"M1", "M2"} {
		j := slices.Index(all.IDs, id)
		if j < 0 || strings.Count(all.Lines[j], mems[i].Body) != 1 {
			t.Errorf("source %s must state its secret once: %v", id, all.Lines)
		}
	}
}

func TestBoundaryKnowledgeTurns(t *testing.T) {
	names := map[string]string{"P": "민", "S": "윤"}
	r := renderedRecord{memory: &memory.KnownMemory{ID: "M1"}}
	secret := map[string]bool{"M1": true, "M2": true}
	unknown := memory.KnownAwareness{Target: "M1", Kind: "unaware", Turn: 2, Knows: memory.Knows{Who: "P"}}
	hidden := unknown
	hidden.Kind = "hide_from"
	known := unknown
	known.Kind, known.Turn = "knows", 5
	for _, origin := range []struct{ via, from, want string }{
		{"전언", "S", " (전언, from 윤)"}, {"", "S", " (from 윤)"}, {"직접", "", " (직접)"}, {"", "", ""},
	} {
		known.Via, known.From = origin.via, origin.from
		r.carried = []memory.KnownAwareness{known, hidden, unknown, known}
		label := namedBoundary(r, names, secret, nil)
		forms := []string{label.suffix}
		if origin.via == "" && origin.from == "" {
			forms = append(forms, label.compact, label.header)
		} else if label.header != "" {
			t.Errorf("qualified knowledge moved to a header: %s", label.header)
		}
		for _, shown := range forms {
			if !strings.Contains(shown, "unaware at T2: 민") || !strings.Contains(shown, "hide from: 민") ||
				strings.Count(shown, "knows at T5: 민"+origin.want) != 1 || strings.Contains(shown, "unaware: 민") ||
				(origin.from == "" && strings.Contains(shown, "from 윤")) {
				t.Errorf("stored via %q, from %q rendered as %q", origin.via, origin.from, shown)
			}
		}
	}
	for _, change := range []func(*memory.KnownAwareness){
		func(a *memory.KnownAwareness) { a.Turn = unknown.Turn },
		func(a *memory.KnownAwareness) { a.Turn = unknown.Turn - 1 },
		func(a *memory.KnownAwareness) { a.Target = "M2" },
		func(a *memory.KnownAwareness) { a.Who = "S" },
	} {
		other := known
		change(&other)
		r.carried = []memory.KnownAwareness{unknown, other}
		if shown := namedBoundary(r, names, secret, nil).suffix; strings.Contains(shown, " at T") {
			t.Errorf("unrelated or non-later knowledge was dated: %s", shown)
		}
	}
}

// 1.11 F2 (user feedback 2): " | " separates a line's fields, so one secret
// subject's own clauses are bound by "; " right up to its (what: ...). Who
// knows a subject never reads as the line's own awareness or another
// subject's. Ordinary awareness keeps " | ".
func TestNamedBoundaryBindsSubjectClauses(t *testing.T) {
	names := map[string]string{"N1": "진미도", "N2": "윤채린", "N3": "시현", "N4": "도윤"}
	aw := func(target, kind, who string) memory.KnownAwareness {
		return memory.KnownAwareness{Target: target, Kind: kind, Knows: memory.Knows{Who: who}}
	}
	view := memory.KnownMemory{ID: "M9", Turn: 1, Memory: memory.Memory{Kind: "view", Aspect: "intent", Owner: "N4", Body: "의도를 숨긴다"}}
	bodies := map[string]string{"M1": "첫 비밀", "M2": "둘째 비밀"}
	f2 := []memory.KnownAwareness{aw("M1", "knows", "N1"), aw("M1", "knows", "N2"), aw("M1", "unaware", "N3"), aw("M1", "hide_from", "N3")}
	const f2Clause = "knows: 진미도, 윤채린; unaware, hide from: 시현 (what: 첫 비밀)"
	const f2Suffix = " | knows: 진미도; knows: 윤채린; unaware: 시현; hide from: 시현 (what: 첫 비밀)"
	for _, tc := range []struct {
		name                     string
		carried                  []memory.KnownAwareness
		secret                   map[string]bool
		bodies                   map[string]string
		compact, suffix, without string
	}{
		{name: "feedback_case", carried: f2, secret: map[string]bool{"M1": true}, bodies: bodies,
			compact: f2Clause, suffix: f2Suffix},
		{name: "two_subjects",
			carried: append(slices.Clone(f2), aw("M2", "knows", "N1"), aw("M2", "hide_from", "N4")),
			secret:  map[string]bool{"M1": true, "M2": true}, bodies: bodies,
			compact: f2Clause + " | knows: 진미도; hide from: 도윤 (what: 둘째 비밀)",
			suffix:  f2Suffix + " | knows: 진미도; hide from: 도윤 (what: 둘째 비밀)"},
		{name: "own_and_inherited",
			carried: []memory.KnownAwareness{aw("M9", "knows", "N1"), aw("M9", "unaware", "N3"), aw("M9", "hide_from", "N3"),
				aw("M1", "unaware", "N3"), aw("M1", "unaware", "N2"), aw("M1", "hide_from", "N3"), aw("M1", "hide_from", "N2")},
			secret: map[string]bool{"M1": true, "M9": true}, bodies: bodies,
			// the line's own clauses carry no subject: they are its own
			compact: "knows: 진미도; unaware, hide from: 시현 | unaware, hide from: 시현, 윤채린 (what: 첫 비밀)",
			suffix:  " | knows: 진미도; unaware: 시현; hide from: 시현 | unaware: 시현; unaware: 윤채린; hide from: 시현; hide from: 윤채린 (what: 첫 비밀)"},
		{name: "ordinary_keeps_bar", carried: []memory.KnownAwareness{aw("M9", "knows", "N1"), aw("M9", "allow_to", "N4")},
			secret: map[string]bool{}, compact: "knows: 진미도 | allow to: 도윤", suffix: " | knows: 진미도 | allow to: 도윤"},
		// one compact clause is as before; its listed suffix is bound by "; "
		{name: "single_clause_compact_unchanged", carried: []memory.KnownAwareness{aw("M1", "unaware", "N3"), aw("M1", "hide_from", "N3")},
			secret: map[string]bool{"M1": true}, bodies: bodies,
			compact: "unaware, hide from: 시현 (what: 첫 비밀)", suffix: " | unaware: 시현; hide from: 시현 (what: 첫 비밀)"},
		{name: "qualified",
			carried: []memory.KnownAwareness{{Target: "M1", Kind: "knows", Knows: memory.Knows{Who: "N1", Via: "직접"}}, aw("M1", "hide_from", "N3")},
			secret:  map[string]bool{"M1": true}, bodies: bodies,
			compact: "", suffix: " | knows: 진미도 (직접); hide from: 시현 (what: 첫 비밀)"},
		{name: "muted_subject",
			carried: append(slices.Clone(f2), aw("M2", "hide_from", "N4")),
			secret:  map[string]bool{"M1": true, "M2": true}, bodies: map[string]string{"M2": "둘째 비밀"},
			compact: "knows: 진미도, 윤채린; unaware, hide from: 시현 | hide from: 도윤 (what: 둘째 비밀)",
			suffix:  " | knows: 진미도; knows: 윤채린; unaware: 시현; hide from: 시현 | hide from: 도윤 (what: 둘째 비밀)",
			without: "첫 비밀"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := renderedRecord{memory: &view, carried: tc.carried}
			label := namedBoundary(r, names, tc.secret, tc.bodies)
			if label.compact != tc.compact || label.suffix != tc.suffix {
				t.Fatalf("compact %q\nsuffix  %q\nwant    %q\n        %q", label.compact, label.suffix, tc.compact, tc.suffix)
			}
			if tc.compact != "" && label.header != tc.compact {
				t.Fatalf("header %q, want %q", label.header, tc.compact)
			}
			if tc.without != "" && strings.Contains(label.header+label.suffix+label.compact, tc.without) {
				t.Fatalf("a muted subject was quoted: %+v", label)
			}
			// the subject text English locale reads is still the clause's own
			for _, s := range label.subjects {
				if _, ok := strings.CutPrefix(s.full, s.people+" (what: "); !ok && s.full != s.people {
					t.Fatalf("subject %+v no longer splits at its (what: ...)", s)
				}
			}
		})
	}
	// grouped under one header and alone on its line
	line := func(id string, turn int) string {
		m := view
		m.ID, m.Turn = id, turn
		return deliveryLine(m, names, "", nil)
	}
	r := renderedRecord{memory: &view, carried: f2}
	label := namedBoundary(r, names, map[string]bool{"M1": true}, bodies)
	lines := []string{line("M8", 1) + label.suffix, line("M9", 2) + label.suffix}
	other := label
	other.record = "M8"
	got := groupLines(lines, []boundaryLabel{other, label}, []int{0, 1})
	want := []string{
		"- [for the lines below] " + f2Clause,
		"  - (T1) view/intent 도윤: 의도를 숨긴다",
		"  - (T2) view/intent 도윤: 의도를 숨긴다",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("grouped\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	alone := groupLines(lines[:1], []boundaryLabel{other}, []int{0})
	if want := "- (T1) view/intent 도윤: 의도를 숨긴다 | " + f2Clause; len(alone) != 1 || alone[0] != want {
		t.Fatalf("alone %q, want %q", alone, want)
	}
}

// Lines sharing one boundary show it once under a header; a line alone keeps
// it compact on its line; the text never grows. Names are made up.
func TestGroupLines(t *testing.T) {
	names := map[string]string{"N1": "가람", "N2": "다온", "N3": "성문 경비대", "N4": "하율"}
	aw := func(kind, who string) memory.KnownAwareness {
		return memory.KnownAwareness{Kind: kind, Knows: memory.Knows{Who: who}}
	}
	shared := []memory.KnownAwareness{aw("unaware", "N2"), aw("unaware", "N3"), aw("hide_from", "N3")}
	alone := []memory.KnownAwareness{aw("unaware", "N4"), aw("unaware", "N4")}
	via := []memory.KnownAwareness{{Kind: "knows", Knows: memory.Knows{Who: "N4", Via: "전언", From: "N1"}}}
	recs := []struct {
		body  string
		aware []memory.KnownAwareness
	}{
		{"가람은 북쪽 기사단 소속이다.", shared},
		{"평범한 줄.", nil},
		{"가람이 상인 행세로 성문을 지났다.", shared},
		{"하율은 밀서가 바뀐 줄 모른다.", alone},
		{"하율이 다온에게서 들었다.", via},
		{"가람은 밀서를 짐 바닥에 숨겼다.", shared},
	}
	var lines []string
	var labels []boundaryLabel
	var at []int
	for i, r := range recs {
		m := memory.KnownMemory{ID: "M" + string(rune('1'+i)), Turn: i + 1, Memory: memory.Memory{Kind: "event", Body: r.body}}
		lines = append(lines, deliveryLine(m, names, "", r.aware))
		labels = append(labels, plainBoundary(r.aware, names))
		at = append(at, i)
	}
	got := groupLines(lines, labels, at)
	want := []string{
		"- [for the lines below] unaware, hide from: 성문 경비대 | unaware: 다온",
		"  - (T1) event 가람은 북쪽 기사단 소속이다.",
		"  - (T3) event 가람이 상인 행세로 성문을 지났다.",
		"  - (T6) event 가람은 밀서를 짐 바닥에 숨겼다.",
		"- (T2) event 평범한 줄.",
		"- (T4) event 하율은 밀서가 바뀐 줄 모른다. | unaware: 하율",
		lines[4], // how one record came to know stays on its line
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if n, o := len([]rune(strings.Join(got, "\n"))), len([]rune(strings.Join(lines, "\n"))); n >= o {
		t.Fatalf("grouped %d chars, lines %d", n, o)
	}
	// two short lines whose header would cost more than it saves stay apart
	short := []memory.KnownAwareness{aw("unaware", "N2")}
	m1 := memory.KnownMemory{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Body: "a"}}
	m2 := memory.KnownMemory{ID: "M2", Turn: 2, Memory: memory.Memory{Kind: "event", Body: "b"}}
	l2 := []string{deliveryLine(m1, names, "", short), deliveryLine(m2, names, "", short)}
	label := plainBoundary(short, names)
	got = groupLines(l2, []boundaryLabel{label, label}, []int{0, 1})
	if strings.Join(got, "\n") != strings.Join(l2, "\n") {
		t.Fatalf("a header longer than it saves was written:\n%s", strings.Join(got, "\n"))
	}
}
