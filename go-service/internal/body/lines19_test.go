package body

import (
	"slices"
	"strings"
	"testing"
)

// 1.9: the body section's 3,000 chars are shared fairly. One person's long
// history no longer starves the people after her; a line is written whole
// or not at all, and kept lines stay in the order given. Names are made up.

// all19 is every line the people have, unbounded, in the order given.
func all19(states []State, name func(string) string) []string {
	var out []string
	for _, st := range states {
		if st.Pending {
			out = append(out, PendingLine)
			break
		}
	}
	for _, st := range states {
		for _, l := range personLines(st, name) {
			out = append(out, l.Line)
		}
	}
	return out
}

// sequential19 is the 1.8 fill: in the order given, stopping at the first
// line that does not fit.
func sequential19(states []State, name func(string) string) []string {
	var out []string
	used := len([]rune(Header)) + 1
	for _, l := range all19(states, name) {
		if used+len([]rune(l))+1 > Budget {
			return out
		}
		out = append(out, l)
		used += len([]rune(l)) + 1
	}
	return out
}

// used19 counts the section with its header and every line's newline.
func used19(lines []string) int {
	n := len([]rune(Header)) + 1
	for _, l := range lines {
		n += len([]rune(l)) + 1
	}
	return n
}

// subsequence19 tells whether sub keeps the order of all, line by line.
func subsequence19(sub, all []string) bool {
	i := 0
	for _, l := range all {
		if i < len(sub) && sub[i] == l {
			i++
		}
	}
	return i == len(sub)
}

func hasPrefix19(lines []string, prefix string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, prefix) })
}

// checkFill19 checks what every fill keeps: the budget, whole lines in the
// order given, and no left-out line that would still fit.
func checkFill19(t *testing.T, got []string, states []State, name func(string) string) {
	t.Helper()
	all := all19(states, name)
	if u := used19(got); u > Budget {
		t.Fatalf("%d chars of %d", u, Budget)
	}
	if !subsequence19(got, all) {
		t.Fatalf("lines changed or out of order:\n%s", strings.Join(got, "\n"))
	}
	room := Budget - used19(got)
	kept := map[string]int{}
	for _, l := range got {
		kept[l]++
	}
	for _, l := range all {
		if kept[l] > 0 {
			kept[l]--
			continue
		}
		if len([]rune(l))+1 <= room {
			t.Fatalf("a line that fits (%d of %d left) was left out: %s", len([]rune(l))+1, room, l)
		}
	}
	if n := strings.Count(strings.Join(got, "\n"), PendingLine); n > 1 {
		t.Fatalf("pending line %d times", n)
	}
}

func longNames19() func(string) string {
	long := map[string]string{
		"P1": "세라피나 발렌타인", "P2": "아나스타샤 문브룩", "P3": "에반젤린 애쉬워스", "P4": "그웬돌린 손필드",
		"FA": strings.Repeat("막시밀리안", 12), "FB": strings.Repeat("바르톨로뮤", 12), "FC": strings.Repeat("코르넬리우스", 10),
		"KID": strings.Repeat("오필리아", 15),
	}
	return func(id string) string {
		if n, ok := long[id]; ok {
			return n
		}
		return id
	}
}

func cycle19(who string) State {
	return State{Who: who, Now: day(200), Species: "highland moon elf", CycleRef: day(181), RefKind: "observed_period_start",
		Cycle: &Cycle{Status: "estimated", CycleDay: Range{20, 20}, FertilePossible: true, NextPeriod: Range{209, 209}, Ovulation: Range{195, 195}, Fertile: Range{190, 195}, PeriodDays: 5}}
}

// a mother of many births: an observed, hidden pregnancy, 14 births and a
// constitution the story stated
func manyBirths19() State {
	p1 := State{Who: "P1", Now: day(400),
		Pregnancy: &Pregnancy{Observed: true, Stage: "observed", Since: day(380), Visibility: "private",
			Paternity: "candidates", Candidates: []string{"FA", "FB"}, Unaware: []string{"FC"},
			KnownBy: []string{"P1"}, HiddenFrom: []string{"FB", "FC"}},
		Read: &Reading{Traits: Traits{Fertility: "subfertile"}, Sources: map[string]string{"fertility": "story T3"}}}
	// days of three digits: every birth line is as long as the others
	for i := 0; i < 14; i++ {
		p1.Births = append(p1.Births, Birth{Day: day(100 + 20*i), Child: "KID", Visibility: "private",
			Paternity: "candidates", Candidates: []string{"FA", "FB"}, Unaware: []string{"FC"}, of: i})
	}
	return p1
}

func TestLines19EveryoneGetsTheirStateNow(t *testing.T) {
	name := longNames19()
	p2 := State{Who: "P2", Now: day(60), Pregnancy: &Pregnancy{Stage: "modeled_implanted_pregnancy", Since: day(20), BirthDay: day(278)}}
	p3 := State{Who: "P3", Now: day(200), Recovery: true, RecoveryVisibility: "public"}
	states := []State{manyBirths19(), p2, cycle19("P4"), p3}
	all := all19(states, name)
	if used19(all) <= Budget {
		t.Fatalf("the fixture fits (%d chars); it must overflow", used19(all))
	}
	// the 1.8 fill starved everyone after the first mother
	if old := sequential19(states, name); hasPrefix19(old, "- body "+name("P2")+" ") {
		t.Fatalf("the fixture does not starve P2 under the 1.8 fill")
	}
	got := Lines(states, name)
	checkFill19(t, got, states, name)
	for _, want := range []string{
		"- body " + name("P1") + " [story fact, private]: pregnancy confirmed",
		"- body " + name("P2") + " [modeled, private, not known to anyone]: pregnancy since",
		"- body " + name("P4") + " [calculated, private, not known to anyone]:",
		"- body " + name("P3") + " [story fact, public]: recovering",
	} {
		if !hasPrefix19(got, want) {
			t.Fatalf("missing %q:\n%s", want, strings.Join(got, "\n"))
		}
	}
	// the births kept are the latest ones, and some older ones are left out
	births := personLines(states[0], name)
	var latest []string
	for _, l := range births {
		if l.kind == lineBirth {
			latest = append(latest, l.Line)
		}
	}
	n := 0
	for _, l := range got {
		if slices.Contains(latest, l) {
			n++
		}
	}
	if n == 0 || n == len(latest) || !slices.Equal(latest[:n], filter19(got, latest)) {
		t.Fatalf("kept %d of %d births, want the latest ones first", n, len(latest))
	}
	// the hidden pregnancy keeps its whole boundary
	if !slices.ContainsFunc(got, func(l string) bool {
		return strings.HasPrefix(l, "- body "+name("P1")+" [story fact, private]: pregnancy") &&
			strings.HasSuffix(l, " | knows: "+name("P1")+" | unaware, hide from: "+name("FB")+", "+name("FC"))
	}) {
		t.Fatalf("pregnancy boundary:\n%s", strings.Join(got, "\n"))
	}
}

func TestLines19StatesNowBeforeHistoryFallback(t *testing.T) {
	// the first person has no state now, only a long history; the people
	// after her each have one state now
	kid := 0
	name := func(id string) string {
		if id == "KID" {
			return strings.Repeat("가", kid)
		}
		return id
	}
	p1 := State{Who: "P1", Now: day(400),
		Births: []Birth{{Day: day(100), Visibility: "private", of: 0},
			{Day: day(300), Child: "KID", Visibility: "private", of: 1}},
		Read: &Reading{Traits: Traits{Fertility: "subfertile"}, Sources: map[string]string{"fertility": "story T3"}}}
	p2 := State{Who: "P2", Now: day(60), Pregnancy: &Pregnancy{Stage: "modeled_implanted_pregnancy", Since: day(20), BirthDay: day(278)}}
	states := []State{p1, p2, cycle19("P3"), cycle19("P4")}
	room := Budget - (len([]rune(Header)) + 1)
	width := func(l bodyLine) int { return len([]rune(l.Line)) + 1 }
	core := 0 // every state-now line, newlines included
	var last int
	for _, st := range states[1:] {
		ls := personLines(st, name)
		if len(ls) != 1 || ls[0].kind == lineBirth || ls[0].kind == lineConstitution {
			t.Fatalf("%s: want one state-now line, got %d", st.Who, len(ls))
		}
		last = width(ls[0])
		core += last
	}
	latest := func() bodyLine { return personLines(p1, name)[0] }
	if l := latest(); l.kind != lineBirth {
		t.Fatalf("first line of P1 is not the latest birth: %s", l.Line)
	}
	// size the latest birth so that it and every state now overflow by one
	// char: taken first it would starve the last person's state now
	kid = room + 1 - core - width(latest())
	if kid <= 0 {
		t.Fatalf("fixture: no room for the child's name (%d)", kid)
	}
	if b := width(latest()); b+core != room+1 || b+core-last > room {
		t.Fatalf("fixture: birth %d + states %d against %d", b, core, room)
	}
	got := Lines(states, name)
	checkFill19(t, got, states, name)
	for _, want := range []string{
		"- body P2 [modeled, private, not known to anyone]: pregnancy since",
		"- body P3 [calculated, private, not known to anyone]:",
		"- body P4 [calculated, private, not known to anyone]:",
	} {
		if !hasPrefix19(got, want) {
			t.Fatalf("missing %q:\n%s", want, strings.Join(got, "\n"))
		}
	}
	if slices.Contains(got, latest().Line) {
		t.Fatalf("the latest birth was kept before a state now:\n%s", strings.Join(got, "\n"))
	}
	// the first person still gets her history in what is left: the
	// constitution and the older birth
	var history []string
	for _, l := range personLines(p1, name)[1:] {
		history = append(history, l.Line)
	}
	if !slices.Equal(filter19(got, history), history) {
		t.Fatalf("history fallback not kept:\n%s", strings.Join(got, "\n"))
	}
}

func filter19(got, of []string) []string {
	var out []string
	for _, l := range got {
		if slices.Contains(of, l) {
			out = append(out, l)
		}
	}
	return out
}

func TestLines19OversizedLineStarvesNoOne(t *testing.T) {
	huge := strings.Repeat("가", Budget)
	name := func(id string) string {
		if id == "FX" {
			return huge
		}
		return id
	}
	p1 := State{Who: "P1", Now: day(200), Recovery: true,
		Pregnancy: &Pregnancy{Observed: true, Stage: "observed", Since: day(150), Paternity: "confirmed", Candidates: []string{"FX"}}}
	p2 := State{Who: "P2", Now: day(60), Pregnancy: &Pregnancy{Stage: "modeled_implanted_pregnancy", Since: day(20), BirthDay: day(278)}}
	p3 := State{Who: "P3", Now: day(200), Recovery: true}
	states := []State{p1, p2, p3}
	got := Lines(states, name)
	checkFill19(t, got, states, name)
	want := []string{"- body P1 [story fact, private]: recovering", "- body P2 [modeled, private, not known to anyone]: pregnancy since Day 20, modeled birth Day 278", "- body P3 [story fact, private]: recovering"}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
}

func TestLines19ExactBoundary(t *testing.T) {
	// a recovery line of n runes: "- body " + who + " [story fact, private]: recovering"
	frame := len([]rune("- body  [story fact, private]: recovering"))
	room := Budget - (len([]rune(Header)) + 1) // what the lines may use, newlines included
	who := map[string]string{"S": "가"}
	name := func(id string) string {
		if n, ok := who[id]; ok {
			return n
		}
		return id
	}
	short := State{Who: "S", Recovery: true}
	shortLen := len([]rune("- body 가 [story fact, private]: recovering")) + 1
	for _, tc := range []struct {
		extra int
		want  []string // the people kept
	}{{0, []string{"S", "B"}}, {1, []string{"S"}}} {
		// B's line makes the section exactly 3,000 chars, or 3,001
		lineLen := room - shortLen - 1 + tc.extra
		who["B"] = strings.Repeat("한", lineLen-frame)
		states := []State{short, {Who: "B", Recovery: true}}
		got := Lines(states, name)
		checkFill19(t, got, states, name)
		if tc.extra == 0 && used19(got) != Budget {
			t.Fatalf("exactly %d chars expected, got %d", Budget, used19(got))
		}
		if len(got) != len(tc.want) {
			t.Fatalf("extra %d: kept %d lines, want %v (%d chars)", tc.extra, len(got), tc.want, used19(got))
		}
	}
	// one line over the budget alone is left out, and a shorter line after
	// it still fits
	who["B"] = strings.Repeat("한", room-frame) // room+1 with its newline
	states := []State{{Who: "B", Recovery: true}, short}
	got := Lines(states, name)
	checkFill19(t, got, states, name)
	if len(got) != 1 || got[0] != "- body 가 [story fact, private]: recovering" {
		t.Fatalf("got %v", got)
	}
}

func TestLines19PendingOnceFirstAndPrivacyKept(t *testing.T) {
	name := longNames19()
	p3 := State{Who: "P3", Now: day(200), Recovery: true, RecoveryVisibility: "public", Pending: true}
	p4 := cycle19("P4")
	p4.Pending = true
	states := []State{manyBirths19(), p3, p4}
	got := Lines(states, name)
	checkFill19(t, got, states, name)
	if got[0] != PendingLine || strings.Count(strings.Join(got, "\n"), PendingLine) != 1 {
		t.Fatalf("pending line not once and first:\n%s", strings.Join(got, "\n"))
	}
	// every kept line is a whole line: its qualifiers are as written
	full := map[string]bool{}
	for _, l := range all19(states, name) {
		full[l] = true
	}
	for _, l := range got {
		if !full[l] {
			t.Fatalf("a line was cut: %s", l)
		}
	}
	joined := strings.Join(got, "\n")
	for _, q := range []string{"[story fact, private]", "not known to anyone", "hide from: ", "(secret: " + name("FC") + " do not know who the father is)"} {
		if !strings.Contains(joined, q) {
			t.Fatalf("qualifier %q missing:\n%s", q, joined)
		}
	}
}

func TestLines19SameOrderWhenEverythingFits(t *testing.T) {
	name := func(id string) string { return id }
	p1 := State{Who: "P1", Now: day(200), Recovery: true, RecoveryVisibility: "public",
		Recovering: &RecoveryEpisode{Outcome: "birth", Ended: day(190)},
		Births: []Birth{{Day: day(100), Visibility: "public", Paternity: "confirmed", Candidates: []string{"FA"}, of: 0},
			{Day: day(190), Child: "KID", Visibility: "public", Paternity: "candidates", Candidates: []string{"FA", "FB"}, Unaware: []string{"FC"}, of: 1}},
		Read: &Reading{Traits: Traits{Fertility: "subfertile"}, Sources: map[string]string{"fertility": "story T3"}}}
	p2 := cycle19("P2")
	p2.Pregnancy = &Pregnancy{Stage: "modeled_implanted_pregnancy", Since: day(20), BirthDay: day(278)}
	p2.Pending = true
	p3 := State{Who: "P3"}
	states := []State{p1, p2, p3}
	got := Lines(states, name)
	if want := all19(states, name); !slices.Equal(got, want) || !slices.Equal(got, sequential19(states, name)) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got[0] != PendingLine || len(got) != 7 {
		t.Fatalf("lines %d:\n%s", len(got), strings.Join(got, "\n"))
	}
	if l := Lines(nil, name); l != nil {
		t.Fatalf("no one, no lines: %v", l)
	}
}
