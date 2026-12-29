package store

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"archivecenter2/goservice/internal/memory"
)

var (
	bodyDatePattern = regexp.MustCompile(`\b[0-9]{4}[-/.][0-9]{1,2}[-/.][0-9]{1,2}(?:[ T][0-9]{1,2}:[0-9]{2}(?::[0-9]{2})?)?\b`)
	bodyInlineCode  = regexp.MustCompile("`+[^`\\n]+`+")
	bodyQuotes      = regexp.MustCompile(`"(?:\\.|[^"\\])*"|“[^”]*”|‘[^’]*’|「[^」]*」|『[^』]*』|(?:^|\s|[(\[])'(?:\\.|[^'\\\n])*'`)
	bodyClockLabel  = regexp.MustCompile(`(?i)^(?:today|now|오늘(?:은|이)?|현재(?:\s*날짜)?)(?:\s*(?:=|[:：])\s*|\s+)`)
	bodyScoreLabel  = regexp.MustCompile(`(?i)^(?:수위|강도|비율|확률|점수|등급|평점|rate|rating|score|level|intensity)(?:\b|\s|[:：=]|$)`)
	bodyScoreBefore = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:수위|강도|비율|확률|점수|등급|평점|rate|rating|score|level|intensity)\s*(?:is\s+|[:：=]\s*)?$`)
	bodyLogLine     = regexp.MustCompile(`(?i)^(?:(?:\[?(?:debug|info|warn(?:ing)?|error|trace|system|log)\b)|\[\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\])`)
	bodyPastCue     = regexp.MustCompile(`(?i)\b(?:years? ago|in the past|look(?:ed|ing) back)\b|과거(?:의|에|를|\s+이야기)|그때를`)
)

// StripQuotedAndFenced hides quoted speech and code while preserving line
// positions for frame readers. An unterminated block fence hides its tail.
func StripQuotedAndFenced(text string) string {
	var out strings.Builder
	var marker byte
	var fence int
	for i, raw := range strings.Split(text, "\n") {
		if i > 0 {
			out.WriteByte('\n')
		}
		line := strings.TrimSpace(raw)
		if fence > 0 {
			run := len(line) - len(strings.TrimLeft(line, string(marker)))
			if run >= fence && strings.TrimSpace(line[run:]) == "" {
				fence = 0
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			marker = line[0]
			run := len(line) - len(strings.TrimLeft(line, string(marker)))
			if !strings.Contains(line[run:], strings.Repeat(string(marker), run)) {
				fence = run
				continue
			}
		}
		out.WriteString(raw)
	}
	text = bodyInlineCode.ReplaceAllString(out.String(), " ")
	return bodyQuotes.ReplaceAllStringFunc(text, func(quote string) string {
		return strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' {
				return r
			}
			return ' '
		}, quote)
	})
}

// ExtractBodyAnchorDate reads the recording frame, excluding dates merely
// mentioned in scene prose. A yearless OOC transition uses an earlier anchor
// in the source, including one supplied by a date variable.
func ExtractBodyAnchorDate(src memory.Source) string {
	return extractBodyAnchorDate(src, true)
}

func extractBodyAnchorDate(src memory.Source, legacyFallback bool) string {
	base, _ := memory.SceneClock(memory.DateText(src.Dates))
	shown := memory.SourceWithoutReasoning(src)
	date, fallback := "", ""
	set := func(raw string) {
		if day, ok := memory.SceneClock(raw); ok {
			date, base = raw, day
		}
	}
	read := func(text string) {
		lines := strings.Split(strings.TrimSpace(StripQuotedAndFenced(text)), "\n")
		aside := false
		for _, raw := range lines {
			line := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "*_"))
			frame := strings.TrimLeft(line, "[(")
			if bodyLogLine.MatchString(line) || bodyScoreLabel.MatchString(frame) {
				continue
			}
			if strings.HasPrefix(line, "[") {
				head, _, _ := strings.Cut(frame, "]")
				switch strings.ToLower(strings.TrimSpace(head)) {
				case "present", "현재", "now", "back to present", "현실", "현재 시점":
					aside = false
					continue
				}
				if pendingAside.MatchString(head) {
					aside = true
					continue
				}
			}
			if !aside {
				anchor := bodyClockLabel.ReplaceAllString(line, "Date: ")
				if i := strings.IndexByte(anchor, ']'); strings.HasPrefix(anchor, "[") && i >= 0 {
					anchor = anchor[:i+1]
				}
				if h := parseDateHeader(anchor, false); !h.date.IsZero() {
					if raw := bodyDatePattern.FindString(anchor); raw != "" {
						set(raw)
					} else {
						date, base = h.date.Format("2006/01/02"), h.date
					}
				} else if anchor != line && !userCueAside.MatchString(anchor) {
					if raw := bodyDatePattern.FindString(anchor); raw != "" {
						set(raw)
					} else if dates := memory.KoreanDates(anchor); len(dates) != 0 {
						set(dates[0])
					}
				} else if legacyFallback && !userCueAside.MatchString(line) && !pendingAside.MatchString(line) &&
					!bodyPastCue.MatchString(line) && !userOOCNote.MatchString(line) && !userOOCLine.MatchString(line) {
					// Legacy narrative dates remain a fallback when no frame
					// exists. Prose cannot override a recognized frame.
					if dates := bodyDatePattern.FindAllString(line, -1); len(dates) != 0 {
						if raw := dates[len(dates)-1]; !strings.HasPrefix(strings.TrimSpace(line), "[") {
							if _, ok := memory.SceneClock(raw); ok {
								fallback = raw
							}
						}
					} else if dates := memory.KoreanDates(line); len(dates) != 0 {
						fallback = dates[len(dates)-1]
					}
				}
			}
			notes := userOOCNote.FindAllStringSubmatch(line, -1)
			if len(notes) == 0 {
				if note := userOOCLine.FindStringSubmatch(line); note != nil {
					notes = append(notes, note)
				}
			}
			for _, note := range notes {
				seg := strings.TrimSpace(note[1])
				if bodyScoreLabel.MatchString(seg) || userCueAside.MatchString(seg) || pendingAside.MatchString(seg) {
					continue
				}
				if raw := bodyDatePattern.FindString(seg); raw != "" {
					set(raw)
					aside = false
					continue
				}
				for _, raw := range memory.KoreanDates(seg) {
					set(raw)
				}
				if base.IsZero() {
					continue
				}
				for _, md := range memory.MonthDays(seg) {
					before, after := seg[:md.Start], seg[md.End:]
					if bodyScoreBefore.MatchString(before) ||
						(!md.Korean && !userOOCClock.MatchString(after) && !userOOCDateLabelBefore.MatchString(before) &&
							!userOOCDateContext.MatchString(seg) && !userOOCDateTransition.MatchString(after)) {
						continue
					}
					year := base.Year()
					if base.Month() == time.December && md.Month == int(time.January) {
						year++
					}
					if day, ok := userCalendarDay(strconv.Itoa(year), strconv.Itoa(md.Month), strconv.Itoa(md.Day)); ok {
						date, base, aside = day.Format("2006/01/02"), day, false
					}
				}
			}
		}
	}
	for _, member := range shown.Members {
		read(member.Data)
	}
	for _, reply := range shown.Responses {
		read(reply.Data)
	}
	if date == "" {
		return fallback
	}
	return date
}
