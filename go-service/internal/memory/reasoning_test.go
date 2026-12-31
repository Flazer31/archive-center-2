package memory

import (
	"slices"
	"strings"
	"testing"
)

// The reasoning envelopes AC1 removed; other tags and the story stay.
func TestWithoutReasoning(t *testing.T) {
	longAttribute := `<think data="` + strings.Repeat("x", 120) + `">story`
	for _, c := range []struct{ in, want string }{
		{"<Thoughts>\n- 계획: 비밀을 밝힌다\n</Thoughts>\n# 응답\n본문", "# 응답\n본문"},
		{"앞 <thinking mode=\"x\">생각</thinking> 뒤", "앞  뒤"},
		{"본문 <reasoning>끝나지 않은 추론", "본문"},
		{"<Hidden_Thoughts>a</hidden_thoughts>본문", "본문"},
		{"<lb-xnai id=\"s\">{{inlay::x}}</lb-xnai> <div class=\"a\">그림</div> 본문", "<lb-xnai id=\"s\">{{inlay::x}}</lb-xnai> <div class=\"a\">그림</div> 본문"},
		{"<Thoughts>a</Thoughts>가<think>b</think>나<__filter_complete__/>", "가나"},
		{"<think><think><think>A</think><ACFinal>SECRET</ACFinal></think>story", "story"},
		{`<think data="a/>b">SECRET</think>story`, "story"},
		{`<think data='a>b'>SECRET</think>story`, "story"},
		{"<think>plan</think />STORY", "STORY"},
		{`<think data="` + strings.Repeat("x", 119) + `">hidden</think>story`, "story"},
		{longAttribute, longAttribute},
		{"literal <think before <think>hidden</think>story", "literal <think before story"},
		{"생각 없는 본문", "생각 없는 본문"},
	} {
		if got := WithoutReasoning(c.in); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

// A postprocessor's final block is what generation reads (AC1).
func TestFinalOutput(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"초안 <ACFinal>최종 응답</ACFinal>", "최종 응답"},
		{"<think><think>nested</think><ACFinal>fake</ACFinal></think><Thoughts>private</Thoughts><ACFinal>real</ACFinal>", "real"},
		{"<think><think><think>A</think><ACFinal>SECRET</ACFinal></think>story", "story"},
		// blocks are collected in the tag list order, as AC1 does
		{"<QualityLayerFinalOutput lang=\"ko\">가</QualityLayerFinalOutput>x<acfinal>나</acfinal>", "나\n\n가"},
		{"보이는 본문<ReKoCompare>비교 초안</ReKoCompare>", "보이는 본문"},
		{"<ReKoCompare>비교</ReKoCompare><ReKoResult>결과</ReKoResult>", "<ReKoResult>결과</ReKoResult>"},
		{"평범한 응답 <b>굵게</b>", "평범한 응답 <b>굵게</b>"},
	} {
		if got := FinalOutput(c.in); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
	src := Source{Responses: []SourceResponse{{Data: "<Thoughts>계획</Thoughts>초안<ACFinal>최종</ACFinal>"}}}
	if got := SourceWithoutReasoning(src).Responses[0].Data; got != "최종" {
		t.Fatalf("generation read %q", got)
	}
}

func TestReasoningSpansEnvelopes(t *testing.T) {
	const (
		turn19First  = "<Thoughts>A<Thoughts>B<Thoughts>C</Thoughts>"
		turn19Second = "<Thoughts>D</Thoughts>"
		mixed        = "<Thoughts>계획 <think>내부언급 </Thoughts>"
		nested       = "<think><think>nested</think><ACFinal>fake</ACFinal></think>"
		stray        = "<Thoughts><Thoughts>stray</Thoughts>"
		closed       = "<Thoughts><Thoughts>A</Thoughts>"
		tail         = "<Thoughts>끝나지 않은 추론"
		consecutive  = "<Thoughts>A<Thoughts>B<Thoughts>C</Thoughts>SECRET-D</Thoughts>"
		interleaved  = "<think>A<Thoughts>B</think>SECRET-C</Thoughts>"
		innerMatched = "<Thoughts><Thoughts>A<think>x</think>B</Thoughts>"
		strayTail    = "STORY</think>MORE"
		marker       = "<__filter_complete__/>"
		withMarker   = "<think>hidden" + marker + "</think>"
	)
	for _, c := range []struct {
		name, in, want string
		spans          [][2]int
		unclosed       bool
	}{
		{
			name: "turn 19",
			in:   turn19First + "\n\n" + turn19Second + "\n실제 본문",
			want: "실제 본문",
			spans: [][2]int{
				{0, len(turn19First)},
				{len(turn19First + "\n\n"), len(turn19First + "\n\n" + turn19Second)},
			},
		},
		{
			name: "stray inner tag with different name",
			in:   mixed + "본문", want: "본문",
			spans: [][2]int{{0, len(mixed)}},
		},
		{
			name: "balanced nesting",
			in:   "앞" + nested + "뒤", want: "앞뒤",
			spans: [][2]int{{len("앞"), len("앞" + nested)}},
		},
		{
			name: "balanced nesting after flat fallback",
			in:   stray + "앞" + nested + "뒤", want: "앞뒤",
			spans: [][2]int{{0, len(stray)}, {len(stray + "앞"), len(stray + "앞" + nested)}},
		},
		{
			name: "consecutive closers in fallback",
			in:   consecutive + "STORY", want: "STORY",
			spans: [][2]int{{0, len(consecutive)}},
		},
		{
			name: "interleaved closers in fallback",
			in:   interleaved + "STORY", want: "STORY",
			spans: [][2]int{{0, len(interleaved)}},
		},
		{
			name: "unrelated closer after fallback",
			in:   closed + strayTail, want: strayTail,
			spans: [][2]int{{0, len(closed)}},
		},
		{
			name: "stray closer for balanced inner tag after fallback",
			in:   innerMatched + strayTail, want: strayTail,
			spans: [][2]int{{0, len(innerMatched)}},
		},
		{
			name: "filter markers around and inside envelope",
			in:   marker + "앞" + withMarker + "뒤" + marker, want: "앞뒤",
			spans: [][2]int{
				{0, len(marker)},
				{len(marker + "앞"), len(marker + "앞" + withMarker)},
				{len(marker + "앞" + withMarker + "뒤"), len(marker + "앞" + withMarker + "뒤" + marker)},
			},
		},
		{
			name: "flat fallback followed by unclosed tail",
			in:   closed + "본문" + tail, want: "본문",
			spans:    [][2]int{{0, len(closed)}, {len(closed + "본문"), len(closed + "본문" + tail)}},
			unclosed: true,
		},
		{
			name:  "unclosed from start",
			in:    tail,
			spans: [][2]int{{0, len(tail)}}, unclosed: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			spans, unclosed := ReasoningSpans(c.in)
			if !slices.Equal(spans, c.spans) || unclosed != c.unclosed {
				t.Errorf("ReasoningSpans = (%v, %t), want (%v, %t)", spans, unclosed, c.spans, c.unclosed)
			}
			if got := WithoutReasoning(c.in); got != c.want {
				t.Errorf("WithoutReasoning = %q, want %q", got, c.want)
			}
		})
	}
}

func TestReasoningSpansTagNames(t *testing.T) {
	const body = "본문"
	for _, c := range []struct{ name, hidden string }{
		{"self-closing", "<think/>"},
		{"self-closing with space", "<Thoughts />"},
		{"self-closing with attribute", `<thinking mode="x"/>`},
		{"self-closing inside envelope", "<Thoughts>a<think />b</Thoughts>"},
		{"self-closing inside balanced nesting", "<think><think/>a<think>b</think>c</think>"},
		{"slash inside attribute", `<thinking mode="a/b">생각</thinking>`},
		{"closer with trailing slash", "<think>plan</think />"},
		{"stray slash-ended closer", "</think/>"},
		{"filter envelope", "<filter>숨김</filter>"},
		{"antThinking", "<antThinking>숨김</antThinking>"},
		{"ant_thinking", "<ant_thinking>숨김</ant_thinking>"},
		{"ant-thinking", "<ant-thinking>숨김</ant-thinking>"},
		{"thought_process", "<thought_process>숨김</thought_process>"},
		{"thinking-process", "<thinking-process>숨김</thinking-process>"},
		{"reasoning_process", "<reasoning_process>숨김</reasoning_process>"},
		{"hidden_thought_process", "<hidden_thought_process>숨김</hidden_thought_process>"},
		{"mixed case and separators", "<Hidden-Thoughts_Process>숨김</hidden_thoughts-process>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := c.hidden + body
			wantSpans := [][2]int{{0, len(c.hidden)}}
			spans, unclosed := ReasoningSpans(in)
			if !slices.Equal(spans, wantSpans) || unclosed {
				t.Errorf("ReasoningSpans = (%v, %t), want (%v, false)", spans, unclosed, wantSpans)
			}
			if got := WithoutReasoning(in); got != body {
				t.Errorf("WithoutReasoning = %q, want %q", got, body)
			}
		})
	}
}

func TestReasoningSpansIgnoresStoryTagsAndStrayClosers(t *testing.T) {
	for _, in := range []string{
		"<ooc>메모</ooc>",
		"<status>HP 10</status>",
		"<mind>속마음</mind>",
		"<inner_monologue>속마음</inner_monologue>",
		"<process>과정</process>",
		"</Thoughts>본문",
		"<svg><filter/></svg>",
		`<svg><filter id="blur"/></svg>`,
	} {
		t.Run(in, func(t *testing.T) {
			spans, unclosed := ReasoningSpans(in)
			if len(spans) != 0 || unclosed {
				t.Errorf("ReasoningSpans = (%v, %t), want no spans and false", spans, unclosed)
			}
			if got := WithoutReasoning(in); got != in {
				t.Errorf("WithoutReasoning = %q, want %q", got, in)
			}
		})
	}
}

func TestReasoningSpansManyFallbackEnvelopes(t *testing.T) {
	in := strings.Repeat("<think><think></think>", 10000) + "tail"
	if got := WithoutReasoning(in); got != "tail" {
		t.Fatalf("WithoutReasoning returned %d bytes starting with %q, want %q", len(got), got[:min(len(got), 40)], "tail")
	}
}
