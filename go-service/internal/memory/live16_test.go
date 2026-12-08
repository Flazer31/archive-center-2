package memory

import (
	"strings"
	"testing"
)

func TestLive16DatePrefixes(t *testing.T) {
	for _, input := range []string{"body = 2027-04-02", "date = 2027/04/02", "date: 2027/04/02", " BODY = date: 2027-04-02 "} {
		if got := StoryDateOf(input); got != "2027/04/02" {
			t.Errorf("StoryDateOf(%q) = %q", input, got)
		}
		if got, ok := ReadDate(input); !ok || strings.ContainsAny(got, "=:") {
			t.Errorf("ReadDate(%q) = %q, %v", input, got, ok)
		}
		if got := DateShown(input); strings.Contains(got, "body") || strings.Contains(got, "date") {
			t.Errorf("DateShown(%q) = %q", input, got)
		}
	}
	for _, input := range []string{"date: soon", "body = they met on 2027-04-02", "date = 2027/04/02; other = 2027/04/03"} {
		if CleanDate(input) != input || StoryDateOf(input) != "" {
			t.Errorf("interpreted prose/conflicting dates: %q", input)
		}
	}
	for _, raw := range []string{
		`{"story_date":"date: 2027/04/02","memories":[{"id":"m1","time":"body = 2027-04-02"}]}`,
		`{"story_date":"date: 2027/04/02","memories":[{"id":"m1","time":"body = 2027-04-02"},{`,
	} {
		out, _ := Parse(raw)
		if out.StoryDate != "2027/04/02" || len(out.Memories) != 1 || out.Memories[0].Time != "2027-04-02" {
			t.Fatalf("parse: %+v", out)
		}
	}
}

func TestLive16ReferenceNameExactFirst(t *testing.T) {
	names := map[string]string{"N21": "강도윤"}
	if got := ReferenceName(names, "n21"); got != "강도윤" {
		t.Fatal(got)
	}
	names["n21"] = "temporary person"
	if got := ReferenceName(names, "n21"); got != "temporary person" {
		t.Fatal(got)
	}
	for _, id := range []string{"nobody", "m1.2", "n", "n-1", "n21x"} {
		if PersistentCase(id) != id {
			t.Fatal("changed non-ID", id)
		}
	}
}

func TestLive16FreeTextTimeAndLegacyDoc(t *testing.T) {
	for _, input := range []string{"alarm = sunset", "time = sunset", "date = tomorrow", "alarm = sunset; date = 2027/04/02"} {
		if got := DateShown(input); got != input {
			t.Errorf("DateShown(%q) = %q", input, got)
		}
		if got := CleanDate(input); got != input {
			t.Errorf("CleanDate(%q) = %q", input, got)
		}
		doc := DocText(KnownMemory{Memory: Memory{Time: input}}, nil)
		if !strings.Contains(doc, input) {
			t.Fatal(doc)
		}
	}
	doc := DocText(KnownMemory{Memory: Memory{Time: "body = 2027-04-02"}}, nil)
	if strings.Contains(doc, "body =") || !strings.Contains(doc, "time 2027-04-02") {
		t.Fatal(doc)
	}
}
