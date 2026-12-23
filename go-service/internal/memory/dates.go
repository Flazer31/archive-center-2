package memory

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Story dates a chat may write (dates the backend did not read, "1423년 5월
// 15일", are read too): year, month and day as numbers ("1423-5-15",
// "1423/05/15", "1423.5.15") or in Korean ("1423년 5월 15일", a weekday in
// brackets after it), with an optional time (HH:MM).
const (
	numericDate = `(\d{1,4})[-/.](\d{1,2})[-/.](\d{1,2})(?:[ T](\d{1,2}):(\d{2})(?::\d{2})?)?`
	koreanDate  = `(\d{1,4})\s*년\s*(\d{1,2})\s*월\s*(\d{1,2})\s*일(?:\s*\(\s*[월화수목금토일]\s*\))?(?:\s*(\d{1,2}):(\d{2}))?`
)

var (
	wholeNumericDate = regexp.MustCompile(`^` + numericDate + `$`)
	wholeKoreanDate  = regexp.MustCompile(`^` + koreanDate + `$`)
	anyKoreanDate    = regexp.MustCompile(`(?:^|\D)` + koreanDate) // the year read whole
)

// normal writes a matched date as year/mm/dd (and HH:MM); false when the
// day does not exist.
func normal(m []string) (string, bool) {
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != mo || t.Day() != d {
		return "", false
	}
	s := fmt.Sprintf("%s/%02d/%02d", m[1], mo, d)
	if m[4] != "" {
		h, _ := strconv.Atoi(m[4])
		s += fmt.Sprintf(" %02d:%s", h, m[5])
	}
	return s, true
}

// ReadDate reads a value that is a date as a whole: a numeric one is kept
// as written, a Korean one is written as numbers (year/mm/dd) so every
// reader of stored dates reads it. false when the value is no date.
func ReadDate(v string) (string, bool) {
	v = CleanDate(v)
	if wholeNumericDate.MatchString(v) {
		return v, true
	}
	if m := wholeKoreanDate.FindStringSubmatch(v); m != nil {
		return normal(m)
	}
	return "", false
}

// KoreanDates are the Korean dates in a text, written as numbers, in order.
func KoreanDates(text string) []string {
	var out []string
	for _, m := range anyKoreanDate.FindAllStringSubmatch(text, -1) {
		if d, ok := normal(m); ok {
			out = append(out, d)
		}
	}
	return out
}

// DaysAgo writes how long before the scene's day a record's day is, for a
// delivered line: "오늘" the same day, "N일 전" an earlier one. "" for a later
// day (a branch or a date set back) or a missing one: nothing is guessed.
func DaysAgo(today, day time.Time) string {
	if today.IsZero() || day.IsZero() {
		return ""
	}
	// whole days by Unix seconds: a Duration saturates past ~292 years
	n := int((today.Unix() - day.Unix()) / 86400)
	switch {
	case n == 0:
		return "오늘"
	case n > 0:
		return strconv.Itoa(n) + "일 전"
	}
	return ""
}

// maxRelativeDays bounds a counted relative time ("N일 전"): a larger count
// is left as written.
const maxRelativeDays = 3660

var (
	relativeFixed = map[string]int{
		"today": 0, "today morning": 0, "today afternoon": 0, "today evening": 0, "today night": 0,
		"tonight": 0, "this morning": 0, "this afternoon": 0, "this evening": 0,
		"오늘": 0, "오늘 아침": 0, "오늘 오전": 0, "오늘 오후": 0, "오늘 저녁": 0, "오늘 밤": 0, "오늘 새벽": 0,
		"yesterday": -1, "last night": -1, "the day before yesterday": -2,
		"yesterday morning": -1, "yesterday afternoon": -1, "yesterday evening": -1, "yesterday night": -1, "last evening": -1,
		"tomorrow": 1, "the day after tomorrow": 2,
		"tomorrow morning": 1, "tomorrow afternoon": 1, "tomorrow evening": 1, "tomorrow night": 1,
		"어제": -1, "어젯밤": -1, "어제 밤": -1, "어제 저녁": -1, "어제 아침": -1,
		"어제 오전": -1, "어제 오후": -1, "어제 새벽": -1, "어제 낮": -1,
		"그저께": -2, "그제": -2, "내일": 1, "모레": 2,
		"내일 아침": 1, "내일 오전": 1, "내일 오후": 1, "내일 저녁": 1, "내일 밤": 1,
		"하루 전": -1, "이틀 전": -2, "사흘 전": -3, "나흘 전": -4,
		"일주일 전": -7, "a week ago": -7, "a day ago": -1,
		"하루 후": 1, "이틀 후": 2, "사흘 후": 3, "나흘 후": 4, "일주일 후": 7,
	}
	relativeYearOffset = map[string]int{
		"last year": -1, "a year ago": -1, "작년": -1, "지난해": -1, "지난 해": -1, "일년 전": -1, "일 년 전": -1,
		"this year": 0, "올해": 0,
		"next year": 1, "내년": 1, "내년도": 1,
	}
	relativeMonthOffset = map[string]int{
		"last month": -1, "a month ago": -1, "지난달": -1, "지난 달": -1, "저번달": -1, "저번 달": -1, "한 달 전": -1,
		"this month": 0, "이번 달": 0, "이번달": 0,
		"next month": 1, "다음 달": 1, "다음달": 1,
	}
	relativeCount = regexp.MustCompile(`^(\d{1,4}|` + koreanNumber + `|` + englishNumber + `)\s*(?:(일|주일|주|개월|달|년)\s*(전|후)|(days?|weeks?|months?|years?)\s+ago)$`)
	relativeIn    = regexp.MustCompile(`^in\s+(\d{1,4}|` + englishNumber + `)\s+(days?|weeks?|months?|years?)$`)
	previousMonth = regexp.MustCompile(`^지난\s*(\d{1,2})월$`)
	weekendsAgo   = regexp.MustCompile(`^(\d{1,2}|` + englishNumber + `) weekends? ago$`)
	// The locations preserve precision through RelativeDay and DayText.
	relativeMonth    = time.FixedZone("relative-month", 0)
	relativeYear     = time.FixedZone("relative-year", 0)
	previousWeekdays = map[string]time.Weekday{
		"last monday": time.Monday, "지난 월요일": time.Monday,
		"last tuesday": time.Tuesday, "지난 화요일": time.Tuesday,
		"last wednesday": time.Wednesday, "지난 수요일": time.Wednesday,
		"last thursday": time.Thursday, "지난 목요일": time.Thursday,
		"last friday": time.Friday, "지난 금요일": time.Friday,
		"last saturday": time.Saturday, "지난 토요일": time.Saturday,
		"last sunday": time.Sunday, "지난 일요일": time.Sunday,
		"last mon": time.Monday,
		"last tue": time.Tuesday, "last tues": time.Tuesday,
		"last wed": time.Wednesday,
		"last thu": time.Thursday, "last thur": time.Thursday, "last thurs": time.Thursday,
		"last fri": time.Friday,
		"last sat": time.Saturday,
		"last sun": time.Sunday,
	}
)

const (
	englishNumber = `one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve|a|an`
	koreanNumber  = `한|두|세|네|다섯|여섯|일곱|여덟|아홉|열|일`
)

var spelledNumbers = map[string]int{
	"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6,
	"seven": 7, "eight": 8, "nine": 9, "ten": 10, "eleven": 11, "twelve": 12, "a": 1, "an": 1,
	"한": 1, "두": 2, "세": 3, "네": 4, "다섯": 5, "여섯": 6, "일곱": 7, "여덟": 8, "아홉": 9, "열": 10, "일": 1,
}

func relativeNumber(text string) int {
	if n, ok := spelledNumbers[text]; ok {
		return n
	}
	n, _ := strconv.Atoi(text)
	return n
}

func relativeText(text string) string {
	v := strings.ToLower(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), ".!,")))
	return strings.Join(strings.Fields(v), " ")
}

// RelativeDay reads a plain relative time against its turn's day, preserving
// day, month, or year precision. A previous weekday is strictly 1..7 days earlier.
// Multi-day periods and ambiguous times give false.
func RelativeDay(text string, base time.Time) (time.Time, bool) {
	if base.IsZero() {
		return time.Time{}, false
	}
	v := relativeText(text)
	if v == "" {
		return time.Time{}, false
	}
	if n, ok := relativeYearOffset[v]; ok {
		return time.Date(base.Year()+n, time.January, 1, 0, 0, 0, 0, relativeYear), true
	}
	if n, ok := relativeMonthOffset[v]; ok {
		return time.Date(base.Year(), base.Month()+time.Month(n), 1, 0, 0, 0, 0, relativeMonth), true
	}
	if weekday, ok := previousWeekdays[v]; ok {
		days := (int(base.Weekday()-weekday) + 7) % 7
		if days == 0 {
			days = 7
		}
		return base.AddDate(0, 0, -days), true
	}
	if d, ok := relativeFixed[v]; ok {
		return base.AddDate(0, 0, d), true
	}
	var month time.Month
	if name, ok := strings.CutPrefix(v, "last "); ok {
		for m := time.January; m <= time.December; m++ {
			if name == strings.ToLower(m.String()) {
				month = m
				break
			}
		}
	} else if match := previousMonth.FindStringSubmatch(v); match != nil {
		mo, _ := strconv.Atoi(match[1])
		month = time.Month(mo)
	}
	if month >= time.January && month <= time.December {
		year := base.Year()
		if month >= base.Month() {
			year--
		}
		return time.Date(year, month, 1, 0, 0, 0, 0, relativeMonth), true
	}
	digits, unit, sign := "", "", -1
	if m := relativeCount.FindStringSubmatch(v); m != nil {
		digits, unit = m[1], m[2]+m[4]
		if m[3] == "후" {
			sign = 1
		}
	} else if m := relativeIn.FindStringSubmatch(v); m != nil {
		digits, unit, sign = m[1], m[2], 1
	} else {
		return time.Time{}, false
	}
	n := relativeNumber(digits)
	// The length limit on numeric years/months predates spelled numbers.
	if _, ok := spelledNumbers[digits]; ok {
		digits = strconv.Itoa(n)
	}
	switch unit {
	case "년", "year", "years":
		if n < 1 || n > 100 || len(digits) > 3 {
			return time.Time{}, false
		}
		return time.Date(base.Year()+sign*n, time.January, 1, 0, 0, 0, 0, relativeYear), true
	case "개월", "달", "month", "months":
		if n < 1 || n > 120 || len(digits) > 3 {
			return time.Time{}, false
		}
		return time.Date(base.Year(), base.Month()+time.Month(sign*n), 1, 0, 0, 0, 0, relativeMonth), true
	case "주", "주일", "week", "weeks":
		n *= 7
	}
	if n == 0 || n > maxRelativeDays {
		return time.Time{}, false
	}
	return base.AddDate(0, 0, sign*n), true
}

// RelativePeriod resolves an entire week, weekend or season against the turn
// day. Both endpoints are inclusive and the label preserves period precision.
func RelativePeriod(text string, base time.Time) (start, end time.Time, label string, ok bool) {
	if base.IsZero() {
		return time.Time{}, time.Time{}, "", false
	}
	v := relativeText(text)
	if v == "" {
		return time.Time{}, time.Time{}, "", false
	}
	day := time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, base.Location())
	monday := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	switch v {
	case "last week", "the previous week", "지난주", "지난 주":
		start, end = monday.AddDate(0, 0, -7), monday.AddDate(0, 0, -1)
	case "this week", "이번주", "이번 주":
		start, end = monday, monday.AddDate(0, 0, 6)
	case "next week", "the following week", "다음주", "다음 주":
		start, end = monday.AddDate(0, 0, 7), monday.AddDate(0, 0, 13)
	case "last weekend", "지난 주말":
		start, end = monday.AddDate(0, 0, -2), monday.AddDate(0, 0, -1)
	case "this weekend", "이번 주말":
		start, end = monday.AddDate(0, 0, 5), monday.AddDate(0, 0, 6)
	case "next weekend", "다음 주말":
		start, end = monday.AddDate(0, 0, 12), monday.AddDate(0, 0, 13)
	default:
		if match := weekendsAgo.FindStringSubmatch(v); match != nil {
			n := relativeNumber(match[1])
			if n < 1 || n > 12 {
				return time.Time{}, time.Time{}, "", false
			}
			start, end = monday.AddDate(0, 0, 5-7*n), monday.AddDate(0, 0, 6-7*n)
		} else {
			return relativeSeason(v, day)
		}
	}
	endLayout := "01/02"
	if start.Year() != end.Year() {
		endLayout = "2006/01/02"
	}
	return start, end, start.Format("2006/01/02") + "~" + end.Format(endLayout), true
}

func relativeSeason(text string, day time.Time) (time.Time, time.Time, string, bool) {
	prefix, season, _ := strings.Cut(text, " ")
	var month time.Month
	switch season {
	case "spring", "봄":
		month = time.March
	case "summer", "여름":
		month = time.June
	case "fall", "autumn", "가을":
		month = time.September
	case "winter", "겨울":
		month = time.December
	default:
		return time.Time{}, time.Time{}, "", false
	}
	start := time.Date(day.Year(), month, 1, 0, 0, 0, 0, day.Location())
	if month == time.December && day.Month() <= time.February {
		start = start.AddDate(-1, 0, 0)
	}
	end := start.AddDate(0, 3, -1)
	switch prefix {
	case "last", "지난":
		if !end.Before(day) {
			start = start.AddDate(-1, 0, 0)
		}
	case "this", "이번":
	case "next", "다음":
		if !start.After(day) {
			start = start.AddDate(1, 0, 0)
		}
	default:
		return time.Time{}, time.Time{}, "", false
	}
	end = start.AddDate(0, 3, -1)
	endLayout := "01"
	if start.Year() != end.Year() {
		endLayout = "2006/01"
	}
	return start, end, start.Format("2006/01") + "~" + end.Format(endLayout), true
}

// RelativeDayText writes a relative time at its available calendar precision.
func RelativeDayText(text string, base time.Time) (string, bool) {
	if d, ok := RelativeDay(text, base); ok {
		return DayText(d), true
	}
	_, _, label, ok := RelativePeriod(text, base)
	return label, ok
}

// RelativeCalendarBounds returns the inclusive extent of a resolved time.
func RelativeCalendarBounds(text string, base time.Time) (start, end time.Time, ok bool) {
	if d, ok := RelativeDay(text, base); ok {
		switch d.Location() {
		case relativeYear:
			return d, d.AddDate(1, 0, -1), true
		case relativeMonth:
			return d, d.AddDate(0, 1, -1), true
		default:
			return d, d, true
		}
	}
	start, end, _, ok = RelativePeriod(text, base)
	return start, end, ok
}

// DayText writes only the available calendar precision.
func DayText(t time.Time) string {
	switch t.Location() {
	case relativeYear:
		return fmt.Sprintf("%d", t.Year())
	case relativeMonth:
		return fmt.Sprintf("%d/%02d", t.Year(), int(t.Month()))
	}
	return fmt.Sprintf("%d/%02d/%02d", t.Year(), int(t.Month()), t.Day())
}

const (
	englishWeekday = `monday|tuesday|wednesday|thursday|friday|saturday|sunday`
	koreanWeekday  = `[월화수목금토일]요일`
	parenWeekday   = `\(\s*(?:[월화수목금토일]|mon|tue|wed|thu|fri|sat|sun|` + englishWeekday + `|` + koreanWeekday + `)\s*\)`
	weekdayToken   = parenWeekday + `|\b(?:` + englishWeekday + `)\b|` + koreanWeekday
)

var (
	explicitWeekday  = regexp.MustCompile(`(?i)` + weekdayToken)
	weekdayStoryDate = regexp.MustCompile(`(?i)^(\d{1,4}[-/.]\d{1,2}[-/.]\d{1,2}|\d{1,4}\s*년\s*\d{1,2}\s*월\s*\d{1,2}\s*일)\s*((?:` +
		weekdayToken + `)(?:\s*,?\s*(?:` + weekdayToken + `))*)\s*(\d{1,2}:\d{2}(?::\d{2})?)?$`)
	storyWeekdays = [...][2]string{{"월", "Mon"}, {"화", "Tue"}, {"수", "Wed"}, {"목", "Thu"}, {"금", "Fri"}, {"토", "Sat"}, {"일", "Sun"}}
)

// ExplicitStoryWeekday reads weekday tokens in a date header. It returns
// Monday=1 through Sunday=7, or zero for absent or contradictory tokens.
func ExplicitStoryWeekday(text string) int {
	day, _ := storyWeekday(text)
	return day
}

func storyWeekday(text string) (int, string) {
	var day int
	var label string
	for _, token := range explicitWeekday.FindAllString(text, -1) {
		token = strings.ToLower(strings.TrimSpace(strings.Trim(token, "()")))
		for i, names := range storyWeekdays {
			korean := strings.HasPrefix(token, names[0])
			if !korean && !strings.HasPrefix(token, strings.ToLower(names[1])) {
				continue
			}
			if day != 0 && day != i+1 {
				return 0, ""
			}
			if day == 0 {
				day, label = i+1, names[1]
				if korean {
					label = names[0]
				}
			}
			break
		}
	}
	return day, label
}

// StoryDateWithWeekday preserves the chat's explicit weekday when its date
// value supplies one unambiguous weekday. Story calendars can name any weekday.
func StoryDateWithWeekday(v string) string {
	if date, weekday := splitWeekdayStoryDate(dateWithoutLabels(v)); date != "" {
		if weekday == "" {
			return date
		}
		day, clock, hasClock := strings.Cut(date, " ")
		day += " (" + weekday + ")"
		if hasClock {
			day += " " + clock
		}
		return day
	}
	return StoryDateOf(v)
}

func splitWeekdayStoryDate(v string) (string, string) {
	m := weekdayStoryDate.FindStringSubmatch(v)
	if m == nil {
		return "", ""
	}
	base := strings.TrimSpace(m[1] + " " + m[3])
	match := wholeNumericDate.FindStringSubmatch(base)
	if match == nil {
		match = wholeKoreanDate.FindStringSubmatch(base)
	}
	if match == nil {
		return "", ""
	}
	date, _ := normal(match)
	_, weekday := storyWeekday(m[2])
	return date, weekday
}

// StoryDateOf reads the date the critic wrote for a turn ("story_date"):
// one that names a day that exists, written as year/mm/dd; "" otherwise.
func StoryDateOf(v string) string {
	v = CleanDate(v)
	m := wholeNumericDate.FindStringSubmatch(v)
	if m == nil {
		m = wholeKoreanDate.FindStringSubmatch(v)
	}
	if m == nil {
		return ""
	}
	d, ok := normal(m)
	if !ok {
		return ""
	}
	return d
}

// CleanDate strips field labels from whole calendar dates and projects
// weekday-annotated stored dates onto their calendar value.
// Prose, relative times and conflicting date variables remain unchanged.
func CleanDate(v string) string {
	v = strings.TrimSpace(v)
	rest := dateWithoutLabels(v)
	m := wholeNumericDate.FindStringSubmatch(rest)
	if m == nil {
		m = wholeKoreanDate.FindStringSubmatch(rest)
	}
	if m != nil {
		if _, ok := normal(m); ok {
			return rest
		}
	}
	if date, _ := splitWeekdayStoryDate(rest); date != "" {
		return date
	}
	return v
}

func dateWithoutLabels(v string) string {
	v = strings.TrimSpace(v)
	for {
		m := dateFieldPrefix.FindStringIndex(v)
		if m == nil {
			return v
		}
		v = strings.TrimSpace(v[m[1]:])
	}
}

var dateFieldPrefix = regexp.MustCompile(`(?i)^(?:body|date|story_date|time|when)\s*[:=]\s*`)

// C-DATE: the one date reader delivery, body and awareness share. A text's
// whole dates (numeric or Korean, in the order the text writes them) and
// its dates without a year ("4/24", "4월 24일") are read by the same rules;
// a score, a ratio or a counter ("[점수 8/10]", "8/10점", "rating: 8/10") is
// never a month and day (M-40), and a day that does not exist is no date
// (M-65).

var (
	anyStoryDate = regexp.MustCompile(`(?:^|\D)(?:` + numericDate + `|` + koreanDate + `)`)
	yearlessDate = regexp.MustCompile(`(\d+)/(\d+)|(\d+)\s*월\s*(\d+)\s*일`)
	// a score word just before "n/m", or a unit just after it
	scoreBefore = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:수위|강도|비율|확률|점수|등급|평점|별점|만족도|rate|rating|score|level|intensity|ratio|progress|part|page|chapter|step|round|진행|진행도|파트|회차|단계|챕터|페이지)\s*(?:는|은|이|가|을|를|is|of|at|:|=)?\s*$`)
	scoreAfter  = regexp.MustCompile(`(?i)^\s*(?:점|정도|%|만점|out of|/|\d|회|화|번째|페이지|쪽|단계)`)
	clockAfter  = regexp.MustCompile(`^\s*(?:[01]?\d|2[0-3]):[0-5]\d(?:$|[^\p{L}\p{N}])`)
)

// StoryDates are the whole dates of a text, numeric and Korean mixed, in the
// order the text writes them, each as year/mm/dd (HH:MM kept); a day that
// does not exist is left out (M-65).
func StoryDates(text string) []string {
	var out []string
	for _, m := range anyStoryDate.FindAllStringSubmatch(text, -1) {
		g := m[1:6]
		if m[1] == "" {
			g = m[6:11]
		}
		if d, ok := normal(append([]string{""}, g...)); ok {
			out = append(out, d)
		}
	}
	return out
}

// ScoreLike reports whether "n/m" with this text before and after it is a
// score, a ratio or a counter, not a month and day (M-40): a score word
// just before it, or a score unit just after it (a clock time after it is
// a date's time, not a unit).
func ScoreLike(before, after string) bool {
	if scoreBefore.MatchString(strings.TrimSpace(before)) {
		return true
	}
	return !clockAfter.MatchString(after) && scoreAfter.MatchString(after)
}

// MonthDay is a date a text writes without its year, at [Start, End).
type MonthDay struct {
	Month, Day int
	Start, End int
	Korean     bool // "4월 24일"; false for "4/24"
}

// MonthDays are the dates without a year in a text, numeric and Korean
// mixed, in the order the text writes them (M-65): a whole date's month and
// day are not read again, "4/24" that is part of a longer number ("1/2/3",
// "10.4/24", "4/24-25") or a score (ScoreLike) is no date, and a month and
// day that no year has (2/30, 13/1) is none. 2/29 is kept: a leap year has
// it.
func MonthDays(text string) []MonthDay {
	blank := anyStoryDate.ReplaceAllStringFunc(text, func(s string) string { return strings.Repeat(" ", len(s)) })
	var out []MonthDay
	for _, at := range yearlessDate.FindAllStringSubmatchIndex(blank, -1) {
		korean := at[2] < 0
		mo, d := 2, 4
		if korean {
			mo, d = 6, 8
		}
		ms, ds := blank[at[mo]:at[mo+1]], blank[at[d]:at[d+1]]
		if len(ms) > 2 || len(ds) > 2 {
			continue
		}
		if !korean {
			if at[0] > 0 && strings.ContainsRune("/.-:", rune(blank[at[0]-1])) ||
				at[1] < len(blank) && strings.ContainsRune("/.-:", rune(blank[at[1]])) {
				continue
			}
			if ScoreLike(blank[:at[0]], blank[at[1]:]) {
				continue
			}
		}
		month, _ := strconv.Atoi(ms)
		day, _ := strconv.Atoi(ds)
		if t := time.Date(2000, time.Month(month), day, 0, 0, 0, 0, time.UTC); int(t.Month()) != month || t.Day() != day {
			continue
		}
		out = append(out, MonthDay{Month: month, Day: day, Start: at[0], End: at[1], Korean: korean})
	}
	return out
}

// SceneClock is the one calendar day a turn's date variables name ("name =
// value; ..." as DateText writes them, or one value): false when they name
// none, or different days (M-41: "3/1" and "4/1" variables give no day, the
// same for delivery, the body and pregnancy awareness, which all read the
// scene's day through it or by its rule).
func SceneClock(text string) (time.Time, bool) {
	var day time.Time
	found := false
	for _, part := range strings.Split(text, "; ") {
		_, value, ok := strings.Cut(part, " = ")
		if !ok {
			value = part
		}
		m := wholeNumericDate.FindStringSubmatch(CleanDate(value))
		if m == nil {
			continue
		}
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC)
		if t.Year() != y || int(t.Month()) != mo || t.Day() != d {
			continue
		}
		if found && !t.Equal(day) {
			return time.Time{}, false
		}
		day, found = t, true
	}
	return day, found
}
