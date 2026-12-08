package store

import (
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func calDay(y, m, d int) time.Time { return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC) }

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
	for weekday, names := range [][2]string{
		{"last Sunday", "지난 일요일"}, {"last Monday", "지난 월요일"},
		{"last Tuesday", "지난 화요일"}, {"last Wednesday", "지난 수요일"},
		{"last Thursday", "지난 목요일"}, {"last Friday", "지난 금요일"},
		{"last Saturday", "지난 토요일"},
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

// The scene day against a record's turn day gives "N일 전" / "오늘"; the
// relative time gets its calendar day on its own line.
func TestDeliverDatesLine(t *testing.T) {
	today := calDay(2023, 8, 28)
	m := memory.KnownMemory{ID: "M1", Turn: 15, Date: "date = 2023/08/20 15:19", Memory: memory.Memory{Kind: "event", Body: "리나가 왔다"}}
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.HasPrefix(got, "- (T15, 2023/08/20, 8일 전) ") {
		t.Fatalf("line %q", got)
	}
	m.Date = "clock = 2023-08-28 15:19"
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.HasPrefix(got, "- (T15, 2023/08/28, 오늘) ") {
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
	m.Time = "last week" // kept as written
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.Contains(got, "time last week") || strings.Contains(got, "time last week (") {
		t.Fatalf("ambiguous %q", got)
	}
	// a later day (a branch, a date set back) shows no count
	m.Date, m.Time = "date = 2023/09/01 15:19", ""
	if got := deliveryLineOn(today, m, nil, "", nil); !strings.HasPrefix(got, "- (T15, 2023/09/01 15:19) ") {
		t.Fatalf("later %q", got)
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
