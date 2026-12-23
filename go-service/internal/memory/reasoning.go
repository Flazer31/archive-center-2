package memory

import (
	"regexp"
	"sort"
	"strings"
)

// Reasoning envelopes are a model's own thinking written into its reply
// (<Thoughts>…</Thoughts>, <think>, <reasoning>, …). Generation reads the
// turn without them (ignored only when memory is made; the stored reply
// keeps them). The names follow AC1 stripHiddenReasoningEnvelopes: the
// tag name, not a plugin, decides.
var (
	reasoningTag        = regexp.MustCompile(`(?i)<\s*(/?)\s*([A-Za-z][A-Za-z0-9_:-]{1,40})(?:\s+[^>\n]{0,120})?\s*>`)
	reasoningName       = regexp.MustCompile(`^(?:internal|hidden|private|model|assistant)?(?:thoughts?|thinking|think|reasoning|reason|analysis|scratchpad|scratch|reflection|reflect|deliberation|rationale|chainofthought|cot)$`)
	filterComplete      = regexp.MustCompile(`(?i)<__filter_complete__\s*/?>`)
	manyBreaks          = regexp.MustCompile(`\n{3,}`)
	reasoningSeparators = strings.NewReplacer(" ", "", "_", "", "-", "", "\t", "")
)

func isReasoningName(tag string) bool {
	n := strings.ToLower(strings.TrimSpace(tag))
	n = reasoningSeparators.Replace(n)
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
	var stack []string
	start := 0
	for _, m := range reasoningTag.FindAllStringSubmatchIndex(text, -1) {
		name := strings.ToLower(text[m[4]:m[5]])
		if !isReasoningName(name) {
			continue
		}
		if text[m[2]:m[3]] == "" {
			if len(stack) == 0 {
				start = m[0]
			}
			stack = append(stack, name)
		} else if len(stack) > 0 && stack[len(stack)-1] == name {
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				spans = append(spans, [2]int{start, m[1]})
			}
		}
	}
	if len(stack) > 0 {
		spans = append(spans, [2]int{start, len(text)})
		unclosed = true
	}
	// The reasoning cleanup also removes the filter-completion markers.
	// Merge those ranges with envelopes so every hidden byte maps once.
	for _, m := range filterComplete.FindAllStringIndex(text, -1) {
		spans = append(spans, [2]int{m[0], m[1]})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	merged := spans[:0]
	for _, span := range spans {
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
