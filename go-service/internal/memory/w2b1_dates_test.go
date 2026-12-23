package memory

import (
	"slices"
	"testing"
)

// C-DATE / M-65: whole dates, numeric and Korean mixed, in source order;
// a day that does not exist is none.
func TestW2B1StoryDatesMixed(t *testing.T) {
	got := StoryDates("1423년 5월 15일 그리고 2026/03/01, 2026/02/30, 2026.3.2 09:30 다음 2024년 2월 29일")
	want := []string{"1423/05/15", "2026/03/01", "2026/03/02 09:30", "2024/02/29"}
	if !slices.Equal(got, want) {
		t.Fatalf("StoryDates: %q, want %q", got, want)
	}
	if got := StoryDates("점수 8/10, 2025년 2월 29일"); len(got) != 0 {
		t.Fatalf("no whole date: %q", got)
	}
}

// M-40 / M-65: dates without a year, numeric and Korean mixed, in source
// order; a score, a ratio or a counter is no month and day.
func TestW2B1MonthDays(t *testing.T) {
	type md struct {
		m, d   int
		korean bool
	}
	read := func(text string) []md {
		var out []md
		for _, x := range MonthDays(text) {
			if text[x.Start:x.End] == "" {
				t.Fatalf("%q: empty span %+v", text, x)
			}
			out = append(out, md{x.Month, x.Day, x.Korean})
		}
		return out
	}
	for _, tc := range []struct {
		text string
		want []md
	}{
		{"4/24 그리고 5월 3일", []md{{4, 24, false}, {5, 3, true}}},
		{"5월 3일, 4/24", []md{{5, 3, true}, {4, 24, false}}},
		{"8/10 14:00 출발", []md{{8, 10, false}}},
		{"2/29", []md{{2, 29, false}}},
		{"점수 8/10", nil},
		{"[점수 8/10]", nil},
		{"평점: 8/10", nil},
		{"rating: 8/10", nil},
		{"8/10점", nil},
		{"8/10 정도", nil},
		{"진행도 3/5", nil},
		{"1/2/3", nil},
		{"10.4/24", nil},
		{"4/24-25", nil},
		{"2/30", nil},
		{"13/1", nil},
		{"2026/04/24", nil},
		{"2026년 4월 24일", nil},
		{"2026/04/24 그리고 5/1", []md{{5, 1, false}}},
	} {
		if got := read(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("MonthDays(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestW2B1ScoreLike(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		want          bool
	}{
		{"[점수 ", "]", true},
		{"score: ", "", true},
		{"", "점", true},
		{"", " out of", true},
		{"", " 14:00", false},
		{"날짜: ", "", false},
		{"update ", "", false},
		{"", "", false},
	} {
		if got := ScoreLike(tc.before, tc.after); got != tc.want {
			t.Errorf("ScoreLike(%q, %q) = %t, want %t", tc.before, tc.after, got, tc.want)
		}
	}
}

// M-41: the one scene clock; variables naming different days give none.
func TestW2B1SceneClock(t *testing.T) {
	if _, ok := SceneClock(DateText(map[string]string{"a": "2026/03/01", "b": "2026/04/01"})); ok {
		t.Fatal("conflicting date variables gave a day")
	}
	day, ok := SceneClock(DateText(map[string]string{"a": "2026/03/15", "b": "2026/03/15 08:00", "c": "Day 3"}))
	if !ok || day.Format("2006/01/02") != "2026/03/15" {
		t.Fatalf("one day: %v %t", day, ok)
	}
	if day, ok := SceneClock("2026/02/30"); ok {
		t.Fatalf("a day that does not exist: %v", day)
	}
}
