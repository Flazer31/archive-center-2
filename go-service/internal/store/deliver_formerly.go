package store

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// formerlyRunes bounds the earlier value a delivered fact shows (12-02
// early-apply prototype): the line says what changed without a second line.
const formerlyRunes = 40

var deliveryCondition = regexp.MustCompile(
	`(?i)\b(if|unless|except|excluding|provided|assuming|after|before|until|without|once|while|when|upon|otherwise|but|however|though|although|not|never|only|no|pending|contingent|requiring|requires|must|needs?|approval|permission|consent|forbidden|prohibited)\b|` +
		`\b(subject\s+to|other\s+than|as\s+long\s+as|save\s+for)\b|` +
		`(?:^|[^\pL\pN])단(?:$|[^\pL\pN])|(?:후|전|때)(?:에|에는|부터|까지|만)?(?:$|[^\pL\pN])|(?:면|(?:^|[^지]|(?:^|[^았었했였])지)만)(?:은|이|을)?(?:$|[^\pL\pN])|` +
		`까지|없이|경우|다만|제외|예외|허가|승인|동의|조건|필수|반드시|금지|불가|전제|아니면|허락|않|한해서|한정|하지\s*말`)

func carriesCondition(fields ...string) bool {
	return slices.ContainsFunc(fields, deliveryCondition.MatchString)
}

// clipRunes returns a complete value only when it fits the supplement limit.
func clipRunes(text string) string {
	normalized := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(normalized) <= formerlyRunes {
		return normalized
	}
	return ""
}

// formerlyText is the short suffix a delivered fact gets when it replaced an
// earlier fact by was: " (formerly T5: 라이벌)". Only the direct
// predecessor counts (one whole fact named by was, fully replaced, shown
// text not muted). The earlier text carries its own protection; the suffix
// is left out unless that protection is none, or exactly the protection the
// line already shows (I333: a secret earlier value never reaches a general
// line, and a value kept from another person never reaches a line kept from
// someone else). Text the current body already holds is not repeated.
// protection reads a record's protection as a line showing its text would
// carry it (its own and its effects' awareness, what it was recorded at);
// inherited reports protection reached through what it was recorded at.
func formerlyText(cur memory.KnownMemory, lineAware []memory.KnownAwareness, byID map[string]*memory.KnownMemory, sup map[string]bool, holds map[string]string,
	protection func(id string) ([]memory.KnownAwareness, bool), invalidWas map[string]bool) string {
	if cur.Kind != "fact" {
		return ""
	}
	prior := ""
	for _, w := range cur.Was {
		if invalidWas[w] || strings.Contains(w, ".") {
			continue // a value an event set, not a fact
		}
		if p := byID[w]; p != nil && p.Kind == "fact" && p.Turn <= cur.Turn {
			if prior != "" && prior != w {
				return "" // two predecessors: no single earlier value
			}
			prior = w
		}
	}
	p := byID[prior]
	if p == nil || !sup[prior] || holds[prior] == HoldMute || p.Basis != nil || p.Scope != "" || p.Terms != "" ||
		len(p.To) > 0 || p.Owner != "" || p.Roles != nil || carriesCondition(p.Status, p.Mode, p.Slot) {
		return ""
	}
	text := strings.Join(strings.Fields(p.Body), " ")
	if text == "" || strings.Contains(normalForm(cur.Body), normalForm(text)) {
		return ""
	}
	aware, protected := protection(prior)
	if protected || len(aware) > 0 {
		if !sameBoundary(aware, lineAware) {
			return ""
		}
	}
	if text = clipRunes(p.Body); text == "" {
		return ""
	}
	stamp := strconv.Itoa(p.Turn)
	if day, ok := turnCalendar(p.Date); ok {
		stamp += ", " + memory.DayText(day)
	}
	return " (formerly T" + stamp + ": " + text + ")"
}

func normalForm(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// sameBoundary: both carry the same set of protections (who, what kind,
// how). An earlier value protected at all needs a line showing exactly that
// protection; a line with none is general and never gets it.
func sameBoundary(a, b []memory.KnownAwareness) bool {
	key := func(l []memory.KnownAwareness) []string {
		var out []string
		for _, x := range l {
			out = append(out, strings.Join([]string{x.Kind, x.Who, x.Via, x.From, x.Extent, x.Part}, "\x1f"))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	ka, kb := key(a), key(b)
	return len(ka) > 0 && slices.Equal(ka, kb)
}
