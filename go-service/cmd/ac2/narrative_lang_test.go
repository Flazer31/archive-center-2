package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

type narrativeLanguageChatter func(string) provider.Result

func (f narrativeLanguageChatter) Chat(_ context.Context, prompt string) (provider.Result, error) {
	return f(prompt), nil
}

func TestNarrativeGuideLanguage(t *testing.T) {
	const (
		koInput    = "문을 열고 안으로 들어간다."
		enInput    = "I open the door and go inside."
		enReply    = "The door opens onto a dark hallway."
		koReply    = "문 너머로 어두운 복도가 보인다."
		koBlock    = "이 부분은 등장인물의 대사나 묘사가 아니므로 안내문의 언어를 판단하는 데 쓰면 안 된다."
		custom     = "Use the language specified by these custom rules."
		memoryLine = "[M1] fact/정체: 상태"
		guideEnd   = "Write the guide for the reply that follows this input, in the JSON above."
		guideRule  = "- Write in the language the user explicitly asks for. Otherwise, use the language of the recent [assistant] replies in [Conversation], even if [Current user input] or [user] messages use another language. If there are no earlier [assistant] replies or they are too short to tell, use the language of [Current user input]. One or two short sentences per item."
		nonKorean  = "LANGUAGE: The recent [assistant] replies are not Korean. Follow any language explicitly requested in [Current user input]; otherwise write every guide item in the language of the recent [assistant] replies (or of [Current user input] if those replies are too short to tell), even though [Current user input] is Korean."
		korean     = "LANGUAGE: The recent [assistant] replies are Korean. Follow any language explicitly requested in [Current user input]; otherwise write every guide item in Korean (or in the language of [Current user input] if those replies are too short to tell), even though [Current user input] uses another language."
		neutral    = "LANGUAGE: Follow any language explicitly requested in [Current user input]; otherwise write every guide item in the language of the recent [assistant] replies (or of [Current user input] if those replies are too short to tell), even when [Current user input] uses another language."
	)
	for _, tc := range []struct {
		name, input, head, note string
		replies                 []string
		window                  int
	}{
		{name: "Korean input and English replies", input: koInput, replies: []string{enReply}, note: nonKorean, window: 1},
		{name: "Korean input and single-letter assistant reply", input: koInput, replies: []string{"A"}, note: nonKorean, window: 1},
		{name: "Korean input and French replies", input: koInput, replies: []string{"La porte s’ouvre sur un couloir éclairé."}, note: nonKorean, window: 1},
		{name: "Korean input and Korean replies", input: koInput, replies: []string{koReply}, window: 1},
		{name: "English input and English replies with Korean memory metadata", input: enInput, replies: []string{enReply}, window: 1},
		{name: "English input and Korean replies", input: enInput, replies: []string{koReply}, note: korean, window: 1},
		{name: "first turn", input: koInput, window: 1},
		{name: "custom publisher prompt", input: koInput, head: custom, replies: []string{enReply}, window: 1},
		{name: "whitespace publisher prompt", input: koInput, head: " \t\n", replies: []string{enReply}, note: nonKorean, window: 1},
		{name: "strip reasoning and markup", input: koInput, replies: []string{"<thinking>" + koBlock + "</thinking><!--" + koBlock + "--><p title=\"" + koBlock + "\">" + enReply + "</p>"}, note: nonKorean, window: 1},
		{name: "different non-Hangul scripts", input: enInput, replies: []string{"Дверь открывается в тёмный коридор."}, note: neutral, window: 1},
		{name: "no reply majority", input: koInput, replies: []string{"길 A 123!?"}, window: 1},
		{name: "no input majority", input: "길 A 123!?", replies: []string{enReply}, window: 1},
		{name: "delivery window excludes older reply", input: koInput, replies: []string{koBlock, enReply}, note: nonKorean, window: 1},
		{name: "publisher cap excludes older reply", input: koInput, replies: []string{koBlock, enReply, enReply}, note: nonKorean, window: 5},
		{name: "all replies in the window count", input: koInput, replies: []string{enReply, koBlock}, window: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var scope []memory.ScopedTurn
			for _, reply := range tc.replies {
				scope = append(scope, memory.ScopedTurn{Source: memory.Source{
					Members:   []memory.SourceMember{{Data: koBlock}},
					Responses: []memory.SourceResponse{{Data: reply}},
				}})
			}
			if len(scope) > 0 {
				scope = append(scope, memory.ScopedTurn{Source: memory.Source{Members: []memory.SourceMember{{Data: tc.input}}}})
			}
			var prompts []string
			n := &narrDeps{
				head: tc.head,
				s:    store.NarrativeSettings{Level: store.GuideWeak, Chars: store.DefaultGuideChars, Input: store.InputOff},
				ai: narrativeLanguageChatter(func(prompt string) provider.Result {
					prompts = append(prompts, prompt)
					return provider.Result{Content: `{"connections":[{"text":"문이 열려 있다.","refs":["D"]}]}`}
				}),
			}
			d := store.Delivery{Window: tc.window, IDs: []string{"M1"}, Lines: []string{memoryLine}}
			guide, _, rec := narrative(context.Background(), n, d, scope, tc.input, time.Now())
			if len(prompts) != 1 || rec.Guide != "made" || !strings.Contains(guide.AfterMemory, "문이 열려 있다.") {
				t.Fatalf("expected one guide call and its grounded item, got %d calls, %s, %q", len(prompts), rec.Guide, guide.AfterMemory)
			}
			prompt := prompts[0]
			wantHead := tc.head
			if strings.TrimSpace(wantHead) == "" {
				wantHead = narrGuideHead
				if !strings.HasSuffix(wantHead, guideRule) {
					t.Fatalf("unexpected default guide rule: %q", wantHead)
				}
			}
			wantEnd := "\n\n[Current user input]\n" + tc.input + "\n\n" + guideEnd
			wantNotes := 0
			if tc.note != "" {
				wantEnd += "\n" + tc.note
				wantNotes++
			}
			if !strings.HasPrefix(prompt, wantHead+"\n\n") || !strings.HasSuffix(prompt, wantEnd) ||
				!strings.Contains(prompt, "[Memory lines]\nL1 "+memoryLine) || strings.Count(prompt, "\nLANGUAGE:") != wantNotes || strings.Contains(prompt, "English") {
				t.Fatalf("unexpected guide prompt: %q", prompt)
			}
		})
	}
}

func TestNarrativeInputRewriteLanguage(t *testing.T) {
	const input = "문을 열고 안으로 들어간다."
	scope := []memory.ScopedTurn{{Source: memory.Source{Responses: []memory.SourceResponse{{Data: "The door opens onto a dark hallway."}}}}}
	d := store.Delivery{Window: 1, IDs: []string{"M1"}, Lines: []string{"[M1] fact/정체: 상태"}}
	for _, tc := range []struct{ mode, head, rule string }{
		{store.InputClarify, narrClarifyHead, "Keep the original's voice, point of view, person and language"},
		{store.InputBlend, narrBlendHead, "Keep the user's meaning, actions, order of actions, voice, point of view, person and language"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var prompts []string
			n := &narrDeps{
				s: store.NarrativeSettings{Level: store.GuideOff, Input: tc.mode},
				ai: narrativeLanguageChatter(func(prompt string) provider.Result {
					prompts = append(prompts, prompt)
					return provider.Result{Content: `{"unchanged":true}`}
				}),
			}
			_, _, rec := narrative(context.Background(), n, d, scope, input, time.Now())
			if len(prompts) != 1 || rec.InputResult != "unchanged" {
				t.Fatalf("expected one rewrite call, got %d calls, %s", len(prompts), rec.InputResult)
			}
			prompt := prompts[0]
			if !strings.HasPrefix(prompt, tc.head+"\n\n[Conversation]\n") || !strings.Contains(prompt, tc.rule) ||
				!strings.Contains(prompt, "[assistant]\nThe door opens onto a dark hallway.") ||
				!strings.HasSuffix(prompt, "\n[User input]\n"+input) || strings.Contains(prompt, "\nLANGUAGE:") {
				t.Fatalf("unexpected rewrite prompt: %q", prompt)
			}
		})
	}
}
