package main

import "archivecenter2/goservice/internal/body"

type v2BodyStage struct {
	Mode            string `json:"mode"`
	GestationalWeek int    `json:"gestational_week"`
	GestationalDay  int    `json:"gestational_day"` // day within gestational week (0..6)
	Trimester       int    `json:"trimester"`
	StageLabel      string `json:"stage_label"`
}

func bodyStage(st body.State, recovery *body.RecoveryProgress) v2BodyStage {
	out := v2BodyStage{Mode: "cycle"}
	if recovery != nil && recovery.Active || recovery == nil && st.Recovery {
		out.Mode, out.StageLabel = "postpartum", "recovering"
	} else if p := st.Pregnancy; p != nil {
		out.Mode = "unaware"
		if p.Observed {
			out.Mode = "confirmed"
		}
		out.StageLabel = p.Stage
		if days, ok := body.GestDays(*p, st.Now); ok && p.Stage != "modeled_birth_completed" {
			out.GestationalWeek, out.GestationalDay = days/7, days%7
			switch body.Trimester(out.GestationalWeek) {
			case "1st":
				out.Trimester = 1
			case "2nd":
				out.Trimester = 2
			case "3rd":
				out.Trimester = 3
			}
		}
	} else if st.Tendency != nil && st.Tendency.CauseUnknown {
		out.Mode = "unaware"
	} else if st.Cycle != nil {
		out.StageLabel = st.Cycle.Status
	}
	if st.Tendency != nil && st.Tendency.Phase != "" {
		out.StageLabel = st.Tendency.Phase
	}
	return out
}

// bodySectionChars measures the section lines as priced by delivery.
func bodySectionChars(lines []string) (facts, tendencies int) {
	if len(lines) == 0 {
		return 0, 0
	}
	if lines[0] != body.TendencyHeader {
		facts = len([]rune(body.Header)) + 1
	}
	inTendencies := false
	for _, line := range lines {
		if line == body.TendencyHeader {
			inTendencies = true
		}
		n := len([]rune(line)) + 1
		if inTendencies {
			tendencies += n
		} else {
			facts += n
		}
	}
	return facts, tendencies
}

type v2CycleSlot struct {
	Slot      int  `json:"slot"`
	DayStart  int  `json:"day_start"`
	DayEnd    int  `json:"day_end"`
	Period    bool `json:"period"`
	Ovulation bool `json:"ovulation"`
	Current   bool `json:"current"`
	Fertile   bool `json:"fertile"`
}

type v2CycleWheel struct {
	Length       int           `json:"length"`
	CurrentDay   int           `json:"current_day"`
	OvulationDay int           `json:"ovulation_day,omitempty"`
	Slots        []v2CycleSlot `json:"slots"`
}

const maxDirectWheelSlots = 36

func cycleWheel(st body.State) *v2CycleWheel {
	c := st.Cycle
	if c == nil || c.Status != "estimated" || c.CycleDay.Min != c.CycleDay.Max || c.NextPeriod.Min != c.NextPeriod.Max || !st.Now.Known() {
		return nil
	}
	start := st.Now.N - c.CycleDay.Min + 1
	length := c.NextPeriod.Min - start
	if length <= 0 {
		return nil
	}
	fertile := body.CycleFertileWindow(*c)
	ovDay := c.Ovulation.Min - start + 1
	ovValid := c.Ovulation.Min <= c.Ovulation.Max && ovDay >= 1 && ovDay <= length
	fertStart, fertEnd := fertile.Min-start+1, fertile.Max-start+1
	wheel := &v2CycleWheel{Length: length, CurrentDay: c.CycleDay.Min}
	if ovValid {
		wheel.OvulationDay = ovDay
	}
	if length <= maxDirectWheelSlots {
		wheel.Slots = make([]v2CycleSlot, length)
		for i := 0; i < length; i++ {
			day := i + 1
			wheel.Slots[i] = v2CycleSlot{
				Slot:      day,
				DayStart:  day,
				DayEnd:    day,
				Period:    day >= 1 && day <= c.PeriodDays,
				Ovulation: ovValid && day == ovDay,
				Current:   day == c.CycleDay.Min,
				Fertile:   day >= fertStart && day <= fertEnd,
			}
		}
		return wheel
	}
	wheel.Slots = make([]v2CycleSlot, 28)
	for i := 0; i < 28; i++ {
		lo := i*length/28 + 1
		hi := (i + 1) * length / 28
		overlaps := func(a, b int) bool { return a <= b && lo <= b && hi >= a }
		inBin := func(d int) bool { return d >= lo && d <= hi }
		wheel.Slots[i] = v2CycleSlot{
			Slot:      i + 1,
			DayStart:  lo,
			DayEnd:    hi,
			Period:    overlaps(1, c.PeriodDays),
			Ovulation: ovValid && inBin(ovDay),
			Current:   inBin(c.CycleDay.Min),
			Fertile:   overlaps(fertStart, fertEnd),
		}
	}
	return wheel
}
