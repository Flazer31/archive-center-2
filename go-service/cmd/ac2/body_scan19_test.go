package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func TestBodyScanHTTPValidation(t *testing.T) {
	h := bodyScanHandler(nil, nil, nil)
	for _, tc := range []struct {
		method, body, code string
		status             int
	}{
		{"GET", "", "method_not_allowed", 405},
		{"POST", `{}`, "chat_required", 400},
		{"POST", `{"chat_id":"  "}`, "chat_required", 400},
		{"POST", `{`, "bad_request", 400},
	} {
		v := bodyCall(t, h, tc.method, "/body/scan", tc.body, tc.status)
		if v["code"] != tc.code {
			t.Fatalf("response = %v", v)
		}
	}
}

func TestBodyScanStrictEvidence(t *testing.T) {
	batch := []bodyScanEvidence{{Who: "N1", Name: "리나", Excerpts: []bodyScanExcerpt{
		{Turn: 1, job: 31, who: "N9", Text: "별명은 리나였다. 그녀는\u2003\t웃었다. 그 의사는 바빴다. She was disguised as an elf."},
		{Turn: 2, job: 17, who: "N1", Text: "리나는 아직 아이였다. He read. 리나는 자라서 어른이 되었다. 리나는 실제로 악마였다."},
		{Turn: 3, job: 0, who: "N1", Text: "그녀가 노래했다."},
		{Turn: 4, job: 33, who: "N1", Text: "They called her baby."},
	}}}
	for _, tc := range []struct {
		name, fields string
		want         int64
	}{
		{"alias and normalized whitespace", `"who":"N1","turn":1,"sex":" 여성 ","q":"그녀는 웃었다."`, 31},
		{"male pronoun", `"who":"N1","turn":2,"sex":"male","q":"He read."`, 17},
		{"explicit child only", `"who":"N1","turn":2,"stage":"child","q":"리나는 아직 아이였다."`, 17},
		{"grown with supported sex", `"who":"N1","turn":2,"sex":"male","stage":"adult","q":"He read. 리나는 자라서 어른이 되었다."`, 17},
		{"real species only", `"who":"N1","turn":2,"species":"악마","q":"리나는 실제로 악마였다."`, 0},
		{"wrong turn", `"who":"N1","turn":2,"sex":"female","q":"그녀는 웃었다."`, 0},
		{"thoughts only", `"who":"N1","turn":1,"sex":"female","q":"She thought in secret."`, 0},
		{"unknown sex", `"who":"N1","turn":1,"sex":"unknown","q":"그녀는 웃었다."`, 0},
		{"unsupported other", `"who":"N1","turn":1,"sex":"other","q":"그 의사는 바빴다."`, 0},
		{"determiner", `"who":"N1","turn":1,"sex":"male","q":"그 의사는 바빴다."`, 0},
		{"unsupported adult", `"who":"N1","turn":1,"sex":"female","stage":"adult","q":"그녀는 웃었다."`, 0},
		{"unsupported child", `"who":"N1","turn":1,"stage":"child","q":"그녀는 웃었다."`, 0},
		{"child nickname", `"who":"N1","turn":4,"stage":"child","q":"baby"`, 0},
		{"disguise", `"who":"N1","turn":1,"sex":"female","species":"elf","q":"She was disguised as an elf."`, 0},
		{"foreign or unmade job", `"who":"N1","turn":3,"sex":"female","q":"그녀가 노래했다."`, 0},
		{"noncandidate", `"who":"N9","turn":1,"sex":"female","q":"그녀는 웃었다."`, 0},
		{"empty quote", `"who":"N1","turn":1,"sex":"female","q":" "`, 0},
		{"missing fields", `"who":"N1","turn":1,"q":"그녀는 웃었다."`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBodyScan("Here is the result.\n```json\n{\"profiles\":[{"+tc.fields+"}]}\n```", batch)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if len(got) != 0 {
					t.Fatalf("accepted %#v", got)
				}
				return
			}
			if len(got) != 1 || got[0].JobID != tc.want || (tc.want == 31 && (got[0].Who != "N9" || got[0].Sex != "female")) {
				t.Fatalf("profiles = %#v", got)
			}
		})
	}
	for _, invalid := range []string{`{invalid`, `{"profiles":null}`, `{}`, `{"profiles":[{"who":"N1" }`, `{"profiles":[],"extra":true}`, `{"profiles":[{"who":"N1","turn":"1"}]}`} {
		if _, err := parseBodyScan(invalid, batch); err == nil {
			t.Errorf("accepted malformed answer %s", invalid)
		}
	}
}

func TestBodyScanEvidenceAcrossSourceRows(t *testing.T) {
	plan := store.BodyScanPlan{
		People: []store.BodyScanPerson{
			{Who: "N1", Aliases: map[string]string{"N1": "미나", "N3": "라라"}},
			{Who: "N2", Aliases: map[string]string{"N2": "다나"}},
		},
		Turns: []store.BodyScanTurn{
			{Number: 1, JobID: 3, Text: []string{"라라가 도착했어?", "그녀는 웃었다."}},
			{Number: 2, JobID: 4, Text: []string{"한 남자가 지나갔다."}},
		},
	}
	batches, remaining := bodyScanBatches(plan)
	if remaining != 0 || len(batches) != 1 || len(batches[0]) != 1 {
		t.Fatalf("only the person with local evidence should be scanned: %+v", batches)
	}
	rows, err := parseBodyScan(`{"profiles":[{"who":"N1","turn":1,"sex":"female","q":"그녀는 웃었다."},
		{"who":"N2","turn":2,"sex":"male","q":"한 남자가 지나갔다."}]}`, batches[0])
	if err != nil || len(rows) != 1 || rows[0].Who != "N3" || rows[0].JobID != 3 {
		t.Fatalf("profile should be attributed to the turn's alias: %+v, %v", rows, err)
	}
}

func TestBodyScanPromptBounds(t *testing.T) {
	plan := store.BodyScanPlan{}
	for i := 1; i <= 100; i++ {
		id, name := fmt.Sprintf("N%d", i), fmt.Sprintf("Person %d", i)
		plan.People = append(plan.People, store.BodyScanPerson{
			Who: id, Aliases: map[string]string{id: name},
			Facts: []store.BodyScanFact{{Turn: i * 10, Text: strings.Repeat("관계", 1200)}},
		})
		for j := 1; j <= 8; j++ {
			plan.Turns = append(plan.Turns, store.BodyScanTurn{Number: i*10 + j, JobID: int64(i*10 + j), Text: []string{name + " said she " + strings.Repeat("가", 280)}})
		}
	}
	batches, remaining := bodyScanBatches(plan)
	if len(batches) != 3 {
		t.Fatalf("batches = %d", len(batches))
	}
	seen := map[string]bool{}
	for _, b := range batches {
		prompt := bodyScanPrompt(b)
		if utf8.RuneCountInString(prompt) > 24000 || !strings.Contains(prompt, "그 의사") {
			t.Fatal("prompt ceiling or W1-B profile rules")
		}
		for _, person := range b {
			raw, _ := json.Marshal(person)
			if seen[person.Who] || utf8.RuneCount(raw) > 2200 || len(person.Excerpts) > 6 || len(person.Excerpts) == 0 {
				t.Fatalf("candidate bounds: %+v", person)
			}
			seen[person.Who] = true
		}
	}
	if len(seen)+remaining != len(plan.People) {
		t.Fatalf("scanned=%d remaining=%d, eligible=%d", len(seen), remaining, len(plan.People))
	}
}

func TestBodyScanPrioritizesCueCandidates(t *testing.T) {
	var plan store.BodyScanPlan
	for i := 1; i <= 75; i++ {
		id, name := fmt.Sprintf("N%d", i), fmt.Sprintf("Person %d", i)
		plan.People = append(plan.People, store.BodyScanPerson{Who: id, Aliases: map[string]string{id: name}})
		line := name + " arrived."
		if i == 75 {
			line += " She was a woman."
		}
		plan.Turns = append(plan.Turns, store.BodyScanTurn{Number: i, JobID: int64(i), Text: []string{line}})
	}
	batches, remaining := bodyScanBatches(plan)
	if len(batches) != 3 || remaining != 3 || batches[0][0].Who != "N75" {
		t.Fatalf("cue-first order or cap: batches=%d remaining=%d", len(batches), remaining)
	}
}

func TestBodyScanChildEvidenceAcrossExcerpts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		texts []string
		facts []store.BodyScanFact
		raw   string
		want  []string
	}{
		{"separate turns", []string{"유리는 아직 아이였다.", "유리가 돌아왔다. 그녀는 잤다."}, nil,
			`{"turn":2,"sex":"female","q":"그녀는 잤다."}`, nil},
		{"separate verified rows", []string{"유리는 아직 아이였다.", "유리가 돌아왔다. 그녀는 잤다."}, nil,
			`{"turn":2,"sex":"female","q":"그녀는 잤다."},{"turn":1,"stage":"child","q":"유리는 아직 아이였다."}`, []string{"child", ""}},
		{"shortened quote", []string{"유리는 아직 아이였다. 그녀는 잤다."}, nil,
			`{"turn":1,"sex":"female","q":"그녀는 잤다."}`, nil},
		{"same turn child retained", []string{"유리는 아직 아이였다. 그녀는 잤다."}, nil,
			`{"turn":1,"sex":"female","q":"그녀는 잤다."},{"turn":1,"stage":"child","q":"유리는 아직 아이였다."}`, []string{"child"}},
		{"known identity", []string{"유리가 돌아왔다. 그녀는 잤다."}, []store.BodyScanFact{{Turn: 1, Text: "identity: 유리는 아직 아이였다."}},
			`{"turn":1,"sex":"female","q":"그녀는 잤다."}`, nil},
		{"child cue beyond excerpt", []string{"유리가 돌아왔다. 그녀는 잤다. " + strings.Repeat("조용했다. ", 60) + "유리는 아직 아이였다."}, nil,
			`{"turn":1,"sex":"female","q":"그녀는 잤다."}`, nil},
		{"later grown up", []string{"유리는 아직 아이였다.", "유리는 자라서 어른이 되었다. 그녀는 웃었다."}, nil,
			`{"turn":2,"sex":"female","stage":"adult","q":"유리는 자라서 어른이 되었다. 그녀는 웃었다."},{"turn":1,"stage":"child","q":"유리는 아직 아이였다."}`, []string{"child", "adult"}},
		{"earlier grown up overridden by child cue", []string{"유리는 자라서 어른이 되었다. 그녀는 웃었다.", "정정: 유리는 아직 아이였다."}, nil,
			`{"turn":1,"sex":"female","stage":"adult","q":"유리는 자라서 어른이 되었다. 그녀는 웃었다."}`, nil},
		{"age-stated six-year-old", []string{"유리는 여섯 살이었다.", "유리가 돌아왔다. 그녀는 잤다."}, nil,
			`{"turn":1,"stage":"child","q":"유리는 여섯 살이었다."},{"turn":2,"sex":"female","q":"그녀는 잤다."}`, []string{"child", ""}},
		{"rejected child row still blocks unstaged female", []string{"유리는 작은 소녀였다.", "유리가 돌아왔다. 그녀는 잤다."}, nil,
			`{"turn":1,"stage":"child","q":"유리는 작은 소녀였다."},{"turn":2,"sex":"female","q":"그녀는 잤다."}`, nil},
		{"child sentence with called her name", []string{"유리 was a child and everyone called her 유리. She smiled."}, nil,
			`{"turn":1,"sex":"female","q":"She smiled."}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := store.BodyScanPlan{People: []store.BodyScanPerson{{Who: "N1", Aliases: map[string]string{"N1": "유리"}, Facts: tc.facts}}}
			for i, line := range tc.texts {
				plan.Turns = append(plan.Turns, store.BodyScanTurn{Number: i + 1, JobID: int64(i + 1), Text: []string{line}})
			}
			batches, _ := bodyScanBatches(plan)
			raw := strings.ReplaceAll(tc.raw, `{"turn"`, `{"who":"N1","turn"`)
			rows, err := parseBodyScan(`{"profiles":[`+raw+`]}`, batches[0])
			var stages []string
			for _, row := range rows {
				stages = append(stages, row.Stage)
			}
			if err != nil || !slices.Equal(stages, tc.want) {
				t.Fatalf("stages=%v rows=%+v err=%v, want %v", stages, rows, err, tc.want)
			}
		})
	}
}

func TestBodyScanRejectsOtherPersonQuotes(t *testing.T) {
	plan := store.BodyScanPlan{
		People:      []store.BodyScanPerson{{Who: "N1", Aliases: map[string]string{"N1": "철수"}}},
		PersonNames: map[string][]string{"N1": {"철수"}, "N2": {"미나"}},
		Turns: []store.BodyScanTurn{
			{Number: 1, JobID: 11, Text: []string{"철수가 들어왔다. 미나는 여자였다."}},
			{Number: 2, JobID: 12, Text: []string{"철수가 들어왔다. 그는 앉았다.\n\n미나는 돌아왔다. 그녀는 웃었다."}},
			{Number: 3, JobID: 13, Text: []string{"철수가 들어왔다. 미나가 돌아왔다. 그녀는 잤다."}},
		},
	}
	batches, _ := bodyScanBatches(plan)
	rows, err := parseBodyScan(`{"profiles":[
		{"who":"N1","turn":1,"sex":"female","q":"미나는 여자였다."},
		{"who":"N1","turn":1,"sex":"female","q":"철수가 들어왔다. 미나는 여자였다."},
		{"who":"N1","turn":2,"sex":"female","q":"그녀는 웃었다."},
		{"who":"N1","turn":3,"sex":"female","q":"그녀는 잤다."},
		{"who":"N1","turn":2,"sex":"male","q":"그는 앉았다."}]}`, batches[0])
	if err != nil || len(rows) != 1 || rows[0].Sex != "male" || rows[0].JobID != 12 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}

func TestBodyScanCueAccuracy(t *testing.T) {
	for _, tc := range []struct {
		text, fields string
		accept       bool
	}{
		{"Mina wore a dragon mask.", `"species":"dragon"`, false},
		{"Mina wore a dragon mask. She looked around.", `"sex":"female","species":"dragon"`, false},
		{"Mina got a minor wound.", `"stage":"child"`, false},
		{"Mina was a minor.", `"stage":"child"`, false},
		{"Mina was a young child.", `"stage":"child"`, true},
		{"Mina는 미성년자였다.", `"stage":"child"`, false},
		{"Mina는 반 아이들과 웃었다.", `"stage":"child"`, false},
		{"Mina said she never grew up.", `"sex":"female","stage":"adult"`, false},
		{"Mina said, \"She never grew up.\"", `"stage":"adult"`, false},
		{"Mina said she hasn't yet reached adulthood.", `"sex":"female","stage":"adult"`, false},
		{"Mina was a child and everyone called her Mina.", `"stage":"child"`, true},
		{"Mina는 아기를 안았다. 그녀는 미소 지었다.", `"sex":"female"`, true},
		{"Mina was an elf.", `"species":"elf"`, false},
		{"Mina는 여동생이었다.", `"sex":"female"`, true},
		{"Mina는 딸기를 먹었다.", `"sex":"female"`, false},
		{"Mina의 여자친구가 왔다.", `"sex":"female"`, false},
		{"Mina의 남자친구가 왔다.", `"sex":"male"`, false},
	} {
		t.Run(tc.text, func(t *testing.T) {
			plan := store.BodyScanPlan{
				People: []store.BodyScanPerson{{Who: "N1", Aliases: map[string]string{"N1": "Mina"}}},
				Turns:  []store.BodyScanTurn{{Number: 1, JobID: 11, Text: []string{tc.text}}},
			}
			batches, _ := bodyScanBatches(plan)
			rows, err := parseBodyScan(fmt.Sprintf(`{"profiles":[{"who":"N1","turn":1,%s,"q":%q}]}`, tc.fields, tc.text), batches[0])
			if err != nil || (len(rows) == 1) != tc.accept {
				t.Fatalf("rows=%+v err=%v, accept=%v", rows, err, tc.accept)
			}
		})
	}
}

func TestBodyScanHighSchoolAndSurnameMatching(t *testing.T) {
	plan := store.BodyScanPlan{
		People: []store.BodyScanPerson{
			{Who: "N262", Aliases: map[string]string{"N262": "야오요로즈 모모"}},
			{Who: "N255", Aliases: map[string]string{"N255": "류 도하"}},
		},
		PersonNames: map[string][]string{
			"N262": {"야오요로즈 모모"},
			"N255": {"류 도하"},
			"N279": {"류 도하의 어머니"},
		},
		Turns: []store.BodyScanTurn{
			{Number: 19, JobID: 628, Text: []string{
				"반 아이들이 웅성거리는 복도에서 1학년 여학생이자 미성년자인 야오요로즈와 부딪힌 도하는 반사적으로 그녀를 껴안고 바닥에 구르며 그녀가 다치는 것을 막았다.",
			}},
		},
	}
	batches, remaining := bodyScanBatches(plan)
	if remaining != 0 || len(batches) != 1 || len(batches[0]) != 2 {
		t.Fatalf("batches=%+v remaining=%d", batches, remaining)
	}
	for _, ev := range batches[0] {
		if ev.childTurn != 0 {
			t.Fatalf("high-school student wrongly flagged as child: %+v", ev)
		}
	}
	rows, err := parseBodyScan(`{"profiles":[{"who":"N262","turn":19,"sex":"female","q":"야오요로즈와 부딪힌 도하는 반사적으로 그녀를 껴안고"}]}`, batches[0])
	if err != nil || len(rows) != 1 || rows[0].Who != "N262" || rows[0].Sex != "female" || rows[0].Stage != "" {
		t.Fatalf("high-school female surname match failed: rows=%+v err=%v", rows, err)
	}
}

type bodyScanFixture struct {
	db    *store.DB
	pipe  *pipeline.Pipeline
	sql   *sql.DB
	calls atomic.Int32
}

func newBodyScanFixture(t *testing.T) *bodyScanFixture {
	t.Helper()
	db := modelsDB(t)
	raw, err := sql.Open("mysql", os.Getenv("AC2_TEST_MARIADB_DSN")+"ac2_test_models?parseTime=true")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return &bodyScanFixture{db: db, pipe: pipeline.New(db), sql: raw}
}

func (f *bodyScanFixture) observe(t *testing.T, chat string, seq int, replies ...string) []memory.ScopedTurn {
	t.Helper()
	var rows []string
	for i, reply := range replies {
		id := fmt.Sprint(i + 1)
		rows = append(rows, memRow(2*i, "user", "u"+id, "", "다음"), memRow(2*i+1, "char", "a"+id, "g"+id, reply))
	}
	if _, err := f.pipe.Process([]observe.Record{attEvent(seq, "output", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	var scope []memory.ScopedTurn
	if err := f.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) { scope = memory.Own(s) }); err != nil {
		t.Fatal(err)
	}
	return scope
}

func (f *bodyScanFixture) name(t *testing.T, job int64, name string) string {
	t.Helper()
	var id int64
	if err := f.sql.QueryRow("SELECT id FROM names WHERE job_id=? AND name=?", job, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("N%d", id)
}

func (f *bodyScanFixture) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := f.sql.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *bodyScanFixture) critic(t *testing.T, respond func(http.ResponseWriter, *http.Request, string)) *models {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		var request struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) == 0 {
			http.Error(w, "invalid test request", 400)
			return
		}
		respond(w, r, request.Messages[len(request.Messages)-1].Content)
	}))
	t.Cleanup(server.Close)
	return &models{flagCritic: provider.Config{Provider: "custom", Model: "test", URL: server.URL}}
}

func scanCriticReply(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"choices": []any{
		map[string]any{"message": map[string]string{"role": "assistant", "content": content}},
	}})
}

func scanPOST(t *testing.T, h http.HandlerFunc, chat string, status int) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"chat_id": chat})
	return bodyCall(t, h, "POST", "/body/scan", string(raw), status)
}

func scanResult(t *testing.T, response map[string]any, scanned, saved int, names ...string) {
	t.Helper()
	if names == nil {
		names = []string{}
	}
	raw, _ := json.Marshal(response)
	var got bodyScanResult
	if err := json.Unmarshal(raw, &got); err != nil || got.Status != "ok" || got.Scanned != scanned ||
		got.ProfilesSaved != saved || !reflect.DeepEqual(got.Added, names) {
		t.Fatalf("response %s, want scanned=%d saved=%d added=%v", raw, scanned, saved, names)
	}
}

const scanMina = `{"id":"n1","name":"미나","type":"person","q":"미나"}`
const scanMinaText = "미나가 도착했다. 그녀는 웃었다."

func TestBodyScanDisabledAndUnconfiguredMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	scope := f.observe(t, "A", 1, scanMinaText)
	u3Save(t, f.db, scope[0].Source, `{"entities":[`+scanMina+`]}`)
	m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, _ string) { scanCriticReply(w, `{"profiles":[]}`) })
	if v := scanPOST(t, bodyScanHandler(f.pipe, f.db, m), "A", 400); v["code"] != "body_tracking_off" {
		t.Fatal(v)
	}
	bodyOn(t, f.pipe, f.db)
	m.saved = store.ModelSettings{CriticSet: true}
	for _, cfg := range []*models{m, {}, {flagCritic: provider.Config{Provider: "custom", Model: "fixture"}}} {
		if v := scanPOST(t, bodyScanHandler(f.pipe, f.db, cfg), "A", 400); v["code"] != "critic_not_configured" {
			t.Fatal(v)
		}
	}
	if f.calls.Load() != 0 || f.count(t, "SELECT COUNT(*) FROM body_events") != 0 || f.count(t, "SELECT COUNT(*) FROM body_settings") != 0 {
		t.Fatal("disabled scan called the model or mutated body tables")
	}
}

func TestBodyScanProfilesAndLifecycleMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	const reply = scanMinaText + " 철수가 왔다. 그는 앉았다. 유리는 아직 아이였다. 그녀는 잤다."
	scope := f.observe(t, "A", 1, reply)
	job := u3Save(t, f.db, scope[0].Source, `{"elapsed_days":0,"entities":[`+scanMina+`,
		{"id":"n2","name":"철수","type":"person"},{"id":"n3","name":"유리","type":"person"},
		{"id":"n4","name":"영희","type":"person"}],"body_events":[{"kind":"profile","who":"n4","sex":"other"}]}`)
	mina, man, kid := f.name(t, job.ID, "미나"), f.name(t, job.ID, "철수"), f.name(t, job.ID, "유리")
	m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		scanCriticReply(w, fmt.Sprintf(`{"profiles":[
			{"who":%q,"turn":1,"sex":"female","q":"그녀는 웃었다."},
			{"who":%q,"turn":1,"sex":"male","q":"그는 앉았다."},
			{"who":%q,"turn":1,"sex":"female","stage":"child","q":"유리는 아직 아이였다. 그녀는 잤다."}]}`, mina, man, kid))
	})
	scan, screen := bodyScanHandler(f.pipe, f.db, m), bodyHandler(f.pipe, f.db)
	scanResult(t, scanPOST(t, scan, "A", 200), 3, 3, "미나")
	if f.count(t, "SELECT COUNT(*) FROM body_settings") != 0 ||
		f.count(t, "SELECT COUNT(DISTINCT pos) FROM body_events WHERE job_id=?", job.ID) != 4 ||
		f.count(t, "SELECT COUNT(*) FROM body_events WHERE job_id<>? OR session_key<>'chat:A'", job.ID) != 0 {
		t.Fatal("scan wrote settings, a duplicate position or a foreign/manual event")
	}
	people, available := a19Get(t, screen, "A")
	first := people[mina]
	if first.State.Cycle == nil || first.Intensity == nil || first.Traits.Tracking == "on" {
		t.Fatalf("female was not automatically modeled: %+v", first)
	}
	if x, ok := people[kid]; !ok || !x.Excluded || x.Intensity != nil || x.State.Cycle != nil ||
		slices.Contains(a19Offered(available), kid) {
		t.Fatalf("child exposed or modeled: %+v %v", x, available)
	}
	delivered := s6Delivered(t, f.pipe, f.db, "A")
	if st := delivered[mina]; st.Cycle == nil || st.Read == nil || st.Read.Intensity == nil {
		t.Fatalf("missing modeled delivery: %+v", st)
	}
	if _, ok := delivered[kid]; ok {
		t.Fatal("delivered the child")
	}
	scanResult(t, scanPOST(t, scan, "A", 200), 0, 0)
	people, _ = a19Get(t, screen, "A")
	if f.calls.Load() != 1 || f.count(t, "SELECT COUNT(*) FROM body_events") != 4 ||
		!reflect.DeepEqual(first.State.Cycle, people[mina].State.Cycle) || !reflect.DeepEqual(first.Intensity, people[mina].Intensity) {
		t.Fatal("retry called critic, wrote a profile, or redrew the model")
	}

	scope = f.observe(t, "A", 2, reply, "미나에 대해 정정했다. 그는 고개를 끄덕였다.")
	u3Save(t, f.db, scope[1].Source, fmt.Sprintf(`{"elapsed_days":1,"body_events":[{"kind":"profile","who":%q,"sex":"male"}]}`, mina))
	a19Tracked(t, screen, f.pipe, f.db, "A", mina, false, "later male correction")
	setOff := func(i int, off bool) {
		t.Helper()
		if err := f.pipe.WithSession("chat:A", func(s *lifecycle.Session) { s.Turns[i].Off = off }); err != nil {
			t.Fatal(err)
		}
	}
	setOff(1, true)
	a19Tracked(t, screen, f.pipe, f.db, "A", mina, true, "correction off")
	setOff(1, false)
	a19Tracked(t, screen, f.pipe, f.db, "A", mina, false, "correction restored")
	setOff(1, true)
	setOff(0, true)
	a19Tracked(t, screen, f.pipe, f.db, "A", mina, false, "supporting turn off")
	setOff(0, false)
	a19Tracked(t, screen, f.pipe, f.db, "A", mina, true, "supporting turn restored")
	if err := f.db.RemakeGeneration(scope[0].Source); err != nil {
		t.Fatal(err)
	}
	a19Tracked(t, screen, f.pipe, f.db, "A", mina, false, "supporting job retired")
}

func TestBodyScanForeignAndMergedAliasMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	past := f.observe(t, "P", 1, "과거 미나. 그녀는 과거 이야기만 했다.")
	pastJob := u3Save(t, f.db, past[0].Source, `{"entities":[`+scanMina+`]}`)
	attach := attachHandler(f.pipe, f.db, nil)
	attCall(t, attach, "POST", "/chats/attach", `{"chat_id":"A","chats":["P"]}`, 200)
	var real, alias string
	m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, prompt string) {
		if strings.Contains(prompt, "과거 이야기만") || strings.Contains(prompt, "비밀생각") || !strings.Contains(prompt, "라라") || !strings.Contains(prompt, "본명") {
			http.Error(w, "invalid prompt scope or aliases", 500)
			return
		}
		scanCriticReply(w, fmt.Sprintf(`{"profiles":[{"who":%q,"turn":3,"sex":"female","q":"그녀가 춤을 췄다."}]}`, real))
	})
	scan, screen := bodyScanHandler(f.pipe, f.db, m), bodyHandler(f.pipe, f.db)
	scanResult(t, scanPOST(t, scan, "A", 200), 0, 0)
	first := "리안이 본명이라고 말했다."
	second := "<Thoughts>비밀생각: 그녀가 울었다.</Thoughts><p>라라는 무대에 올랐다. 그녀가 춤을 췄다.</p>"
	scope := f.observe(t, "A", 1, first, second)
	one := u3Save(t, f.db, scope[0].Source, `{"elapsed_days":0,"entities":[{"id":"n1","name":"리안","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","mode":"정체","about":"n1","body":"리안이 본명이다","q":"리안이 본명이라고 말했다."}]}`)
	two := u3Save(t, f.db, scope[1].Source, `{"elapsed_days":1,"entities":[{"id":"n2","name":"라라","type":"person"}]}`)
	real, alias = f.name(t, one.ID, "리안"), f.name(t, two.ID, "라라")
	if _, err := f.db.MergeNames("chat:A", real, alias); err != nil {
		t.Fatal(err)
	}
	scanResult(t, scanPOST(t, scan, "A", 200), 1, 1, "리안")
	if f.calls.Load() != 1 || f.count(t, "SELECT COUNT(*) FROM body_events WHERE job_id=?", pastJob.ID) != 0 ||
		f.count(t, "SELECT COUNT(*) FROM body_events WHERE job_id=? AND who=? AND JSON_UNQUOTE(JSON_EXTRACT(detail,'$.who'))=who", two.ID, alias) != 1 {
		t.Fatal("foreign evidence or wrong persisted alias")
	}
	a19Tracked(t, screen, f.pipe, f.db, "A", real, true, "merged")
	merges, err := f.db.NameMerges("chat:A")
	if err != nil || len(merges) != 1 {
		t.Fatalf("merges: %v %v", merges, err)
	}
	if _, err := f.db.UnmergeNames("chat:A", merges[0].ID); err != nil {
		t.Fatal(err)
	}
	a19Tracked(t, screen, f.pipe, f.db, "A", real, false, "unmerged canonical")
	a19Tracked(t, screen, f.pipe, f.db, "A", alias, true, "unmerged alias")
}

func TestBodyScanChildSafetyMariaDB(t *testing.T) {
	for _, tc := range []struct {
		name, first, second string
		withChild           bool
		wantRows            int
	}{
		{"cross-turn omitted child", "유리는 아직 아이였다.", "유리가 돌아왔다. 그녀는 잤다.", false, 0},
		{"cross-turn explicit child", "유리는 아직 아이였다.", "유리가 돌아왔다. 그녀는 잤다.", true, 2},
		{"same-turn short quote", "유리는 아직 아이였다. 그녀는 잤다.", "", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBodyScanFixture(t)
			bodyOn(t, f.pipe, f.db)
			texts := []string{tc.first}
			if tc.second != "" {
				texts = append(texts, tc.second)
			}
			scope := f.observe(t, "A", 1, texts...)
			first := u3Save(t, f.db, scope[0].Source, `{"entities":[{"id":"n1","name":"유리","type":"person"}]}`)
			if tc.second != "" {
				u3Save(t, f.db, scope[1].Source, `{"entities":[]}`)
			}
			kid := f.name(t, first.ID, "유리")
			m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
				rows := fmt.Sprintf(`{"who":%q,"turn":%d,"sex":"female","q":"그녀는 잤다."}`, kid, len(texts))
				if tc.withChild {
					rows += fmt.Sprintf(`,{"who":%q,"turn":1,"stage":"child","q":"유리는 아직 아이였다."}`, kid)
				}
				scanCriticReply(w, `{"profiles":[`+rows+`]}`)
			})
			scanResult(t, scanPOST(t, bodyScanHandler(f.pipe, f.db, m), "A", 200), 1, tc.wantRows)
			if got := f.count(t, "SELECT COUNT(*) FROM body_events"); got != tc.wantRows {
				t.Fatalf("stored %d profiles, want %d", got, tc.wantRows)
			}
			people, _ := a19Get(t, bodyHandler(f.pipe, f.db), "A")
			if p, ok := people[kid]; ok && (!p.Excluded || p.Intensity != nil || p.State.Cycle != nil) {
				t.Fatalf("child modeled: %+v", p)
			}
			if _, ok := s6Delivered(t, f.pipe, f.db, "A")[kid]; ok {
				t.Fatal("child delivered")
			}
		})
	}
}

func TestBodyScanAttachedSameNameMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	past := f.observe(t, "P", 1, "미나가 걸어갔다.")
	pastJob := u3Save(t, f.db, past[0].Source, `{"entities":[`+scanMina+`]}`)
	pastID := f.name(t, pastJob.ID, "미나")
	local := f.observe(t, "A", 1, scanMinaText)
	localJob := u3Save(t, f.db, local[0].Source, `{"entities":[`+scanMina+`]}`)
	localID := f.name(t, localJob.ID, "미나")
	attCall(t, attachHandler(f.pipe, f.db, nil), "POST", "/chats/attach", `{"chat_id":"A","chats":["P"]}`, 200)
	const chat = "chat:A"
	var scope []memory.ScopedTurn
	if err := f.pipe.WithSession(chat, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
		t.Fatal(err)
	}
	plan, err := f.db.BodyScanPlan(context.Background(), chat, scope)
	if err != nil || len(plan.People) != 1 || plan.People[0].Who != localID || len(plan.Turns) != 1 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	forged := store.ScannedBodyProfile{JobID: localJob.ID, Who: pastID, Canonical: pastID, Sex: "female", Quote: "그녀는 웃었다."}
	if saved, err := f.db.SaveScannedBodyProfiles(context.Background(), chat, scope, []store.ScannedBodyProfile{forged}); err != nil || saved.ProfilesSaved != 0 {
		t.Fatalf("attached ID saved into a local job: %+v %v", saved, err)
	}
	m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		scanCriticReply(w, fmt.Sprintf(`{"profiles":[{"who":%q,"turn":%d,"sex":"female","q":"그녀는 웃었다."}]}`, localID, plan.Turns[0].Number))
	})
	scanResult(t, scanPOST(t, bodyScanHandler(f.pipe, f.db, m), "A", 200), 1, 1, "미나")
	if got := f.count(t, "SELECT COUNT(*) FROM body_events WHERE job_id=? AND who=?", localJob.ID, localID); got != 1 ||
		f.count(t, "SELECT COUNT(*) FROM body_events") != 1 {
		t.Fatal("only the local identity should have a profile")
	}
}

func TestBodyScanStaleDefiningTurnMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	scope := f.observe(t, "A", 1, "미나가 왔다.", "미나는 여자였다.")
	first := u3Save(t, f.db, scope[0].Source, `{"entities":[`+scanMina+`]}`)
	later := u3Save(t, f.db, scope[1].Source, `{"entities":[]}`)
	mina := f.name(t, first.ID, "미나")
	plan, err := f.db.BodyScanPlan(context.Background(), "chat:A", scope)
	if err != nil || len(plan.People) != 1 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	batches, _ := bodyScanBatches(plan)
	rows, err := parseBodyScan(fmt.Sprintf(`{"profiles":[{"who":%q,"turn":2,"sex":"female","q":"미나는 여자였다."}]}`, mina), batches[0])
	if err != nil || len(rows) != 1 || rows[0].JobID != later.ID {
		t.Fatalf("planned profile=%+v err=%v", rows, err)
	}
	if _, err := f.sql.Exec("UPDATE logical_turns SET off=1 WHERE session_key=? AND turn_id=?", "chat:A", scope[0].Source.Turn); err != nil {
		t.Fatal(err)
	}
	saved, err := f.db.SaveScannedBodyProfiles(context.Background(), "chat:A", scope, rows)
	if err != nil || saved.ProfilesSaved != 0 || len(saved.Added) != 0 || f.count(t, "SELECT COUNT(*) FROM body_events") != 0 {
		t.Fatalf("stale identity saved: %+v err=%v", saved, err)
	}
}

func TestBodyScanSemanticRescanMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	scope := f.observe(t, "A", 1, "미나는 엘프였다. 그녀는 웃었다. 미나는 여자였다.")
	job := u3Save(t, f.db, scope[0].Source, `{"entities":[`+scanMina+`]}`)
	mina := f.name(t, job.ID, "미나")
	p := store.ScannedBodyProfile{JobID: job.ID, Who: mina, Canonical: mina, Species: "엘프", Quote: "미나는 엘프였다."}
	save := func(want int) {
		t.Helper()
		result, err := f.db.SaveScannedBodyProfiles(context.Background(), "chat:A", scope, []store.ScannedBodyProfile{p})
		if err != nil || result.ProfilesSaved != want {
			t.Fatalf("saved=%+v err=%v, want %d rows", result, err, want)
		}
	}
	save(0)
	save(0)
	p.Sex, p.Species, p.Quote = "female", "", "그녀는 웃었다."
	save(1)
	p.Quote = "미나는 여자였다."
	save(0)
	p.Sex, p.Stage, p.Quote = "", "child", "미나는 아직 아이였다."
	save(1)
	p.Quote = "미나는 어린이였다."
	save(0)
	if got := f.count(t, "SELECT COUNT(*) FROM body_events"); got != 2 {
		t.Fatalf("stored %d profiles, want 2", got)
	}
}

func TestBodyScanExclusionsMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	scope := f.observe(t, "A", 1, scanMinaText+" 아이와 엄마, 추적중, 어린이, 이전여성, 이전남성이 함께 왔다.")
	job := u3Save(t, f.db, scope[0].Source, `{"entities":[`+scanMina+`,
		{"id":"n2","name":"아이","type":"person"},{"id":"n3","name":"엄마","type":"person"},
		{"id":"n4","name":"추적중","type":"person"},{"id":"n5","name":"어린이","type":"person"},
		{"id":"n6","name":"이전여성","type":"person"},{"id":"n7","name":"이전남성","type":"person"}],
		"body_events":[{"kind":"pregnancy_ended","who":"n3","outcome":"birth"},{"kind":"child_named","who":"n3","child":"n2"},
		{"kind":"profile","who":"n5","stage":"child"},{"kind":"profile","who":"n6","sex":"female"},{"kind":"profile","who":"n7","sex":"male"}]}`)
	set := func(id, tracking string) {
		t.Helper()
		if err := f.db.SetBodyPerson("chat:A", body.Person{Who: id, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: tracking}}); err != nil {
			t.Fatal(err)
		}
	}
	set(f.name(t, job.ID, "미나"), "off")
	set(f.name(t, job.ID, "추적중"), "on")
	m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, _ string) { scanCriticReply(w, `{"profiles":[]}`) })
	scanResult(t, scanPOST(t, bodyScanHandler(f.pipe, f.db, m), "A", 200), 0, 0)
	if f.calls.Load() != 0 || f.count(t, "SELECT COUNT(*) FROM body_events") != 5 || f.count(t, "SELECT COUNT(*) FROM body_settings") != 2 {
		t.Fatal("excluded candidate was scanned or settings seeded")
	}
}

func TestBodyScanFailureAndAtomicRecheckMariaDB(t *testing.T) {
	for _, action := range []string{"exclude", "tracking off", "new correction", "remade", "malformed", "provider error", "cancel", "forged excerpts"} {
		t.Run(action, func(t *testing.T) {
			f := newBodyScanFixture(t)
			bodyOn(t, f.pipe, f.db)
			reply := "<Thoughts>She was secretly a woman.</Thoughts>" + scanMinaText
			scope := f.observe(t, "A", 1, reply, "다른 장면. 여기서만 그녀가 노래했다.")
			job := u3Save(t, f.db, scope[0].Source, `{"entities":[`+scanMina+`]}`)
			if action == "forged excerpts" {
				u3Save(t, f.db, scope[1].Source, `{"memories":[{"id":"m1","kind":"fact","body":"이름 없는 장면"}]}`)
			}
			mina := f.name(t, job.ID, "미나")
			entered, release := make(chan struct{}), make(chan struct{}, 1)
			m := f.critic(t, func(w http.ResponseWriter, r *http.Request, prompt string) {
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				if strings.Contains(prompt, "secretly a woman") {
					http.Error(w, "thoughts leaked", 500)
					return
				}
				switch action {
				case "malformed":
					scanCriticReply(w, `{"profiles":[`)
				case "provider error":
					http.Error(w, "provider failed", 500)
				case "forged excerpts":
					scanCriticReply(w, fmt.Sprintf(`{"profiles":[{"who":%q,"turn":1,"sex":"female","q":"She was secretly a woman."},
						{"who":%q,"turn":1,"sex":"female","q":"그녀가 노래했다."}]}`, mina, mina))
				default:
					scanCriticReply(w, fmt.Sprintf(`{"profiles":[{"who":%q,"turn":1,"sex":"female","q":"그녀는 웃었다."}]}`, mina))
				}
			})
			h := bodyScanHandler(f.pipe, f.db, m)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				h(rec, httptest.NewRequest("POST", "/body/scan", strings.NewReader(`{"chat_id":"A"}`)).WithContext(ctx))
			}()
			defer func() { cancel(); close(release); <-done }()
			select {
			case <-entered:
			case <-done:
				t.Fatalf("critic was not called: %s", rec.Body)
			case <-time.After(5 * time.Second):
				t.Fatal("critic was not called")
			}
			if v := scanPOST(t, h, "A", 409); v["code"] != "body_scan_in_progress" {
				t.Fatal(v)
			}
			wantStatus, wantCode, wantRows := 200, "", 0
			switch action {
			case "exclude":
				if err := f.db.SetBodyPerson("chat:A", body.Person{Who: mina, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "off"}}); err != nil {
					t.Fatal(err)
				}
			case "tracking off":
				if err := f.db.SetBodyTracking(body.Toggles{}); err != nil {
					t.Fatal(err)
				}
				wantStatus, wantCode = 400, "body_tracking_off"
			case "new correction":
				// Taking the observation lock while the critic is blocked must succeed.
				if err := f.pipe.WithSession("chat:A", func(*lifecycle.Session) {}); err != nil {
					t.Fatal(err)
				}
				u3Save(t, f.db, scope[1].Source, fmt.Sprintf(`{"body_events":[{"kind":"profile","who":%q,"sex":"male"}]}`, mina))
				wantRows = 1
			case "remade":
				if err := f.db.RemakeGeneration(scope[0].Source); err != nil {
					t.Fatal(err)
				}
			case "malformed", "provider error", "cancel":
				wantStatus, wantCode = 502, "body_scan_failed"
				if action == "cancel" {
					cancel()
				}
			}
			release <- struct{}{}
			<-done
			var result map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != wantStatus || (wantCode != "" && result["code"] != wantCode) {
				t.Fatalf("status=%d response=%s", rec.Code, rec.Body)
			}
			if wantStatus == 200 {
				scanResult(t, result, 1, 0)
			}
			wantSettings := 0
			if action == "exclude" {
				wantSettings = 1
			}
			if f.calls.Load() != 1 || f.count(t, "SELECT COUNT(*) FROM body_events") != wantRows || f.count(t, "SELECT COUNT(*) FROM body_settings") != wantSettings {
				t.Fatal("unexpected provider call, profile or settings write after recheck")
			}
		})
	}
}

// 1.10 (RP v3 S4-P10): 하늬, named during her mother's pregnancy under an id
// of her own and later born as 백하늬, is never a scan candidate, and a
// profile for her is refused at save time; another person of the same turn
// still is one.
func TestBodyScanNewbornNamesakeMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	scope := f.observe(t, "A", 1, "소율이 임신했다. 그녀는 웃었다.", "아기가 딸이라는 걸 알았다. 하늬라고 부르기로 했다. 미나가 왔다. 그녀는 웃었다.",
		"백하늬가 태어났다.", "하늬가 울었다. 그녀는 잤다.")
	one := u3Save(t, f.db, scope[0].Source, `{"entities":[{"id":"n1","name":"소율","type":"person"}],"body_events":[{"kind":"profile","who":"n1","sex":"female"}]}`)
	mom := f.name(t, one.ID, "소율")
	two := u3Save(t, f.db, scope[1].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":"하늬","type":"person"},{"id":"n2","name":"미나","type":"person"}],
		"body_events":[{"kind":"pregnancy_confirmed","who":%q}]}`, mom))
	haneul, mina := f.name(t, two.ID, "하늬"), f.name(t, two.ID, "미나")
	u3Save(t, f.db, scope[2].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":"백하늬","type":"person"}],
		"body_events":[{"kind":"pregnancy_ended","who":%q,"outcome":"birth","child":"n1","visibility":"public"},{"kind":"child_named","who":%q,"child":"n1"}]}`, mom, mom))
	four := u3Save(t, f.db, scope[3].Source, `{"entities":[]}`)
	plan, err := f.db.BodyScanPlan(context.Background(), "chat:A", scope)
	if err != nil {
		t.Fatal(err)
	}
	var who []string
	for _, p := range plan.People {
		who = append(who, p.Who)
	}
	if slices.Contains(who, haneul) || !slices.Contains(who, mina) {
		t.Fatalf("scan candidates %v (하늬 %s, 미나 %s)", who, haneul, mina)
	}
	forged := []store.ScannedBodyProfile{
		{JobID: four.ID, Who: haneul, Canonical: haneul, Name: "하늬", Sex: "female", Quote: "그녀는 잤다."},
		{JobID: two.ID, Who: mina, Canonical: mina, Name: "미나", Sex: "female", Quote: "그녀는 웃었다."},
	}
	saved, err := f.db.SaveScannedBodyProfiles(context.Background(), "chat:A", scope, forged)
	if err != nil || saved.ProfilesSaved != 1 {
		t.Fatalf("saved %+v %v", saved, err)
	}
	if f.count(t, "SELECT COUNT(*) FROM body_events WHERE kind='profile' AND who=?", haneul) != 0 {
		t.Fatal("a profile was saved for the newborn namesake")
	}
}

func TestBodyScanFutureBirthKeepsNamesakeMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	scope := f.observe(t, "A", 1, "Mira is pregnant.", "Haneul smiles.", "Mira expects a baby later.")
	one := u3Save(t, f.db, scope[0].Source, `{"elapsed_days":0,"entities":[{"id":"n1","name":"Mira","type":"person"}],"body_events":[{"kind":"pregnancy_confirmed","who":"n1"}]}`)
	mom := f.name(t, one.ID, "Mira")
	two := u3Save(t, f.db, scope[1].Source, `{"elapsed_days":1,"entities":[{"id":"n1","name":"Haneul","type":"person"}]}`)
	haneul := f.name(t, two.ID, "Haneul")
	u3Save(t, f.db, scope[2].Source, fmt.Sprintf(`{"elapsed_days":1,"entities":[{"id":"n1","name":"P Haneul","type":"person"}],
		"body_events":[{"kind":"pregnancy_ended","who":%q,"outcome":"birth","child":"n1","when":"30 days later"}]}`, mom))

	plan, err := f.db.BodyScanPlan(context.Background(), "chat:A", scope)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(plan.People, func(p store.BodyScanPerson) bool { return p.Who == haneul }) {
		t.Fatalf("future birth excluded %s from scan candidates: %+v", haneul, plan.People)
	}
	saved, err := f.db.SaveScannedBodyProfiles(context.Background(), "chat:A", scope, []store.ScannedBodyProfile{
		{JobID: two.ID, Who: haneul, Canonical: haneul, Name: "Haneul", Sex: "female", Quote: "Haneul smiles."},
	})
	if err != nil || saved.ProfilesSaved != 1 {
		t.Fatalf("saved %+v %v", saved, err)
	}
}
