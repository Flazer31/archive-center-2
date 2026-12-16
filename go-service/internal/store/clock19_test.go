package store

import (
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func TestClock19PendingSceneDay(t *testing.T) {
	db := testDB(t)
	scope := make([]memory.ScopedTurn, 8)
	for i := range scope {
		scope[i].Source = memory.Source{Session: "chat:clock", Turn: i + 1}
	}
	scope[1].Source.Responses = []memory.SourceResponse{{Seq: 1, Data: "약속했다."}}
	scope[1].Source.Dates = map[string]string{"date": "2024/04/12"}
	a24Save(t, db, scope[1].Source, `{"memories":[{"id":"m1","kind":"event","body":"동쪽 문에서 약속했다"}]}`)
	base := memory.Source{Session: "chat:clock", Turn: 8, Responses: []memory.SourceResponse{{Seq: 1, Data: "날짜: 2024년 4월 15일\n다시 만났다."}}}
	if _, err := db.JobFor(base); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, reply, age string
		dates            map[string]string
		off, past, copy  bool
	}{
		{name: "pending", reply: base.Responses[0].Data, age: "3일 전"},
		{name: "bracket", reply: "[2024년 4월 15일 (월) 오후 9:40 | 로비]", age: "3일 전"},
		{name: "status", reply: "[Status | lobby | 2024/04/15]", age: "3일 전"},
		{name: "Unicode status delimiter", reply: "[상태 · 로비 · 2024/04/15]", age: "3일 전"},
		{name: "bold date field", reply: "**날짜:** 2024년 4월 15일", age: "3일 전"},
		{name: "status prose", reply: "Status: The letter was dated 2035/01/01", age: "오늘"},
		{name: "emoji", reply: "📅 2024/04/15", age: "3일 전"},
		{name: "English field", reply: "Date: 2024/04/15", age: "3일 전"},
		{name: "explicit variable wins", reply: "Date: 2035/01/01", dates: map[string]string{"clock": "2024년 4월 15일", "date": "2024-04-15"}, age: "3일 전"},
		{name: "letter", reply: "A letter dated 2035/01/01 lay on the desk.", age: "오늘"},
		{name: "bracketed letter", reply: "[2035/01/01 is the date on the letter.]", age: "오늘"},
		{name: "fenced letter", reply: "The letter read:\n```\nDate: 2035/01/01\n```", age: "오늘"},
		{name: "hidden reasoning", reply: "<think>\nDate: 2035/01/01\n</think>\n다시 만났다.", age: "오늘"},
		{name: "flashback prose", reply: "그는 1998년 5월 1일을 떠올렸다.", age: "오늘"},
		{name: "backwards header", reply: "날짜: 1998년 5월 1일", age: "오늘"},
		{name: "unfenced_letter", reply: "The letter read:\nDate: 2035/01/01\nDear Mina,\nI hope you are well.", age: "오늘"},
		{name: "italic_letter", reply: "He unfolded the letter.\n*Date: 2035/01/01*\nDear Mina,", age: "오늘"},
		{name: "undelimited_trailing_date", reply: "He unfolded the letter.\nDate: 2035/01/01", age: "오늘"},
		{name: "flashback_status", reply: "[Status | Flashback | 2035/01/01]", age: "오늘"},
		{name: "vision_status", reply: "[2030년 1월 1일 | 미래 환상]", age: "오늘"},
		{name: "memory_status", reply: "[Status | 기억 속 | 2030/01/01]", age: "오늘"},
		{name: "dream_status", reply: "[Status | DREAM | 2030/01/01]", age: "오늘"},
		{name: "leading_flashback_block", reply: "[Status | Flashback]\nDate: 2035/01/01\nShe remembered the old house.", age: "오늘"},
		{name: "trailing_flashback_block", reply: "She remembered the old house.\n\n[Status | Flashback]\nDate: 2035/01/01", age: "오늘"},
		{name: "leading_korean_aside_block", reply: "[상태 | 과거 회상]\n날짜: 2035년 1월 1일\n그녀는 옛집을 떠올렸다.", age: "오늘"},
		{name: "trailing_korean_aside_block", reply: "그녀는 옛집을 떠올렸다.\n\n[상태 | 회상]\n날짜: 2035년 1월 1일", age: "오늘"},
		{name: "dream_block", reply: "[Status | Dream]\nDate: 2035/01/01", age: "오늘"},
		{name: "aside_does_not_cancel_separate_block", reply: "Date: 2024/04/15\nThey returned home.\n\n[Status | Vision]\nDate: 2035/01/01", age: "3일 전"},
		{name: "four_backtick_fence", reply: "````markdown\n```\n\nDate: 2035/01/01\n\n```\n````", age: "오늘"},
		{name: "tilde_fence_non_closing_line", reply: "~~~~markdown\n~~~~suffix\n````\n\nDate: 2035/01/01\n~~~~", age: "오늘"},
		{name: "hidden_reasoning_acfinal", reply: "<think>\n<ACFinal>\nDate: 2035/01/01\n</ACFinal>\n</think>\nThey returned home.", age: "오늘"},
		{name: "trailing_status_block", reply: "They returned home.\n\n[Status | lobby | 2024/04/15]", age: "3일 전"},
		{name: "trailing_divider", reply: "They returned home.\n---\nDate: 2024/04/15", age: "3일 전"},
		{name: "trailing_status_box", reply: "They returned home.\n┌────────┐\n│ Date: 2024/04/15 │\n└────────┘", age: "3일 전"},
		{name: "short_year_rejected", reply: "Date: 03/01/24", age: "오늘"},
		{name: "short_year_bracket_rejected", reply: "[1.2.3]", age: "오늘"},
		{name: "english_weekday", reply: "Date: 2024/04/15 (Mon)", age: "3일 전"},
		{name: "invalid leap day", reply: "Date: 2025/02/29", age: "오늘"},
		{name: "invalid variable", reply: "Date: 2024/04/15", dates: map[string]string{"clock": "2025/02/29"}, age: "오늘"},
		{name: "conflicting variables", reply: "Date: 2024/04/15", dates: map[string]string{"a": "2024/04/15", "b": "2024/04/16"}, age: "오늘"},
		{name: "conflicting headers", reply: "Date: 2024/04/15\n일시: 2024년 4월 16일", age: "오늘"},
		{name: "multiple dates in status", reply: "[Status: 2024/04/15 | since 2024/04/11]", age: "오늘"},
		{name: "disabled", reply: base.Responses[0].Data, off: true, age: "오늘"},
		{name: "attached past", reply: base.Responses[0].Data, past: true, age: "오늘"},
		{name: "inherited unmade", reply: base.Responses[0].Data, copy: true, age: "오늘"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := base
			src.Dates = tc.dates
			src.Responses = []memory.SourceResponse{{Seq: 1, Data: tc.reply}}
			scope[7] = memory.ScopedTurn{Source: src, Off: tc.off, Past: tc.past, Inherited: tc.copy}
			req := DeliveryRequest{Input: "동쪽 문에서 만났나요?", Payload: []TextPrint{{Role: "user"}}, Chars: 1000}
			d, err := db.Deliver(scope, req)
			if want := "(T2, 2024/04/12, " + tc.age + ")"; err != nil || !strings.Contains(d.Block, want) {
				t.Fatalf("block %q, err %v, want %q", d.Block, err, want)
			}
		})
	}
	done, err := db.CurrentJobs([]memory.Source{base})
	if err != nil || len(done) != 0 {
		t.Fatalf("pending read completed a job: %v, %v", done, err)
	}
	a24Save(t, db, base, `{"memories":[],"story_date":"2024/04/15"}`)
	scope[7] = memory.ScopedTurn{Source: base}
	d, err := db.Deliver(scope, DeliveryRequest{Input: "동쪽 문에서 만났나요?", Chars: 1000})
	if err != nil || !strings.Contains(d.Block, "(T2, 2024/04/12, 3일 전)") {
		t.Fatalf("pending-to-made clock changed: %q, err %v", d.Block, err)
	}
}

func TestClock19UnansweredCurrentInput(t *testing.T) {
	db := testDB(t)
	const input = "동쪽 문에서 만났나요?"
	s := chatOf(t, [][2]string{{"어디에서 약속했나요?", "동쪽 문에서 약속했다."},
		{"언제 다시 만났나요?", "날짜: 2024년 4월 15일\n다시 만났다."}}, input)
	scope := memory.ScopeOf(s)
	if len(scope) != 3 || len(scope[1].Source.Responses) == 0 || len(scope[2].Source.Responses) != 0 || len(scope[2].Source.Dates) != 0 {
		t.Fatalf("expected two finished turns and one unanswered input, got %+v", scope)
	}
	a24Save(t, db, scope[0].Source, `{"story_date":"2024/04/12","memories":[{"id":"m1","kind":"event","body":"동쪽 문에서 약속했다"}]}`)
	req := DeliveryRequest{Input: input, Payload: []TextPrint{{Role: "user"}}, Chars: 1000}
	for _, tc := range []struct {
		name, age string
		dates     map[string]string
	}{
		{name: "use_pending_finished_reply", age: "3일 전"},
		{name: "current_variables_take_precedence", dates: map[string]string{"clock": "2024/04/16"}, age: "4일 전"},
		{name: "invalid_current_variable", dates: map[string]string{"clock": "2024/02/30"}, age: "오늘"},
		{name: "conflicting_current_variables", dates: map[string]string{"a": "2024/04/16", "b": "2024/04/17"}, age: "오늘"},
		{name: "backward_current_variable", dates: map[string]string{"clock": "2024/04/11"}, age: "오늘"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope[2].Source.Dates = tc.dates
			d, err := db.Deliver(scope, req)
			if want := "(T1, 2024/04/12, " + tc.age + ")"; err != nil || !strings.Contains(d.Block, want) {
				t.Fatalf("block %q, err %v, want %q", d.Block, err, want)
			}
		})
	}
}

func TestClock19MadeTurnWithNoMemories(t *testing.T) {
	db := testDB(t)
	first := memory.Source{Session: "chat:made", Turn: 1, Dates: map[string]string{"clock": "2024/04/12"}, Responses: []memory.SourceResponse{{Seq: 1, Data: "왔다."}}}
	empty := memory.Source{Session: first.Session, Turn: 2, Dates: map[string]string{"clock": "2024/04/15"}, Responses: []memory.SourceResponse{{Seq: 1, Data: "기다렸다."}}}
	a24Save(t, db, first, `{"memories":[{"id":"m1","kind":"event","body":"동쪽 문에 왔다"}]}`)
	a24Save(t, db, empty, `{"memories":[]}`)
	scope := []memory.ScopedTurn{{Source: first}, {Source: empty}}
	var day time.Time
	k, _, err := db.knownScope(scope, true, &day)
	if err != nil || len(k.Memories) != 1 || !day.Equal(calDay(2024, 4, 15)) {
		t.Fatalf("latest made day %v, memories %d, err %v", day, len(k.Memories), err)
	}
}

func TestClock19LatestActiveOwnTurn(t *testing.T) {
	db := testDB(t)
	first := memory.Source{Session: "chat:latest", Turn: 1, Dates: map[string]string{"clock": "2024/04/12"},
		Responses: []memory.SourceResponse{{Seq: 1, Data: "They arrived."}}}
	for _, tc := range []struct {
		name, firstDay, reply string
		dates                 map[string]string
		made                  bool
	}{
		{name: "backward_variable", firstDay: "2024/04/15", reply: "Date: 2024/04/20", dates: map[string]string{"clock": "2024/04/12"}},
		{name: "older_pending_variable_ignored", firstDay: "2024/04/12", reply: "They returned home."},
		{name: "older_pending_variable_ignored_on_conflict", firstDay: "2024/04/12", reply: "Date: 2024/04/21\nDate: 2024/04/22"},
		{name: "older_pending_variable_ignored_after_made", firstDay: "2024/04/12", reply: "They stayed.", made: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			made := first
			made.Dates = map[string]string{"clock": tc.firstDay}
			a24Save(t, db, made, `{"memories":[]}`)
			older := memory.Source{Session: first.Session, Turn: 2, Dates: map[string]string{"clock": "2024/04/20"},
				Responses: []memory.SourceResponse{{Seq: 1, Data: "They waited."}}}
			latest := memory.Source{Session: first.Session, Turn: 3, Dates: tc.dates,
				Responses: []memory.SourceResponse{{Seq: 1, Data: tc.reply}}}
			if tc.made {
				a24Save(t, db, latest, `{"memories":[]}`)
			}
			var day time.Time
			_, _, err := db.knownScope([]memory.ScopedTurn{{Source: made}, {Source: older}, {Source: latest}}, true, &day)
			if err != nil || memory.DayText(day) != tc.firstDay {
				t.Fatalf("clock = %v, err %v, want %s", day, err, tc.firstDay)
			}
		})
	}
}

func TestClock19HeaderFormat(t *testing.T) {
	for _, reply := range []string{
		"[1.2.3]",
		"Date: 03/01/24",
		"Date: 0999/04/12",
		"````markdown\n```\n\nDate: 2035/01/01",
		"~~~~markdown\n~~~~suffix\n\nDate: 2035/01/01",
		"~~~~markdown\n````\n\nDate: 2035/01/01",
	} {
		if got := pendingReplyDay(reply); !got.IsZero() {
			t.Errorf("%q set clock to %v", reply, got)
		}
	}
	if got := pendingReplyDay("Date: 2024-03-01 (Fri)"); !got.Equal(calDay(2024, 3, 1)) {
		t.Fatalf("English weekday clock = %v", got)
	}
}
