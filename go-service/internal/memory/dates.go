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
		"yesterday": -1, "last night": -1, "the day before yesterday": -2,
		"tomorrow": 1, "the day after tomorrow": 2,
		"어제": -1, "어젯밤": -1, "어제 밤": -1, "어제 저녁": -1, "어제 아침": -1,
		"그저께": -2, "그제": -2, "내일": 1, "모레": 2,
		"하루 전": -1, "이틀 전": -2, "사흘 전": -3, "나흘 전": -4,
		"일주일 전": -7, "a week ago": -7, "a day ago": -1,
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
	relativeCount = regexp.MustCompile(`^(\d{1,4})\s*(?:(일|주|개월|달|년)\s*(전|후)|(days?|weeks?|months?|years?)\s+ago)$`)
	relativeIn    = regexp.MustCompile(`^in\s+(\d{1,4})\s+(days?|weeks?|months?|years?)$`)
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
	}
)

// RelativeDay reads a plain relative time against its turn's day, preserving
// day, month, or year precision. A previous weekday is strictly 1..7 days earlier.
// Ambiguous times ("last week", "며칠 전", "recently") give false.
func RelativeDay(text string, base time.Time) (time.Time, bool) {
	if base.IsZero() {
		return time.Time{}, false
	}
	v := strings.ToLower(strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), ".!,")))
	v = strings.Join(strings.Fields(v), " ")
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
	n, _ := strconv.Atoi(digits)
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
	case "주", "week", "weeks":
		n *= 7
	}
	if n == 0 || n > maxRelativeDays {
		return time.Time{}, false
	}
	return base.AddDate(0, 0, sign*n), true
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
