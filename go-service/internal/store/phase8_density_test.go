package store

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// p8Dated renders a record's line as delivered (English) and what date
// grouping knows of it.
func p8Dated(today time.Time, m memory.KnownMemory) (string, datedLine) {
	line := deliveryLineOn(today, m, nil, "", nil, true)
	header := deliveryGroupDate(line, m.Turn, deliveryDateHeader(today, m, true))
	return line, datedLine{header: header, turn: m.Turn}
}

func p8Event(turn int, date, body string) memory.KnownMemory {
	return memory.KnownMemory{ID: "M" + body[:1], Turn: turn, Date: date, Memory: memory.Memory{Kind: "event", Body: body}}
}

// p8Contents is a block's text lines after its title.
func p8Contents(block string) []string {
	_, contents, _ := strings.Cut(block, "\n")
	contents = strings.TrimSuffix(contents, "\n")
	if contents == "" {
		return nil
	}
	return strings.Split(contents, "\n")
}

func p8Size(lines []string) int {
	n := 0
	for _, l := range lines {
		n += lineSize(l)
	}
	return n
}

// p8WithoutDateLine is a general lane's lines after its current-date line,
// and that line's chars (0 without one).
func p8WithoutDateLine(lines []string) ([]string, int) {
	if len(lines) > 0 && (strings.HasPrefix(lines[0], "Current date: ") || strings.HasPrefix(lines[0], "현재 날짜: ")) {
		return lines[1:], lineSize(lines[0])
	}
	return lines, 0
}

// p8Header is the date a delivered line's stamp shows for turn 1.
func p8Header(t *testing.T, line string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(line, "- (T1, ")
	header, _, found := strings.Cut(rest, ") ")
	if !ok || !found || header == "" {
		t.Fatalf("no dated stamp in %q", line)
	}
	return header
}

func TestPhase8DateHeaderMatchesStamp(t *testing.T) {
	today := calDay(2023, 10, 22)
	m := p8Event(9, "2023/07/17", "Ships left the harbor")
	line, d := p8Dated(today, m)
	if d.header != "2023/07/17, 97d ago" || !strings.HasPrefix(line, "- (T9, 2023/07/17, 97d ago) ") {
		t.Fatalf("header %q, line %q", d.header, line)
	}
	short, ok := dateShortLine(line, d)
	if !ok || short != "- (T9) event Ships left the harbor" {
		t.Fatalf("short line %q", short)
	}
	// a line without a date is never grouped
	undated := p8Event(9, "", "Ships left the harbor")
	if _, d := p8Dated(today, undated); d.header != "" {
		t.Fatalf("undated header %q", d.header)
	}
}

// The chars counted while selecting (each line less its date credit) are
// exactly the chars the grouped lines are written in, for every date.
func TestPhase8DateGroupCountsExactly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		today time.Time
		dates []string
	}{
		{"calendar", calDay(2023, 10, 22), []string{"2023/07/17", "2023/07/17", "2023/09/01", "2023/07/17", "2023/09/01", ""}},
		{"short_day", time.Time{}, []string{"Day 1", "Day 1"}},
		{"short_day_three", time.Time{}, []string{"Day 1", "Day 1", "Day 1"}},
		{"single", calDay(2023, 10, 22), []string{"2023/07/17"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines []string
			var dated []datedLine
			order := make([]int, len(tc.dates))
			g := dateGrouping{}
			counted := 0
			for i, date := range tc.dates {
				line, d := p8Dated(tc.today, p8Event(i+1, date, string(rune('a'+i))+" thing happened"))
				lines, dated, order[i] = append(lines, line), append(dated, d), i
				counted += lineSize(line) - g.discount(d.header)
				g.add(d.header)
			}
			got := dateGroupedLines(lines, make([]boundaryLabel, len(lines)), order, dated)
			if p8Size(got) != counted {
				t.Fatalf("written %d chars, counted %d:\n%s", p8Size(got), counted, strings.Join(got, "\n"))
			}
			if p8Size(got) > p8Size(lines) {
				t.Fatalf("grouping lengthened the lines: %d > %d", p8Size(got), p8Size(lines))
			}
			if len(tc.dates) == 1 && !slices.Equal(got, lines) {
				t.Fatalf("a date with one line got a header: %q", got)
			}
		})
	}
	// "[Day 1]" (8 with its line break) against ", Day 1" (7) on each line:
	// two lines still save L+1 = 6
	if d := (dateGrouping{"Day 1": 1}).discount("Day 1"); d != 6 {
		t.Fatalf("second Day 1 line credit %d", d)
	}
	if d := (dateGrouping{"Day 1": 2}).discount("Day 1"); d != 7 {
		t.Fatalf("third Day 1 line credit %d", d)
	}
	if d := (dateGrouping{}).discount("Day 1"); d != 0 {
		t.Fatalf("first line credit %d", d)
	}
}

// Lines of one date go under one header at the first one's place, in turn
// order (selection order within a turn); other lines keep their places.
func TestPhase8DateGroupChronological(t *testing.T) {
	today := calDay(2023, 10, 22)
	ms := []memory.KnownMemory{
		p8Event(5, "2023/07/17", "a fifth turn"),
		p8Event(3, "2023/07/17", "b third turn"),
		p8Event(9, "2023/09/01", "c other day"),
		p8Event(4, "2023/07/17", "d fourth turn"),
		p8Event(3, "2023/07/17", "e third turn again"),
	}
	var lines []string
	var dated []datedLine
	for _, m := range ms {
		l, d := p8Dated(today, m)
		lines, dated = append(lines, l), append(dated, d)
	}
	got := dateGroupedLines(lines, make([]boundaryLabel, len(lines)), []int{0, 1, 2, 3, 4}, dated)
	want := []string{
		"[2023/07/17, 97d ago]",
		"- (T3) event b third turn",
		"- (T3) event e third turn again",
		"- (T4) event d fourth turn",
		"- (T5) event a fifth turn",
		"- (T9, 2023/09/01, 51d ago) event c other day",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("grouped\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// the header goes where the date's first line in the given order is
	got = dateGroupedLines(lines, make([]boundaryLabel, len(lines)), []int{2, 3, 0}, dated)
	want = []string{"- (T9, 2023/09/01, 51d ago) event c other day", "[2023/07/17, 97d ago]", "- (T4) event d fourth turn", "- (T5) event a fifth turn"}
	if !slices.Equal(got, want) {
		t.Fatalf("placed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPhase8DateGroupContradictionAdjacency(t *testing.T) {
	for _, tc := range []struct {
		name  string
		turns [3]int
		pair  [2]int
		want  []string
	}{
		{"reordered", [3]int{3, 2, 1}, [2]int{2, 0}, []string{
			"[Day 0]", "- (T2) event b observation", "- (T1) event c observation", "- (T3) event a observation",
		}},
		{"already_adjacent", [3]int{3, 1, 2}, [2]int{1, 0}, []string{
			"[Day 0]", "- (T3) event a observation", "- (T1) event b observation", "- (T2) event c observation",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines []string
			var dated []datedLine
			var records []renderedRecord
			for i, turn := range tc.turns {
				m := p8Event(turn, "Day 0", string(rune('a'+i))+" observation")
				l, d := p8Dated(time.Time{}, m)
				lines, dated = append(lines, l), append(dated, d)
				records = append(records, renderedRecord{memory: &m})
			}
			links := []memory.KnownLink{{From: records[tc.pair[0]].memory.ID, Rel: "contradicts", To: records[tc.pair[1]].memory.ID}}
			labels := make([]boundaryLabel, len(lines))
			order, keep := contradictionTransportOrder(records, links, nil, lines, labels)
			got := dateGroupedLines(lines, labels, order, dated, keep)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("grouped %q, want %q", got, tc.want)
			}
		})
	}
}

// A date that contrast left with one line writes it whole; it is charged
// its whole line when the selection is replayed, never more than its
// grouped form was.
func TestPhase8DateGroupContrastFallback(t *testing.T) {
	today := calDay(2023, 10, 22)
	first, d0 := p8Dated(today, p8Event(2, "2023/07/17", "a kept record"))
	second, d1 := p8Dated(today, p8Event(3, "2023/07/17", "b removed record"))
	other, d2 := p8Dated(today, p8Event(4, "2023/09/01", "c another day"))
	lines, dated := []string{first, second, other}, []datedLine{d0, d1, d2}
	labels := make([]boundaryLabel, 3)
	// before contrast: both lines of the date
	g := dateGrouping{}
	before := 0
	for i := range lines {
		before += lineSize(lines[i]) - g.discount(dated[i].header)
		g.add(dated[i].header)
	}
	if got := dateGroupedLines(lines, labels, []int{0, 1, 2}, dated); p8Size(got) != before {
		t.Fatalf("grouped %d, counted %d", p8Size(got), before)
	}
	// replayed without the removed line: the date's sole line is whole
	g = dateGrouping{}
	after := 0
	for _, i := range []int{0, 2} {
		after += lineSize(lines[i]) - g.discount(dated[i].header)
		g.add(dated[i].header)
	}
	got := dateGroupedLines(lines, labels, []int{0, 2}, dated)
	if !slices.Equal(got, []string{first, other}) || p8Size(got) != after || after > before {
		t.Fatalf("fallback %q (%d chars), replay counted %d, before %d", got, p8Size(got), after, before)
	}
	short, _ := dateShortLine(first, d0)
	if lineSize(first) != lineSize(dateHeaderLine(d0.header))+lineSize(short)-1 {
		t.Fatalf("a sole whole line must be one char shorter than header and short line")
	}
}

// A line with a boundary of its own (an awareness group) is never put under
// a date header.
func TestPhase8DateGroupSkipsBoundaryLines(t *testing.T) {
	today := calDay(2023, 10, 22)
	a, da := p8Dated(today, p8Event(2, "2023/07/17", "a public"))
	b, db := p8Dated(today, p8Event(3, "2023/07/17", "b protected"))
	labels := []boundaryLabel{{}, {boundaryKey: boundaryKey{header: "hide from: Jon"}, suffix: " | hide from: Jon", compact: "hide from: Jon"}}
	b += " | hide from: Jon"
	got := dateGroupedLines([]string{a, b}, labels, []int{0, 1}, []datedLine{da, db})
	for _, line := range got {
		if strings.HasPrefix(line, "[") {
			t.Fatalf("a boundary line joined a date group: %q", got)
		}
	}
	// and a datedLine with no header (as take records a secret line) neither
	got = dateGroupedLines([]string{a, a}, make([]boundaryLabel, 2), []int{0, 1}, []datedLine{da, {}})
	if !slices.Equal(got, []string{a, a}) {
		t.Fatalf("an unmarked line was grouped: %q", got)
	}
}

func p8Fixture(t *testing.T, mems []memory.Memory) (*DB, []memory.ScopedTurn) {
	t.Helper()
	db := fixtureDB(t, &contrastFixture{memories: mems})
	scope := syntheticScope()
	scope[0].Source.Dates = map[string]string{"date": "2025/04/22"}
	return db, scope
}

// The full delivery: same-date general lines share one header, the saved
// chars are credited while selecting (a ceiling that only holds the grouped
// lines takes all three), out.Lines and out.Whole keep whole dated lines.
func TestPhase8DateGroupDeliverBudget(t *testing.T) {
	db, scope := p8Fixture(t, []memory.Memory{
		{Kind: "event", Body: "The east gate was locked at dusk"},
		{Kind: "event", Body: "The bell above the gate rang twice"},
		{Kind: "event", Body: "A courier arrived at the gate with a sealed letter"},
	})
	req := DeliveryRequest{Input: "What happened at the gate?", Payload: []TextPrint{{Role: "user"}}, Chars: 2000}
	wide := bundleDelivery(t, db, scope, req)
	if len(wide.IDs) != 3 || len(wide.Lines) != 3 || len(wide.Whole) != 3 {
		t.Fatalf("want three records: %+v", wide)
	}
	header := p8Header(t, wide.Lines[0])
	stamp := "- (T1, " + header + ") "
	for i := range wide.Lines {
		if !strings.HasPrefix(wide.Lines[i], stamp) || !strings.HasPrefix(wide.Whole[i], stamp) {
			t.Fatalf("record lines must keep their dates: %q / %q", wide.Lines, wide.Whole)
		}
	}
	for i, id := range wide.IDs {
		at := slices.IndexFunc(wide.Trace, func(row TraceRow) bool { return row.ID == id })
		if at < 0 || wide.Trace[at].Result != "taken" || wide.Trace[at].Size != lineSize(wide.Lines[i]) {
			t.Fatalf("trace must retain the standalone size of %q: %+v", wide.Lines[i], wide.Trace)
		}
	}
	sent := p8Contents(wide.PDFBlock)
	records, dateSize := p8WithoutDateLine(sent)
	if len(records) != 4 || records[0] != dateHeaderLine(header) || strings.Count(wide.Block, dateHeaderLine(header)+"\n") != 1 {
		t.Fatalf("want one date header and three lines: %q", sent)
	}
	for _, line := range wide.Lines {
		if !slices.Contains(records, "- (T1) "+strings.TrimPrefix(line, stamp)) {
			t.Fatalf("missing grouped line for %q in %q", line, sent)
		}
	}
	n := utf8.RuneCountInString(header)
	whole := p8Size(wide.Lines) + dateSize
	if wide.Chars != p8Size(sent) || wide.Chars != whole-(n+1)-(n+2) {
		t.Fatalf("counted %d, written %d, whole lines %d", wide.Chars, p8Size(sent), whole)
	}
	// the ceiling the grouped lines fill holds all three (without the credit
	// the third line would not fit)
	req.Chars = wide.Chars
	exact := bundleDelivery(t, db, scope, req)
	if len(exact.IDs) != 3 || exact.Chars != wide.Chars || exact.PDFBlock != wide.PDFBlock {
		t.Fatalf("exact ceiling %d: %+v", req.Chars, exact)
	}
	req.Chars = wide.Chars - 1
	tight := bundleDelivery(t, db, scope, req)
	if len(tight.IDs) != 2 || tight.Chars > req.Chars || tight.Chars != p8Size(p8Contents(tight.PDFBlock)) {
		t.Fatalf("one char short %d: %+v", req.Chars, tight)
	}
	last := len(wide.IDs) - 1
	at := slices.IndexFunc(wide.Trace, func(row TraceRow) bool { return row.ID == wide.IDs[last] })
	req.Only = map[string]bool{wide.IDs[last]: true}
	req.Chars = wide.Trace[at].Size + dateSize
	solo := bundleDelivery(t, db, scope, req)
	if !slices.Equal(solo.IDs, []string{wide.IDs[last]}) || solo.Chars != req.Chars || !slices.Equal(solo.Lines, []string{wide.Lines[last]}) {
		t.Fatalf("standalone trace size did not fit chosen record: %+v", solo)
	}
}

// One dated line is written whole, with no header.
func TestPhase8DateGroupSingleLine(t *testing.T) {
	db, scope := p8Fixture(t, []memory.Memory{{Kind: "event", Body: "The east gate was locked at dusk"}})
	got := bundleDelivery(t, db, scope, DeliveryRequest{Input: "What happened at the gate?", Payload: []TextPrint{{Role: "user"}}, Chars: 2000})
	if len(got.IDs) != 1 {
		t.Fatalf("want one record: %+v", got)
	}
	sent := p8Contents(got.PDFBlock)
	if records, _ := p8WithoutDateLine(sent); len(records) != 1 || records[0] != got.Lines[0] || got.Chars != p8Size(sent) {
		t.Fatalf("a sole dated line must stay whole: %q", sent)
	}
	p8Header(t, got.Lines[0])
}

// Secret lines keep their whole dated stamps; only the general lines share
// the date header.
func TestPhase8DateGroupSecretNotGrouped(t *testing.T) {
	hidden := memory.Awareness{HideFrom: memory.Who{"N1"}}
	db, scope := p8Fixture(t, []memory.Memory{
		{Kind: "event", Body: "The east gate was locked at dusk"},
		{Kind: "event", Body: "The bell above the gate rang twice"},
		{Kind: "event", Body: "A hidden door opened under the gate", Awareness: hidden},
		{Kind: "event", Body: "A second gate key was cut in secret", Awareness: hidden},
	})
	req := DeliveryRequest{Input: "What happened at the gate?", Payload: []TextPrint{{Role: "user"}}, Chars: 2000, Secret: 4000}
	got := bundleDelivery(t, db, scope, req)
	if len(got.IDs) != 4 || len(got.SecretIDs) != 2 {
		t.Fatalf("want two general and two secret records: %+v", got)
	}
	header := p8Header(t, got.Lines[0])
	for _, line := range p8Contents(got.RetainedBlock) {
		if line == dateHeaderLine(header) || strings.Contains(line, "- (T1) ") {
			t.Fatalf("a secret line was put under the date: %q", got.RetainedBlock)
		}
	}
	if strings.Count(got.RetainedBlock, "(T1, "+header+")") != 2 {
		t.Fatalf("secret lines lost their dates: %q", got.RetainedBlock)
	}
	if strings.Count(got.Block, dateHeaderLine(header)+"\n") != 1 || strings.Count(got.PDFBlock, "- (T1) ") != 2 {
		t.Fatalf("general lines not grouped: %q", got.PDFBlock)
	}
	for i := range got.Whole {
		if !strings.Contains(got.Whole[i], "(T1, "+header+")") {
			t.Fatalf("whole line without its date: %q", got.Whole[i])
		}
	}
}

// A view's subject its body names anywhere is left out, which lets its owner
// the body opens with go too; a fact keeps a subject its body does not open
// with.
func TestPhase8ViewTopicOwnerEcho(t *testing.T) {
	names := map[string]string{"N1": "Caroline"}
	view := memory.KnownMemory{ID: "M1", Turn: 4, Memory: memory.Memory{Kind: "view", Aspect: "emotion", Owner: "N1",
		About: "LGBTQ support group", Body: "Caroline feels accepted because of LGBTQ support group"}}
	before := memory.DocText(view, names)
	if got := deliveryLine(view, names, "", nil); got != "- (T4) view/emotion Caroline feels accepted because of LGBTQ support group" {
		t.Fatalf("view line %q", got)
	}
	if memory.DocText(view, names) != before || view.About == "" || view.Owner == "" {
		t.Fatal("the stored view changed")
	}
	// a subject the body does not name stays, and with it the owner
	view.About = "the parade"
	if got := deliveryLine(view, names, "", nil); got != "- (T4) view/emotion Caroline: the parade Caroline feels accepted because of LGBTQ support group" {
		t.Fatalf("view line %q", got)
	}
	// a record id subject is never left out by this
	view.About = "M12"
	if !strings.Contains(deliveryLine(view, names, "", nil), "view/emotion Caroline feels") {
		t.Fatal("record subject handling changed")
	}
	fact := memory.KnownMemory{ID: "M2", Turn: 4, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "The group accepted Caroline"}}
	if got := deliveryLine(fact, names, "", nil); got != "- (T4) fact Caroline The group accepted Caroline" {
		t.Fatalf("fact line %q", got)
	}
	fact.Body = "Caroline joined the group"
	if got := deliveryLine(fact, names, "", nil); got != "- (T4) fact Caroline joined the group" {
		t.Fatalf("fact line %q", got)
	}
}

func TestPhase8ViewSubjectRetention(t *testing.T) {
	names := map[string]string{"N1": "Melanie", "N2": "Caroline"}
	m := memory.KnownMemory{Memory: memory.Memory{Kind: "view", Owner: "N1", About: "N2"}}
	for _, tc := range []struct {
		body string
		echo bool
	}{
		{"She is braver than Caroline's sister", false},
		{"Melanie admires Caroline’s sister", false},
		{"They think Caroline is brave", false},
		{"She's worried about Caroline", false},
		{"She’s worried about Caroline", false},
		{"He's worried about Caroline", false},
		{"They’re worried about Caroline", false},
		{"It's about Caroline", false},
		{"Caroline feels accepted in the group", true},
		{"Melanie trusts Caroline more than Caroline's sister", true},
	} {
		m.Body = tc.body
		if got := deliverySubjectEcho(m, names); got != tc.echo {
			t.Errorf("%q echo=%v, want %v", tc.body, got, tc.echo)
		}
	}
	names["N2"] = "James"
	for _, body := range []string{"Melanie admires James' sister", "Melanie admires James’ sister"} {
		m.Body = body
		if deliverySubjectEcho(m, names) {
			t.Errorf("%q: possessive-only mention removed the subject", body)
		}
	}
}

func TestPhase8DateGroupBasisOrder(t *testing.T) {
	def := p8Event(5, "Day 1", "a source")
	ref := p8Event(2, "Day 1", "b reference")
	lines := []string{"- (T5, Day 1) event a source [text B1]", "- (T2, Day 1) event b reference [text B1]"}
	dated := []datedLine{{header: "Day 1", turn: 5}, {header: "Day 1", turn: 2}}
	records := []renderedRecord{{memory: &def, textDefines: true, textMark: "B1"}, {memory: &ref, textMark: "B1", basisShared: true}}
	labels := make([]boundaryLabel, len(lines))
	order, keep := contradictionTransportOrder(records, nil, nil, lines, labels)
	got := dateGroupedLines(lines, labels, order, dated, keep)
	want := []string{"[Day 1]", "- (T5) event a source [text B1]", "- (T2) event b reference [text B1]"}
	if !slices.Equal(got, want) {
		t.Fatalf("basis order %q, want %q", got, want)
	}
	lines = []string{`- (T5, Day 1) event a source [based on B1 "quote"]`, "- (T2, Day 1) event b reference [based on B1]"}
	records = []renderedRecord{{memory: &def, basis: `B1 "quote"`}, {memory: &ref, basis: "B1"}}
	order, keep = contradictionTransportOrder(records, nil, nil, lines, labels)
	got = dateGroupedLines(lines, labels, order, dated, keep)
	want = []string{"[Day 1]", `- (T5) event a source [based on B1 "quote"]`, "- (T2) event b reference [based on B1]"}
	if !slices.Equal(got, want) {
		t.Fatalf("basis reference order %q, want %q", got, want)
	}
}

func TestPhase8RedundantTime(t *testing.T) {
	for _, tc := range []struct {
		name, date, time string
		turn             int
		want             string // the time written ("" none)
	}{
		{"own_day", "Day 4", "day 4", 3, ""},
		{"own_turn", "", "T21", 21, ""},
		{"own_turn_case", "", "t21", 21, ""},
		{"other_turn", "", "T20", 21, "T20"},
		{"temp_id_only", "", "m1 중", 2, ""},
		{"temp_id_lowercase", "", "m1", 2, ""},
		{"temp_id_bare", "", "M7", 2, ""},
		{"temp_id_prefix", "", "m526 이후 밤", 2, "밤"},
		{"temp_id_relative_days", "2025/01/15", "m526 3일 전", 2, ""},
		{"temp_id_relative_future", "2025/01/15", "m12 이틀 후", 2, ""},
		{"temp_id_previous_day", "2025/01/15", "m2 전날", 2, ""},
		{"temp_id_previous_night", "", "m2 전날 밤", 2, "밤"},
		{"temp_id_relative_evening", "", "m526 3일 전 저녁", 2, "저녁"},
		{"temp_id_relative_morning", "", "m12 이틀 후 아침", 2, "아침"},
		{"temp_id_genitive_day", "", "m621의 날 저녁", 2, "저녁"},
		{"temp_id_genitive_relation", "", "m637의 이후", 2, ""},
		{"temp_id_like_word", "", "m100m 달리기", 2, "m100m 달리기"},
		{"temp_id_before_word", "", "m5 전투 직후", 2, "전투 직후"},
		{"plain", "Day 4", "밤", 3, "밤"},
		{"other_day", "Day 4", "Day 3", 3, "Day 3"},
		{"morning_word", "", "morning", 2, "morning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := memory.KnownMemory{ID: "M1", Turn: tc.turn, Date: tc.date, Memory: memory.Memory{Kind: "event", Body: "The gate closed", Time: tc.time}}
			before := memory.DocText(m, nil)
			line := deliveryLine(m, nil, "", nil)
			if tc.want == "" && strings.Contains(line, " time ") || tc.want != "" && !strings.HasSuffix(line, " time "+tc.want) {
				t.Fatalf("line %q, want time %q", line, tc.want)
			}
			if memory.DocText(m, nil) != before || m.Time != tc.time {
				t.Fatal("the stored time changed")
			}
		})
	}
}

func TestPhase8DecorativeFactMode(t *testing.T) {
	fact := func(mode string) memory.KnownMemory {
		return memory.KnownMemory{ID: "M1", Turn: 2, Memory: memory.Memory{Kind: "fact", Mode: mode, Body: "The keeper guards the vault"}}
	}
	for _, tc := range []struct {
		mode    string
		english bool
		head    string
	}{
		{"정체", false, "fact The keeper"},
		{"정체", true, "fact The keeper"},
		{"identity", false, "fact The keeper"},
		{"특성", false, "fact The keeper"},
		{"습관", true, "fact The keeper"},
		{"관계", true, "fact The keeper"},
		{"배경", false, "fact The keeper"},
		{"상태", true, "fact The keeper"},
		{"Trait", false, "fact The keeper"},
		{"의무", false, "fact/의무 The keeper"},
		{"의무", true, "fact/obligation The keeper"},
		{"obligation", false, "fact/obligation The keeper"},
		{"경계", false, "fact/경계 The keeper"},
		{"경계", true, "fact/boundary The keeper"},
		{"세계 규칙", false, "fact/세계 규칙 The keeper"},
		{"세계 규칙", true, "fact/world rule The keeper"},
		{"공동 목표", true, "fact/shared goal The keeper"},
		{"약속", false, "fact/약속 The keeper"},
		{"비밀", false, "fact/비밀 The keeper"},
	} {
		m := fact(tc.mode)
		before := memory.DocText(m, nil)
		if got := deliveryLineOn(time.Time{}, m, nil, "", nil, tc.english); got != "- (T2) "+tc.head+" guards the vault" {
			t.Errorf("mode %q (english %v): %q", tc.mode, tc.english, got)
		}
		if memory.DocText(m, nil) != before || m.Mode != tc.mode {
			t.Errorf("mode %q: the stored record changed", tc.mode)
		}
	}
	// a view's mode is never left out
	view := memory.KnownMemory{ID: "M2", Turn: 2, Memory: memory.Memory{Kind: "view", Mode: "관계", Aspect: "emotion", Body: "The keeper seems tired"}}
	if got := deliveryLine(view, nil, "", nil); got != "- (T2) view/관계/emotion The keeper seems tired" {
		t.Fatalf("view line %q", got)
	}
}
