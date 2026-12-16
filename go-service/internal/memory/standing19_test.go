package memory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestStandingFlagRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		want      bool
	}{
		{"bool", "true", true},
		{"string", `"true"`, true},
		{"yes", `"yes"`, true},
		{"false", "false", false},
		{"no", `"no"`, false},
		{"empty", `""`, false},
		{"unknown", `"sometimes"`, false},
		{"object", `{"enabled":true}`, false},
		{"number", "1", false},
		{"null", "null", false},
		{"absent", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			field := ""
			if tc.raw != "" {
				field = `,"standing":` + tc.raw
			}
			out, notes := Parse(`{"memories":[{"id":"m1","kind":"fact","mode":"의무","body":"Use the east entrance"` + field + `}]}`)
			if len(notes) != 0 || len(out.Memories) != 1 || out.Memories[0].Body != "Use the east entrance" || bool(out.Memories[0].Standing) != tc.want {
				t.Fatalf("parse = %+v, notes = %v", out.Memories, notes)
			}
			detail, err := json.Marshal(out.Memories[0])
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(detail), `"standing":true`); got != tc.want || (!tc.want && strings.Contains(string(detail), `"standing"`)) {
				t.Fatalf("unexpected detail: %s", detail)
			}
			var read Memory
			if err := json.Unmarshal(detail, &read); err != nil || bool(read.Standing) != tc.want {
				t.Fatalf("read = %+v, err = %v", read, err)
			}
		})
	}
}

func TestStandingObligationClosurePaths(t *testing.T) {
	for _, tc := range []struct {
		status   string
		accepted bool
		open     bool
	}{
		{"fulfilled", false, true},
		{"missed", false, true},
		{"cancelled", true, false},
		{"changed", true, false},
		{"impossible", true, false},
		{"resolved", true, false},
		{"active", true, true},
		{"partial", true, true},
		{"paused", true, true},
		{"resumed", true, true},
	} {
		t.Run(tc.status, func(t *testing.T) {
			k := Known{
				Names: []KnownName{{ID: "N1", Name: "Mina"}},
				Memories: []KnownMemory{{ID: "M1", Turn: 1, Memory: Memory{
					Kind: "fact", Mode: "의무", About: "N1", Standing: true, Body: "Use this convention for every migration",
				}}},
			}
			carrier := Memory{ID: "m1", Kind: "event", Body: "The team updated the procedure"}
			out, notes := Fold(Output{
				Memories: []Memory{carrier},
				Closed:   []Closed{{Ref: "M1", Status: tc.status}},
			}, k)
			if tc.accepted {
				if len(notes) != 0 || len(out.Memories[0].Effects) != 1 {
					t.Fatalf("folded = %+v, notes = %v", out.Memories, notes)
				}
			} else if len(out.Memories[0].Effects) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "standing obligation M1") {
				t.Fatalf("folded = %+v, notes = %v", out.Memories, notes)
			}
			carrier.Effects = []Effect{{About: "M1", Status: tc.status}}
			for _, path := range []struct {
				name  string
				event Memory
			}{{"closed", out.Memories[0]}, {"direct", carrier}} {
				t.Run(path.name, func(t *testing.T) {
					snapshot := k
					snapshot.Memories = append(snapshot.Memories, KnownMemory{ID: "M2", Turn: 2, Memory: path.event})
					got, exists := StatusEffects(snapshot)["M1"]
					if exists != tc.accepted || (exists && got != (StatusEffect{Status: tc.status, Ref: "M2.1"})) {
						t.Fatalf("effective status = %+v, exists = %v", got, exists)
					}
					if current := CurrentFacts(snapshot); (len(current) == 1) != tc.open {
						t.Fatalf("current = %+v, want open = %v", current, tc.open)
					}
					sel, _ := SelectWithin(snapshot, "Mina asked about the migration", nil, 0)
					render := RenderKnown(sel, Superseded(snapshot))
					if sel.Open["M1"] != tc.open || strings.Contains(render, "\nOPEN (") != tc.open || !strings.Contains(render, "standing yes") {
						t.Fatalf("want open = %v, got:\n%s", tc.open, render)
					}
					if len(sel.Effects) != 0 && !tc.accepted {
						t.Fatalf("rejected standalone effect: %+v", sel.Effects)
					}
				})
			}
		})
	}
}

func TestStandingClosureSameTurnWithoutCarrier(t *testing.T) {
	out, notes := Fold(Output{
		Memories: []Memory{{ID: "m1", Kind: "fact", Mode: "의무", Standing: true, Body: "Report daily"}},
		Closed: []Closed{
			{Ref: "m1", Status: "missed", How: "One report was late"},
			{Ref: "m1", Status: "resolved", How: "The reporting period ended"},
		},
	}, Known{})
	if len(notes) != 1 || !strings.Contains(notes[0], `ignored "missed" for standing obligation m1`) {
		t.Fatalf("notes = %v", notes)
	}
	if len(out.Memories) != 2 || out.Memories[1].Body != "The reporting period ended" ||
		len(out.Memories[1].Effects) != 1 || out.Memories[1].Effects[0].Status != "resolved" {
		t.Fatalf("folded = %+v", out.Memories)
	}
}

func TestStandingStatusHistoryAndOriginalRefs(t *testing.T) {
	k := Known{Names: []KnownName{{ID: "N1", Name: "Mina"}}, Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", Mode: "의무", About: "N1", Standing: true, Body: "Daily migration checks"}},
		{ID: "M2", Turn: 1, Memory: Memory{Kind: "fact", Mode: "의무", About: "N1", Body: "Whenever convenient, return this particular key"}},
		{ID: "M3", Turn: 3, Memory: Memory{Kind: "event", Body: "The audit recorded one successful run", Effects: []Effect{
			{About: "M1", Status: "fulfilled"},
			{About: "M1", Status: "missed", Slot: "reports", Value: "one"},
			{About: "M2", Status: "resumed"},
		}}},
		{ID: "M4", Turn: 2, Memory: Memory{Kind: "event", Body: "Policy repealed and key returned", Effects: []Effect{
			{About: "M1", Status: "cancelled"},
			{About: "M2", Status: "fulfilled"},
		}}},
	}}
	if status := StatusEffects(k); status["M1"] != (StatusEffect{Status: "cancelled", Ref: "M4.1"}) ||
		status["M2"] != (StatusEffect{Status: "resumed", Ref: "M3.3"}) {
		t.Fatalf("effective statuses = %+v", status)
	}
	current := CurrentFacts(k)
	if len(current) != 1 || current[0].ID != "M2" {
		t.Fatalf("current = %+v", current)
	}
	for _, text := range []string{"Mina discussed migration", "Mina discussed migration after the audit"} {
		sel, _ := SelectWithin(k, text, nil, 0)
		render := RenderKnown(sel, Superseded(k))
		if sel.Open["M1"] || !sel.Open["M2"] || strings.Contains(render, "[M3.1]") || strings.Contains(render, "status missed") {
			t.Fatalf("lifecycle mismatch for %q:\n%s", text, render)
		}
		if !strings.Contains(render, "[M3.2]") || !strings.Contains(render, "[M3.3]") || !strings.Contains(render, "status cancelled") ||
			!strings.Contains(render, "status resumed") || !strings.Contains(render, "[M4.2]") {
			t.Fatalf("value or valid status lost for %q:\n%s", text, render)
		}
	}
	if got := k.Memories[2].Effects[1].Status; got != "missed" {
		t.Fatalf("render changed the stored effect: %q", got)
	}
}

func TestStandingDirectEffectDoesNotReplaceObligation(t *testing.T) {
	rule := KnownMemory{ID: "M1", Turn: 1, Memory: Memory{
		Kind: "fact", Mode: "의무", Standing: true, Body: "Log every inspection",
	}}
	out, notes := Parse(`{"memories":[{"id":"m2","kind":"event","body":"Inspection logged","effects":[{"about":"M1","status":"fulfilled","was":"M1"},{"about":"M1","slot":"money","before":"10","value":"5","status":"missed"}]}]}`)
	if len(notes) != 0 || len(out.Memories) != 1 {
		t.Fatalf("parse: %+v, notes %v", out, notes)
	}
	event := KnownMemory{ID: "M2", Turn: 2, Memory: out.Memories[0]}
	k := Known{Memories: []KnownMemory{rule, event}}
	sup := Superseded(k)
	if current := CurrentFacts(k); sup["M1"] || len(current) != 1 || current[0].ID != "M1" {
		t.Fatalf("superseded %v, current %+v", sup, current)
	}
	sel, _ := SelectWithin(k, "inspection", nil, 0)
	if rendered := RenderKnown(sel, sup); !sel.Open["M1"] || !strings.HasPrefix(rendered, "OPEN (") {
		t.Fatalf("standing obligation missing from OPEN:\n%s", rendered)
	}
	for _, tc := range []struct {
		name string
		sel  Selection
	}{
		{"whole", Selection{Memories: k.Memories}},
		{"standalone", Selection{Standing: StandingTargets(k), Effects: []KnownEffect{
			{Ref: "M2.1", Effect: event.Effects[0]}, {Ref: "M2.2", Effect: event.Effects[1]},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rendered := RenderKnown(tc.sel, sup)
			if strings.Contains(rendered, "fulfilled") || strings.Contains(rendered, "missed") ||
				strings.Contains(rendered, "[M2.1]") || !strings.Contains(rendered, `[M2.2] effect M1 "money": 10 -> 5`) {
				t.Fatalf("rendered:\n%s", rendered)
			}
		})
	}
	folded, notes := Fold(out, Known{Memories: []KnownMemory{rule}})
	effects := folded.Memories[0].Effects
	if len(notes) != 2 || !strings.Contains(notes[0], `ignored "fulfilled" for standing obligation M1`) ||
		len(effects) != 2 || effects[0].Status != "" || len(effects[0].Was) != 0 ||
		effects[1].Status != "" || effects[1].Before != "10" || effects[1].Value != "5" {
		t.Fatalf("folded %+v, notes %v", effects, notes)
	}
	if e := event.Effects[0]; e.Status != "fulfilled" || !slices.Equal(e.Was, Refs{"M1"}) {
		t.Fatalf("fold changed caller's effect: %+v", e)
	}
	for _, tc := range []struct {
		name   string
		effect Effect
	}{
		{"unrelated was", Effect{About: "M1", Status: "fulfilled", Was: Refs{"M1", "M8"}}},
		{"value change", Effect{About: "M1", Status: "fulfilled", Value: "5", Was: Refs{"M1"}}},
		{"valid status", Effect{About: "M1", Status: "cancelled", Was: Refs{"M1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := Known{Memories: []KnownMemory{rule, {ID: "M2", Memory: Memory{Kind: "event", Effects: []Effect{tc.effect}}}}}
			sup := Superseded(snapshot)
			if tc.name == "unrelated was" {
				if sup["M1"] || !sup["M8"] {
					t.Fatalf("superseded %v", sup)
				}
			} else if !sup["M1"] {
				t.Fatalf("valid replacement lost: %v", sup)
			}
			folded, _ := Fold(Output{Memories: []Memory{snapshot.Memories[1].Memory}}, snapshot)
			want := tc.effect.Was
			if tc.name == "unrelated was" {
				want = Refs{"M8"}
			}
			if got := folded.Memories[0].Effects[0].Was; !slices.Equal(got, want) {
				t.Fatalf("folded was = %v, want %v", got, want)
			}
		})
	}
}

func TestStanding19FoldedEffectVisibility(t *testing.T) {
	k := Known{Memories: []KnownMemory{{ID: "M1", Turn: 1, Memory: Memory{
		Kind: "fact", Mode: "의무", Standing: true, Body: "Keep a checklist for every inspection",
	}}}}
	folded, notes := Fold(Output{Memories: []Memory{{
		ID: "m2", Kind: "event", Body: "Inspection logged", Effects: []Effect{
			{About: "M1", Status: "fulfilled"},
			{About: "M1", Slot: "보상", Before: "10", Value: "5", Status: "fulfilled"},
		},
	}}}, k)
	event := KnownMemory{ID: "M2", Turn: 2, Memory: folded.Memories[0]}
	if len(event.Effects) != 2 || event.Effects[0].About != "M1" ||
		event.Effects[0].Status != "" || hasEffectValueChange(event.Effects[0]) {
		t.Fatalf("fold did not preserve the empty slot: %+v, notes %v", event.Effects, notes)
	}
	k.Memories = append(k.Memories, event)
	sup := Superseded(k)
	for _, tc := range []struct {
		name string
		sel  Selection
	}{
		{"whole", Select(k, "Inspection logged", nil)},
		{"standalone selection", Select(k, "checklist", nil)},
		{"standalone rendering", Selection{Standing: StandingTargets(k), Effects: []KnownEffect{
			{Ref: "M2.1", Effect: event.Effects[0]},
			{Ref: "M2.2", Effect: event.Effects[1]},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rendered := RenderKnown(tc.sel, sup)
			if strings.Contains(rendered, "[M2]") != (tc.name == "whole") ||
				strings.Contains(rendered, "[M2.1]") || strings.Contains(rendered, "fulfilled") ||
				!strings.Contains(rendered, "[M2.2]") || !strings.Contains(rendered, `effect M1 "보상": 10 -> 5`) {
				t.Fatalf("rendered:\n%s", rendered)
			}
		})
	}
}

func TestStandingOwnOccurrenceStatusStaysOpen(t *testing.T) {
	for _, status := range []string{"fulfilled", "missed"} {
		t.Run(status, func(t *testing.T) {
			rule := Memory{ID: "m1", Kind: "fact", Mode: "의무", Standing: true, Status: status, Body: "Log every inspection"}
			out, notes := Fold(Output{Memories: []Memory{rule}}, Known{})
			if out.Memories[0].Status != "" || len(notes) != 1 ||
				!strings.Contains(notes[0], `ignored "`+status+`" for standing obligation m1`) {
				t.Fatalf("folded %+v, notes %v", out.Memories, notes)
			}
			k := Known{Memories: []KnownMemory{{ID: "M1", Turn: 1, Memory: rule}}}
			sel, _ := SelectWithin(k, "inspection", nil, 0)
			rendered := RenderKnown(sel, Superseded(k))
			if current := CurrentFacts(k); len(current) != 1 || current[0].ID != "M1" ||
				!sel.Open["M1"] || !strings.HasPrefix(rendered, "OPEN (") ||
				!strings.Contains(rendered, "standing yes") || strings.Contains(rendered, "status "+status) {
				t.Fatalf("current %+v, rendered:\n%s", current, rendered)
			}
		})
	}
}

func TestStandingFlagDoesNotPreventGoalOrQuestionClosure(t *testing.T) {
	for _, mode := range []string{"공동 목표", "질문·위험"} {
		t.Run(mode, func(t *testing.T) {
			record := KnownMemory{ID: "M1", Memory: Memory{Kind: "fact", Mode: mode, Standing: true, Body: "Finish the bridge"}}
			k := Known{Memories: []KnownMemory{record}}
			out, notes := Fold(Output{Closed: []Closed{{Ref: "M1", Status: "fulfilled", How: "Bridge finished"}}}, k)
			if len(notes) != 0 || len(out.Memories) != 1 {
				t.Fatalf("folded %+v, notes %v", out.Memories, notes)
			}
			k.Memories = append(k.Memories, KnownMemory{ID: "M2", Turn: 2, Memory: out.Memories[0]})
			rendered := RenderKnown(Selection{Memories: k.Memories}, Superseded(k))
			if len(CurrentFacts(k)) != 0 || !strings.Contains(rendered, "status fulfilled") || strings.Contains(rendered, "standing yes") {
				t.Fatalf("closure missing:\n%s", rendered)
			}
		})
	}
}

func TestStandingStatusStaysWithinObligationModes(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Memory: Memory{Kind: "fact", Mode: "경계", Standing: true}},
		{ID: "M2", Memory: Memory{Kind: "fact", Mode: "세계 규칙", Standing: true}},
		{ID: "M3", Memory: Memory{Kind: "fact", Mode: "의무", Standing: true, Status: "changed"}},
		{ID: "M4", Memory: Memory{Kind: "fact", Mode: "의무", Standing: true, Was: Refs{"M3"}}},
		{ID: "M5", Memory: Memory{Kind: "fact", Mode: "의무", Body: "Always use the east entrance"}},
		{ID: "M6", Turn: 2, Memory: Memory{Kind: "event", Effects: []Effect{
			{About: "M1", Status: "cancelled"},
			{About: "M2", Status: "changed"},
			{About: "M5", Status: "fulfilled"},
		}}},
	}}
	status := StatusEffects(k)
	if len(status) != 1 || status["M5"].Status != "fulfilled" {
		t.Fatalf("effective statuses = %+v", status)
	}
	current := CurrentFacts(k)
	if len(current) != 3 || current[0].ID != "M1" || current[1].ID != "M2" || current[2].ID != "M4" {
		t.Fatalf("current = %+v", current)
	}
	if got := CurrentFacts(Known{Memories: k.Memories[:3]}); len(got) != 3 || got[2].ID != "M3" {
		t.Fatalf("a revised obligation's own changed status should be open: %+v", got)
	}
}

func TestWaveTwoCriticPromptContracts(t *testing.T) {
	for _, must := range []string{
		`"standing":false`, "Write the shortest complete body",
		`"never", "not A but B", "hasn't yet", "no longer"`,
		"conditions, exceptions, exact values and versions",
		"what was proposed, attempted and actually done",
	} {
		if !strings.Contains(Instructions, must) {
			t.Errorf("Instructions missing %q", must)
		}
	}
	for _, must := range []string{
		`"standing":true`, "Never mark a standing obligation fulfilled or missed",
		"only when THIS TURN lifts, replaces or ends the rule itself",
		"consequential hidden truth, deception, or knowledge gap supported by THIS TURN",
		"Ordinary mistakes, self-corrections, casual observations, openly known or public traits, and mere absence",
		`Keep ordinary mistaken beliefs as views with "differs":"yes"`,
		"their own openly known trait or a public fact unless THIS TURN shows they do not know it",
		"amnesia, hidden lineage, a secret curse, or an unknown pregnancy",
		"add an entry with the same unaware and hide_from for each",
		"unaware: does not know. hide_from: must not be told.",
	} {
		if !strings.Contains(StructureRules, must) {
			t.Errorf("StructureRules missing %q", must)
		}
	}
	if got := strings.Count(Instructions, "a fact (mode 공동 목표)"); got != 1 {
		t.Errorf("shared goal instruction appears %d times", got)
	}
}
