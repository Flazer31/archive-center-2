package store

import (
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

func TestDeliveryDateProvenance(t *testing.T) {
	const plain = "현재 날짜: 2028/03/18"
	const saturday = plain + " (토)"
	for _, tc := range []struct {
		name, member, reply, variable, want string
		off, past, inherited                bool
	}{
		{name: "no explicit weekday", want: plain},
		{name: "user bracket and inline prose", member: "[2028년 3월 18일 토요일 오전 10시] 다시 만났다.", want: saturday},
		{name: "labelled assistant", reply: "Date: 2028-03-18 (토)\nThey met again.", want: saturday},
		{name: "bare assistant", reply: "2028/03/18 (Sat)\nThey met again.", want: saturday},
		{name: "unparenthesized English", reply: "Date: 2028-03-18 Saturday", want: saturday},
		{name: "date variable", variable: "2028-03-18 토요일", want: saturday},
		{name: "agreement across languages", variable: "2028-03-18 (Sat)", member: "[2028년 3월 18일 토요일]", want: saturday},
		{name: "conflict", member: "[2028년 3월 18일 토요일]", reply: "Date: 2028-03-18 Friday", want: plain},
		{name: "conflict in comma tail", member: "[2028-03-18 (Sat), Friday]", want: plain},
		{name: "conflict in status field", reply: "Status: Friday | Date: 2028-03-18 (Sat)", want: plain},
		{name: "explicit fantasy weekday", reply: "Date: 2028-03-18 Friday", want: plain + " (금)"},
		{name: "other date", member: "[2028년 3월 17일 금요일]", want: plain},
		{name: "weekday in prose", reply: "Date: 2028-03-18\nThey would return on Saturday.", want: plain},
		{name: "weekday from aside", member: "[회상: 2028년 3월 18일 토요일]", want: plain},
		{name: "aside header block", reply: "[Status | Flashback]\n2028/03/18 (Sat)\nThey remembered.", want: plain},
		{name: "bracketed flashback after date", reply: "Date: 2028-03-18 Friday\n[Flashback]\n과거 장면", want: plain},
		{name: "hidden and draft", reply: "<think>Date: 2028-03-18 (Sat)</think>\nDate: 2028-03-18 (Sat)\n<ACFinal>They left.</ACFinal>", want: plain},
		{name: "fenced", reply: "~~~\nDate: 2028-03-18 (Sat)\n~~~", want: plain},
		{name: "off", member: "[2028년 3월 18일 토요일]", off: true, want: plain},
		{name: "past", member: "[2028년 3월 18일 토요일]", past: true, want: plain},
		{name: "inherited", member: "[2028년 3월 18일 토요일]", inherited: true, want: plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, scope, req := date110Fixture(t, "동쪽 문이 잠겼다.", "2028-03-18")
			earlier := memory.Source{Session: "synthetic", Turn: 2,
				Members:   []memory.SourceMember{{Data: tc.member}},
				Responses: []memory.SourceResponse{{Seq: 1, Data: tc.reply}},
				Dates:     map[string]string{"clock": tc.variable}}
			scope = append(scope[:1], memory.ScopedTurn{Source: earlier, Off: tc.off, Past: tc.past, Inherited: tc.inherited}, scope[1])
			got := bundleDelivery(t, db, scope, req)
			_, contents, _ := strings.Cut(got.Block, "\n")
			first, _, _ := strings.Cut(contents, "\n")
			if first != tc.want || len(got.IDs) != 1 {
				t.Fatalf("first line = %q, want %q, records %v", first, tc.want, got.IDs)
			}
		})
	}
}

func TestSceneDayDeliveryDateClock(t *testing.T) {
	for _, tc := range []struct {
		name, made, reply, want string
		dates                   map[string]string
	}{
		{name: "made job with no records", made: "2028/03/18", want: "2028/03/18"},
		{name: "made job with annotated variable", made: "clock = 2028/03/18 (토)", want: "2028/03/18"},
		{name: "relative", made: "Day 4"},
		{name: "unknown"},
		{name: "pending Korean header", made: "2028/03/03", reply: "[2028년 3월 18일 토요일 오전 10시]", want: "2028/03/18"},
		{name: "pending English header", made: "2028/03/03", reply: "Date: 2028-03-18 Saturday", want: "2028/03/18"},
		{name: "pending flashback", made: "2028/03/03", reply: "Date: 2028-03-18 Friday\n[Flashback]\n과거 장면", want: "2028/03/03"},
		{name: "no backwards pending", made: "2028/03/18", reply: "Date: 2028-03-17 Friday", want: "2028/03/18"},
		{name: "pending agreement", made: "2028/03/03", dates: map[string]string{"a": "2028-03-18", "b": "2028/03/18"}, want: "2028/03/18"},
		{name: "pending conflict", made: "2028/03/03", dates: map[string]string{"a": "2028-03-18", "b": "2028/03/19"}, want: "2028/03/03"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := make([]memory.ScopedTurn, 3)
			scope[2].Source.Dates = tc.dates
			if tc.reply != "" {
				scope[2].Source.Responses = []memory.SourceResponse{{Seq: 1, Data: tc.reply}}
			}
			day := sceneDayFromJobs(scope, 0, map[int]string{1: tc.made})
			if tc.want == "" && !day.IsZero() || tc.want != "" && memory.DayText(day) != tc.want {
				t.Fatalf("scene day = %v, want %q", day, tc.want)
			}
		})
	}
}

func TestDeliveryDateShortStoryYear(t *testing.T) {
	const raw = "823년 3월 18일 (토)"
	const normalized = "823/03/18 (토)"
	if got := memory.StoryDateWithWeekday(raw); got != normalized {
		t.Fatalf("normalized story date = %q, want %q", got, normalized)
	}
	for _, tc := range []struct{ name, text, input, want string }{
		{"Korean", "동쪽 문이 잠겼다.", "문이 열렸나요?", "현재 날짜: 823/03/18 (토)"},
		{"English", "The east gate was locked.", "Is the gate open?", "Current date: 823/03/18 (Sat)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, scope, req := date110Fixture(t, tc.text, normalized)
			req.Input = tc.input
			for _, value := range []string{raw, normalized} {
				scope[len(scope)-1].Source.Dates["clock"] = value
				got := bundleDelivery(t, db, scope, req)
				if len(got.IDs) != 1 || !strings.Contains(got.Block, "\n"+tc.want+"\n") {
					t.Fatalf("source date %q: expected %q with one record, got %+v", value, tc.want, got)
				}
			}
		})
	}
}

func TestPendingReplyDayWidenedHeaders(t *testing.T) {
	for _, reply := range []string{
		"[2028-03-18 Saturday]",
		"[2028년 3월 18일 토요일 오전 10시]",
		"[2028-03-18 (Sat), north station]",
		"[2028-03-18 (Sat), Friday]",
	} {
		if got := pendingReplyDay(reply); got.IsZero() || memory.DayText(got) != "2028/03/18" {
			t.Errorf("pendingReplyDay(%q) = %v", reply, got)
		}
	}
}

func TestSceneWeekdayDoesNotUseOlderResponses(t *testing.T) {
	today, _ := turnCalendar("2028/03/18")
	scope := []memory.ScopedTurn{{Source: memory.Source{Responses: []memory.SourceResponse{
		{Seq: 1, Data: "Date: 2028-03-18 (Sat)"},
		{Seq: 2, Data: "They left the gate."},
	}}}}
	if got := sceneWeekday(scope, today); got != 0 {
		t.Errorf("weekday from a superseded response = %d", got)
	}
}

func TestDeliveryDateBudgetAndLanes(t *testing.T) {
	for _, tc := range []struct{ name, text, input, dateLine string }{
		{"Korean", "동쪽 문이 잠겼다.", "문이 열렸나요?", "현재 날짜: 2028/03/18 (토)"},
		{"English", "The east gate was locked.", "Is the gate open?", "Current date: 2028/03/18 (Sat)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, scope, req := date110Fixture(t, tc.text, "2028-03-18")
			scope[0].Source.Members[0].Data = "[2028년 3월 18일 토요일 오전 10시]"
			req.Input = tc.input
			wide := bundleDelivery(t, db, scope, req)
			if len(wide.IDs) != 1 {
				t.Fatalf("wanted one record, got %v", wide.Trace)
			}
			recordSize, dateSize := lineSize(wide.Lines[0]), len([]rune(tc.dateLine))+1
			for _, test := range []struct {
				name        string
				chars, cost int
				wantDate    bool
			}{
				{"exact fit", recordSize + dateSize, recordSize + dateSize, true},
				{"one char short", recordSize + dateSize - 1, recordSize, false},
				{"sole record fit", recordSize, recordSize, false},
			} {
				t.Run(test.name, func(t *testing.T) {
					req.Chars = test.chars
					got := bundleDelivery(t, db, scope, req)
					if got.Chars != test.cost || !slices.Equal(got.IDs, wide.IDs) {
						t.Fatalf("budget %d, charged %d, want %d, records %v", req.Chars, got.Chars, test.cost, got.IDs)
					}
					wantCount := 0
					if test.wantDate {
						wantCount = 1
					}
					for _, block := range []string{got.Block, got.PDFBlock} {
						title, contents, _ := strings.Cut(block, "\n")
						if strings.Count(contents, tc.dateLine+"\n") != wantCount ||
							test.wantDate && !strings.HasPrefix(contents, tc.dateLine+"\n") ||
							title != BlockTitle+textPrint(contents).H+"]" {
							t.Fatalf("date or fingerprint incorrect: %q", block)
						}
					}
					if got.BlockChars != len([]rune(got.Block)) || strings.Contains(got.RetainedBlock, tc.dateLine) ||
						!slices.Equal(got.Lines, wide.Lines) || !slices.Equal(got.Whole, wide.Whole) {
						t.Fatalf("date changed record lines or the retained lane: %+v", got)
					}
				})
			}
			req.Chars = recordSize - 1
			req.Body = []string{"Body state fixture."}
			got := bundleDelivery(t, db, scope, req)
			if len(got.IDs) != 0 || got.Chars != 0 || got.PDFBlock != "" ||
				got.Block != deliveryBlock([]string{body.Header, req.Body[0]}) || got.RetainedBlock != got.Block {
				t.Fatalf("expected a body-only delivery, got %+v", got)
			}
			req.Body = nil
			if got := bundleDelivery(t, db, scope, req); got.Block != "" {
				t.Fatalf("expected empty delivery, got %q", got.Block)
			}
		})
	}
}

func TestDeliveryDateUnknownAndRelative(t *testing.T) {
	for _, day := range []string{"", "Day 4"} {
		db, scope, req := date110Fixture(t, "동쪽 문이 잠겼다.", day)
		scope[0].Source.Members[0].Data = "[2028년 3월 18일 토요일]"
		got := bundleDelivery(t, db, scope, req)
		if len(got.IDs) != 1 || strings.Contains(got.Block, "현재 날짜:") || strings.Contains(got.Block, "Current date:") {
			t.Fatalf("date %q, got %+v", day, got)
		}
	}
}

func TestDeliveryDateReservesRoomBeforeSelecting(t *testing.T) {
	const date = "현재 날짜: 2028/03/18 (토)"
	for _, tc := range []struct {
		name   string
		holds  map[int64]string
		pinned bool
	}{
		// ordinary records give their room to the date header
		{name: "ordinary"},
		// 1.11: the date header never displaces a pinned record
		{name: "pinned", holds: map[int64]string{1: HoldPin, 2: HoldPin}, pinned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mems := []memory.Memory{
				{Kind: "event", Scene: "S1", Body: "동쪽의 오래된 성문이 굳게 잠겨 있었다."},
				{Kind: "event", Scene: "S1", Body: "서쪽의 작은 문이 어제 크게 열렸다."},
			}
			db := fixtureDB(t, &contrastFixture{memories: mems, holds: tc.holds})
			scope := append(syntheticScope(), memory.ScopedTurn{Source: memory.Source{Dates: map[string]string{"clock": "2028/03/18 (토)"}}})
			req := DeliveryRequest{Input: "문이 열렸나요?", Payload: []TextPrint{{Role: "user"}}, Chars: 1000}
			wide := bundleDelivery(t, db, scope, req)
			if len(wide.Lines) != 2 || !strings.Contains(wide.Block, "\n"+date+"\n") {
				t.Fatalf("expected both records and the date with room to spare: %+v", wide)
			}
			both := lineSize(wide.Lines[0]) + lineSize(wide.Lines[1])
			for _, extra := range []int{0, lineSize(date) - 1} {
				req.Chars = both + extra
				tight := bundleDelivery(t, db, scope, req)
				if tight.Chars > req.Chars || tight.BlockChars != len([]rune(tight.Block)) {
					t.Fatalf("ceiling %d broken: %+v", req.Chars, tight)
				}
				if tc.pinned {
					if !slices.Equal(tight.IDs, wide.IDs) || tight.Chars != both || strings.Contains(tight.Block, date) {
						t.Fatalf("the date displaced a pinned record at %d chars: %+v", req.Chars, tight)
					}
					continue
				}
				if len(tight.IDs) != 1 || tight.IDs[0] != wide.IDs[0] ||
					tight.Chars != lineSize(tight.Lines[0])+lineSize(date) ||
					!strings.Contains(tight.Block, "\n"+date+"\n") || !strings.Contains(tight.PDFBlock, "\n"+date+"\n") {
					t.Fatalf("date did not get its reserved room at %d chars: %+v", req.Chars, tight)
				}
			}
			// with room for both records and the date, both keep the date
			req.Chars = both + lineSize(date)
			if got := bundleDelivery(t, db, scope, req); !slices.Equal(got.IDs, wide.IDs) || got.Chars != req.Chars ||
				!strings.Contains(got.Block, "\n"+date+"\n") {
				t.Fatalf("exact fit with the date at %d chars: %+v", req.Chars, got)
			}
		})
	}
}

func TestDeliveryDateContrastAndSecretOnly(t *testing.T) {
	db := fixtureDB(t, &contrastFixture{
		memories: []memory.Memory{
			{Kind: "event", Scene: "S1", Body: "비밀 문이 열렸다.", Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}},
			{Kind: "event", Scene: "S1", Body: "옛 종이 울렸다."},
			{Kind: "event", Scene: "S1", Body: "새 종이 어두운 북쪽 탑에서 울려 퍼졌다."},
			{Kind: "event", Scene: "S1", Body: strings.Repeat("커다란 종", 600)},
		},
		vectors: map[int64][]float32{1: {-1, 0}, 2: {-1, 0}, 3: {1, 0}},
	})
	scope, req := shownSubjectRequest()
	scope = append(scope, memory.ScopedTurn{Source: memory.Source{Dates: map[string]string{"clock": "2028/03/18"}}})
	const date = "현재 날짜: 2028/03/18"
	got := bundleDelivery(t, db, scope, req)
	if !slices.ContainsFunc(got.Trace, func(r TraceRow) bool { return r.ID == "M2" && r.Result == "contrast_removed" }) ||
		len(got.IDs) != 2 || !got.SecretIDs["M1"] || !slices.Contains(got.IDs, "M3") {
		t.Fatalf("expected contrast replay with one general and one secret record, got %+v", got.Trace)
	}
	var general int
	for i, id := range got.IDs {
		if !got.SecretIDs[id] {
			general += lineSize(got.Lines[i])
		}
	}
	if got.Chars != general+lineSize(date) || strings.Count(got.PDFBlock, date+"\n") != 1 ||
		strings.Count(got.Block, date+"\n") != 1 || strings.Contains(got.RetainedBlock, date) {
		t.Fatalf("date charge after contrast or lane split was incorrect: %+v", got)
	}
	req.Chars = general
	tight := bundleDelivery(t, db, scope, req)
	if general < lineSize(date) || !slices.Equal(tight.IDs, got.IDs) || !tight.SecretIDs["M1"] ||
		tight.Chars != general || tight.PDFBlock == "" || strings.Contains(tight.Block, date) {
		t.Fatalf("expected both records to fit at %d chars without the date, got %+v", general, tight)
	}
	req.Only = map[string]bool{"M1": true, "M3": true}
	req.Chars = general - 1
	secretOnly := bundleDelivery(t, db, scope, req)
	if !slices.Equal(secretOnly.IDs, []string{"M1"}) || secretOnly.Chars != lineSize(date) ||
		secretOnly.PDFBlock != "" || !strings.Contains(secretOnly.Block, date) {
		t.Fatalf("expected the date and secret record when the general record cannot fit, got %+v", secretOnly)
	}
	req.Only = map[string]bool{"M1": true}
	for _, budget := range []int{lineSize(date), lineSize(date) - 1} {
		req.Chars = budget
		secret := bundleDelivery(t, db, scope, req)
		withDate := budget == lineSize(date)
		if !slices.Equal(secret.IDs, []string{"M1"}) || secret.SecretChars == 0 || secret.Chars > budget ||
			strings.Contains(secret.Block, date) != withDate || secret.PDFBlock != "" ||
			// 2.2 M-98: with no general text every PDF mode sends the block
			// itself (memoryTransport "text_only"), which has the date
			strings.Contains(secret.RetainedBlock, date) || (secret.Chars == lineSize(date)) != withDate {
			t.Fatalf("secret-only budget %d, got %+v", budget, secret)
		}
	}
}

func date110Fixture(t *testing.T, text, day string) (*DB, []memory.ScopedTurn, DeliveryRequest) {
	t.Helper()
	db := fixtureDB(t, &contrastFixture{memories: []memory.Memory{{Kind: "event", Body: text}}})
	scope := syntheticScope()
	scope = append(scope, memory.ScopedTurn{Source: memory.Source{Session: "synthetic", Turn: 3, Dates: map[string]string{"clock": day}}})
	return db, scope, DeliveryRequest{Input: "문이 열렸나요?", Payload: []TextPrint{{Role: "user"}}, Chars: 1000}
}
