package store

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestDateAnchorReturnsFromFlashback(t *testing.T) {
	for _, header := range []string{"Present", "현재", "Now", "Back to present", "현실", "현재 시점"} {
		t.Run(header, func(t *testing.T) {
			src := memory.Source{Members: []memory.SourceMember{{Data: "[2028-03-08]\n[Flashback]\n[2019-01-01]\n[" + header + "]\n[2028-03-09]"}}}
			if got := ExtractBodyAnchorDate(src); got != "2028-03-09" {
				t.Fatalf("date %q", got)
			}
		})
	}
}

func TestDateAnchor(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"mixed", "today = 2028/03/08\n\"2019/01/01\"\n「2019/01/01」\n'2020-05-01'\n『2018-02-02』\n‘2017-03-03’", "2028/03/08"},
		{"fenced", "[2028-03-08]\n```log\n[2019-01-01 00:00:00]\n```\n~~~json\n2029-02-14\n~~~", "2028-03-08"},
		{"open fence", "today = 2028/03/08\n```\n2020-01-01", "2028/03/08"},
		{"system", "[2019-01-01 00:00:00] ERROR\nINFO 2020-08-01\n[system] 2021-05-05", ""},
		{"scores", "8/10\n점수 9/10\n(OOC: rating 8/10 morning)\n(OOC: 강도 9/10 아침)", ""},
		{"korean", "2028년 3월 8일", "2028/03/08"},
		{"korean label", "오늘은 1423년 5월 16일이다", "1423/05/16"},
		{"legacy explicit present", "1423/05/14 과거 이야기\n현재 1423/05/15 13:00", "1423/05/15 13:00"},
		{"legacy fallback", "달력에는 1423년 5월 20일이라고 적혀 있다.", "1423/05/20"},
		{"ooc full", "(OOC: 2028/03/08 09:00)", "2028/03/08 09:00"},
		{"ooc partial", "today = 2028/03/08\n(OOC: 4/24 아침부터)", "2028/04/24"},
		{"ooc transition and score", "today = 2028/03/08\n(OOC: 4/24 아침부터, 점수 9/10)", "2028/04/24"},
		{"ooc year rollover", "[2028/12/31]\n(OOC: 1/1 아침부터)", "2029/01/01"},
		{"aside", "[2028/03/08]\n[Flashback]\n[2019/01/01]\n\nHe recalls 2018/01/01.", "2028/03/08"},
		{"invalid", "[2028/02/30]", ""},
		{"quoted only", "He said “1999-08-15”; then \"2019/01/01\".", ""},
		{"escaped quote", `He said "an escaped \"quote\" from 2019/01/01".`, ""},
		{"past prose", "Looking back to 1999-08-15", ""},
		{"inline code", "today = 2028/03/08 `date: 1999-08-15`", "2028/03/08"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := memory.Source{Responses: []memory.SourceResponse{{Data: tc.text}}}
			if got := ExtractBodyAnchorDate(src); got != tc.want {
				t.Fatalf("anchor %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDateAnchorObservedDateAndReasoning(t *testing.T) {
	src := memory.Source{
		Dates:     map[string]string{"clock": "2028/03/08"},
		Responses: []memory.SourceResponse{{Data: "<think>today = 2019/01/01</think>\n(OOC: 4/24 아침부터)"}},
	}
	if got := ExtractBodyAnchorDate(src); got != "2028/04/24" {
		t.Fatalf("anchor %q", got)
	}
	if got := sourceWithBodyDate(src); got.Dates["clock"] != "2028/03/08" || len(got.Dates) != 1 {
		t.Fatalf("observed dates changed: %v", got.Dates)
	}
	src.Dates = nil
	if got := ExtractBodyAnchorDate(src); got != "" {
		t.Fatalf("a yearless date used a hidden year: %q", got)
	}
}

func TestDateAnchorStripQuotedAndFenced(t *testing.T) {
	raw := "it's fine \"old\ntext\"\n````go\n```\nsecret\n````\nstill here"
	got := StripQuotedAndFenced(raw)
	if !strings.HasPrefix(got, "it's fine") || !strings.HasSuffix(got, "still here") ||
		strings.Contains(got, "secret") || strings.Contains(got, "old") || strings.Count(got, "\n") != strings.Count(raw, "\n") {
		t.Fatalf("strip = %q", got)
	}
}
