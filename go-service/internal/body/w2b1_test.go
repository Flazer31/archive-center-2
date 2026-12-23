package body

import (
	"strings"
	"testing"
)

// M-16: the same father confirmed again with others not knowing adds them
// ([A] then [B] is [A, B]); only a learns lifts one.
func TestW2B1SameFatherUnawareUnion(t *testing.T) {
	recs := []Record{{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "pregnancy_confirmed", Day: day(40), Paternity: "confirmed", Candidates: []string{"NF"}, Unaware: []string{"NA"}},
		{ID: 3, Kind: "pregnancy_confirmed", Day: day(50), Paternity: "confirmed", Candidates: []string{"NF"}, Unaware: []string{"NB"}}}
	st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, recs, day(60))
	if st.Pregnancy == nil || strings.Join(st.Pregnancy.Unaware, ",") != "NA,NB" {
		t.Fatalf("re-confirmed father: %+v", st.Pregnancy)
	}
	// the father omitted on a re-confirmation: still added to
	omitted := append(recs[:2:2], Record{ID: 3, Kind: "pregnancy_confirmed", Day: day(50), Unaware: []string{"NB"}})
	if st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, omitted, day(60)); strings.Join(st.Pregnancy.Unaware, ",") != "NA,NB" {
		t.Fatalf("father omitted: %+v", st.Pregnancy)
	}
	learned := append(append([]Record(nil), recs...), Record{ID: 4, Kind: "paternity_learned", Day: day(55), Learns: []string{"NA"}})
	if st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, learned, day(60)); strings.Join(st.Pregnancy.Unaware, ",") != "NB" {
		t.Fatalf("after NA learns: %+v", st.Pregnancy)
	}
	// another father starts over from the people the record names
	other := append(append([]Record(nil), recs...), Record{ID: 4, Kind: "pregnancy_confirmed", Day: day(55), Paternity: "confirmed", Candidates: []string{"NG"}, Unaware: []string{"NC"}})
	if st, _, _ := Assess(on, "seed", Person{Who: "N1", Spec: DefaultSpec()}, other, day(60)); strings.Join(st.Pregnancy.Unaware, ",") != "NC" {
		t.Fatalf("another father: %+v", st.Pregnancy)
	}
}

// M-89: an incompatible partner in the fertile window is never a candidate,
// before or after the exposure that conceived.
func TestW2B1IncompatibleNeverACandidate(t *testing.T) {
	incompatible := ExposureInput{Classification: "potentially_conceiving", Compatibility: "incompatible", Contraception: "none"}
	p := Person{Who: "N1", Spec: DefaultSpec()}
	for _, tc := range []struct {
		name string
		recs []Record
	}{
		{"after the conception", []Record{{ID: 1, Kind: "period_start", Day: day(0)},
			{ID: 2, Kind: "conception_exposure", Day: day(10), Exposure: poss, Partners: []string{"NA"}, Result: implanted(10, 12, 20, 278)},
			{ID: 3, Kind: "conception_exposure", Day: day(11), Exposure: incompatible, Partners: []string{"NC"}},
			{ID: 4, Kind: "conception_exposure", Day: day(12), Exposure: poss, Partners: []string{"NB"}}}},
		{"before the conception", []Record{{ID: 1, Kind: "period_start", Day: day(0)},
			{ID: 2, Kind: "conception_exposure", Day: day(10), Exposure: poss, Partners: []string{"NA"}, Result: &Exposure{Version: ModelVersion, Status: "evaluated", ExposureDay: 10}},
			{ID: 3, Kind: "conception_exposure", Day: day(11), Exposure: incompatible, Partners: []string{"NC"}},
			{ID: 4, Kind: "conception_exposure", Day: day(12), Exposure: poss, Partners: []string{"NB"}, Result: implanted(12, 12, 20, 278)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _, _ := Assess(on, "seed", p, tc.recs, day(60))
			if st.Pregnancy == nil {
				t.Fatalf("no pregnancy: %+v", st)
			}
			for _, c := range st.Pregnancy.Candidates {
				if c == "NC" {
					t.Fatalf("incompatible partner kept: %v", st.Pregnancy.Candidates)
				}
			}
			if strings.Join(st.Pregnancy.Candidates, ",") != "NA,NB" {
				t.Fatalf("candidates %v", st.Pregnancy.Candidates)
			}
		})
	}
}

// M-90: a flashback (history only) never moves the model's own start.
func TestW2B1FlashbackDoesNotMoveTheModelStart(t *testing.T) {
	p := Person{Who: "N1", Spec: DefaultSpec()}
	_, plain, _ := Assess(on, "seed", p, nil, day(100))
	flash := []Record{{ID: 1, Kind: "period_start", Scope: "flashback", Day: day(5)}}
	_, withFlash, _ := Assess(on, "seed", p, flash, day(100))
	if !plain.Known() || plain != withFlash {
		t.Fatalf("model start %v, with a flashback %v", plain, withFlash)
	}
}

// M-91: a past attached before the story (+10 days) moves the kept model
// start with the frozen result, so the cycle read is the same before and
// after the attach.
func TestW2B1AttachedPastAlignsModelStart(t *testing.T) {
	p := Person{Who: "N1", Spec: DefaultSpec(), Ref: day(0)}
	frozen := func(at int) []Record {
		return []Record{{ID: 1, Kind: "conception_exposure", Day: day(at), Exposure: poss, Partners: []string{"NA"},
			Result: &Exposure{Version: ModelVersion, Status: "evaluated", ExposureDay: 20}}}
	}
	before, _, _ := Assess(on, "seed", p, frozen(20), day(40))
	after, _, _ := Assess(on, "seed", p, frozen(30), day(50))
	if before.Cycle == nil || after.Cycle == nil {
		t.Fatalf("no cycle: %+v / %+v", before.Cycle, after.Cycle)
	}
	if before.CycleRef != day(0) || after.CycleRef != day(10) {
		t.Fatalf("model start before %v, after %v", before.CycleRef, after.CycleRef)
	}
	if before.Cycle.CycleDay != after.Cycle.CycleDay {
		t.Fatalf("cycle day before %+v, after %+v", before.Cycle.CycleDay, after.Cycle.CycleDay)
	}
}

// M-41: date variables naming different days give no day.
func TestW2B1DayOfConflictingVariables(t *testing.T) {
	if d := DayOf("a = 2026/03/01; b = 2026/04/01"); d.Known() {
		t.Fatalf("conflicting variables: %v", d)
	}
	if d := DayOf("a = 2026/03/01; b = 2026/03/01"); d.Text() != "2026/03/01" {
		t.Fatalf("agreeing variables: %v", d)
	}
	if d := DayOf("clock = 2026/03/01 아침"); d.Text() != "2026/03/01" {
		t.Fatalf("one variable: %v", d)
	}
}
