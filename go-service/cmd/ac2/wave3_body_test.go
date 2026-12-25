package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

// 2.1 wave 3, lane B: the historical body event scan, M-93, M-94, M-95 and
// what the screen and delivery show of a child.

// w3Plan is a plan of people N1, N2, ... named so, and turns 1, 2, ... of the
// jobs 11, 12, ...
func w3Plan(names []string, texts ...string) store.BodyScanPlan {
	plan := store.BodyScanPlan{PersonNames: map[string][]string{}}
	for i, name := range names {
		id := fmt.Sprintf("N%d", i+1)
		p := store.BodyScanPerson{Who: id, Aliases: map[string]string{id: name}, Appearances: map[int64][]string{}}
		plan.People = append(plan.People, p)
		plan.Cast = append(plan.Cast, store.BodyScanMember{BodyScanPerson: p})
		plan.PersonNames[id] = []string{name}
	}
	for i, text := range texts {
		plan.Turns = append(plan.Turns, store.BodyScanTurn{Number: i + 1, JobID: int64(i + 11), Text: []string{text}})
		plan.Jobs = append(plan.Jobs, int64(i+11))
	}
	return plan
}

// w3Events are the events kept of a model's rows about the plan's turns.
func w3Events(t *testing.T, plan store.BodyScanPlan, rows string) []store.ScannedBodyEvent {
	t.Helper()
	index := newScanIndex(plan)
	var out []store.ScannedBodyEvent
	for _, batch := range bodyScanEventBatches(bodyScanEventTurns(plan, index, nil), 3) {
		got, err := parseBodyScanEvents(`{"events":[`+rows+`]}`, batch, plan, index)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, got...)
	}
	return out
}

func w3Row(who string, turn int, kind, more, q string) string {
	return fmt.Sprintf(`{"who":%q,"turn":%d,"kind":%q%s,"q":%q}`, who, turn, kind, more, q)
}

func TestWave3BodyEventsAccepted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		names []string
		texts []string
		rows  []string
		want  []string // canonical kind outcome child when job
	}{
		{"two women, English", []string{"Mina", "Yuri"}, []string{"Mina and Yuri both started their periods."},
			[]string{w3Row("N1", 1, "period_start", "", "Mina and Yuri both started their periods."), w3Row("N2", 1, "period_start", "", "Mina and Yuri both started their periods.")},
			[]string{"N1 period_start    11", "N2 period_start    11"}},
		{"two women, Korean", []string{"미나", "유리"}, []string{"미나와 유리는 둘 다 생리를 시작했다."},
			[]string{w3Row("N1", 1, "period_start", "", "미나와 유리는 둘 다 생리를 시작했다."), w3Row("N2", 1, "period_start", "", "미나와 유리는 둘 다 생리를 시작했다.")},
			[]string{"N1 period_start    11", "N2 period_start    11"}},
		{"a positive test", []string{"Mina"}, []string{"Mina's pregnancy test was positive."},
			[]string{w3Row("N1", 1, "pregnancy_confirmed", "", "Mina's pregnancy test was positive.")},
			[]string{"N1 pregnancy_confirmed    11"}},
		{"pregnant and uneasy", []string{"미나"}, []string{"미나는 임신했고 불안했다."},
			[]string{w3Row("N1", 1, "pregnancy_confirmed", "", "미나는 임신했고 불안했다.")},
			[]string{"N1 pregnancy_confirmed    11"}},
		{"he got her pregnant", []string{"Jun", "Mina"}, []string{"Jun got Mina pregnant."},
			[]string{w3Row("N1", 1, "pregnancy_confirmed", "", "Jun got Mina pregnant."), w3Row("N2", 1, "pregnancy_confirmed", "", "Jun got Mina pregnant.")},
			[]string{"N2 pregnancy_confirmed    11"}},
		{"a birth and its child", []string{"Mina", "Yuri", "Hani"}, []string{"Mina gave birth to Hani. Yuri held her hand."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N3"`, "Mina gave birth to Hani.")},
			[]string{"N1 pregnancy_ended birth N3  11"}},
		{"a birth told of the child", []string{"미나", "유리", "하늬"}, []string{"미나의 딸 하늬가 태어났다."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N3"`, "미나의 딸 하늬가 태어났다."), w3Row("N2", 1, "pregnancy_ended", `,"outcome":"birth","child":"N3"`, "미나의 딸 하늬가 태어났다.")},
			[]string{"N1 pregnancy_ended birth N3  11"}},
		{"a miscarriage called a birth", []string{"Mina"}, []string{"Mina miscarried."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "Mina miscarried.")},
			[]string{"N1 pregnancy_ended loss   11"}},
		{"a stillbirth called a birth", []string{"미나"}, []string{"미나는 아이를 사산했다."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "미나는 아이를 사산했다.")},
			[]string{"N1 pregnancy_ended loss   11"}},
		{"a child named later", []string{"Mina", "Hani"}, []string{"Mina gave birth to a girl.", "It rained.", "Mina named her daughter Hani."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "Mina gave birth to a girl."), w3Row("N1", 3, "child_named", `,"child":"N2"`, "Mina named her daughter Hani.")},
			[]string{"N1 pregnancy_ended birth   11", "N1 child_named  N2  13"}},
		{"days before", []string{"미나"}, []string{"미나는 사흘 전 생리를 시작했다."},
			[]string{w3Row("N1", 1, "period_start", "", "미나는 사흘 전 생리를 시작했다.")},
			[]string{"N1 period_start   3 days before 11"}},
		{"a thought of something else", []string{"Mina"}, []string{"Mina sat alone. She thought of home when her period started."},
			[]string{w3Row("N1", 1, "period_start", "", "She thought of home when her period started.")},
			[]string{"N1 period_start    11"}},
		{"a thought of something else, Korean", []string{"미나"}, []string{"미나는 혼자 앉아 있었다. 집 생각을 하다가 생리가 시작되었다."},
			[]string{w3Row("N1", 1, "period_start", "", "집 생각을 하다가 생리가 시작되었다.")},
			[]string{"N1 period_start    11"}},
		{"remembered to breathe, then", []string{"Mina"}, []string{"Mina remembered to breathe. Then she gave birth to a healthy girl."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "Then she gave birth to a healthy girl.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"unlike before, that night", []string{"미나"}, []string{"예전과 달리 미나는 침착했다. 그날 밤 미나는 딸을 낳았다."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "그날 밤 미나는 딸을 낳았다.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"remembered someone as it happened", []string{"Mina"}, []string{"Mina remembered her mother as her period started."},
			[]string{w3Row("N1", 1, "period_start", "", "Mina remembered her mother as her period started.")},
			[]string{"N1 period_start    11"}},
		{"thought of spring", []string{"Mina"}, []string{"Mina thought of spring when her period started."},
			[]string{w3Row("N1", 1, "period_start", "", "Mina thought of spring when her period started.")},
			[]string{"N1 period_start    11"}},
		{"meant to hide it", []string{"미나"}, []string{"미나는 임신 사실을 숨기려고 했다."},
			[]string{w3Row("N1", 1, "pregnancy_confirmed", "", "미나는 임신 사실을 숨기려고 했다.")},
			[]string{"N1 pregnancy_confirmed    11"}},
		{"had wanted, and now", []string{"Mina"}, []string{"Mina smiled. She had wanted a baby for so long and now she was pregnant."},
			[]string{w3Row("N1", 1, "pregnancy_confirmed", "", "She had wanted a baby for so long and now she was pregnant.")},
			[]string{"N1 pregnancy_confirmed    11"}},
		{"married last year, today", []string{"미나"}, []string{"미나는 작년에 결혼했고 오늘 딸을 낳았다."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "미나는 작년에 결혼했고 오늘 딸을 낳았다.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"about to leave when", []string{"Mina"}, []string{"Mina was about to leave when her period started."},
			[]string{w3Row("N1", 1, "period_start", "", "Mina was about to leave when her period started.")},
			[]string{"N1 period_start    11"}},
		{"as calm as before", []string{"미나"}, []string{"미나는 예전처럼 침착하게 딸을 낳았다."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "미나는 예전처럼 침착하게 딸을 낳았다.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"awake from a dream", []string{"미나"}, []string{"꿈에서 깬 미나는 생리를 시작했다."},
			[]string{w3Row("N1", 1, "period_start", "", "꿈에서 깬 미나는 생리를 시작했다.")},
			[]string{"N1 period_start    11"}},
		{"remembered someone after it", []string{"Mina"}, []string{"Mina gave birth to a girl, and she remembered her mother."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "Mina gave birth to a girl, and she remembered her mother.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"with someone in mind", []string{"미나"}, []string{"미나는 엄마를 떠올리며 딸을 낳았다."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth"`, "미나는 엄마를 떠올리며 딸을 낳았다.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		// F03: only the one born is the child; the birth stays without
		{"a visitor is not the child", []string{"Mina", "Yuri"}, []string{"Mina gave birth to a girl. Yuri visited her."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N2"`, "Mina gave birth to a girl.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"a visitor is not the child, Korean", []string{"미나", "유리"}, []string{"미나는 딸을 낳았다. 유리가 찾아왔다."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N2"`, "미나는 딸을 낳았다.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"the child named right after", []string{"Mina", "Hani"}, []string{"Mina gave birth to a girl. She named her daughter Hani."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N2"`, "Mina gave birth to a girl.")},
			[]string{"N1 pregnancy_ended birth N2  11"}},
		{"another mother's child", []string{"Mina", "Sara", "Yuri"}, []string{"Mina gave birth to a girl. Sara named her own daughter Yuri."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N3"`, "Mina gave birth to a girl.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"an unknown mother's child", []string{"Mina", "Yuri"}, []string{"Mina gave birth to a girl. Sara named her own daughter Yuri."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N2"`, "Mina gave birth to a girl.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"an unknown mother's child, with an adverb", []string{"Mina", "Yuri"}, []string{"Mina gave birth. Sara quietly named her own daughter Yuri."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N2"`, "Mina gave birth.")},
			[]string{"N1 pregnancy_ended birth   11"}},
		{"one birth answered twice", []string{"Mina", "Yuri", "Hani"}, []string{"Mina gave birth to Hani. Yuri held her hand."},
			[]string{w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N2"`, "Mina gave birth to Hani."), w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N3"`, "Mina gave birth to Hani.")},
			[]string{"N1 pregnancy_ended birth N3  11"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, e := range w3Events(t, w3Plan(tc.names, tc.texts...), strings.Join(tc.rows, ",")) {
				got = append(got, fmt.Sprintf("%s %s %s %s %s %d", e.Canonical, e.Kind, e.Outcome, e.Child, e.When, e.JobID))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("events %q, want %q", got, tc.want)
			}
		})
	}
}

// A date is read with its weekday or without; one the turn does not write is
// not taken from the model.
func TestWave3BodyEventDates(t *testing.T) {
	for _, tc := range []struct{ line, when, want string }{
		{"2025-03-04", "2025-03-04", "2025/03/04"},
		{"2025-03-04 (Tue)", "2025-03-04 (Tue)", "2025/03/04"},
		{"2025-03-04 (Tue)", "2025/03/04", "2025/03/04"},
		{"2025년 3월 4일 화요일", "2025년 3월 4일 화요일", "2025/03/04"},
		{"2025년 3월 4일 화요일", "2025/03/04", "2025/03/04"},
		{"March 4, 2025", "2025/03/04", "2025/03/04"},
		{"2025-03-04", "2025/03/09", ""},
		{"2025-03-04", "", ""},
	} {
		plan := w3Plan([]string{"미나"}, tc.line+"\n미나는 생리를 시작했다.")
		got := w3Events(t, plan, w3Row("N1", 1, "period_start", fmt.Sprintf(`,"when":%q`, tc.when), "미나는 생리를 시작했다."))
		if len(got) != 1 || got[0].When != tc.want {
			t.Errorf("%q when %q: %+v, want %q", tc.line, tc.when, got, tc.want)
		}
	}
}

func TestWave3BodyEventsRejected(t *testing.T) {
	for _, tc := range []struct{ name, text, who, kind, more string }{
		{"remembered", "Mina remembered the day she gave birth to Hani.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"years ago", "3년 전 미나는 아이를 낳았다.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"flashback heading", "[회상] 미나는 아이를 낳았다.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"flashback scope", "Mina gave birth.", "N1", "pregnancy_ended", `,"outcome":"birth","scope":"flashback"`},
		{"planned", "Mina plans to get pregnant next year.", "N1", "pregnancy_confirmed", ""},
		{"planned, Korean", "미나는 임신할 계획이다.", "N1", "pregnancy_confirmed", ""},
		{"hypothetical", "If Mina were pregnant, she would quit.", "N1", "pregnancy_confirmed", ""},
		{"hypothetical, Korean", "미나가 임신했다면 달랐을 것이다.", "N1", "pregnancy_confirmed", ""},
		{"denied", "미나는 임신하지 않았다.", "N1", "pregnancy_confirmed", ""},
		{"denied, English", "Mina was not pregnant.", "N1", "pregnancy_confirmed", ""},
		{"asked", "Is Mina pregnant?", "N1", "pregnancy_confirmed", ""},
		{"a test bought", "미나는 임신 테스트기를 샀다.", "N1", "pregnancy_confirmed", ""},
		{"thought she might be", "Mina thought she might be pregnant.", "N1", "pregnancy_confirmed", ""},
		{"thought she was", "Mina thought she was pregnant.", "N1", "pregnancy_confirmed", ""},
		{"thought of being", "Mina thought of getting pregnant.", "N1", "pregnancy_confirmed", ""},
		{"thought of what would be", "Mina thought of what would happen when her period started.", "N1", "period_start", ""},
		{"thought of a plan", "Mina thought of resting after she gave birth.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"thought of the day", "Mina thought of the day when she gave birth.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"thought of back then", "Mina thought of home when she was pregnant.", "N1", "pregnancy_confirmed", ""},
		{"sickness", "Mina felt sick and craved pickles.", "N1", "pregnancy_confirmed", ""},
		{"morning sickness, Korean", "미나는 입덧 같은 메스꺼움을 느꼈다.", "N1", "pregnancy_confirmed", ""},
		{"a late period", "미나의 생리가 늦어졌다.", "N1", "period_start", ""},
		{"cramps", "미나는 생리통이 심했다.", "N1", "period_start", ""},
		{"wished", "미나는 아이를 낳고 싶었다.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"the one born", "Yuri gave birth to Mina.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"the one born, Korean", "유리는 미나를 낳았다.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"someone else", "Mina watched. Yuri started her period.", "N1", "period_start", ""},
		{"not that kind", "Mina gave birth.", "N1", "period_start", ""},
		{"no such kind", "Mina was pregnant.", "N1", "ovulation", ""},
		{"a past that goes on", "3년 전 겨울이었다. 그날 미나는 아이를 낳았다.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"a memory that goes on", "Mina remembered that winter. She had given birth alone.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"the night remembered, Korean", "미나는 아이를 낳은 밤을 떠올렸다.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"told as dreamed", "Mina gave birth, she dreamed.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"dreamed", "Mina dreamed that she gave birth.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"years ago, at the end", "Mina gave birth to Hani three years ago.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"but years ago", "Mina gave birth, but that was years ago.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"last year, Korean", "작년 봄 미나는 아이를 낳았다.", "N1", "pregnancy_ended", `,"outcome":"birth"`},
		{"supposed, and now", "If Mina were rich and now she was pregnant, she would quit.", "N1", "pregnancy_confirmed", ""},
		{"meant to, Korean", "미나는 임신하려고 했다.", "N1", "pregnancy_confirmed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := w3Plan([]string{"Mina", "Yuri", "Hani"}, strings.NewReplacer("미나", "Mina", "유리", "Yuri").Replace(tc.text))
			if got := w3Events(t, plan, w3Row(tc.who, 1, tc.kind, tc.more, plan.Turns[0].Text[0])); len(got) != 0 {
				t.Fatalf("kept %+v", got)
			}
			plan = w3Plan([]string{"미나", "유리", "하늬"}, strings.NewReplacer("Mina", "미나", "Yuri", "유리").Replace(tc.text))
			if got := w3Events(t, plan, w3Row(tc.who, 1, tc.kind, tc.more, plan.Turns[0].Text[0])); len(got) != 0 {
				t.Fatalf("kept %+v", got)
			}
		})
	}
	plan := w3Plan([]string{"Mina"}, "Mina started her period.")
	if got := w3Events(t, plan, w3Row("N1", 1, "period_start", "", "Mina said she started her period.")); len(got) != 0 {
		t.Fatalf("a quote the turn does not have: %+v", got)
	}
}

// F03: a name is the one born where the birth, or a naming after it, says so.
func TestWave3BodyBornAs(t *testing.T) {
	names := []string{"Mina", "Yuri", "Hani", "미나", "유리", "하늬"}
	for _, tc := range []struct {
		text, child string
		want        bool
	}{
		{"Mina gave birth to a healthy baby girl named Hani.", "Hani", true},
		{"Mina gave birth to a girl, Hani.", "Hani", true},
		{"Mina gave birth to Hani at dawn.", "Hani", true},
		{"Mina gave birth to a girl whom she named Hani.", "Hani", true},
		{"Mina delivered a healthy boy named Hani.", "Hani", true},
		{"Hani was born at dawn.", "Hani", true},
		{"Hani, her first daughter, was born.", "Hani", true},
		{"Mina gave birth to a girl. The nurse called her Hani.", "Hani", true},
		{"미나는 하늬를 무사히 낳았다.", "하늬", true},
		{"미나의 딸 하늬가 태어났다.", "하늬", true},
		{"하늬라는 딸이 태어났다.", "하늬", true},
		{"미나가 낳은 딸 하늬는 울었다.", "하늬", true},
		{"미나는 딸을 낳았다. 이름은 하늬였다.", "하늬", true},
		{"미나는 딸을 낳았다. 비가 내렸다. 아이를 하늬라고 불렀다.", "하늬", true},

		{"Mina gave birth to a girl. Mina named her own daughter Hani.", "Hani", true},
		{"Mina gave birth to a girl. She named her own daughter Hani.", "Hani", true},
		{"Mina Park gave birth to a girl. Mina Park named her daughter Hani.", "Hani", true},
		{"Mina gave birth to a girl. Mina's daughter was named Hani.", "Hani", true},
		{"Mina gave birth to a girl. Mina's husband named their daughter Hani.", "Hani", true},
		{"Mina gave birth to a girl. Jun named his daughter Hani.", "Hani", true},
		{"Mina gave birth to a girl. Yuri called her Hani.", "Hani", true},
		{"Mina gave birth to a girl. Yuri named the baby Hani.", "Hani", true},
		{"미나는 딸을 낳았다. 미나는 자기 딸을 하늬라고 이름 지었다.", "하늬", true},
		{"미나는 딸을 낳았다. 미나의 딸 이름은 하늬였다.", "하늬", true},

		{"Mina gave birth to a girl. Yuri named her own daughter Hani.", "Hani", false},
		{"Mina gave birth to a girl. Yuri named her daughter Hani.", "Hani", false},
		{"Mina gave birth to a girl, and Yuri named her own daughter Hani.", "Hani", false},
		{"Mina gave birth to a girl. Mina watched as Yuri named her own daughter Hani.", "Hani", false},
		{"Mina gave birth to a girl. Yuri smiled. She named her own daughter Hani.", "Hani", false},
		{"Mina gave birth to a girl. Yuri's daughter was named Hani.", "Hani", false},
		{"Mina gave birth to a girl. Sara had named her own daughter Hani.", "Hani", false},
		{"Mina gave birth to a girl. Sara's daughter was named Hani.", "Hani", false},
		{"Mina gave birth to a girl. Mina's sister named her own daughter Hani.", "Hani", false},
		{"Mina gave birth. Sara quietly named her own daughter Hani.", "Hani", false},
		{"Mina gave birth. Sara already named her own daughter Hani.", "Hani", false},
		{"Mina gave birth. Sara had later quietly named her own daughter Hani.", "Hani", false},
		{"Mina gave birth. Yuri quietly named her own daughter Hani.", "Hani", false},
		{"Mina gave birth. Mina quietly named her own daughter Hani.", "Hani", true},
		{"Mina gave birth. She quietly named her own daughter Hani.", "Hani", true},
		{"Mina gave birth. Mina smiled at Sara and quietly named her own daughter Hani.", "Hani", true},
		{"미나는 딸을 낳았다. 유리는 자기 딸을 하늬라고 이름 지었다.", "하늬", false},
		{"미나는 딸을 낳았다. 유리의 딸 이름은 하늬였다.", "하늬", false},
		{"Mina gave birth to a girl. Yuri visited her.", "Yuri", false},
		{"Mina gave birth to a girl, Yuri at her side.", "Yuri", false},
		{"Mina gave birth to a girl and Yuri smiled.", "Yuri", false},
		{"Mina gave birth with Yuri beside her.", "Yuri", false},
		{"Mina gave birth, Yuri.", "Yuri", false},
		{"Yuri wept when Hani was born.", "Yuri", false},
		{"Mina gave birth to a girl. It rained. A man met a woman and called her Yuri.", "Yuri", false},
		{"미나는 유리를 보며 딸을 낳았다.", "유리", false},
		{"미나는 유리를 만난 뒤에 딸을 낳았다.", "유리", false},
		{"유리가 온 날 딸이 태어났다.", "유리", false},
		{"미나는 딸을 낳았다. 비가 내렸다. 고양이를 유리라고 불렀다.", "유리", false},
		{"미나는 딸을 낳았다. 딸을 유리라고 부르지 않았다.", "유리", false},
	} {
		index := newScanIndex(w3Plan(names, tc.text))
		rows := index.turns[0].rows
		child := index.cast[slices.Index(names, tc.child)]
		mother := index.cast[slices.Index(names, tc.child)/3*3] // Mina or 미나
		cue := scanBore
		span := cue.FindStringIndex(rows[0].text)
		if span == nil {
			cue = scanBorn
			span = cue.FindStringIndex(rows[0].text)
		}
		if span == nil {
			t.Errorf("%q: no birth", tc.text)
			continue
		}
		for _, loc := range scanSentences.FindAllStringIndex(rows[0].text, -1) {
			if span[0] < loc[0] || span[0] >= loc[1] {
				continue
			}
			if got := child.bornAs(mother, rows, 0, loc, span, cue); got != tc.want {
				t.Errorf("%q: %s born %v, want %v", tc.text, tc.child, got, tc.want)
			}
		}
	}
}

// F06: a turn with more people than one part takes is read in further parts;
// it is done when all of them are, and only its new people are read again.
func TestWave3BodyEventPeoplePages(t *testing.T) {
	var names []string
	for i := 1; i <= 45; i++ {
		names = append(names, fmt.Sprintf("Person%02d", i))
	}
	text := strings.Join(names, ", ") + " watched. Person45 started her period."
	plan := w3Plan(names, text)
	done := map[string]bodyScanEventMark{}
	read := func(plan store.BodyScanPlan) (who []string, left int) {
		t.Helper()
		turns := bodyScanEventTurns(plan, newScanIndex(plan), done)
		n := 0
		for _, batch := range bodyScanEventBatches(turns, 1) {
			for _, part := range batch {
				if len(part.People) > bodyScanEventPeople {
					t.Fatalf("%d people in one part", len(part.People))
				}
				for _, p := range part.People {
					who = append(who, p.Who)
				}
				done[part.key] = part.mark.and(done[part.key])
				n++
			}
		}
		return who, len(turns) - n
	}
	ids := func(from, to int) (out []string) {
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprintf("N%d", i))
		}
		return out
	}
	if who, left := read(plan); !slices.Equal(who, ids(1, 40)) || left != 1 {
		t.Fatalf("first scan: %v, %d left", who, left)
	}
	if who, left := read(plan); !slices.Equal(who, ids(41, 45)) || left != 0 {
		t.Fatalf("second scan: %v, %d left", who, left)
	}
	if who, left := read(plan); who != nil || left != 0 {
		t.Fatalf("read already: %v, %d left", who, left)
	}
	more := w3Plan(append(slices.Clone(names), "Person46"), text)
	more.Cast[45].Appearances[11] = []string{"N46"}
	if who, left := read(more); !slices.Equal(who, ids(46, 46)) || left != 0 {
		t.Fatalf("a new person: %v, %d left", who, left)
	}
	if who, left := read(w3Plan(names, text+" It rained.")); !slices.Equal(who, ids(1, 40)) || left != 1 {
		t.Fatalf("a changed text: %v, %d left", who, left)
	}
	got := w3Events(t, plan, w3Row("N45", 1, "period_start", "", "Person45 started her period."))
	if len(got) != 1 || got[0].Canonical != "N45" {
		t.Fatalf("the last person's event: %+v", got)
	}
}

// A birth's child may be on another page than its mother: every child the turn
// names is offered on each page, and only the page's own people have events.
func TestWave3BodyEventChildOnOtherPage(t *testing.T) {
	var names []string
	for i := 1; i <= 41; i++ {
		names = append(names, fmt.Sprintf("Person%02d", i))
	}
	const quote = "Person01 gave birth to Person41."
	row := w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N41"`, quote)
	text := strings.Join(names[1:40], ", ") + " watched. " + quote
	plan := w3Plan(names, text)
	index := newScanIndex(plan)
	turns := bodyScanEventTurns(plan, index, nil)
	if len(turns) != 2 || len(turns[0].People) != 40 || len(turns[1].People) != 1 {
		t.Fatalf("%d pages", len(turns))
	}
	if prompt := bodyScanEventPrompt(turns[:1]); !strings.Contains(prompt, `"children":[{"who":"N41","name":"Person41"}]`) {
		t.Fatalf("the child is not offered: %s", prompt)
	}
	got, err := parseBodyScanEvents(`{"events":[`+row+`]}`, turns[:1], plan, index)
	if err != nil || len(got) != 1 || got[0].Canonical != "N1" || got[0].Child != "N41" {
		t.Fatalf("page 1: %+v %v", got, err)
	}
	// page 2 offers the mother as a child only
	if got, err := parseBodyScanEvents(`{"events":[`+row+`]}`, turns[1:], plan, index); err != nil || len(got) != 0 {
		t.Fatalf("page 2: %+v %v", got, err)
	}
	plan.Cast[40].Stage = "adult"
	turns = bodyScanEventTurns(plan, index, nil)
	got, err = parseBodyScanEvents(`{"events":[`+row+`]}`, turns[:1], plan, index)
	if len(turns[0].Children) != 0 || err != nil || slices.ContainsFunc(got, func(e store.ScannedBodyEvent) bool { return e.Child != "" }) {
		t.Fatalf("a grown child: %+v %v", got, err)
	}
	// those who can only be a child are all offered too, past one page
	const last = "Person01 gave birth to Person42."
	plan = w3Plan(append(slices.Clone(names), "Person42"), strings.Join(names[1:], ", ")+" slept. "+last)
	for i := 1; i < 42; i++ {
		plan.Cast[i].Blocked = true
	}
	if got := w3Events(t, plan, w3Row("N1", 1, "pregnancy_ended", `,"outcome":"birth","child":"N42"`, last)); len(got) != 1 || got[0].Child != "N42" {
		t.Fatalf("the last of many children: %+v", got)
	}
}

func TestWave3BodyEventPeoplePagesMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	var entities, lines []string
	for i := 1; i <= 45; i++ {
		name := fmt.Sprintf("Person%02d", i)
		entities = append(entities, fmt.Sprintf(`{"id":"n%d","name":%q,"type":"person"}`, i, name))
		lines = append(lines, name+" arrived.")
	}
	const quote = "Person45 started her period."
	scope := f.observe(t, "A", 1, strings.Join(append(lines, quote), "\n"))
	job := u3Save(t, f.db, scope[0].Source, `{"entities":[`+strings.Join(entities, ",")+`]}`)
	last := f.name(t, job.ID, "Person45")
	asked := map[string]int{}
	var sizes []int
	h := bodyScanHandler(f.pipe, f.db, f.critic(t, func(w http.ResponseWriter, _ *http.Request, prompt string) {
		if !strings.HasPrefix(prompt, "Find the body events") {
			scanCriticReply(w, `{"profiles":[]}`)
			return
		}
		n := 0
		for i := 1; i <= 45; i++ {
			if name := fmt.Sprintf("Person%02d", i); strings.Contains(prompt, fmt.Sprintf(`"name":%q`, name)) {
				asked[name]++
				n++
			}
		}
		sizes = append(sizes, n)
		if !strings.Contains(prompt, `"name":"Person45"`) {
			scanCriticReply(w, `{"events":[]}`)
			return
		}
		scanCriticReply(w, `{"events":[`+w3Row(last, 1, "period_start", "", quote)+`]}`)
	}))
	saved := 0.0
	for scan := 1; len(sizes) < 2; scan++ {
		if scan > 5 {
			t.Fatalf("people asked about in parts of %v after %d scans", sizes, scan-1)
		}
		v := scanPOST(t, h, "A", 200)
		n, _ := v["events_saved"].(float64)
		saved += n
		if left, _ := v["event_turns_remaining"].(float64); (left == 0) != (len(sizes) >= 2) {
			t.Fatalf("scan %d: %v after parts of %v", scan, v, sizes)
		}
	}
	if !slices.Equal(sizes, []int{40, 5}) || len(asked) != 45 || saved != 1 {
		t.Fatalf("parts of %v, %d people asked about, %v events saved", sizes, len(asked), saved)
	}
	if f.count(t, "SELECT COUNT(*) FROM body_events WHERE kind='period_start' AND who=?", last) != 1 {
		t.Fatal("the event of the last person is not stored")
	}
}

// P2-02: a scan the story outran at every save says so, saves nothing and
// leaves its turns to the next scan.
func TestWave3BodyScanStaleMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	const text = "미나는 여자였다. 미나는 생리를 시작했다."
	replies := []string{text}
	scope := f.observe(t, "A", 1, replies...)
	mina := f.name(t, u3Save(t, f.db, scope[0].Source, `{"entities":[`+scanMina+`]}`).ID, "미나")
	h := bodyScanHandler(f.pipe, f.db, f.critic(t, func(w http.ResponseWriter, _ *http.Request, prompt string) {
		if strings.HasPrefix(prompt, "Find the body events") {
			scanCriticReply(w, `{"events":[`+w3Row(mina, 1, "period_start", "", "미나는 생리를 시작했다.")+`]}`)
			return
		}
		scanCriticReply(w, fmt.Sprintf(`{"profiles":[{"who":%q,"turn":1,"sex":"female","q":"미나는 여자였다."}]}`, mina))
	}))
	save, moving, saves := saveBodyScan, true, 0
	t.Cleanup(func() { saveBodyScan = save })
	saveBodyScan = func(db *store.DB, ctx context.Context, chat string, turns []memory.ScopedTurn, found store.BodyScanFound) (store.BodyScanSaved, error) {
		saves++
		if moving { // a turn is made and its job ends right before this save
			replies = append(replies, fmt.Sprintf("비가 %d번 내렸다.", saves))
			now := f.observe(t, "A", 1+saves, replies...)
			u3Save(t, f.db, now[len(now)-1].Source, `{"entities":[]}`)
		}
		return save(db, ctx, chat, turns, found)
	}
	v := scanPOST(t, h, "A", 200)
	if v["stale"] != true || v["code"] != "body_scan_stale" || v["status"] != "ok" || saves != 3 || v["event_turns_remaining"] == nil || v["events_saved"] != nil || v["profiles_saved"] != 0.0 {
		t.Fatalf("%v after %d saves", v, saves)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM body_events"); n != 0 {
		t.Fatalf("%d rows saved", n)
	}
	moving = false
	v = scanPOST(t, h, "A", 200)
	if v["stale"] != nil || v["code"] != nil || v["events_saved"] != 1.0 || v["profiles_saved"] != 1.0 {
		t.Fatalf("scanned again: %v", v)
	}
}

// The turns read do not depend on who still needs a profile; a turn with no
// event word costs no call; and a child is only offered as a child.
func TestWave3BodyEventTurns(t *testing.T) {
	plan := w3Plan([]string{"Mina", "Hani"}, "Mina felt sick.", "Mina held Hani. Mina gave birth.")
	plan.People = nil // both already profiled
	plan.Cast[1].Blocked = true
	turns := bodyScanEventTurns(plan, newScanIndex(plan), nil)
	if len(turns) != 1 || turns[0].Turn != 2 || len(turns[0].People) != 2 || turns[0].People[0].ChildOnly || !turns[0].People[1].ChildOnly {
		t.Fatalf("turns %+v", turns)
	}
	if got := w3Events(t, plan, w3Row("N2", 2, "pregnancy_ended", "", "Mina gave birth.")); len(got) != 0 {
		t.Fatalf("an event of a child: %+v", got)
	}
	plan.Cast[0].Blocked = true
	if turns := bodyScanEventTurns(plan, newScanIndex(plan), nil); len(turns) != 0 {
		t.Fatalf("a turn with nobody to record for: %+v", turns)
	}
}

// Of two people with one name, a turn is about the one its memory refers to.
func TestWave3BodyEventSameName(t *testing.T) {
	plan := w3Plan([]string{"Mina", "Mina"}, "Mina gave birth.")
	plan.Cast[1].Appearances[11] = []string{"N2"}
	turns := bodyScanEventTurns(plan, newScanIndex(plan), nil)
	if len(turns) != 1 || len(turns[0].People) != 1 || turns[0].People[0].Who != "N2" {
		t.Fatalf("turns %+v", turns)
	}
}

func TestWave3BodyEventBatches(t *testing.T) {
	var texts []string
	for i := 0; i < 120; i++ {
		texts = append(texts, "Mina started her period. "+strings.Repeat("It rained. ", 80))
	}
	plan := w3Plan([]string{"Mina"}, texts...)
	turns := bodyScanEventTurns(plan, newScanIndex(plan), nil)
	read := 0
	for len(turns[read:]) > 0 {
		batches := bodyScanEventBatches(turns[read:], bodyScanCalls)
		if len(batches) == 0 || len(batches) > bodyScanCalls {
			t.Fatalf("%d batches with %d turns left", len(batches), len(turns)-read)
		}
		for _, batch := range batches {
			if n := utf8.RuneCountInString(bodyScanEventPrompt(batch)); n > bodyScanMaxPrompt || len(batch) > bodyScanMaxPeople {
				t.Fatalf("a prompt of %d runes, %d parts", n, len(batch))
			}
			for _, turn := range batch {
				if turn.key != turns[read].key {
					t.Fatalf("part %s out of order", turn.key)
				}
				read++
			}
		}
	}
	if bodyScanEventJobs(turns) != 120 || bodyScanEventBatches(turns, 0) != nil {
		t.Fatalf("%d turns read", bodyScanEventJobs(turns))
	}
}

// M-94: a cue belongs to the person its clause is about.
func TestWave3BodyScanSubjects(t *testing.T) {
	for _, tc := range []struct {
		name, text, who, fields string
		accept                  bool
	}{
		{"her baby", "Mina was her baby.", "N1", `"stage":"child"`, true},
		{"held her baby", "Mina held her baby.", "N1", `"stage":"child"`, false},
		{"newborn with a nickname", "Mina is a newborn, nicknamed Pip.", "N1", `"stage":"child"`, true},
		{"nickname only", "Mina was nicknamed baby.", "N1", `"stage":"child"`, false},
		{"the wife", "철수는 Mina의 남편이고 Mina는 여자였다.", "N1", `"sex":"female"`, true},
		{"the wife is no man", "철수는 Mina의 남편이고 Mina는 여자였다.", "N1", `"sex":"male"`, false},
		{"the husband", "철수는 Mina의 남편이고 Mina는 여자였다.", "N2", `"sex":"male"`, true},
		{"the husband is no woman", "철수는 Mina의 남편이고 Mina는 여자였다.", "N2", `"sex":"female"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batches, _ := bodyScanBatches(w3Plan([]string{"Mina", "철수"}, tc.text))
			rows, err := parseBodyScan(fmt.Sprintf(`{"profiles":[{"who":%q,"turn":1,%s,"q":%q}]}`, tc.who, tc.fields, tc.text), batches[0])
			if err != nil || (len(rows) == 1) != tc.accept {
				t.Fatalf("rows %+v err %v, accept %v", rows, err, tc.accept)
			}
		})
	}
}

// M-93: turns made after the plan are placed among the scanned rows.
func TestWave3BodyScanProjection(t *testing.T) {
	names := []string{"미나", "유리"}
	const woman, child, grown = "미나는 여자였다. 유리는 여자였다.", "미나는 아직 아이였다.", "미나는 자라서 어른이 되었다."
	plan := w3Plan(names, woman)
	rows := []store.ScannedBodyProfile{
		{JobID: 11, Who: "N1", Canonical: "N1", Name: "미나", Sex: "female", Quote: "미나는 여자였다."},
		{JobID: 11, Who: "N2", Canonical: "N2", Name: "유리", Sex: "female", Quote: "유리는 여자였다."},
	}
	of := func(now store.BodyScanPlan) (mina []store.ScannedBodyProfile, yuri int) {
		for _, r := range projectBodyScan(rows, plan, now) {
			if r.Canonical == "N1" {
				mina = append(mina, r)
			} else {
				yuri++
			}
		}
		return mina, yuri
	}
	if mina, yuri := of(plan); len(mina) != 1 || yuri != 1 {
		t.Fatalf("an unchanged story: %+v %d", mina, yuri)
	}
	if mina, yuri := of(w3Plan(names, woman, "비가 내렸다.")); len(mina) != 1 || yuri != 1 {
		t.Fatalf("an unrelated turn: %+v %d", mina, yuri)
	}
	if mina, yuri := of(w3Plan(names, woman, child)); len(mina) != 0 || yuri != 1 {
		t.Fatalf("a child now: %+v %d", mina, yuri)
	}
	if mina, yuri := of(w3Plan(names, woman, child, grown)); len(mina) != 1 || mina[0].JobID != 13 || mina[0].Sex != "female" || mina[0].Stage != "adult" || mina[0].Quote != grown || yuri != 1 {
		t.Fatalf("grown up later: %+v %d", mina, yuri)
	}
	if mina, yuri := of(w3Plan(names, woman, grown, child)); len(mina) != 0 || yuri != 1 {
		t.Fatalf("a child after the growth: %+v %d", mina, yuri)
	}
	if len(rows) != 2 || rows[0].Canonical != "N1" {
		t.Fatalf("the scan's own rows changed: %+v", rows)
	}
}

// M-95: scanning again goes on after the people already checked, also when a
// batch ends early for its size; each is checked once in a round.
func TestWave3BodyScanContinuation(t *testing.T) {
	for _, size := range []int{0, 280} {
		var names, texts []string
		for i := 1; i <= 100; i++ {
			names = append(names, fmt.Sprintf("Person%03d", i))
			for j := 0; j < 1+size/50; j++ {
				texts = append(texts, names[i-1]+" said she came. "+strings.Repeat("가", size))
			}
		}
		plan := w3Plan(names, texts...)
		index := newScanIndex(plan)
		people := bodyScanCandidates(plan, index, nil)
		if len(people) != 100 {
			t.Fatalf("%d candidates", len(people))
		}
		if len(index.hits) > len(texts) {
			t.Fatalf("%d texts read for %d rows: not shared", len(index.hits), len(texts))
		}
		done, seen := map[string]string{}, 0
		for scan := 1; ; scan++ {
			batches, left := bodyScanBatchesOf(people, done, bodyScanCalls)
			if len(batches) == 0 || len(batches) > bodyScanCalls || scan > 100 {
				t.Fatalf("scan %d: %d batches, %d left", scan, len(batches), left)
			}
			for _, batch := range batches {
				if len(batch) == 0 || len(batch) > bodyScanMaxPeople || utf8.RuneCountInString(bodyScanPrompt(batch)) > bodyScanMaxPrompt {
					t.Fatalf("scan %d: a batch of %d", scan, len(batch))
				}
				for _, p := range batch {
					if _, again := done[p.Who]; again {
						t.Fatalf("scan %d: %s again", scan, p.Who)
					}
					done[p.Who] = p.mark
					seen++
				}
			}
			if left != 100-seen {
				t.Fatalf("scan %d: %d left after %d", scan, left, seen)
			}
			if left == 0 {
				break
			}
		}
	}
}

func TestWave3BodyScanContinuationMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	var entities, lines []string
	for i := 1; i <= 80; i++ {
		name := fmt.Sprintf("Person%02d", i)
		entities = append(entities, fmt.Sprintf(`{"id":"n%d","name":%q,"type":"person"}`, i, name))
		lines = append(lines, name+" arrived.")
	}
	scope := f.observe(t, "A", 1, strings.Join(lines, "\n"))
	job := u3Save(t, f.db, scope[0].Source, `{"entities":[`+strings.Join(entities, ",")+`]}`)
	asked := map[string]int{}
	h := bodyScanHandler(f.pipe, f.db, f.critic(t, func(w http.ResponseWriter, _ *http.Request, prompt string) {
		for i := 1; i <= 80; i++ {
			if strings.Contains(prompt, fmt.Sprintf(`"name":"Person%02d"`, i)) {
				asked[fmt.Sprintf("Person%02d", i)]++
			}
		}
		scanCriticReply(w, `{"profiles":[]}`)
	}))
	total := 0
	for scan := 1; ; scan++ {
		before := f.calls.Load()
		v := scanPOST(t, h, "A", 200)
		n, _ := v["scanned"].(float64)
		left, _ := v["remaining"].(float64)
		total += int(n)
		if calls := f.calls.Load() - before; n == 0 || calls > bodyScanCalls || int(left) != 80-total || scan > 20 {
			t.Fatalf("scan %d: %v after %d calls, %d checked", scan, v, calls, total)
		}
		if left == 0 {
			if scan == 1 {
				t.Fatal("80 people in one scan")
			}
			break
		}
	}
	for i := 1; i <= 80; i++ {
		if name := fmt.Sprintf("Person%02d", i); asked[name] != 1 {
			t.Fatalf("%s (%s) asked %d times", name, f.name(t, job.ID, name), asked[name])
		}
	}
}

// The whole story is read for events, whoever has a profile; scanning again,
// also after a restart, adds nothing; the child born is not modeled.
func TestWave3BodyEventRescanMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	scope := f.observe(t, "A", 1, "2025-03-04 (Tue)\n미나와 유리는 둘 다 생리를 시작했다.", "미나는 임신했다. 의사가 확인해 주었다.", "미나는 딸을 낳았다.",
		"미나는 딸의 이름을 하늬라고 지었다.", "유리는 유산했다.")
	first := u3Save(t, f.db, scope[0].Source, `{"elapsed_days":0,"entities":[`+scanMina+`,{"id":"n2","name":"유리","type":"person"}],
		"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"profile","who":"n2","sex":"female"}]}`)
	jobs := []int64{first.ID}
	for i := 1; i < 5; i++ {
		entities := ""
		if i == 3 {
			entities = `{"id":"n1","name":"하늬","type":"person"}`
		}
		jobs = append(jobs, u3Save(t, f.db, scope[i].Source, `{"elapsed_days":100,"entities":[`+entities+`]}`).ID)
	}
	mina, yuri, hani := f.name(t, jobs[0], "미나"), f.name(t, jobs[0], "유리"), f.name(t, jobs[3], "하늬")
	const both = "미나와 유리는 둘 다 생리를 시작했다."
	m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, prompt string) {
		if !strings.HasPrefix(prompt, "Find the body events") {
			scanCriticReply(w, `{"profiles":[]}`)
			return
		}
		scanCriticReply(w, `{"events":[`+strings.Join([]string{
			w3Row(mina, 1, "period_start", `,"when":"2025-03-04 (Tue)"`, both), w3Row(yuri, 1, "period_start", "", both),
			w3Row(mina, 2, "pregnancy_confirmed", "", "미나는 임신했다."),
			w3Row(mina, 3, "pregnancy_ended", `,"outcome":"birth"`, "미나는 딸을 낳았다."),
			w3Row(mina, 4, "child_named", fmt.Sprintf(`,"child":%q`, hani), "미나는 딸의 이름을 하늬라고 지었다."),
			w3Row(yuri, 5, "pregnancy_ended", `,"outcome":"birth"`, "유리는 유산했다."),
		}, ",")+`]}`)
	})
	scan := bodyScanHandler(f.pipe, f.db, m)
	v := scanPOST(t, scan, "A", 200)
	if v["events_saved"] != 6.0 || v["event_turns_scanned"] != 5.0 || v["event_turns_remaining"] != nil {
		t.Fatalf("first scan %v", v)
	}
	for _, want := range []struct {
		job       int64
		who, kind string
		outcome   string
	}{{jobs[0], mina, "period_start", ""}, {jobs[0], yuri, "period_start", ""}, {jobs[1], mina, "pregnancy_confirmed", ""},
		{jobs[2], mina, "pregnancy_ended", "birth"}, {jobs[3], mina, "child_named", ""}, {jobs[4], yuri, "pregnancy_ended", "loss"}} {
		if f.count(t, `SELECT COUNT(*) FROM body_events WHERE job_id=? AND who=? AND kind=? AND COALESCE(JSON_UNQUOTE(JSON_EXTRACT(detail,'$.outcome')),'')=?
			AND JSON_UNQUOTE(JSON_EXTRACT(detail,'$.visibility'))='private' AND JSON_UNQUOTE(JSON_EXTRACT(detail,'$.q'))<>''`, want.job, want.who, want.kind, want.outcome) != 1 {
			t.Fatalf("not stored once, private and quoted: %+v", want)
		}
	}
	calls := f.calls.Load()
	if v := scanPOST(t, scan, "A", 200); v["events_saved"] != nil || f.calls.Load() != calls {
		t.Fatalf("again: %v after %d calls", v, f.calls.Load()-calls)
	}
	if v := scanPOST(t, bodyScanHandler(f.pipe, f.db, m), "A", 200); v["events_saved"] != nil || f.calls.Load() == calls {
		t.Fatalf("after a restart: %v after %d calls", v, f.calls.Load()-calls)
	}
	if n := f.count(t, "SELECT COUNT(*) FROM body_events WHERE kind<>'profile'"); n != 6 {
		t.Fatalf("%d events stored", n)
	}
	x, ok := s6People(t, bodyHandler(f.pipe, f.db), "A")[hani]
	if !ok || !x.Excluded || x.Intensity != nil || x.State.Cycle != nil || x.State.Pregnancy != nil {
		t.Fatalf("the child on the screen: %v %+v", ok, x)
	}
	if st, ok := s6Delivered(t, f.pipe, f.db, "A")[hani]; ok {
		t.Fatalf("the child delivered: %+v", st)
	}
}

// M-93: turns made while the model answers.
func TestWave3BodyScanMovedStoryMariaDB(t *testing.T) {
	const woman = "미나는 여자였다."
	for _, tc := range []struct {
		name  string
		later []string
		saved int
		job   int // the turn her row is stored on
	}{
		{"childhood", []string{"미나는 아직 아이였다."}, 0, 0},
		{"childhood, then growth", []string{"미나는 아직 아이였다.", "미나는 자라서 어른이 되었다."}, 1, 2},
		{"an unrelated turn", []string{"비가 내렸다."}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBodyScanFixture(t)
			bodyOn(t, f.pipe, f.db)
			scope := f.observe(t, "A", 1, woman)
			jobs := []int64{u3Save(t, f.db, scope[0].Source, `{"entities":[`+scanMina+`]}`).ID}
			mina := f.name(t, jobs[0], "미나")
			entered, release := make(chan struct{}, 1), make(chan struct{})
			m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
				entered <- struct{}{}
				<-release
				scanCriticReply(w, fmt.Sprintf(`{"profiles":[{"who":%q,"turn":1,"sex":"female","q":%q}]}`, mina, woman))
			})
			rec, done := httptest.NewRecorder(), make(chan struct{})
			go func() {
				defer close(done)
				bodyScanHandler(f.pipe, f.db, m)(rec, httptest.NewRequest("POST", "/body/scan", strings.NewReader(`{"chat_id":"A"}`)))
			}()
			released := false
			defer func() {
				if !released {
					close(release)
				}
				<-done
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the critic was not called")
			}
			// normal turns are observed and saved while the scan waits
			scope = f.observe(t, "A", 2, append([]string{woman}, tc.later...)...)
			for i := range tc.later {
				jobs = append(jobs, u3Save(t, f.db, scope[i+1].Source, `{"entities":[]}`).ID)
			}
			close(release)
			released = true
			<-done
			if rec.Code != 200 || f.calls.Load() != 1 || !strings.Contains(rec.Body.String(), fmt.Sprintf(`"profiles_saved":%d`, tc.saved)) {
				t.Fatalf("%d %s after %d calls", rec.Code, rec.Body, f.calls.Load())
			}
			if f.count(t, "SELECT COUNT(*) FROM body_events") != tc.saved || f.count(t, "SELECT COUNT(*) FROM body_events WHERE job_id=? AND who=?", jobs[tc.job], mina) != tc.saved {
				t.Fatal("her row is not where the story tells it")
			}
		})
	}
}

// The screen lists a child known only by birth, and a person not tracked with
// her observed facts; delivery has observed facts alone, nothing modeled.
func TestWave3BodyChildParityMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	h := bodyHandler(f.pipe, f.db)
	ids := s6Chat(t, f.pipe, f.db, "A",
		`{"id":"n1","name":"엄마","type":"person"},{"id":"n2","name":"다온","type":"person"},{"id":"n3","name":"소녀","type":"person"},{"id":"n4","name":"리나","type":"person"}`,
		`{"kind":"profile","who":"n1","sex":"female"},{"kind":"pregnancy_ended","who":"n1","outcome":"birth","child":"n2","visibility":"public"},`+
			`{"kind":"profile","who":"n3","sex":"female","stage":"child"},{"kind":"period_start","who":"n3"},`+
			`{"kind":"pregnancy_ended","who":"n4","outcome":"loss"}`)
	daon, girl, rina := ids["다온"], ids["소녀"], ids["리나"]
	// 리나 is read once while tracked, so an intensity is kept for her
	if x, ok := s6People(t, h, "A")[rina]; !ok || x.Excluded || x.Intensity == nil {
		t.Fatalf("리나 tracked first: %v %+v", ok, x)
	}
	t12Post(t, h, map[string]any{"chat_id": "A", "who": rina, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: "off"}, "changed": []string{"tracking"}}, 200)
	screen, delivered := s6People(t, h, "A"), s6Delivered(t, f.pipe, f.db, "A")
	for _, c := range []struct {
		name, who string
		facts     int
	}{{"다온", daon, 0}, {"소녀", girl, 1}, {"리나", rina, 1}} {
		x, ok := screen[c.who]
		if !ok || !x.Excluded || x.Intensity != nil || x.State.Cycle != nil || x.State.Pregnancy != nil || x.State.RecoveryProgress != nil || len(x.Facts) != c.facts {
			t.Fatalf("%s on the screen: %v %+v", c.name, ok, x)
		}
		st, ok := delivered[c.who]
		if c.facts == 0 && ok {
			t.Fatalf("%s delivered: %+v", c.name, st)
		}
		if ok && (!st.Excluded || st.Cycle != nil || st.Pregnancy != nil || st.Tendency != nil) {
			t.Fatalf("%s modeled in delivery: %+v", c.name, st)
		}
	}
	// the v2 screen calculates nothing for them either
	v2 := s6Raw(t, h, "A&view=v2")
	for _, who := range []string{daon, girl, rina} {
		x := v2[who]
		st, ok := x["state"].(map[string]any)
		if !ok || x["excluded"] != true || x["intensity"] != nil || st["cycle"] != nil || st["cycle_wheel"] != nil || st["recovery_progress"] != nil {
			t.Fatalf("%s on the v2 screen: %v", who, x)
		}
	}
	// tracking on from the screen is the user's word
	t12Post(t, h, map[string]any{"chat_id": "A", "who": daon, "spec": body.DefaultSpec(), "traits": body.Traits{Tracking: "on"}, "changed": []string{"tracking"}}, 200)
	if x, ok := s6People(t, h, "A")[daon]; !ok || x.Excluded || x.Intensity == nil {
		t.Fatalf("다온 tracked: %v %+v", ok, x)
	}
}

// A child the story later tells grown up is a woman; a grown person with a
// child's name is not that child.
func TestWave3BodyLaterAdultAndNamesakeMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	scope := f.observe(t, "A", 1, "하늬는 아직 아이였다. 이웃 하늬는 여자였다.", "하늬는 자라서 어른이 되었다.")
	one := u3Save(t, f.db, scope[0].Source, `{"elapsed_days":0,"entities":[{"id":"n1","name":"하늬","type":"person","q":"아이"},{"id":"n2","name":"하늬","type":"person","q":"이웃"}],
		"body_events":[{"kind":"profile","who":"n1","sex":"female","stage":"child"},{"kind":"profile","who":"n2","sex":"female"}]}`)
	id := func(q string) string {
		t.Helper()
		return fmt.Sprintf("N%d", f.count(t, "SELECT id FROM names WHERE job_id=? AND name='하늬' AND q=?", one.ID, q))
	}
	hani, other := id("아이"), id("이웃")
	screen := s6People(t, bodyHandler(f.pipe, f.db), "A")
	if x, ok := screen[hani]; !ok || !x.Excluded {
		t.Fatalf("the child: %v %+v", ok, x)
	}
	if x, ok := screen[other]; !ok || x.Excluded || x.Intensity == nil {
		t.Fatalf("the grown namesake: %v %+v", ok, x)
	}
	u3Save(t, f.db, scope[1].Source, fmt.Sprintf(`{"elapsed_days":7000,"body_events":[{"kind":"profile","who":%q,"sex":"female","stage":"adult"}]}`, hani))
	screen = s6People(t, bodyHandler(f.pipe, f.db), "A")
	delivered := s6Delivered(t, f.pipe, f.db, "A")
	for _, who := range []string{hani, other} {
		if x, ok := screen[who]; !ok || x.Excluded || x.Intensity == nil {
			t.Fatalf("%s on the screen: %v %+v", who, ok, x)
		}
		if st, ok := delivered[who]; !ok || st.Excluded {
			t.Fatalf("%s delivered: %v %+v", who, ok, st)
		}
	}
}
