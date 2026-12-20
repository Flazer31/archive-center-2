package memory

import (
	"testing"
	"time"
)

func TestRelative111Exact(t *testing.T) {
	base := time.Date(2023, time.March, 15, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		want, start, end string
		texts            []string
	}{
		{"2023/03/15", "2023/03/15", "2023/03/15", []string{"today morning", "today afternoon", "today evening", "today night", "tonight", "this morning", "this afternoon", "this evening", "오늘 아침", "오늘 오전", "오늘 오후", "오늘 저녁", "오늘 밤", "오늘 새벽"}},
		{"2023/03/14", "2023/03/14", "2023/03/14", []string{"yesterday morning", "yesterday afternoon", "yesterday evening", "yesterday night", "last evening", "어제 오전", "어제 오후", "어제 새벽", "어제 낮", "one day ago", "a day ago"}},
		{"2023/03/16", "2023/03/16", "2023/03/16", []string{"tomorrow morning", "tomorrow afternoon", "tomorrow evening", "tomorrow night", "내일 아침", "내일 오전", "내일 오후", "내일 저녁", "내일 밤", "하루 후", "in a day"}},
		{"2023/03/01", "2023/03/01", "2023/03/01", []string{"two weeks ago", "2주 전", "두 주 전", "두 주일 전"}},
		{"2023/03/12", "2023/03/12", "2023/03/12", []string{"three days ago", "세 일 전"}},
		{"2023/03/17", "2023/03/17", "2023/03/17", []string{"이틀 후", "in two days"}},
		{"2023/03/18", "2023/03/18", "2023/03/18", []string{"사흘 후", "in three days"}},
		{"2023/03/19", "2023/03/19", "2023/03/19", []string{"나흘 후", "in four days"}},
		{"2023/03/22", "2023/03/22", "2023/03/22", []string{"일주일 후", "in a week", "한 주일 후"}},
		{"2023/01", "2023/01/01", "2023/01/31", []string{"two months ago", "두 달 전"}},
		{"2022/12", "2022/12/01", "2022/12/31", []string{"last december", "지난 12월", "3개월 전", "세 달 전"}},
		{"2022/03", "2022/03/01", "2022/03/31", []string{"last march", "지난 3월", "twelve months ago"}},
		{"2023/02", "2023/02/01", "2023/02/28", []string{"last february", "지난 2월"}},
		{"2023/04", "2023/04/01", "2023/04/30", []string{"한 달 후", "in one month", "in a month"}},
		{"2021", "2021/01/01", "2021/12/31", []string{"two years ago", "2년 전", "두 년 전"}},
		{"2024", "2024/01/01", "2024/12/31", []string{"일년 후", "일 년 후", "in one year", "in an year"}},
	} {
		for _, input := range tc.texts {
			t.Run(input, func(t *testing.T) {
				d, ok := RelativeDay(input, base)
				if !ok || DayText(d) != tc.want {
					t.Fatalf("RelativeDay = %s, %v, want %s", DayText(d), ok, tc.want)
				}
				if got, ok := RelativeDayText(input, base); !ok || got != tc.want {
					t.Fatalf("RelativeDayText = %q, %v", got, ok)
				}
				start, end, ok := RelativeCalendarBounds(input, base)
				if !ok || start.Format("2006/01/02") != tc.start || end.Format("2006/01/02") != tc.end {
					t.Fatalf("bounds = %v..%v, %v", start, end, ok)
				}
			})
		}
	}
	for i, word := range []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"} {
		for _, tc := range []struct {
			text   string
			offset int
		}{{word + " days ago", -i - 1}, {"in " + word + " weeks", (i + 1) * 7}} {
			if d, ok := RelativeDay(tc.text, base); !ok || !d.Equal(base.AddDate(0, 0, tc.offset)) {
				t.Errorf("%q -> %v, %v", tc.text, d, ok)
			}
		}
	}
	for i, word := range []string{"한", "두", "세", "네", "다섯", "여섯", "일곱", "여덟", "아홉", "열"} {
		if d, ok := RelativeDay(word+" 일 후", base); !ok || !d.Equal(base.AddDate(0, 0, i+1)) {
			t.Errorf("%q -> %v, %v", word, d, ok)
		}
	}
}

func TestRelative111Periods(t *testing.T) {
	for _, tc := range []struct {
		base, start, end, label string
		texts                   []string
	}{
		{"2023/05/10", "2023/05/01", "2023/05/07", "2023/05/01~05/07", []string{"last week", "the previous week", "지난주", "지난 주"}},
		{"2023/05/10", "2023/05/08", "2023/05/14", "2023/05/08~05/14", []string{"this week", "이번주", "이번 주"}},
		{"2023/05/10", "2023/05/15", "2023/05/21", "2023/05/15~05/21", []string{"next week", "the following week", "다음주", "다음 주"}},
		{"2023/05/14", "2023/05/06", "2023/05/07", "2023/05/06~05/07", []string{"last weekend", "지난 주말", "one weekend ago", "1 weekend ago"}},
		{"2023/05/14", "2023/05/13", "2023/05/14", "2023/05/13~05/14", []string{"this weekend", "이번 주말"}},
		{"2023/05/14", "2023/05/20", "2023/05/21", "2023/05/20~05/21", []string{"next weekend", "다음 주말"}},
		{"2023/05/14", "2023/04/29", "2023/04/30", "2023/04/29~04/30", []string{"two weekends ago", "2 weekends ago"}},
		{"2023/01/05", "2022/12/26", "2023/01/01", "2022/12/26~2023/01/01", []string{"last week"}},
		{"2023/05/02", "2023/05/01", "2023/05/07", "2023/05/01~05/07", []string{"this week"}},
		{"2023/05/02", "2023/04/24", "2023/04/30", "2023/04/24~04/30", []string{"last week"}},
		{"2023/03/15", "2022/06/01", "2022/08/31", "2022/06~08", []string{"last summer", "지난 여름"}},
		{"2023/07/01", "2022/06/01", "2022/08/31", "2022/06~08", []string{"last summer"}},
		{"2023/03/15", "2023/06/01", "2023/08/31", "2023/06~08", []string{"this summer", "이번 여름", "next summer", "다음 여름"}},
		{"2023/07/01", "2024/06/01", "2024/08/31", "2024/06~08", []string{"next summer"}},
		{"2023/02/01", "2022/12/01", "2023/02/28", "2022/12~2023/02", []string{"this winter", "이번 겨울"}},
		{"2023/03/15", "2022/12/01", "2023/02/28", "2022/12~2023/02", []string{"last winter", "지난 겨울"}},
		{"2023/09/15", "2023/09/01", "2023/11/30", "2023/09~11", []string{"this autumn", "this fall", "이번 가을"}},
		{"2024/03/01", "2023/12/01", "2024/02/29", "2023/12~2024/02", []string{"last winter"}},
	} {
		base, _ := time.Parse("2006/01/02", tc.base)
		for _, input := range tc.texts {
			t.Run(tc.base+"/"+input, func(t *testing.T) {
				if _, ok := RelativeDay(input, base); ok {
					t.Fatal("period fabricated a single day")
				}
				s, e, label, ok := RelativePeriod(input, base)
				if !ok || s.Format("2006/01/02") != tc.start || e.Format("2006/01/02") != tc.end || label != tc.label {
					t.Fatalf("period = %v..%v, %q, %v; want %s..%s, %q", s, e, label, ok, tc.start, tc.end, tc.label)
				}
				if got, ok := RelativeDayText(input, base); !ok || got != label {
					t.Fatalf("period label = %q, %v", got, ok)
				}
				if start, end, ok := RelativeCalendarBounds(input, base); !ok || !start.Equal(s) || !end.Equal(e) {
					t.Fatalf("bounds = %v..%v, %v", start, end, ok)
				}
			})
		}
	}
}

func TestRelative111RejectsVague(t *testing.T) {
	base := time.Date(2023, time.May, 18, 0, 0, 0, 0, time.UTC)
	for _, input := range []string{"recently", "a few days ago", "a couple days ago", "a couple of weeks ago", "a few weeks ago", "some time ago", "lately", "earlier", "two weekends later", "3 days later", "며칠 전", "몇 주 전", "얼마 전", "요즘", "최근", "예전", "0 weekends ago", "13 weekends ago"} {
		t.Run(input, func(t *testing.T) {
			_, dayOK := RelativeDay(input, base)
			_, _, _, periodOK := RelativePeriod(input, base)
			_, textOK := RelativeDayText(input, base)
			_, _, boundsOK := RelativeCalendarBounds(input, base)
			if dayOK || periodOK || textOK || boundsOK {
				t.Fatalf("vague time resolved: %t %t %t %t", dayOK, periodOK, textOK, boundsOK)
			}
		})
	}
	if _, ok := RelativeDayText("last week", time.Time{}); ok {
		t.Fatal("period resolved without base")
	}
	if _, _, ok := RelativeCalendarBounds("last year", time.Time{}); ok {
		t.Fatal("year resolved without base")
	}
}
