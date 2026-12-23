package body

// Pregnancy and postpartum time as the body fact lines give it (1.8 ①):
// calculated values, known to no one, told only on lines tagged so.

// humanGestation is the default term (DefaultSpec): weeks and trimesters
// are a human pregnancy's, never stamped on another term.
const humanGestation = 266

// GestWeek is the gestational week on now of a pregnancy the model started
// (counted as from a last period two weeks before the modeled ovulation);
// none for a pregnancy counted from its confirmation, a day on another axis
// or before the start, or a term not human.
func GestWeek(pg Pregnancy, now Day) (int, bool) {
	days, ok := GestDays(pg, now)
	return days / 7, ok
}

// GestDays gives the same modeled gestational age used by GestWeek.
func GestDays(pg Pregnancy, now Day) (int, bool) {
	if !pg.startModeled || !pg.start.Same(now) || now.N < pg.start.N {
		return 0, false
	}
	if pg.gestDays != 0 && pg.gestDays != humanGestation {
		return 0, false
	}
	return now.N - pg.start.N + 14, true
}

// Trimester names the trimester of a gestational week.
func Trimester(week int) string {
	switch {
	case week <= 13:
		return "1st"
	case week <= 27:
		return "2nd"
	}
	return "3rd"
}

// PostpartumWeek is the week after a birth on now, counted from the birth
// (the pregnancy's end), not from a recovery the story started later.
func PostpartumWeek(ep *RecoveryEpisode, now Day) (int, bool) {
	if ep == nil || ep.Outcome != "birth" || !ep.Ended.Same(now) || ep.Ended.N > now.N {
		return 0, false
	}
	return (now.N-ep.Ended.N)/7 + 1, true
}
