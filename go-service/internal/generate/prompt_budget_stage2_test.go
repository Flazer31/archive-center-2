package generate

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
)

func TestCriticProfileRuneCountsAndRuleCoverage(t *testing.T) {
	base, structure := memory.InstructionsForProfile(memory.PromptProfileDefault)
	if base != memory.Instructions || structure != memory.StructureRules {
		t.Fatal("default profile did not return the full rule bundle")
	}
	if b, s := memory.InstructionsForProfile("unknown"); b != base || s != structure {
		t.Fatal("unknown profile changed the default profile")
	}
	defaultRunes := utf8.RuneCountInString(base + "\n" + structure)
	for _, tc := range []struct {
		profile                       string
		runes, minSavings, maxSavings int
	}{
		{memory.PromptProfileDefault, 19367, 0, 0},
		{memory.PromptProfileCompactT1, 18026, 1200, 1800},
		{memory.PromptProfileCompactT2, 15721, 3500, 4200},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			instructions, structure := memory.InstructionsForProfile(tc.profile)
			rules := instructions + "\n" + structure
			runes := utf8.RuneCountInString(rules)
			if saved := defaultRunes - runes; runes != tc.runes || saved < tc.minSavings || saved > tc.maxSavings {
				t.Errorf("got %d runes (%d saved), want %d with savings in [%d,%d]",
					runes, saved, tc.runes, tc.minSavings, tc.maxSavings)
			}
			for _, required := range []string{
				"negation", "not A but B", "hide_from", "unaware", "knows", "standing", "closed",
				"정체", "상태", "성향", "말투", "습관", "관계", "경계", "세계 규칙", "의무", "질문·위험", "공동 목표",
				"belief", "memory", "interpretation", "emotion", "motive", "goal", "intent",
				"\"was\"", "\"delta\"", "\"causes\"", "contradicts", "resulting total", "+35만 원", "-40만 원",
				"\"title\"", "one-line", "\"elapsed_days\"", "\"story_date\"", "\"entities\"", "\"memories\"",
				"\"imp\"", "\"roles\"", "\"seen_by\"", "\"effects\"", "\"status\"", "\"at\"", "\"basis\"",
				"\"confidence\"", "\"affect\"", "\"expressed\"", "\"differs\"", "\"unlike\"", "\"scenes\"",
				"\"links\"", "\"on\"", "\"whose\"", "\"knows\"", "\"allow_to\"", "\"extent\"", "\"part\"", "\"how\"",
			} {
				if !strings.Contains(rules, required) {
					t.Errorf("rule bundle missing %q", required)
				}
			}
		})
	}
}

func TestCriticGate2DefaultPromptFitsBudget(t *testing.T) {
	const ceiling = 50_000
	model, report := langTurn(t, &langStore{}, "Mina opens the ledger.", "Mina records the new balance.", ceiling)
	if len(model.prompts) != 1 || len(report.PromptBudgets) != 1 {
		t.Fatalf("got %d prompts and %d budgets, want one each", len(model.prompts), len(report.PromptBudgets))
	}
	budget := report.PromptBudgets[0]
	runes := utf8.RuneCountInString(model.prompts[0])
	if budget.TotalLimitChars != ceiling || runes >= ceiling || runes != measuredPromptRunes(budget) {
		t.Fatalf("default prompt uses %d runes with budget %+v", runes, budget)
	}
	t.Logf("default prompt uses %d of %d runes", runes, ceiling)
}

type stage2PromptStore struct {
	bodyPromptStore
	profile string
}

func (s *stage2PromptStore) CriticPromptProfile() string { return s.profile }

type stage2PromptModel struct {
	langModel
	prefixes []string
}

func (p *stage2PromptModel) Chat(ctx context.Context, prompt string) (provider.Result, error) {
	p.prefixes = append(p.prefixes, provider.CachePrefixOf(ctx))
	return p.langModel.Chat(ctx, prompt)
}

func TestStage2PairsAndStaticPrefixBudget(t *testing.T) {
	const custom = "Record only facts in the author's wording.\n사용자 지시 🚲  "
	for _, tc := range []struct {
		profile, editable string
	}{
		{profile: memory.PromptProfileDefault},
		{profile: memory.PromptProfileCompactT1},
		{profile: memory.PromptProfileCompactT2},
		{profile: memory.PromptProfileCompactT2, editable: custom},
	} {
		name := tc.profile
		if tc.editable != "" {
			name = "edited"
		}
		t.Run(name, func(t *testing.T) {
			k := memory.Known{
				Names: []memory.KnownName{{ID: "N1", Name: "레나"}},
				Memories: []memory.KnownMemory{{ID: "M1", Turn: 1, Memory: memory.Memory{
					Kind: "fact", About: "N1", Slot: "세율", Body: "세율은 10퍼센트다.", Mode: "상태",
				}}},
			}
			st := &stage2PromptStore{bodyPromptStore: bodyPromptStore{langStore: langStore{t: t, critic: tc.editable, known: k}}, profile: tc.profile}
			p := &stage2PromptModel{}
			instructions, structure := memory.InstructionsForProfile(tc.profile)
			effectiveProfile := tc.profile
			if tc.editable != "" {
				instructions, structure = custom, memory.CustomPromptStructureRules
				effectiveProfile = memory.PromptProfileDefault
			}
			wantPrefix := instructions + "\n" + structure
			for i, reply := range []string{"레나는 세율을 확인했다.", "레나는 세율이 변경됐다고 말했다."} {
				src := memory.Source{Session: "chat:stage2-budget", Turn: i + 2,
					Members:   []memory.SourceMember{{Key: "u", Data: "레나는 문서를 펼친다."}},
					Responses: []memory.SourceResponse{{Key: "a", Data: reply, Seq: 1}}}
				rep, err := turn(t.Context(), st, p, "fake", nil, 0, src, nil, nil, 50_000)
				if err != nil || len(rep.PromptBudgets) != 1 || len(p.prompts) != i+1 {
					t.Fatalf("turn %d: budgets %+v, calls %d, err %v", i, rep.PromptBudgets, len(p.prompts), err)
				}
				b := rep.PromptBudgets[0]
				if b.PromptProfile != effectiveProfile || b.StaticPrefixRunes != utf8.RuneCountInString(wantPrefix) ||
					b.UserPromptCustomized != (tc.editable != "") || b.BodyRulesRunes != 0 || b.ReminderRunes != 0 ||
					b.KnownOverflowRunes != 0 || measuredPromptRunes(b) != utf8.RuneCountInString(p.prompts[i]) {
					t.Errorf("budget %+v", b)
				}
				if p.prefixes[i] != wantPrefix || !strings.HasPrefix(p.prompts[i], wantPrefix+"\n\nKNOWN:\n") {
					t.Fatal("static provider prefix changed")
				}
				wantPairs := i
				pairOffset := strings.Index(rep.Known, "CHECK AGAINST THIS TURN")
				pairRunes := 0
				if pairOffset >= 0 {
					pairRunes = utf8.RuneCountInString(rep.Known[pairOffset:])
				}
				if b.CheckPairCount != wantPairs || (pairOffset >= 0) != (wantPairs > 0) ||
					b.CheckPairRunes != pairRunes || (wantPairs > 0 && !strings.Contains(rep.Known[pairOffset:], "[M1] T1")) {
					t.Errorf("pair budget %+v, KNOWN %q", b, rep.Known)
				}
				if got := p.prompts[i]; !strings.Contains(got, "\nKNOWN:\n"+rep.Known+"\nTHIS TURN") {
					t.Fatal("KNOWN was not in the dynamic portion of the request")
				}
			}
		})
	}
}

func TestStage2PinnedOverflowIsMeasuredWithoutFiller(t *testing.T) {
	st := &langStore{known: memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "Lena"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "fact", Mode: "의무", About: "N1", Standing: true, Body: strings.Repeat("Keep the station open. ", 1000)}},
			{ID: "M2", Turn: 2, Memory: memory.Memory{Kind: "fact", Mode: "의무", About: "N1", Body: strings.Repeat("Repair the gate. ", 1000)}},
			{ID: "M3", Turn: 3, Memory: memory.Memory{Kind: "fact", Mode: "정체", About: "N1", Body: "Gate keeper."}},
		},
	}}
	p, rep := langTurn(t, st, "Lena watches.", "Lena counts the steps.", 50_000)
	b := rep.PromptBudgets[0]
	if b.KnownOverflowRunes <= 0 || b.KnownOverflowRunes != b.KnownUsedRunes-b.KnownBudgetRunes ||
		b.OversizedSingleMemoryKept || b.CheckPairCount != 0 ||
		strings.Contains(rep.Known, "[M3]") || !strings.Contains(rep.Known, "[M1]") || !strings.Contains(rep.Known, "[M2]") ||
		utf8.RuneCountInString(p.prompts[0]) != b.TotalLimitChars+b.KnownOverflowRunes {
		t.Fatalf("protected overflow budget %+v", b)
	}
}
