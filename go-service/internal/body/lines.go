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

const Header = "[Archive Center: body state — no character knows a body fact unless the story shows it; calculated and modeled values are known to no one]"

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
	return " (secret: " + names(ids, name) + " do not know who the father is)"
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

// recoveryLine is the recovery fact; after a birth it tells the week since
// the birth only where the birth is as open as the line: a private birth
// is never told on a public recovery line, nor a twin of it born the day
// before (1.8 ①).
func recoveryLine(st State, who string) string {
	line := fmt.Sprintf("- body %s [story fact, %s]: recovering", who, visibility(st.RecoveryVisibility))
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

// constitutionLine tells the recurring body traits the story itself stated
// of the person (1.8 ④⑦), as read (st.Read: a field whose source is the
// story, so no pin holds over it); never a drawn, default or manual value,
// never "usual", nothing for a child not tracked. "" when there is none.
func constitutionLine(st State, who string) string {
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
	return fmt.Sprintf("- body %s [story fact, private]: constitution: %s", who, strings.Join(parts, "; "))
}

// Lines writes each person's body as delivered lines, in the order given,
// up to Budget chars: a story fact keeps its visibility; a calculated cycle
// and the pregnancy model are private and known to no one (AC1).
func Lines(states []State, name func(string) string) []string {
	var out []string
	used := len([]rune(Header)) + 1 // the section's header is inside the budget
	add := func(line string) bool {
		if used+len([]rune(line))+1 > Budget {
			return false
		}
		out = append(out, line)
		used += len([]rune(line)) + 1
		return true
	}
	for _, st := range states {
		if st.Pending {
			if !add(PendingLine) {
				return out
			}
			break
		}
	}
	for _, st := range states {
		who := name(st.Who)
		if p := st.Pregnancy; p != nil {
			var line string
			if p.Observed {
				line = fmt.Sprintf("- body %s [story fact, %s]: pregnancy confirmed %s", who, visibility(p.Visibility), p.Since.Text())
				// the configured term is the model's, never an observed birth (AC1)
				switch {
				case p.Stage == "modeled_birth_completed":
					line = fmt.Sprintf("- body %s [story fact, %s]: pregnancy confirmed %s; modeled term reached %s (no birth observed, modeled, not known to anyone)", who, visibility(p.Visibility), p.Since.Text(), p.BirthDay.Text())
				default:
					if p.BirthDay.Known() {
						line += fmt.Sprintf("; modeled term ends %s (modeled, not known to anyone)", p.BirthDay.Text())
					}
					// the time: a modeled start's week, tagged as the model's;
					// else the weeks since the confirmation, a story fact
					if w, ok := GestWeek(*p, st.Now); ok {
						line += fmt.Sprintf("; gestational week %d, %s trimester (modeled, not known to anyone)", w, Trimester(w))
					} else if !p.startModeled && p.Since.Same(st.Now) && st.Now.N >= p.Since.N {
						if w := (st.Now.N - p.Since.N) / 7; w > 0 {
							line += "; confirmed " + weeksAgo(w)
						}
					}
				}
			} else {
				line = fmt.Sprintf("- body %s [modeled, private, not known to anyone]: %s since %s, modeled birth %s", who,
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
			if !add(line) {
				return out
			}
		}
		if st.Recovery && !add(recoveryLine(st, who)) {
			return out
		}
		// the children she bore, the latest first (1.1: the mother and
		// the father stay after a birth; a father the mother does not
		// know is a secret)
		for i := len(st.Births) - 1; i >= 0; i-- {
			b := st.Births[i]
			line := fmt.Sprintf("- body %s [story fact, %s]: gave birth %s", who, visibility(b.Visibility), b.Day.Text())
			if b.Child != "" {
				line += "; child " + name(b.Child)
			}
			line += "; mother " + who + "; father " + fatherOf(b, who, name)
			if !add(line) {
				return out
			}
		}
		if line := constitutionLine(st, who); line != "" && !add(line) {
			return out
		}
		if c := st.Cycle; c != nil && c.Status == "estimated" {
			ref := "model start"
			if st.RefKind == "observed_period_start" {
				ref = "period started " + st.CycleRef.Text()
			}
			// the species is the critic's record, private like the calculation
			kind := ""
			if st.Species != "" {
				kind = "species " + st.Species + "; "
			}
			line := fmt.Sprintf("- body %s [calculated, private, not known to anyone]: %son %s cycle day %s (%s); period %s; fertile window possible: %s; next period %s",
				who, kind, st.Now.Text(), span(c.CycleDay), ref,
				map[bool]string{true: "now", false: map[bool]string{true: "possible", false: "no"}[c.MenstruationPossible]}[c.Menstruation],
				yesNo(c.FertilePossible), dayRange(st.Now.Axis, c.NextPeriod))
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
			if !add(line) {
				return out
			}
		}
	}
	return out
}
