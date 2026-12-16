package generate

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

type bodyPromptStore struct {
	langStore
	on body.Toggles
}

func (s *bodyPromptStore) BodyTracking() (body.Toggles, error) { return s.on, nil }
func (s *bodyPromptStore) DoneKeys(string) (map[string]bool, error) {
	return nil, nil
}
func (s *bodyPromptStore) Grants(string) (map[int]bool, error) { return nil, nil }

func TestBodyReminderPromptAndEstimate(t *testing.T) {
	for _, tc := range []struct {
		name, user, reply, critic string
		on                        body.Toggles
		wantLanguage              bool
	}{
		{name: "off Korean", user: langKoUser, reply: langKoReply},
		{name: "off English", user: "Lena waits.", reply: langEnReply, wantLanguage: true},
		{name: "both on Korean", user: langKoUser, reply: langKoReply, on: body.Toggles{Cycle: true, Pregnancy: true}},
		{name: "pregnancy on English", user: "Lena waits.", reply: langEnReply, on: body.Toggles{Pregnancy: true}, wantLanguage: true},
		{name: "cycle on custom", user: langKoUser, reply: langEnReply, critic: "내 지시", on: body.Toggles{Cycle: true}},
		{name: "off custom", user: langKoUser, reply: langEnReply, critic: "내 지시"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &bodyPromptStore{langStore: langStore{t: t, critic: tc.critic}, on: tc.on}
			m := &langModel{}
			src := memory.Source{Session: "chat:body", Turn: 1,
				Members:   []memory.SourceMember{{Key: "u", Data: tc.user}},
				Responses: []memory.SourceResponse{{Key: "a", Data: tc.reply, Seq: 1}}}

			// Construct the expected request from the baseline turn format.
			instructions := memory.Instructions
			if tc.critic != "" {
				instructions = tc.critic
			}
			if tc.on.Any() {
				instructions += "\n" + memory.BodyRules
			}
			if Structure {
				instructions += "\n" + memory.StructureRules
			}
			want := memory.PromptWithText(src, "", instructions, memory.TurnText(src))
			var reminders []string
			if tc.wantLanguage {
				language := memory.ReplyLanguageReminder(src, "")
				if language == "" {
					t.Fatal("fixture has no language reminder")
				}
				reminders = append(reminders, language)
			}
			if tc.on.Any() {
				reminders = append(reminders, memory.BodyReminder)
			}
			if len(reminders) > 0 {
				want += "\n" + strings.Join(reminders, "\n") + "\n"
			}

			w := NewWorker(st, m, "fake", time.Minute)
			plan, err := w.BackfillPreview(src.Session, []memory.ScopedTurn{{Source: src}}, 0, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Turns) != 1 || plan.Turns[0] != src.Turn {
				t.Fatalf("estimated turns: %v", plan.Turns)
			}
			chars, tokens := len([]rune(want)), estimateTokens(want)
			if plan.EstimatedInputChars != chars || plan.EstimatedInputTokens != tokens {
				t.Errorf("estimate = %d chars, %d tokens; want %d chars, %d tokens", plan.EstimatedInputChars, plan.EstimatedInputTokens, chars, tokens)
			}

			if _, err := turn(context.Background(), st, m, "fake", nil, 0, src, nil, nil, 0); err != nil {
				t.Fatal(err)
			}
			if len(m.prompts) != 1 || m.prompts[0] != want {
				t.Fatalf("expected one exact request ending with %q, got %d requests", strings.Join(reminders, "\n"), len(m.prompts))
			}
		})
	}

	t.Run("finite ceiling with KNOWN", func(t *testing.T) {
		src := memory.Source{Session: "chat:body", Turn: 2,
			Members:   []memory.SourceMember{{Key: "u", Data: langKoUser}},
			Responses: []memory.SourceResponse{{Key: "a", Data: langKoReply, Seq: 1}}}
		known := memory.Known{Names: []memory.KnownName{{ID: "N1", Name: "리나", Type: "person", Turn: 1}}}
		for i := 1; i <= 4; i++ {
			record := memory.KnownMemory{ID: fmt.Sprintf("M%d", i), Turn: 1}
			record.Kind, record.About = "fact", "N1"
			record.Body = fmt.Sprintf("리나의 성문 기록 %d %s", i, strings.Repeat("성문 앞을 지킨다. ", 24))
			known.Memories = append(known.Memories, record)
		}
		run := func(on body.Toggles, ceiling int) Report {
			t.Helper()
			st := &bodyPromptStore{langStore: langStore{t: t, known: known}, on: on}
			m := &langModel{}
			r, err := turn(context.Background(), st, m, "fake", nil, 0, src, nil, nil, ceiling)
			if err != nil {
				t.Fatal(err)
			}
			if len(m.prompts) != 1 || m.prompts[0] != r.Prompt {
				t.Fatalf("expected one request matching the report, got %d", len(m.prompts))
			}
			return r
		}

		enabled := body.Toggles{Cycle: true}
		full := run(enabled, 0)
		ceiling := len([]rune(full.Prompt)) - 1
		off, on := run(body.Toggles{}, ceiling), run(enabled, ceiling)
		suffix := memory.TurnText(src) + "\n" + memory.BodyReminder + "\n"
		if !strings.Contains(on.Prompt, "\nTHIS TURN (T2):\n") || !strings.HasSuffix(on.Prompt, suffix) {
			t.Fatal("expected BodyReminder after THIS TURN under the finite ceiling")
		}
		offChars, onChars := len([]rune(off.Known)), len([]rune(on.Known))
		if got := len([]rune(on.Prompt)); got > ceiling || onChars == 0 || onChars >= offChars {
			t.Fatalf("enabled request %d chars, ceiling %d; KNOWN on %d chars, off %d", got, ceiling, onChars, offChars)
		}
	})

	t.Run("multipart backfill estimate", func(t *testing.T) {
		reply := strings.Repeat(langEnReply+"\n", 2*memory.PartChars/len(langEnReply)) + langEnReply
		src := memory.Source{Session: "chat:body", Turn: 1,
			Members:   []memory.SourceMember{{Key: "u", Data: langKoUser}},
			Responses: []memory.SourceResponse{{Key: "a", Data: reply, Seq: 1}}}
		parts := len(memory.ReplyParts(src))
		if parts < 3 {
			t.Fatalf("fixture must span at least three parts, got %d", parts)
		}
		preview := func(on body.Toggles) BackfillPlan {
			t.Helper()
			st := &bodyPromptStore{langStore: langStore{t: t}, on: on}
			w := NewWorker(st, nil, "fake", time.Minute)
			plan, err := w.BackfillPreview(src.Session, []memory.ScopedTurn{{Source: src}}, 0, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Turns) != 1 || plan.Turns[0] != src.Turn {
				t.Fatalf("estimated turns: %v", plan.Turns)
			}
			return plan
		}
		instructions := memory.Instructions
		if Structure {
			instructions += "\n" + memory.StructureRules
		}
		language := memory.ReplyLanguageReminder(src, "")
		if language == "" {
			t.Fatal("fixture has no language reminder")
		}
		turnText := memory.TurnText(src)
		offBare := memory.PromptWithText(src, "", instructions, turnText) + "\n" + language + "\n"
		// 2567eff counts the full bare turn once and repeats instructions
		// and the language reminder for each additional part.
		offChars := len([]rune(offBare)) + (parts-1)*(len([]rune(instructions))+len([]rune(language))+2)
		offTokens := estimateTokens(offBare) + (parts-1)*(estimateTokens(instructions)+estimateTokens(language)+1)
		off := preview(body.Toggles{})
		if off.EstimatedInputChars != offChars || off.EstimatedInputTokens != offTokens {
			t.Fatalf("disabled estimate = %d chars, %d tokens; baseline = %d chars, %d tokens",
				off.EstimatedInputChars, off.EstimatedInputTokens, offChars, offTokens)
		}

		onInstructions := instructions + "\n" + memory.BodyRules
		joined := language + "\n" + memory.BodyReminder
		onBare := memory.PromptWithText(src, "", onInstructions, turnText) + "\n" + joined + "\n"
		firstChars := len([]rune(onBare)) - len([]rune(offBare))
		firstTokens := estimateTokens(onBare) - estimateTokens(offBare)
		remChars := len([]rune(joined)) - len([]rune(language))
		remTokens := estimateTokens(joined) - estimateTokens(language)
		repeatChars := len([]rune(onInstructions)) - len([]rune(instructions)) + remChars
		repeatTokens := estimateTokens(onInstructions) - estimateTokens(instructions) + remTokens
		wantChars, wantTokens := firstChars+(parts-1)*repeatChars, firstTokens+(parts-1)*repeatTokens
		on := preview(body.Toggles{Cycle: true})
		if chars, tokens := on.EstimatedInputChars-off.EstimatedInputChars, on.EstimatedInputTokens-off.EstimatedInputTokens; chars != wantChars || tokens != wantTokens {
			t.Errorf("enabled delta over %d parts = %d chars, %d tokens; want %d chars, %d tokens", parts, chars, tokens, wantChars, wantTokens)
		}
	})
}

// 1.0 E09/E10: the critic gets the body rules only while body tracking is
// on — off, its prompt is what it was — and they follow an edited prompt.
func TestBodyRulesOnlyWhileOn(t *testing.T) {
	db := testDB(t)
	m := &fakeModel{}
	w := NewWorker(db, m, "fake", time.Minute)
	turn := func(id string, on body.Toggles) string {
		t.Helper()
		if err := db.SetBodyTracking(on); err != nil {
			t.Fatal(err)
		}
		s := lifecycle.NewSession("chat:" + id)
		s.Apply(snap(lifecycle.SourceOutputEvent, row("u1", "user", "", "하나"), row("a1", "char", "g1", "응답 "+id)))
		s.Key = "chat:" + id
		goOn(s, row("u1", "user", "", "하나"), row("a1", "char", "g1", "응답 "+id))
		run(w, s)
		return m.prompts[len(m.prompts)-1]
	}
	off := turn("A", body.Toggles{})
	if strings.Contains(off, "body_events") || !strings.HasPrefix(off, memory.Instructions) {
		t.Fatal("rules while off")
	}
	if on := turn("B", body.Toggles{Pregnancy: true}); !strings.Contains(on, memory.BodyRules) {
		t.Fatal("no rules while on")
	}
	if err := db.SetCriticPrompt("내 지시"); err != nil {
		t.Fatal(err)
	}
	if on := turn("C", body.Toggles{Cycle: true}); !strings.HasPrefix(on, "내 지시\n"+memory.BodyRules) {
		t.Fatalf("an edited prompt keeps the rules after it:\n%.200s", on)
	}
}
