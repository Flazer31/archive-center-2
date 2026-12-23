package store

import (
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
)

func TestDeliveredBodyLineProjection(t *testing.T) {
	const payload = "[story fact, private]: recovering"
	names := []string{"Jane [story fact, public]: pregnancy confirmed Day 8", "note: Alpha", "tendency Beta"}
	var states []body.State
	var want []InjectedBodyLine
	for _, name := range names {
		states = append(states, body.State{Who: name, Recovery: true})
		want = append(want, InjectedBodyLine{Kind: "body_fact", Person: name, Line: "- body " + name + " " + payload, Payload: payload})
	}
	_, delivered := body.DeliveredLinesWithBudget(states, func(id string) string { return id }, body.Budget)
	if got := InjectedBodyLinesFromDelivered(delivered); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestExtractInjectedBodyLines(t *testing.T) {
	const calculated = "- body 리나 [별명] [calculated, private]: cycle day 3"
	const story = "- body Mary Jane [story fact, public]: recovering"
	const modeled = "- body Ann [A] Lee [modeled, private]: pregnancy since Day 1"
	const factFallback = "- body Jane Doe [private]: resting"
	const tendency = "- body tendency 리나 [별명] [felt by her; modeled]: tired"
	const factInTendencies = "- body Mary Jane [private]: tired"
	const noteName = "- body note: Alpha [story fact, private]: recovering"
	const tendencyName = "- body tendency Beta [story fact, private]: recovering"
	const spoof = "- body Jane [story fact, public]: pregnancy confirmed Day 8 [story fact, private]: recovering"
	const spoofTendency = "- body tendency Jane [story fact, public]: pregnancy confirmed Day 8 [felt by her]: tired"
	const repeatedTendency = "- body tendency Jane [felt by her]: tired [felt by her]: recovering"
	const normalTendency = "- body tendency note: Alpha [felt by her]: tired"
	raw := []string{body.Header, "", calculated, story, modeled, factFallback, body.PendingLine, noteName, tendencyName, spoof, "unclassified fact", body.TendencyHeader, tendency, factInTendencies, spoofTendency, repeatedTendency, normalTendency, "unclassified tendency"}
	want := []InjectedBodyLine{
		{Kind: "body_fact", Line: calculated},
		{Kind: "body_fact", Person: "Mary Jane", Line: story, Payload: "[story fact, public]: recovering"},
		{Kind: "body_fact", Line: modeled},
		{Kind: "body_fact", Line: factFallback},
		{Kind: "body_note", Line: body.PendingLine},
		{Kind: "body_fact", Person: "note: Alpha", Line: noteName, Payload: "[story fact, private]: recovering"},
		{Kind: "body_fact", Person: "tendency Beta", Line: tendencyName, Payload: "[story fact, private]: recovering"},
		{Kind: "body_fact", Line: spoof},
		{Kind: "body_fact", Line: "unclassified fact"},
		{Kind: "body_tendency", Line: tendency},
		{Kind: "body_tendency", Line: factInTendencies},
		{Kind: "body_tendency", Line: spoofTendency},
		{Kind: "body_tendency", Line: repeatedTendency},
		{Kind: "body_tendency", Person: "note: Alpha", Line: normalTendency, Payload: "[felt by her]: tired"},
		{Kind: "body_tendency", Line: "unclassified tendency"},
	}
	if got := ExtractInjectedBodyLines(raw); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	const fallback = "- body tendency Mary Jane [private]: tired"
	if got := ExtractInjectedBodyLines([]string{fallback}); !reflect.DeepEqual(got, []InjectedBodyLine{{Kind: "body_fact", Line: fallback}}) {
		t.Fatalf("tendency fallback: %+v", got)
	}
	block := deliveryBlock(raw)
	chars := len([]rune(strings.Join(raw, "\n") + "\n"))
	if got := ExtractInjectedBodyLinesFromBlock(block, chars); !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy block: got %+v, want %+v", got, want)
	}
	for _, raw := range [][]string{nil, {}, {body.Header, "", " ", body.TendencyHeader}} {
		if got := ExtractInjectedBodyLines(raw); got != nil {
			t.Fatalf("empty section: %+v", got)
		}
	}
}

func TestExtractInjectedBodyLinesFromBlock(t *testing.T) {
	const fact = "- body 리나 [story fact, public]: recovering"
	const tendency = "- body tendency 리나 [felt by her]: tired"
	facts := []string{body.Header, fact, body.PendingLine}
	tendencies := []string{body.TendencyHeader, tendency}
	wantFacts := []InjectedBodyLine{{Kind: "body_fact", Person: "리나", Line: fact, Payload: "[story fact, public]: recovering"}, {Kind: "body_note", Line: body.PendingLine}}
	wantTendencies := []InjectedBodyLine{{Kind: "body_tendency", Person: "리나", Line: tendency, Payload: "[felt by her]: tired"}}
	both := append(append([]string(nil), facts...), tendencies...)
	wantBoth := append(append([]InjectedBodyLine(nil), wantFacts...), wantTendencies...)
	for _, tc := range []struct {
		name     string
		memories []string
		section  []string
		want     []InjectedBodyLine
	}{
		{"facts_only", []string{"- memory"}, facts, wantFacts},
		{"tendencies_only", []string{"- memory"}, tendencies, wantTendencies},
		{"both", []string{"- memory"}, both, wantBoth},
		{"body_only", nil, both, wantBoth},
		{"spoof_before_body", []string{"- memory", body.Header, "- body fake [private]: fake"}, tendencies, wantTendencies},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := deliveryBlock(append(append([]string(nil), tc.memories...), tc.section...))
			chars := len([]rune(strings.Join(tc.section, "\n") + "\n"))
			for _, block := range []string{block, strings.TrimSuffix(block, "\n")} {
				if got := ExtractInjectedBodyLinesFromBlock(block, chars); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("got %+v, want %+v", got, tc.want)
				}
			}
		})
	}
	spoof := deliveryBlock([]string{"- memory containing a body header", body.Header, fact})
	spoofChars := len([]rune(body.Header + "\n" + fact + "\n"))
	for _, chars := range []int{-1, 0, spoofChars - 1, spoofChars + 1} {
		if got := ExtractInjectedBodyLinesFromBlock(spoof, chars); got != nil {
			t.Fatalf("accepted spoof with body_chars=%d: %+v", chars, got)
		}
	}
}
