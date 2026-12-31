package memory

import (
	"regexp"
	"strings"
)

// Reasoning envelopes are a model's own thinking written into its reply
// (<Thoughts>…</Thoughts>, <think>, <reasoning>, …). Generation reads the
// turn without them (ignored only when memory is made; the stored reply
// keeps them). The names follow AC1 stripHiddenReasoningEnvelopes: the
// tag name, not a plugin, decides.
var (
	reasoningTag        = regexp.MustCompile(`(?i)<\s*(/?)\s*([A-Za-z][A-Za-z0-9_:-]{1,40})(?:\s+(?:[^<>"'\n]|"[^"\n]*"|'[^'\n]*')*)?\s*/?\s*>`)
	reasoningName       = regexp.MustCompile(`^(?:internal|hidden|private|model|assistant)?(?:thoughts?|thinking|think|reasoning|reason|analysis|scratchpad|scratch|reflection|reflect|deliberation|rationale|chainofthought|cot|antthinking|(?:thoughts?|thinking|reasoning)process)$`)
	filterComplete      = regexp.MustCompile(`(?i)<__filter_complete__\s*/?>`)
	manyBreaks          = regexp.MustCompile(`\n{3,}`)
	reasoningSeparators = strings.NewReplacer(" ", "", "_", "", "-", "", "\t", "")
)

func reasoningKey(tag string) string {
	return reasoningSeparators.Replace(strings.ToLower(strings.TrimSpace(tag)))
}

func isReasoningName(tag string) bool {
	n := reasoningKey(tag)
	return n == "filter" || n == "filtercomplete" || reasoningName.MatchString(n)
}

// WithoutReasoning is the text with its reasoning envelopes removed: a
// closed one with its content, an unclosed one with everything after it.
func WithoutReasoning(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	clean := strings.ReplaceAll(text, "\r\n", "\n")
	spans, _ := ReasoningSpans(clean)
	var visible strings.Builder
	start := 0
	for _, span := range spans {
		visible.WriteString(clean[start:span[0]])
		start = span[1]
	}
	visible.WriteString(clean[start:])
	clean = visible.String()
	return strings.TrimSpace(manyBreaks.ReplaceAllString(clean, "\n\n"))
}

// ReasoningSpans returns byte ranges hidden by reasoning envelopes and whether
// the last envelope is unclosed. Callers matching original text can retain
// its offsets without stripping every prefix independently.
func ReasoningSpans(text string) (spans [][2]int, unclosed bool) {
	if !strings.Contains(text, "<") {
		return nil, false
	}
	type reasoningToken struct {
		start, end                   int
		name                         string
		close, selfClose, slashClose bool
	}
	var tags []reasoningToken
	lastClose := -1
	for _, m := range reasoningTag.FindAllStringSubmatchIndex(text, -1) {
		if m[1]-m[5] > 128 {
			continue
		}
		name := text[m[4]:m[5]]
		if !isReasoningName(name) {
			continue
		}
		raw := text[m[0]:m[1]]
		isClose := m[2] != m[3]
		trailingSlash := strings.HasSuffix(strings.TrimSpace(raw[:len(raw)-1]), "/")
		if isClose {
			lastClose = len(tags)
		}
		tags = append(tags, reasoningToken{
			start: m[0], end: m[1], name: reasoningKey(name),
			close: isClose, selfClose: !isClose && trailingSlash, slashClose: isClose && trailingSlash,
		})
	}

	// Until an opener is popped, the stack below it cannot affect its match.
	matchClose := make([]int, len(tags))
	var stack []int
	for i, tag := range tags {
		matchClose[i] = -1
		if tag.selfClose {
			continue
		}
		if !tag.close {
			stack = append(stack, i)
		} else if top := len(stack) - 1; top >= 0 && tags[stack[top]].name == tag.name {
			matchClose[stack[top]] = i
			stack = stack[:top]
		}
	}

	for pos := 0; pos < len(tags); {
		outer := tags[pos]
		if outer.selfClose {
			if outer.name != "filter" {
				spans = append(spans, [2]int{outer.start, outer.end})
			}
			pos++
			continue
		}
		if outer.close {
			// A stray slash-ended closer hides only the tag itself.
			if outer.slashClose {
				spans = append(spans, [2]int{outer.start, outer.end})
			}
			pos++
			continue
		}
		if closeAt := matchClose[pos]; closeAt != -1 {
			spans = append(spans, [2]int{outer.start, tags[closeAt].end})
			pos = closeAt + 1
			continue
		}

		// Recover at the first outer closer. Extend through later closers only
		// while they can close tags opened in this envelope.
		openCounts := map[string]int{outer.name: 1}
		closeAt := -1
		for k := pos + 1; k <= lastClose; k++ {
			tag := tags[k]
			if tag.selfClose {
				continue
			}
			if closeAt != -1 {
				if !tag.close || openCounts[tag.name] == 0 {
					break
				}
				openCounts[tag.name]--
				closeAt = k
				continue
			}
			if !tag.close {
				openCounts[tag.name]++
				continue
			}
			if openCounts[tag.name] > 0 {
				openCounts[tag.name]--
			}
			if tag.name == outer.name {
				closeAt = k
			}
		}
		if closeAt == -1 {
			spans = append(spans, [2]int{outer.start, len(text)})
			unclosed = true
			break
		}
		spans = append(spans, [2]int{outer.start, tags[closeAt].end})
		pos = closeAt + 1
	}
	markers := filterComplete.FindAllStringIndex(text, -1)
	if len(markers) == 0 {
		return spans, unclosed
	}
	// Both sets of ranges are already ordered by start offset.
	merged := make([][2]int, 0, len(spans)+len(markers))
	for len(spans) > 0 || len(markers) > 0 {
		var span [2]int
		if len(markers) == 0 || (len(spans) > 0 && spans[0][0] <= markers[0][0]) {
			span = spans[0]
			spans = spans[1:]
		} else {
			span = [2]int{markers[0][0], markers[0][1]}
			markers = markers[1:]
		}
		if i := len(merged) - 1; i >= 0 && span[0] < merged[i][1] {
			merged[i][1] = max(merged[i][1], span[1])
		} else {
			merged = append(merged, span)
		}
	}
	return merged, unclosed
}

// Postprocessor final output (AC1 extractPostprocessorCanonicalAssistantText):
// a reply carrying a quality layer's final block is read as that block;
// the legacy compare format is read without its compare block.
var (
	finalTags = []string{"ArchiveCenterFinalOutput", "ArchiveCenterFinal", "ACFinalOutput", "ACFinal",
		"PostprocessorFinalOutput", "PostprocessorFinal", "PostProcessFinal", "FinalAssistantOutput",
		"CanonicalAssistantOutput", "QualityLayerFinalOutput", "QualityLayerFinal"}
	rekoPresent = regexp.MustCompile(`(?i)<\s*ReKo(?:Compare|Result)\b`)
	finalBlocks = func() map[string]*regexp.Regexp {
		out := map[string]*regexp.Regexp{}
		for _, tag := range append(append([]string{}, finalTags...), "ReKoCompare", "ReKoAfter", "ReKoResult") {
			q := regexp.QuoteMeta(tag)
			out[tag] = regexp.MustCompile(`(?is)<\s*` + q + `\b[^>]*>(.*?)<\s*/\s*` + q + `\s*>`)
		}
		return out
	}()
)

// tagged is a whole <tag ...>…</tag> block, its content as the submatch.
func tagged(tag string) *regexp.Regexp {
	return finalBlocks[tag]
}

func blocks(text string, tags ...string) []string {
	var out []string
	for _, tag := range tags {
		for _, m := range tagged(tag).FindAllStringSubmatch(text, -1) {
			if b := strings.TrimSpace(m[1]); b != "" {
				out = append(out, b)
			}
		}
	}
	return out
}

// FinalOutput is the reply as a postprocessor marked it final, else the reply.
func FinalOutput(text string) string {
	text = WithoutReasoning(text)
	if !strings.Contains(text, "<") {
		return text
	}
	if b := blocks(text, finalTags...); len(b) > 0 {
		return strings.Join(b, "\n\n")
	}
	if rekoPresent.MatchString(text) {
		visible := strings.TrimSpace(tagged("ReKoCompare").ReplaceAllString(text, ""))
		if visible == "" {
			visible = strings.Join(blocks(text, "ReKoAfter", "ReKoResult"), "\n\n")
		}
		if visible != "" {
			return visible
		}
	}
	return text
}

// SourceWithoutReasoning is the turn as generation reads it: reasoning is
// removed before selecting the final output, and the original reply is kept.
func SourceWithoutReasoning(src Source) Source {
	out := src
	out.Responses = append([]SourceResponse(nil), src.Responses...)
	for i := range out.Responses {
		out.Responses[i].Data = FinalOutput(out.Responses[i].Data)
	}
	return out
}
