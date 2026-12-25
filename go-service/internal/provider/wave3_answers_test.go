package provider

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

const m112Answers = `"zero":%0,"one":%1,"big":%1.2,"low":%-0.1,"huge":%1e999,"text":%"0.5","null":%null,"good":%0.75`

var m112Questions = []Question{{ID: "zero"}, {ID: "one"}, {ID: "big"}, {ID: "low"}, {ID: "huge"}, {ID: "text"}, {ID: "null"}, {ID: "good"}, {ID: "absent"}}

var m112Want = map[string]float64{"zero": 0, "one": 1, "good": 0.75}

func TestM112ValidProbability(t *testing.T) {
	for p, want := range map[float64]bool{0: true, 1: true, 0.5: true, 1.0000001: false, -0.0000001: false, math.Inf(1): false, math.Inf(-1): false} {
		if ValidProbability(p) != want {
			t.Errorf("%v", p)
		}
	}
	if ValidProbability(math.NaN()) {
		t.Error("NaN")
	}
}

// A number that is no probability leaves only its own question undecided.
func TestM112DecisionKeepsSiblings(t *testing.T) {
	answers := "{" + strings.ReplaceAll(strings.ReplaceAll(m112Answers, `,"`, `},"`), "%", `{"type":"noul","noul":`) + "}}"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"answers":`+answers+`}`)
	}))
	defer s.Close()
	d, err := NewDecider(DecisionConfig{Provider: "ollama", URL: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Ask(context.Background(), "state", m112Questions)
	if err != nil || a.Calls != 1 || !reflect.DeepEqual(a.Yes, m112Want) {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestM112ChoiceProbability(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"answers":{"a":{"probabilities":{"yes":1.5,"no":0}},"b":{"probabilities":{"yes":0.25,"no":0.75}}}}`)
	}))
	defer s.Close()
	d, err := NewDecider(DecisionConfig{Provider: "typesafe", URL: s.URL, Key: "k"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Ask(context.Background(), "state", []Question{{ID: "a"}, {ID: "b"}})
	if err != nil || !reflect.DeepEqual(a.Yes, map[string]float64{"b": 0.25}) {
		t.Fatalf("%+v %v", a, err)
	}
}

// A null probability is no answer; the number 0 is one.
func TestM112NullProbability(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"answers":{"null":{"probabilities":{"yes":null,"no":0}},"zero":{"probabilities":{"yes":0,"no":null}},"none":{"probabilities":null}}}`)
	}))
	defer s.Close()
	d, err := NewDecider(DecisionConfig{Provider: "typesafe", URL: s.URL, Key: "k"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.Ask(context.Background(), "state", []Question{{ID: "null"}, {ID: "zero"}, {ID: "none"}})
	if err != nil || !reflect.DeepEqual(a.Yes, map[string]float64{"zero": 0}) {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestM112HostKeepsSiblings(t *testing.T) {
	t.Cleanup(func() { SetHostRelay(nil) })
	answer := "{" + strings.ReplaceAll(m112Answers, "%", "") + "}"
	SetHostRelay(hostRelayFake(func(context.Context, HostRequest) (string, error) { return answer, nil }))
	d := NewHostDecision("submodel", Options{})
	a, err := d.Ask(context.Background(), "state", m112Questions)
	if err != nil || a.Calls != 1 || !reflect.DeepEqual(a.Yes, m112Want) {
		t.Fatalf("%+v %v", a, err)
	}
	for _, bad := range []string{`{"zero":2}`, `[]`, `no JSON`} {
		answer = bad
		if a, err := d.Ask(context.Background(), "state", m112Questions[:1]); err == nil || len(a.Yes) != 0 {
			t.Errorf("%s: %+v %v", bad, a, err)
		}
	}
}

// cutServer answers with body and ends the connection short of the length
// it named.
func cutServer(t *testing.T, status int, body string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 " + strconv.Itoa(status) + " X\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)+100) + "\r\n\r\n" + body)
		buf.Flush()
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestM113VoyageEmptyVectors(t *testing.T) {
	var body string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) }))
	defer s.Close()
	v := Voyage{URL: s.URL + "/v1", Model: "v", Key: "k"}

	body = `{"data":[{"index":2,"embedding":[3]},{"index":1,"embedding":[]},{"index":0,"embedding":[1]}],"usage":{"total_tokens":4}}`
	flat, err := v.Embed(context.Background(), []string{"a", "b", "c"}, "document")
	if err != nil || flat.Tokens != 4 || !reflect.DeepEqual(flat.Vectors, [][]float32{{1}, nil, {3}}) {
		t.Errorf("flat: %+v %v", flat, err)
	}
	body = `{"data":[{"index":0,"embedding":[]},{"index":0,"embedding":[1]}]}`
	if _, err := v.Embed(context.Background(), []string{"a", "b"}, "document"); err == nil || !strings.Contains(err.Error(), "bad index") {
		t.Errorf("an index twice, empty first: %v", err)
	}
	for _, none := range []string{`[]`, `null`} {
		body = `{"data":[{"index":0,"embedding":` + none + `}]}`
		if _, err := v.Embed(context.Background(), []string{"a"}, "query"); err == nil || !strings.Contains(err.Error(), "no vector") {
			t.Errorf("single %s: %v", none, err)
		}
	}

	body = `{"data":[{"index":1,"data":[{"index":0,"embedding":[3]}]},{"index":0,"data":[{"index":1,"embedding":[]},{"index":0,"embedding":[1]}]}]}`
	grouped, err := v.EmbedGroups(context.Background(), [][]string{{"a", "b"}, {"c"}}, "document")
	if err != nil || !reflect.DeepEqual(grouped.Vectors, [][][]float32{{{1}, nil}, {{3}}}) {
		t.Errorf("groups: %+v %v", grouped, err)
	}
	body = `{"data":[{"index":0,"data":[{"index":0,"embedding":[]}]}]}`
	if _, err := v.EmbedGroups(context.Background(), [][]string{{"a"}}, "query"); err == nil || !strings.Contains(err.Error(), "no vector") {
		t.Errorf("single group: %v", err)
	}
}

// An answer that reads as JSON but not as the vectors asked for says too that
// its reading stopped.
func TestM150CutVoyageChecks(t *testing.T) {
	const stopped = "answer read stopped"
	for _, tc := range [][2]string{
		{`{"data":[]}`, "0 vectors for 2 inputs"},
		{`{"data":[{"index":0,"embedding":[1]},{"index":7,"embedding":[1]}]}`, "bad index 7"},
		{`{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[1]}]}`, "bad index 0"},
		{`{"data":[{"index":0,"embedding":[]},{"index":1,"embedding":[]}]}`, "no vector"},
	} {
		body, want := tc[0], tc[1]
		_, err := Voyage{URL: cutServer(t, 200, body), Model: "v", Key: "k"}.Embed(context.Background(), []string{"a", "b"}, "document")
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), stopped) {
			t.Errorf("%s: %v", want, err)
		}
	}
	for _, tc := range [][2]string{
		{`{"data":[]}`, "0 groups for 1 inputs"},
		{`{"data":[{"data":[]}]}`, "missing group index"},
		{`{"data":[{"index":3,"data":[]}]}`, "bad group index 3"},
		{`{"data":[{"index":0,"data":[]}]}`, "0 vectors for 2 inputs in group 0"},
		{`{"data":[{"index":0,"data":[{"embedding":[1]},{"index":1,"embedding":[1]}]}]}`, "missing chunk index in group 0"},
		{`{"data":[{"index":0,"data":[{"index":5,"embedding":[1]},{"index":1,"embedding":[1]}]}]}`, "bad chunk index 5 in group 0"},
		{`{"data":[{"index":0,"data":[{"index":0,"embedding":[]},{"index":1,"embedding":[]}]}]}`, "no vector"},
	} {
		body, want := tc[0], tc[1]
		_, err := Voyage{URL: cutServer(t, 200, body), Model: "voyage-context-4", Key: "k"}.EmbedGroups(context.Background(), [][]string{{"a", "b"}}, "document")
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), stopped) {
			t.Errorf("groups, %s: %v", want, err)
		}
	}
}

// An answer whose reading failed says so; one that had arrived whole is kept.
func TestM150CutAnswers(t *testing.T) {
	const stopped = "answer read stopped"
	ctx := context.Background()
	voyage := func(status int, body string) (Embedding, error) {
		return Voyage{URL: cutServer(t, status, body), Model: "v", Key: "k"}.Embed(ctx, []string{"a"}, "query")
	}
	if e, err := voyage(200, `{"data":[{"index":0,"embedding":[1]}]}`); err != nil || len(e.Vectors) != 1 {
		t.Errorf("voyage whole: %+v %v", e, err)
	}
	if _, err := voyage(200, `{"data":[{"index":0,"emb`); err == nil || !strings.Contains(err.Error(), stopped) {
		t.Errorf("voyage cut: %v", err)
	}
	if _, err := voyage(400, `{"detail":"too lo`); !Rejected(err) || !strings.Contains(err.Error(), stopped) || !strings.Contains(err.Error(), "too lo") {
		t.Errorf("voyage refusal cut: %v", err)
	}
	if _, err := voyage(503, `busy`); err == nil || Rejected(err) || !strings.Contains(err.Error(), stopped) {
		t.Errorf("voyage failure cut: %v", err)
	}
	if _, err := (Voyage{URL: cutServer(t, 200, `{"data":[`), Model: "voyage-context-4", Key: "k"}).EmbedGroups(ctx, [][]string{{"a"}}, "query"); err == nil || !strings.Contains(err.Error(), stopped) {
		t.Errorf("voyage groups cut: %v", err)
	}
	ollama := func(status int, body string) (Result, error) {
		return Ollama{URL: cutServer(t, status, body), Model: "m"}.Chat(ctx, "prompt")
	}
	if r, err := ollama(200, `{"message":{"content":"whole"}}`); err != nil || r.Content != "whole" {
		t.Errorf("ollama whole: %+v %v", r, err)
	}
	if _, err := ollama(200, `{"message":{"content":"ha`); err == nil || !strings.Contains(err.Error(), stopped) {
		t.Errorf("ollama cut: %v", err)
	}
	if _, err := ollama(500, `{"error":"load"}`); err == nil || !strings.Contains(err.Error(), "load") || !strings.Contains(err.Error(), stopped) {
		t.Errorf("ollama failure cut: %v", err)
	}
}
