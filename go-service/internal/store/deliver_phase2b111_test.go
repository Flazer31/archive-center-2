package store

import (
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// 1.11 Phase 2B: one scene clock for the date header, the record stamps and
// the body states; lossless delivery formatting on the delivery copy only.

func p2bDay(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// p2bScope is two made turns (scope 0 and 1) and the user's unanswered
// current turn (scope 2).
func p2bScope(current string) []memory.ScopedTurn {
	made := func(n int) memory.ScopedTurn {
		return memory.ScopedTurn{Confirmed: true, Source: memory.Source{Session: "chat:p2b", Turn: n,
			Members: []memory.SourceMember{{Key: "u", Data: "이전 장면"}}, Responses: []memory.SourceResponse{{Seq: 1, Data: "답"}}}}
	}
	return []memory.ScopedTurn{made(1), made(2), {Source: memory.Source{Session: "chat:p2b", Turn: 3,
		Members: []memory.SourceMember{{Key: "u", Data: current}}}}}
}

func TestPhase2BSceneClock(t *testing.T) {
	april := map[int]string{0: "2025/04/22", 1: "2025/04/23"}
	for _, tc := range []struct {
		name         string
		made         map[int]string
		current      string
		want         time.Time
		transitioned bool
	}{
		{"header_full_date", april, "[2025/04/24 아침] 미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"header_full_date_own_line", april, "[2025/04/24 아침]\n미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"ooc_yearless", april, "(OOC: 4/24 아침부터 시작)\n미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"padded_slash_header", april, "[04/24] 미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"slash_header_time", april, "[4/24 아침] 미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"slash_header_weekday", april, "[4/24 (목)] 미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"slash_header_divider", april, "[4/24 | 서부서] 미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"slash_date_label", april, "날짜: 4/24\n미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"bare_korean_header", april, "[4월 24일] 미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"part_counter", map[int]string{1: "2025/01/15"}, "[2/3] 다음 장면으로 이어간다", p2bDay(2025, 1, 15), false},
		{"two_digit_part_counter", map[int]string{1: "2025/01/15"}, "[10/12] 다음 장면으로 이어간다", p2bDay(2025, 1, 15), false},
		{"padded_short_date", map[int]string{1: "2025/01/15"}, "[02/3] 다음 장면으로 이어간다", p2bDay(2025, 2, 3), false},
		{"labelled_short_date", map[int]string{1: "2025/01/15"}, "날짜: 2/3\n다음 장면으로 이어간다", p2bDay(2025, 2, 3), false},
		{"ooc_short_date_without_context", map[int]string{1: "2025/01/15"}, "(OOC: 2/3)\n다음 장면으로 이어간다", p2bDay(2025, 1, 15), false},
		{"ooc_short_date", map[int]string{1: "2025/01/15"}, "(OOC: 날짜: 2/3)\n다음 장면으로 이어간다", p2bDay(2025, 2, 3), false},
		{"short_date_with_context", map[int]string{1: "2025/01/15"}, "[2/3 아침] 다음 장면으로 이어간다", p2bDay(2025, 2, 3), false},
		{"korean_yearless_header", april, "[4월 24일 (목)]\n미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"date_label", april, "날짜: 4월 24일\n미나가 기지개를 켰다.", p2bDay(2025, 4, 24), false},
		{"multi_day_skip", april, "[2025/04/27]\n사흘이 지났다.", p2bDay(2025, 4, 27), false},
		{"dream_name_not_aside", april, "[장소: 꿈나무 카페]\n[2025/04/24 아침]\n미나가 커피를 시켰다.", p2bDay(2025, 4, 24), false},
		{"unnamed_next_morning", april, "다음날 아침, 미나가 기지개를 켰다.", p2bDay(2025, 4, 23), true},
		{"english_next_morning", april, "The next morning, Mina stretched.", p2bDay(2025, 4, 23), true},
		{"span_cue", april, "며칠 뒤, 미나가 돌아왔다.", p2bDay(2025, 4, 23), true},
		{"plan_not_move", april, "다음 날 만나기로 했다.", p2bDay(2025, 4, 23), false},
		{"memory_not_move", april, "다음날 아침의 기억이 떠올랐다.", p2bDay(2025, 4, 23), false},
		{"quoted_date", april, "미나가 말했다. \"2025/04/30에 가자.\"", p2bDay(2025, 4, 23), false},
		{"quoted_in_header", april, "[날씨: 맑음 \"4/30 약속\"]\n미나가 웃었다.", p2bDay(2025, 4, 23), false},
		{"prose_date", april, "미나는 2025/04/30에 떠날 생각이다.", p2bDay(2025, 4, 23), false},
		{"flashback_header", april, "[회상: 2025/04/30]\n그날은 비가 왔다.", p2bDay(2025, 4, 23), false},
		{"dream_block", april, "[꿈]\n[2025/04/30]\n그녀는 끝없이 달렸다.", p2bDay(2025, 4, 23), false},
		{"conflicting_frames", april, "[4/24]\n(OOC: 4/25 아침)\n미나가 일어났다.", p2bDay(2025, 4, 23), false},
		{"backward_header", april, "[4/22 저녁]\n미나가 돌아봤다.", p2bDay(2025, 4, 23), false},
		{"no_made_day_yearless", map[int]string{}, "[4/24]\n미나가 일어났다.", time.Time{}, false},
		{"december_to_january", map[int]string{0: "2025/12/30", 1: "2025/12/31"}, "[1/2 새해]\n미나가 일어났다.", p2bDay(2026, 1, 2), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := sceneClockFromJobs(p2bScope(tc.current), 0, tc.made)
			if !got.day.Equal(tc.want) || got.transitioned != tc.transitioned {
				t.Fatalf("clock = %v transitioned %v, want %v transitioned %v", got.day, got.transitioned, tc.want, tc.transitioned)
			}
			if day := sceneDayFromJobs(p2bScope(tc.current), 0, tc.made); !day.Equal(got.day) {
				t.Fatalf("sceneDayFromJobs %v differs from the clock %v", day, got.day)
			}
		})
	}
}

func TestPhase2BPendingAsideDream(t *testing.T) {
	for _, text := range []string{"꿈", "꿈 속", "꿈속에서", "꿈에서", "상태: 꿈", "꿈 장면", "회상", "Dream"} {
		if !pendingAside.MatchString(text) {
			t.Errorf("%q is an aside", text)
		}
	}
	for _, text := range []string{"장소: 꿈나무 카페", "꿈결", "꿈꾸는 소녀", "2025/04/24 아침"} {
		if pendingAside.MatchString(text) {
			t.Errorf("%q is no aside", text)
		}
	}
}

func TestPhase2BTransitionedDateLine(t *testing.T) {
	d := p2bDay(2025, 4, 23)
	for _, tc := range []struct {
		weekday               int
		english, transitioned bool
		want                  string
	}{
		{0, false, false, "현재 날짜: 2025/04/23"},
		{3, false, false, "현재 날짜: 2025/04/23 (수)"},
		{0, false, true, "직전 기록 날짜: 2025/04/23"},
		{3, true, true, "Last recorded date: 2025/04/23 (Wed)"},
		{0, true, false, "Current date: 2025/04/23"},
	} {
		if got := deliveryDateLine(d, tc.weekday, tc.english, tc.transitioned); got != tc.want {
			t.Errorf("deliveryDateLine = %q, want %q", got, tc.want)
		}
	}
	// After an unnamed move the stamps say no "today" or "N days ago": the
	// scene's day is not known.
	m := memory.KnownMemory{Turn: 1, Date: "2025/04/22"}
	for _, english := range []bool{false, true} {
		prefix, _ := deliveryStamp(time.Time{}, m, english)
		if !strings.Contains(prefix, "2025/04/22") || strings.Contains(prefix, "전") || strings.Contains(prefix, "ago") || strings.Contains(prefix, "오늘") || strings.Contains(prefix, "today") {
			t.Errorf("zero day stamp = %q", prefix)
		}
	}
	if prefix, _ := deliveryStamp(p2bDay(2025, 4, 24), m, false); !strings.Contains(prefix, "2일 전") {
		t.Errorf("named day stamp = %q, want 2일 전", prefix)
	}
	if prefix, _ := deliveryStamp(p2bDay(2025, 4, 23), m, false); !strings.Contains(prefix, "1일 전") {
		t.Errorf("recorded day stamp = %q, want 1일 전", prefix)
	}
	if prefix, _ := deliveryStamp(p2bDay(2025, 4, 23), m, true); !strings.Contains(prefix, "1d ago") {
		t.Errorf("English stamp = %q, want 1d ago", prefix)
	}
}

// A reply's date header or opening line can close with a time of day and no
// clock digits; a date inside prose or followed by prose is not a header.
func TestPhase2BPendingReplyDayTimeOfDay(t *testing.T) {
	for _, tc := range []struct {
		reply string
		want  time.Time
	}{
		{"[2025/04/23 밤]", p2bDay(2025, 4, 23)},
		{"날짜: 2025/04/24 아침", p2bDay(2025, 4, 24)},
		{"1423년 5월 20일 아침이다", p2bDay(1423, 5, 20)},
		{"[2025/04/23 밤]\n미나가 창밖을 봤다.", p2bDay(2025, 4, 23)},
		{"2025/04/23 night\nMina looked outside.", p2bDay(2025, 4, 23)},
		{"그는 2026/03/20의 일을 떠올렸다.", time.Time{}},
		{"2025/04/24에 다시 만나기로 했다.", time.Time{}},
		{"편지에는 1423년 5월 20일이라고 적혀 있었다", time.Time{}},
		{"2028/03/18 They met again.", time.Time{}},
		{"2025/04/24 밤에 만났다.", time.Time{}},
		{"2025/04/24", time.Time{}},
		{"[회상 2025/04/20 밤]\n미나가 울었다.", time.Time{}},
	} {
		if got := pendingReplyDay(tc.reply); !got.Equal(tc.want) {
			t.Errorf("pendingReplyDay(%q) = %v, want %v", tc.reply, got, tc.want)
		}
	}
}

func TestPhase2BYearlessWeekday(t *testing.T) {
	today := p2bDay(2025, 4, 24) // a Thursday
	for _, current := range []string{"[4/24 (목) 아침]\n미나가 일어났다.", "(OOC: 4/24 목요일 아침)\n미나가 일어났다."} {
		weekday := sceneWeekday(p2bScope(current), today)
		if weekday == 0 || deliveryWeekdays[weekday][0] != "목" {
			t.Errorf("%q: weekday %d, want 목", current, weekday)
		}
	}
	if weekday := sceneWeekday(p2bScope("[4/24 (금) 아침]\n미나가 일어났다."), p2bDay(2025, 4, 25)); weekday != 0 {
		t.Errorf("another day's weekday was read: %d", weekday)
	}
}

func p2bNames() map[string]string {
	return map[string]string{"N1": "가람", "N2": "Al", "N3": "이안", "N4": "세라", "N5": "미", "N6": "다온"}
}

func TestPhase2BLosslessFormat(t *testing.T) {
	names := p2bNames()
	for _, tc := range []struct {
		name    string
		m       memory.KnownMemory
		english bool
		want    string
	}{
		{"roles_echoed", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "event", Body: "가람이 다온에게 편지를 건넸다",
			Roles: &memory.Roles{Actor: []string{"N1"}, Target: []string{"N6"}}, SeenBy: memory.Who{"N3"}}},
			false, "- (T1) event 가람이 다온에게 편지를 건넸다 seen by 이안"},
		{"seen_by_and_to_preserved", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "fact", Body: "이안은 세라에게 갚기로 했다",
			To: memory.Who{"N4"}, SeenBy: memory.Who{"N3", "N1"}}},
			false, "- (T1) fact 이안은 세라에게 갚기로 했다 to 세라 seen by 이안,가람"},
		{"word_boundary", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "event", Body: "She always waits",
			Roles: &memory.Roles{Actor: []string{"N2"}}}},
			true, "- (T1) event She always waits actor Al"},
		{"whole_word", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "event", Body: "Al waits",
			Roles: &memory.Roles{Actor: []string{"N2"}}}},
			true, "- (T1) event Al waits"},
		{"one_rune_name_kept", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "event", Body: "미 가 웃었다",
			Roles: &memory.Roles{Actor: []string{"N5"}}}},
			false, "- (T1) event 미 가 웃었다 actor 미"},
		{"part_of_longer_name_kept", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "event", Body: "윤가람이 웃었다",
			Roles: &memory.Roles{Actor: []string{"N1"}}}},
			false, "- (T1) event 윤가람이 웃었다 actor 가람"},
		{"about_echoed", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "가람은 약속을 지킨다", Status: "fulfilled"}},
			false, "- (T1) fact 가람은 약속을 지킨다 status fulfilled"},
		{"status_active_omitted", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "약속을 지킨다", Status: "active"}},
			false, "- (T1) fact 가람 약속을 지킨다"},
		{"status_active_omitted_english", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "keeps the promise", Status: "active"}},
			true, "- (T1) fact 가람 keeps the promise"},
		{"now_slot_state", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "fact", Mode: "상태", Slot: "지금/위치", About: "N1", Body: "부엌에 있다"}},
			false, "- (T1) fact 가람 지금/위치: 부엌에 있다"},
		{"owner_leads", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "세라는 비가 싫다"}},
			false, "- (T1) view 세라는 비가 싫다"},
		{"owner_not_leading", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "비가 오면 세라는 우울하다"}},
			false, "- (T1) view 세라: 비가 오면 세라는 우울하다"},
		{"owner_kept_before_subject", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", About: "N1", Body: "세라는 그가 거짓말을 한다고 믿는다"}},
			false, "- (T1) view 세라: 가람 세라는 그가 거짓말을 한다고 믿는다"},
		{"inner_narration_omitted", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "비가 싫다", Basis: &memory.Basis{Via: "내면 서술"}}},
			false, "- (T1) view 세라: 비가 싫다"},
		{"inner_narration_omitted_english", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "hates rain", Basis: &memory.Basis{Via: "내면 서술"}}},
			true, "- (T1) view 세라: hates rain"},
		{"inference_kept", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "비가 싫다", Basis: &memory.Basis{Via: "추론"}}},
			false, "- (T1) view 세라: 비가 싫다 | basis 추론"},
		{"sourced_narration_kept", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "hates rain", Basis: &memory.Basis{Via: "내면 서술", From: "N3"}}},
			true, "- (T1) view 세라: hates rain | basis internal narration, from 이안"},
		{"confident_narration_kept", memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "비가 싫다", Basis: &memory.Basis{Via: "내면 서술", Confidence: "high"}}},
			false, "- (T1) view 세라: 비가 싫다 | basis 내면 서술, confidence high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := memory.DocText(tc.m, names)
			var roles []string
			if tc.m.Roles != nil {
				roles = append(roles, tc.m.Roles.Actor...)
			}
			got := deliveryLineOn(time.Time{}, tc.m, names, "", nil, tc.english)
			if got != tc.want {
				t.Fatalf("line = %q, want %q", got, tc.want)
			}
			// the stored record and its vector text stay as they were
			if after := memory.DocText(tc.m, names); after != before {
				t.Fatalf("DocText changed: %q -> %q", before, after)
			}
			if tc.m.Roles != nil && strings.Join(tc.m.Roles.Actor, ",") != strings.Join(roles, ",") {
				t.Fatalf("stored roles changed: %v -> %v", roles, tc.m.Roles.Actor)
			}
		})
	}
	// a basis given by the delivery (a shared definition) keeps the narration
	m := memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "view", Owner: "N4", Body: "비가 싫다", Basis: &memory.Basis{Via: "내면 서술"}}}
	if got := deliveryLineOn(time.Time{}, m, names, "based on B1", nil); !strings.HasSuffix(got, " | basis 내면 서술, based on B1") {
		t.Fatalf("shared basis line = %q", got)
	}
}

// DocText of a stored record keeps every echoed name: the vector text of a
// 1.6-1.10 record is unchanged.
func TestPhase2BDocTextKeepsEchoes(t *testing.T) {
	names := p2bNames()
	m := memory.KnownMemory{Turn: 1, Memory: memory.Memory{Kind: "event", Body: "가람이 다온에게 편지를 건넸다",
		Roles: &memory.Roles{Actor: []string{"N1"}, Target: []string{"N6"}}, SeenBy: memory.Who{"N3"}, Status: "active"}}
	want := "event 가람이 다온에게 편지를 건넸다 actor 가람 target 다온 seen by 이안 status active"
	if got := memory.DocText(m, names); got != want {
		t.Fatalf("DocText = %q, want %q", got, want)
	}
	_ = deliveryLineOn(time.Time{}, m, names, "", nil)
	if got := memory.DocText(m, names); got != want {
		t.Fatalf("DocText after delivery = %q, want %q", got, want)
	}
}

func TestPhase2BTimeDedup(t *testing.T) {
	names := p2bNames()
	for _, english := range []bool{false, true} {
		same := memory.KnownMemory{Turn: 3, Date: "2025/04/22", Memory: memory.Memory{Kind: "event", Body: "rain fell", Time: "2025/04/22"}}
		if got := deliveryLineOn(time.Time{}, same, names, "", nil, english); strings.Contains(got, "time ") {
			t.Errorf("english=%v: the record's own day was repeated: %q", english, got)
		}
		clock := memory.KnownMemory{Turn: 3, Date: "2025/04/22", Memory: memory.Memory{Kind: "event", Body: "rain fell", Time: "밤 9시"}}
		if got := deliveryLineOn(time.Time{}, clock, names, "", nil, english); !strings.Contains(got, "time 밤 9시") {
			t.Errorf("english=%v: a clock time was dropped: %q", english, got)
		}
	}
}

func TestPhase2BRelativeTime(t *testing.T) {
	for _, tc := range []struct {
		text, want string
	}{
		// Relative weeks and weekends retain the reference day without a fixed span.
		{"last week", "last week (week before 2023/05/08)"},
		{"last weekend", "last weekend (weekend before 2023/05/08)"},
		{"last Tues", "last Tues (2023/05/02)"},
		{"two weeks ago", "two weeks ago (2023/04/24)"},
		{"yesterday evening", "yesterday evening (2023/05/07)"},
		{"last month", "last month (2023/04)"},
		{"last year", "last year (2022)"},
		{"recently", "recently"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			m := memory.KnownMemory{Turn: 1, Date: "2023/05/08", Memory: memory.Memory{
				Kind: "event", Body: "Rain fell", Time: tc.text,
			}}
			got := deliveryLineOn(time.Time{}, m, nil, "", nil, true)
			want := "- (T1, 2023/05/08) event Rain fell time " + tc.want
			if got != want {
				t.Fatalf("line = %q, want %q", got, want)
			}
		})
	}
}

// bodyStates reads the same scene clock as the delivery: the user's named
// day moves the body's day; a quoted date or a reply's prose date does not.
func TestPhase2BBodyStatesSceneClock(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	const chat = "chat:p2b-body-clock"
	t1 := p17Turn(chat, 1, "2026/03/10")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"Alice"},{"id":"n2","name":"Bob"}],`+
		`"memories":[{"id":"m1","kind":"view","owner":"n2","about":"n1","aspect":"belief","body":"Bob thinks Alice is tired","q":"scene"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","hide_from":["n2"],"q":"scene"}]}`)
	_, ids := p17Names(it)
	reached := body.DayOf(memory.DateText(t1.Dates))
	if !reached.Known() {
		t.Fatalf("fixture: T1 date unread: %v", t1.Dates)
	}
	user := func(text string) memory.Source {
		return memory.Source{Session: chat, Turn: 2, Members: []memory.SourceMember{{Key: "u", Data: text}}}
	}
	for _, tc := range []struct {
		name    string
		pending memory.Source
		want    body.Day
	}{
		{"user_header", user("[2026/03/12 아침]\n앨리스가 일어났다."), body.DayOf("2026/03/12")},
		{"user_ooc", user("(OOC: 3/12 아침부터)\n앨리스가 일어났다."), body.DayOf("2026/03/12")},
		{"user_quote", user("앨리스가 말했다. \"2026/03/20에 보자.\""), reached},
		{"user_flashback", user("[회상: 2026/03/20]\n그날은 비가 왔다."), reached},
		{"user_backward", user("[2026/03/05]\n앨리스가 일어났다."), reached},
		{"reply_prose", memory.Source{Session: chat, Turn: 2, Responses: []memory.SourceResponse{{Seq: 1, Data: "그는 2026/03/20의 일을 떠올렸다."}}}, reached},
	} {
		states, err := db.BodyStates(chat, []memory.ScopedTurn{{Source: t1, Confirmed: true}, {Source: tc.pending}})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, s := range states {
			if s.Who == ids["Alice"] {
				found = true
				if !s.Now.Same(tc.want) || s.Now.N != tc.want.N {
					t.Fatalf("%s: now %+v want %+v", tc.name, s.Now, tc.want)
				}
			}
		}
		if !found {
			t.Fatalf("%s: no state for Alice: %+v", tc.name, states)
		}
	}
}
