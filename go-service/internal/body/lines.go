package body

import (
	"fmt"
	"strings"
)

// Budget is the body section's own ceiling (AC1: 3,000 chars for both
// switches together), apart from the memory and secret budgets.
const Budget = 3000

// Header opens the body section of the delivered memory. PendingLine
// says the body is read before the latest reply was: the main model
// goes on from the reply itself.
const PendingLine = "- body note: the latest reply is not read yet; the days it moved on and the body events in it are not counted in these lines, so follow the reply where they differ"

// 1.10: a calculated or modeled line is silent background continuity; a
// line being present is never a reason to show a period, a symptom or a
// pregnancy (a person met for the first time was made to bleed at once).
// 1.11: the same rules in fewer words (the "[Archive Center: body state —"
// opening stays: the plugin and the scorer find the section by it).
const Header = "[Archive Center: body state — body facts not shown are known to no one; calculated/modeled lines are silent background continuity; never force or invent menstruation, symptoms or pregnancy; mention only if naturally relevant or the story shows it]"

// premenstrualDays are the days before a next period read as its onset
// (the premenstrual phase: the last five cycle days, phaseOf).
const premenstrualDays = 5

// quietCycle reports a routine cycle day (1.10): no period now or possible,
// not in the days before the next one, no pregnancy or recovery, and no
// period start the story observed today. Its line keeps the cycle day and
// the phase but no period wording, so a neutral day does not bait the main
// model into a period (a Chekhov's gun on a first encounter).
func quietCycle(st State, c *Cycle) bool {
	if c == nil || c.Status != "estimated" || c.Menstruation || c.MenstruationPossible {
		return false
	}
	if st.Pregnancy != nil || st.Recovery || st.Recovering != nil {
		return false
	}
	if c.NextPeriod.Min-st.Now.N <= premenstrualDays {
		return false
	}
	for _, r := range st.Facts {
		if r.Kind == "period_start" && r.current() && r.Day.Same(st.Now) && r.Day.N == st.Now.N {
			return false
		}
	}
	return true
}

func dayRange(axis string, r Range) string {
	a, b := Day{axis, r.Min}.Text(), Day{axis, r.Max}.Text()
	if a == b {
		return a
	}
	return a + "~" + b
}

func span(r Range) string {
	if r.Min == r.Max {
		return fmt.Sprint(r.Min)
	}
	return fmt.Sprintf("%d~%d", r.Min, r.Max)
}

// unawareOf marks a father the story keeps from some people as their
// secret.
func unawareOf(ids []string, name func(string) string) string {
	if len(ids) == 0 {
		return ""
	}
	var people, qualifications []string
	unresolved := false
	for _, id := range ids {
		if id == "unresolved_secret" {
			unresolved = true
		} else {
			people = append(people, name(id))
		}
	}
	if len(people) > 0 {
		qualifications = append(qualifications, strings.Join(people, ", ")+" do not know who the father is")
	}
	if unresolved {
		qualifications = append(qualifications, "identity of an unaware person is unresolved")
	}
	return " (secret: " + strings.Join(qualifications, "; ") + ")"
}

// fatherOf is a birth's father as the story and the model have him.
func fatherOf(b Birth, mother string, name func(string) string) string {
	switch {
	case b.ModeledParent && b.Paternity == "modeled_link":
		return names(b.Candidates, name) + " (modeled, a secret known to no one, " + mother + " included; not a confirmed father)"
	case b.ModeledParent:
		return "one of " + names(b.Candidates, name) + " (modeled candidates, a secret known to no one, " + mother + " included)"
	case b.Paternity == "confirmed":
		return names(b.Candidates, name) + unawareOf(b.Unaware, name)
	case b.Paternity == "candidates":
		return "not established; candidates " + names(b.Candidates, name) + unawareOf(b.Unaware, name)
	case b.Paternity == "modeled_link":
		return names(b.Candidates, name) + " (not a confirmed father)" + unawareOf(b.Unaware, name)
	}
	return "unknown" + unawareOf(b.Unaware, name)
}

func names(ids []string, name func(string) string) string {
	var out []string
	for _, id := range ids {
		out = append(out, name(id))
	}
	return strings.Join(out, ", ")
}

func visibility(v string) string {
	if v == "public" {
		return "public"
	}
	return "private"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func weeksAgo(w int) string {
	if w == 1 {
		return "1 week ago"
	}
	return fmt.Sprintf("%d weeks ago", w)
}

// recoveryPayload is the recovery fact; after a birth it tells the week since
// the birth only where the birth is as open as the line: a private birth
// is never told on a public recovery line, nor a twin of it born the day
// before (1.8 ①).
func recoveryPayload(st State) string {
	line := fmt.Sprintf("[story fact, %s]: recovering", visibility(st.RecoveryVisibility))
	ep := st.Recovering
	w, ok := PostpartumWeek(ep, st.Now)
	if !ok {
		return line
	}
	// the deliveries ended that day, and every birth of them (twins, also
	// born across midnight) as open as the line
	ofs := map[int]bool{}
	for _, b := range st.Births {
		if b.Day == ep.Ended {
			ofs[b.of] = true
		}
	}
	if len(ofs) == 0 {
		return line
	}
	for _, b := range st.Births {
		if ofs[b.of] && visibility(b.Visibility) != "public" && visibility(st.RecoveryVisibility) == "public" {
			return line
		}
	}
	return line + fmt.Sprintf("; postpartum week %d", w)
}

// constitutionLabels name the constitution fields a story observation may
// give, in the order the line tells them.
var constitutionLabels = [][2]string{{"fertility", "fertility"}, {"fragility", "frailty"}, {"cramps", "period cramps"},
	{"premenstrual", "premenstrual symptoms"}, {"nausea", "pregnancy nausea"}, {"pregnancy_discomfort", "pregnancy discomfort"},
	{"recovery_speed", "recovery"}}

// constitutionPayload tells the recurring body traits the story itself stated
// of the person (1.8 ④⑦), as read (st.Read: a field whose source is the
// story, so no pin holds over it); never a drawn, default or manual value,
// never "usual", nothing for a child not tracked. "" when there is none.
func constitutionPayload(st State) string {
	rd := st.Read
	if rd == nil || st.Excluded {
		return ""
	}
	var parts []string
	for _, f := range constitutionLabels {
		if !strings.HasPrefix(rd.Sources[f[0]], "story") {
			continue
		}
		v := TraitValue(rd.Traits, f[0])
		if levels, ok := intensityKinds[f[0]]; ok {
			v = ""
			if rd.Intensity != nil {
				for lv, n := range levels {
					if n == *rd.Intensity.field(f[0]) {
						v = lv
					}
				}
			}
		}
		if v != "" && v != "usual" {
			parts = append(parts, f[1]+" "+v)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("[story fact, private]: constitution: %s", strings.Join(parts, "; "))
}

// The kinds of a person's body line. The states now (a pregnancy, a
// recovery, a cycle) come before the history (births, constitution) when
// the budget is short (1.9).
const (
	linePregnancy = iota
	lineRecovery
	lineCycle
	lineBirth
	lineConstitution
)

// DeliveredLine keeps the identity and clause from body line construction.
type DeliveredLine struct {
	Kind    string // body_fact, body_tendency, or body_note
	Person  string // exact delivered display name
	Line    string // exact delivered line
	Payload string // Go-generated clause starting at "["
}

type bodyLine struct {
	DeliveredLine
	kind int
}

// Lines writes each person's body as delivered lines, in the order given,
// up to Budget chars: a story fact keeps its visibility; a calculated cycle
// and the pregnancy model are private and known to no one (AC1).
//
// When every line fits, all are written in the order given. When they do
// not, no person's long history starves the next people (1.9): first every
// person gets one line of their state now (a pregnancy, else a recovery,
// else a cycle), then every person with none of them the latest birth or
// the constitution, then the other states now one person at a time, then the history one
// person at a time (births latest first, then the constitution). A line is
// written whole or not at all; the kept lines stay in the order given.
func Lines(states []State, name func(string) string) []string {
	return LinesWithBudget(states, name, Budget)
}

// LinesWithBudget writes body facts under the supplied section ceiling.
func LinesWithBudget(states []State, name func(string) string, budget int) []string {
	lines, _ := DeliveredLinesWithBudget(states, name, budget)
	return lines
}

// DeliveredLinesWithBudget writes facts and their structured projection together.
func DeliveredLinesWithBudget(states []State, name func(string) string, budget int) ([]string, []DeliveredLine) {
	if budget <= 0 {
		return nil, nil
	}
	var out []string
	var delivered []DeliveredLine
	used := len([]rune(Header)) + 1 // the section's header is inside the budget
	fits := func(line string) bool { return used+len([]rune(line))+1 <= budget }
	for _, st := range states {
		if st.Pending {
			if !fits(PendingLine) {
				return out, delivered
			}
			out = append(out, PendingLine)
			delivered = append(delivered, DeliveredLine{Kind: "body_note", Line: PendingLine})
			used += len([]rune(PendingLine)) + 1
			break
		}
	}
	people := make([][]bodyLine, len(states))
	taken := make([][]bool, len(states))
	for i, st := range states {
		people[i] = personLines(st, name)
		taken[i] = make([]bool, len(people[i]))
	}
	// take keeps line j of person i if it is not kept yet and fits; a line
	// that does not fit never fits later (used only grows)
	take := func(i, j int) bool {
		if taken[i][j] || !fits(people[i][j].Line) {
			return false
		}
		taken[i][j] = true
		used += len([]rune(people[i][j].Line)) + 1
		return true
	}
	// of lists the indexes of person i's lines of the kinds, kind by kind
	// and in the order given within a kind
	of := func(i int, kinds ...int) []int {
		var at []int
		for _, k := range kinds {
			for j, l := range people[i] {
				if l.kind == k {
					at = append(at, j)
				}
			}
		}
		return at
	}
	// one line of each person in turn, until none of them has a line that
	// fits
	byTurns := func(kinds ...int) {
		queues := make([][]int, len(people))
		for i := range people {
			queues[i] = of(i, kinds...)
		}
		for more := true; more; {
			more = false
			for i := range queues {
				for len(queues[i]) > 0 {
					j := queues[i][0]
					queues[i] = queues[i][1:]
					if take(i, j) {
						more = true
						break
					}
				}
			}
		}
	}
	// every person's first line: the highest state now that fits, for every
	// person before anyone's history; then, for a person with no state now,
	// the latest birth or the constitution
	first := func(i int, core []int) {
		for _, j := range core {
			if take(i, j) {
				return
			}
		}
	}
	for i := range people {
		first(i, of(i, linePregnancy, lineRecovery, lineCycle))
	}
	for i := range people {
		if len(of(i, linePregnancy, lineRecovery, lineCycle)) > 0 {
			continue
		}
		var core []int
		if births := of(i, lineBirth); len(births) > 0 {
			core = births[:1]
		}
		first(i, append(core, of(i, lineConstitution)...))
	}
	byTurns(linePregnancy, lineRecovery, lineCycle)
	byTurns(lineBirth, lineConstitution)
	for i := range people {
		for j, l := range people[i] {
			if taken[i][j] {
				out = append(out, l.Line)
				delivered = append(delivered, l.DeliveredLine)
			}
		}
	}
	return out, delivered
}

// ConfirmedWeeksAgo reports whole weeks since a story-confirmed pregnancy.
func ConfirmedWeeksAgo(p Pregnancy, now Day) (int, bool) {
	if !p.Observed || p.startModeled || !p.Since.Same(now) || now.N < p.Since.N {
		return 0, false
	}
	w := (now.N - p.Since.N) / 7
	return w, w > 0
}

// personLines writes one person's body lines in the order they are
// delivered: the pregnancy, the recovery, the births latest first, the
// constitution, the cycle.
func personLines(st State, name func(string) string) []bodyLine {
	var out []bodyLine
	who := name(st.Who)
	add := func(payload string, kind int) {
		out = append(out, bodyLine{DeliveredLine: DeliveredLine{
			Kind: "body_fact", Person: who, Line: "- body " + who + " " + payload, Payload: payload,
		}, kind: kind})
	}
	if p := st.Pregnancy; p != nil {
		var line string
		if p.Observed {
			line = fmt.Sprintf("[story fact, %s]: pregnancy confirmed %s", visibility(p.Visibility), p.Since.Text())
			// the configured term is the model's, never an observed birth (AC1)
			switch {
			case p.Stage == "modeled_birth_completed":
				line = fmt.Sprintf("[story fact, %s]: pregnancy confirmed %s; modeled term reached %s (no birth observed, modeled, not known to anyone)", visibility(p.Visibility), p.Since.Text(), p.BirthDay.Text())
			default:
				if p.BirthDay.Known() {
					line += fmt.Sprintf("; modeled term ends %s (modeled, not known to anyone)", p.BirthDay.Text())
				}
				// the time: a modeled start's week, tagged as the model's;
				// else the weeks since the confirmation, a story fact
				if w, ok := GestWeek(*p, st.Now); ok {
					line += fmt.Sprintf("; gestational week %d, %s trimester (modeled, not known to anyone)", w, Trimester(w))
				} else if w, ok := ConfirmedWeeksAgo(*p, st.Now); ok {
					line += "; confirmed " + weeksAgo(w)
				}
			}
		} else {
			line = fmt.Sprintf("[modeled, private, not known to anyone]: %s since %s, modeled birth %s",
				map[string]string{"modeled_implanted_pregnancy": "pregnancy", "modeled_birth_completed": "modeled term reached (no birth observed)"}[p.Stage],
				p.Since.Text(), p.BirthDay.Text())
			if w, ok := GestWeek(*p, st.Now); ok && p.Stage != "modeled_birth_completed" {
				line += fmt.Sprintf(", gestational week %d, %s trimester", w, Trimester(w))
			}
		}
		switch {
		case p.ModeledParent && p.Paternity == "modeled_link":
			// a link the model gave a confirmed pregnancy stays the model's
			// (AC1 basis modeled_exposure, private, not known)
			line += "; modeled partner: " + names(p.Candidates, name) + " (modeled, not known to anyone, not a confirmed father)"
		case p.ModeledParent:
			line += "; modeled parent candidates: " + names(p.Candidates, name) + " (modeled, not known to anyone, not confirmed)"
		case p.Paternity == "confirmed":
			line += "; parent established: " + names(p.Candidates, name) + unawareOf(p.Unaware, name)
		case p.Paternity == "modeled_link":
			line += "; modeled partner: " + names(p.Candidates, name) + " (not a confirmed father)"
		case p.Paternity == "candidates":
			line += "; parent candidates: " + names(p.Candidates, name) + unawareOf(p.Unaware, name)
		}
		if p.Observed {
			// who knows of the pregnancy itself, as delivery writes a boundary
			if len(p.KnownBy) > 0 {
				line += " | knows: " + names(p.KnownBy, name)
			}
			if len(p.HiddenFrom) > 0 {
				line += " | unaware, hide from: " + names(p.HiddenFrom, name)
			}
		}
		add(line, linePregnancy)
	}
	if st.Recovery {
		add(recoveryPayload(st), lineRecovery)
	}
	// the children she bore, the latest first (1.1: the mother and the
	// father stay after a birth; a father the mother does not know is a
	// secret)
	for i := len(st.Births) - 1; i >= 0; i-- {
		b := st.Births[i]
		line := fmt.Sprintf("[story fact, %s]: gave birth %s", visibility(b.Visibility), b.Day.Text())
		if b.Child != "" {
			line += "; child " + name(b.Child)
		}
		line += "; mother " + who + "; father " + fatherOf(b, who, name)
		add(line, lineBirth)
	}
	if line := constitutionPayload(st); line != "" {
		add(line, lineConstitution)
	}
	// a person with nothing of her body observed (State.FirstEncounter, set
	// for delivery only, 1.10; however long she has been in the story since
	// 1.11): her calculated cycle, routine or not, is held back with her
	// tendency; the state and the screen keep it, and an observed fact or
	// the screen's tracking on clears it
	if c := st.Cycle; c != nil && c.Status == "estimated" && !st.FirstEncounter {
		ref := "model start"
		if st.RefKind == "observed_period_start" {
			ref = "period started " + st.CycleRef.Text()
		}
		// the species is the critic's record, private like the calculation
		kind := ""
		if st.Species != "" {
			kind = "species " + st.Species + "; "
		}
		var line string
		if quietCycle(st, c) {
			// a routine day: the cycle day and when the next cycle starts,
			// without period wording (1.10)
			line = fmt.Sprintf("[calculated, private, not known to anyone]: %son %s cycle day %s (%s); fertile window possible: %s; next cycle starts %s",
				kind, st.Now.Text(), span(c.CycleDay), ref, yesNo(c.FertilePossible), dayRange(st.Now.Axis, c.NextPeriod))
		} else {
			line = fmt.Sprintf("[calculated, private, not known to anyone]: %son %s cycle day %s (%s); period %s; fertile window possible: %s; next period %s",
				kind, st.Now.Text(), span(c.CycleDay), ref,
				map[bool]string{true: "now", false: map[bool]string{true: "possible", false: "no"}[c.MenstruationPossible]}[c.Menstruation],
				yesNo(c.FertilePossible), dayRange(st.Now.Axis, c.NextPeriod))
		}
		if c.PeriodDays > 0 {
			// one drawn cycle: its days, so the main model can place a
			// scene a day or two on
			line += fmt.Sprintf("; fertile window %s, ovulation %s", dayRange(st.Now.Axis, c.Fertile), Day{st.Now.Axis, c.Fertile.Max}.Text())
			// its phase, as the tendencies read it (1.8 ②)
			d := c.CycleDay.Min
			start := st.Now.N - d + 1
			phase, _ := phaseOf(c.PeriodDays, c.NextPeriod.Min-start, c.Ovulation.Min-start+1, d)
			line += "; phase " + phase
		}
		add(line, lineCycle)
	}
	return out
}
