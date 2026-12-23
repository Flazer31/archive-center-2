package store

import (
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func calDay(y, m, d int) time.Time { return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC) }

func TestWave2B2SharedClockScoreOOC(t *testing.T) {
	base := calDay(2024, 5, 1)
	for _, text := range []string{"[8/10]", "[점수 8/10]", "환상서점에서 기다린다"} {
		members := []memory.SourceMember{{Data: text}}
		if !pendingUserDay(members, base).IsZero() || hasUserDateTransitionCue(members) {
			t.Fatalf("false date transition %q", text)
		}
	}
	for _, text := range []string{"(OOC: 다음날 아침부터 시작)", "환상서점에서 기다린다 (OOC: 다음날 아침부터 시작)"} {
		if !hasUserDateTransitionCue([]memory.SourceMember{{Data: text}}) {
			t.Fatalf("OOC transition missed: %q", text)
		}
	}
	if _, ok := pendingVariableDay(map[string]string{"a": "2024/05/01", "b": "2024/05/02"}); ok {
		t.Fatal("conflicting date variables selected a clock")
	}
}

// A plain relative day is read against the turn's own day; a time that
// names no one day is left as written (nothing guessed).
func TestDeliverDatesRelativeDay(t *testing.T) {
	base := calDay(2023, 7, 6)
	for text, want := range map[string]string{
		"yesterday": "2023/07/05", "Yesterday.": "2023/07/05", "어제": "2023/07/05",
		"그저께": "2023/07/04", "the day before yesterday": "2023/07/04", "내일": "2023/07/07",
		"3일 전": "2023/07/03", "3 days ago": "2023/07/03", "2주 전": "2023/06/22",
		"a week ago": "2023/06/29", "in 2 days": "2023/07/08", "10일 후": "2023/07/16",
		"last Friday": "2023/06/30", "지난 금요일": "2023/06/30",
		"last month": "2023/06", "지난달": "2023/06",
	} {
		got, ok := memory.RelativeDay(text, base)
		if !ok || memory.DayText(got) != want {
			t.Fatalf("%q: %v %v, want %s", text, memory.DayText(got), ok, want)
		}
	}
	for _, text := range []string{"", "last week", "recently", "며칠 전", "지난주", "0일 전", "99999 days ago", "그날 밤", "2023/07/05"} {
		if got, ok := memory.RelativeDay(text, base); ok {
			t.Fatalf("%q read as %s", text, memory.DayText(got))
		}
	}
	if _, ok := memory.RelativeDay("yesterday", time.Time{}); ok {
		t.Fatal("no base day, no reading")
	}
}

func TestDeliverDatesPreviousWeekdayAndMonth(t *testing.T) {
	for weekday, names := range [][]string{
		{"last Sunday", "지난 일요일", "last sun"}, {"last Monday", "지난 월요일", "last mon"},
		{"last Tuesday", "지난 화요일", "last tue", "last Tues"}, {"last Wednesday", "지난 수요일", "last wed"},
		{"last Thursday", "지난 목요일", "last thu", "last thur", "last thurs"}, {"last Friday", "지난 금요일", "last fri"},
		{"last Saturday", "지난 토요일", "last sat"},
	} {
		for offset := 0; offset < 7; offset++ {
			base := calDay(2023, 7, 2+offset)
			for _, text := range names {
				got, ok := memory.RelativeDay(text, base)
				days := int(base.Sub(got).Hours() / 24)
				if !ok || days < 1 || days > 7 || got.Weekday() != time.Weekday(weekday) {
					t.Fatalf("%q from %s: %v (%d days)", text, memory.DayText(base), got, days)
				}
			}
		}
	}
	for _, base := range []time.Time{calDay(2023, 3, 31), calDay(2024, 3, 31), calDay(2023, 1, 31)} {
		for _, text := range []string{"last month", "지난달"} {
			got, ok := memory.RelativeDay(text, base)
			want := time.Date(base.Year(), base.Month()-1, 1, 0, 0, 0, 0, time.UTC).Format("2006/01")
			if !ok || memory.DayText(got) != want {
				t.Fatalf("%q from %v: %s, want %s", text, base, memory.DayText(got), want)
			}
		}
	}
}

func TestDeliverDatesRelativeMonthAndYear(t *testing.T) {
	for _, tc := range []struct {
		base time.Time
		want string
		text []string
	}{
		{calDay(2023, 1, 31), "2022/12", []string{"last month", "A month ago.", "지난달", "지난 달", "저번 달", "한 달 전", "1 month ago", "1개월전", "1 달 전"}},
		{calDay(2023, 1, 31), "2023/01", []string{"this month", "이번 달", "이번달"}},
		{calDay(2023, 12, 31), "2024/01", []string{"next month", "다음 달", "다음달", "in 1 month", "1개월 후", "1달후"}},
		{calDay(2024, 1, 31), "2024/02", []string{"next month"}},
		{calDay(2023, 1, 31), "2013/01", []string{"120 months ago", "120개월 전"}},
		{calDay(2023, 1, 31), "2033/01", []string{"in 120 months", "120달 후"}},
		{calDay(2024, 2, 29), "2023", []string{"last year", "a year ago", "작년", "지난해", "지난 해", "일 년 전", "1 year ago", "1년전"}},
		{calDay(2024, 2, 29), "2024", []string{"this year", "올해"}},
		{calDay(2024, 2, 29), "2025", []string{"next year", "내년", "내년도", "in 1 year", "1 년 후"}},
		{calDay(2024, 2, 29), "1924", []string{"100 years ago", "100년 전"}},
		{calDay(2024, 2, 29), "2124", []string{"in 100 years", "100년후"}},
	} {
		for _, text := range tc.text {
			got, ok := memory.RelativeDay(text, tc.base)
			if !ok || memory.DayText(got) != tc.want {
				t.Errorf("%q from %v: got %s (%t), want %s", text, tc.base, memory.DayText(got), ok, tc.want)
			}
		}
	}
	base := calDay(2023, 1, 31)
	for _, text := range []string{"next Friday", "다음 금요일", "0 years ago", "101년후", "in 101 years", "0001년 전", "in 0 months", "121 months ago", "121달 전", "in 0001 month", "several months ago", "last year at the gate"} {
		if got, ok := memory.RelativeDay(text, base); ok {
			t.Errorf("%q read as %s", text, memory.DayText(got))
		}
	}
}

// The scene day against a record's turn day gives "N일 전" / "오늘"; the
// relative time gets its calendar day on its own line.
func TestDeliverDatesLine(t *testing.T) {
	today := calDay(2023, 8, 28)
	m := memory.KnownMemory{ID: "M1", Turn: 15, Date: "date = 2023/08/20 15:19", Memory: memory.Memory{Kind: "event", Body: "리나가 왔다"}}
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.HasPrefix(got, "- (T15, 2023/08/20 15:19, 8일 전) ") {
		t.Fatalf("line %q", got)
	}
	m.Date = "clock = 2023-08-28 15:19"
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.HasPrefix(got, "- (T15, 2023/08/28 15:19, 오늘) ") {
		t.Fatalf("same day %q", got)
	}
	m.Date, m.Time = "date = 2023/07/06", "yesterday"
	got := deliveryLineOn(today, m, nil, "", nil)
	if !strings.HasPrefix(got, "- (T15, 2023/07/06, 53일 전) ") || !strings.Contains(got, "time yesterday (2023/07/05)") {
		t.Fatalf("relative %q", got)
	}
	for text, want := range map[string]string{"last Friday": "2023/06/30", "지난 금요일": "2023/06/30", "last month": "2023/06", "지난달": "2023/06"} {
		m.Time = text
		if got := deliveryLineOn(today, m, nil, "", nil); !strings.Contains(got, "time "+text+" ("+want+")") {
			t.Fatalf("relative %q: %q", text, got)
		}
	}
	// a later day (a branch, a date set back) shows no count
	m.Date, m.Time = "date = 2023/09/01 15:19", ""
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.HasPrefix(got, "- (T15, 2023/09/01 15:19) ") {
		t.Fatalf("later %q", got)
	}
}

func TestDeliverDatesRelativeWeekAnchor(t *testing.T) {
	for _, tc := range []struct {
		texts  []string
		en, ko string
	}{
		{[]string{"last week", "the previous week", "지난주", "지난 주", "Last Week."}, "week before 2023/07/06", "2023/07/06 이전 주"},
		{[]string{"last weekend", "this past weekend", "지난 주말"}, "weekend before 2023/07/06", "2023/07/06 이전 주말"},
		{[]string{"next week", "the following week", "다음주", "다음 주"}, "week after 2023/07/06", "2023/07/06 다음 주"},
		{[]string{"next weekend", "다음 주말"}, "weekend after 2023/07/06", "2023/07/06 다음 주말"},
	} {
		for _, phrase := range tc.texts {
			m := memory.KnownMemory{Turn: 15, Date: "date = 2023/07/06", Memory: memory.Memory{Kind: "event", Body: "Rain fell", Time: phrase}}
			english, hangul := englishDelivery("Inspect", []renderedRecord{{memory: &m}}, nil, nil, Delivery{}, nil)
			wantEnglish := phrase[0] < 128
			if english != wantEnglish || hangul == wantEnglish {
				t.Fatalf("locale for %q: English %t, Hangul %t", phrase, english, hangul)
			}
			for _, locale := range []bool{false, english} {
				anchor := tc.ko
				if locale {
					anchor = tc.en
				}
				got := deliveryLineOn(calDay(2023, 8, 28), m, nil, "", nil, locale)
				if !strings.HasSuffix(got, "time "+phrase+" ("+anchor+")") {
					t.Fatalf("relative week %q: %q", phrase, got)
				}
			}
			if m.Time != phrase {
				t.Fatal("stored time changed")
			}
		}
	}
	for _, tc := range []struct{ date, text string }{
		{"2023/07/06", "this week"}, {"2023/07/06", "last week at the gate"},
		{"2023/07/06", "last summer"}, {"2023/07/06", "recently"},
		{"", "last week"}, {"Day 4", "next weekend"},
	} {
		m := memory.KnownMemory{Turn: 15, Date: tc.date, Memory: memory.Memory{Kind: "event", Body: "Rain fell", Time: tc.text}}
		if got := deliveryLineOn(time.Time{}, m, nil, "", nil, true); !strings.HasSuffix(got, "time "+tc.text) {
			t.Fatalf("unexpected anchor for %q on %q: %q", tc.text, tc.date, got)
		}
	}
}

func TestDeliverDatesLineAcrossKinds(t *testing.T) {
	for _, kind := range []string{"event", "fact", "view"} {
		for text, want := range map[string]string{"last year": "2022", "다음 달": "2023/06", "yesterday": "2023/05/24"} {
			m := memory.KnownMemory{ID: "M1", Turn: 1, Date: "date = 2023/05/25", Memory: memory.Memory{Kind: kind, Body: "A parcel arrived", Time: text}}
			got := deliveryLineOn(calDay(2024, 8, 28), m, nil, "", nil)
			if !strings.Contains(got, "time "+text+" ("+want+")") {
				t.Errorf("%s time %q rendered as %q", kind, text, got)
			}
		}
	}
}

// Lines without a turn day, or without a scene day, are byte for byte the
// lines before (fixtures of other tests assert them whole).
func TestDeliverDatesUndatedUnchanged(t *testing.T) {
	today := calDay(2023, 8, 28)
	m := memory.KnownMemory{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Body: "리나가 왔다", Time: "yesterday"}}
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.HasPrefix(got, "- (T1) ") || strings.Contains(got, "(2023") {
		t.Fatalf("undated %q", got)
	}
	if deliveryLineOn(today, m, nil, "", nil) != deliveryLine(m, nil, "", nil) {
		t.Fatal("undated line changed")
	}
	for _, date := range []string{"Day 3", "clock = 1423/05/15; date = 1423/05/16"} {
		m.Date = date
		if deliveryLineOn(today, m, nil, "", nil) != deliveryLine(m, nil, "", nil) {
			t.Fatalf("%q line changed", date)
		}
	}
	// no scene day: the count is not shown, the relative time still reads
	m.Date = "date = 2023/07/06 15:19"
	if got := deliveryLineOn(time.Time{}, m, nil, "", nil); !strings.HasPrefix(got, "- (T1, 2023/07/06 15:19) ") || !strings.Contains(got, "time yesterday (2023/07/05)") {
		t.Fatalf("no scene day %q", got)
	}
}

// The scene day is the latest turn date of the chat's own scope; an attached
// past chat's dates and a record's own time never set it.
func TestDeliverDatesSceneDay(t *testing.T) {
	turn := func(past bool, dates map[string]string) memory.ScopedTurn {
		return memory.ScopedTurn{Past: past, Source: memory.Source{Dates: dates}}
	}
	scope := []memory.ScopedTurn{
		turn(true, map[string]string{"date": "2030/01/01"}),
		turn(false, map[string]string{"date": "2023/08/20"}),
		turn(false, nil),
		turn(false, map[string]string{"date": "2023/08/28"}),
	}
	k := memory.Known{Memories: []memory.KnownMemory{
		{ID: "M1", Turn: 1, Date: "date = 2030/01/01"},
		{ID: "M2", Turn: 3, Date: "date = 2023/08/25", Memory: memory.Memory{Time: "tomorrow"}},
	}}
	if got := sceneDay(scope, 1, k); !got.Equal(calDay(2023, 8, 28)) {
		t.Fatalf("scene day %v", got)
	}
	// the input turn has no date: a later recorded (carried) turn date wins
	scope[3].Source.Dates = nil
	if got := sceneDay(scope, 1, k); !got.Equal(calDay(2023, 8, 25)) {
		t.Fatalf("carried %v", got)
	}
	// only the attached past is dated: no scene day
	if got := sceneDay(scope[:1], 1, memory.Known{Memories: k.Memories[:1]}); !got.IsZero() {
		t.Fatalf("past chat %v", got)
	}
}
