package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const batchKey = "batch-secret-key"

// batchServer answers "METHOD path" with the body given for it (any other
// call fails the test) and keeps the bodies received.
func batchServer(t *testing.T, answers map[string]string) (string, map[string]string) {
	t.Helper()
	got := map[string]string{} // each call is answered before the next is made
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.Method + " " + r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		got[call] = string(raw)
		if r.URL.RawQuery != "region=a" {
			t.Errorf("%s lost the query: %q", call, r.URL.RawQuery)
		}
		if r.Header.Get("Authorization")+r.Header.Get("x-api-key")+r.Header.Get("x-goog-api-key") == "" {
			t.Errorf("%s without a key", call)
		}
		answer, ok := answers[call]
		if !ok {
			t.Errorf("unexpected call %s", call)
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	return s.URL, got
}

func newBatch(t *testing.T, c Config) Batcher {
	t.Helper()
	c.Key = batchKey
	b, err := NewBatch(c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var (
	batchPrompts = []BatchPrompt{{"a", "first"}, {"b", "second"}, {"c", "third"}}
	batchAsked   = []string{"a", "b", "c"}
)

// checkBatch: a answered, b failed by itself, c missing, z not asked for.
func checkBatch(t *testing.T, r BatchResults, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if a := r.Answers["a"]; a.Err != nil || a.Result.Content != "one" {
		t.Errorf("a: %+v", a)
	}
	if b := r.Answers["b"]; b.Err == nil || !strings.Contains(b.Err.Error(), "refused") || strings.Contains(b.Err.Error(), batchKey) {
		t.Errorf("b: %+v", b)
	}
	if len(r.Answers) != 2 || !reflect.DeepEqual(r.Missing, []string{"c"}) || !reflect.DeepEqual(r.Unknown, []string{"z"}) {
		t.Errorf("results %+v", r)
	}
}

func TestM110BatchOpenAI(t *testing.T) {
	answers := map[string]string{
		"POST /v1/files":   `{"id":"file-in"}`,
		"POST /v1/batches": `{"id":"batch_1","status":"validating"}`,
		"GET /v1/batches/batch_1": `{"id":"batch_1","status":"in_progress","output_file_id":null,"error_file_id":null,
			"request_counts":{"total":3,"completed":1,"failed":0}}`,
	}
	address, got := batchServer(t, answers)
	b := newBatch(t, Config{Provider: "openai", Model: "gpt-x", URL: address + "/v1?region=a", Options: Options{ServiceTier: "flex"}})
	ctx := context.Background()
	id, err := b.Submit(ctx, batchPrompts)
	if err != nil || id != "batch_1" {
		t.Fatalf("submit: %q %v", id, err)
	}
	// the upload is one request per line, with the prompt's id, the endpoint
	// and the tier as chosen
	var lines []map[string]any
	scan := bufio.NewScanner(strings.NewReader(got["POST /v1/files"]))
	for scan.Scan() {
		var line map[string]any
		if json.Unmarshal(scan.Bytes(), &line) == nil {
			lines = append(lines, line)
		}
	}
	if len(lines) != 3 || !strings.Contains(got["POST /v1/files"], `name="purpose"`) {
		t.Fatalf("upload: %s", got["POST /v1/files"])
	}
	for i, line := range lines {
		body, _ := line["body"].(map[string]any)
		if line["custom_id"] != batchPrompts[i].ID || line["method"] != "POST" || line["url"] != "/v1/chat/completions" || body["model"] != "gpt-x" || body["service_tier"] != "flex" || body["stream"] != nil {
			t.Errorf("line %d: %v", i, line)
		}
	}
	var created map[string]string
	json.Unmarshal([]byte(got["POST /v1/batches"]), &created)
	if !reflect.DeepEqual(created, map[string]string{"input_file_id": "file-in", "endpoint": "/v1/chat/completions", "completion_window": "24h"}) {
		t.Errorf("create: %v", created)
	}

	state, err := b.Status(ctx, id)
	if err != nil || state != (BatchState{ID: "batch_1", State: "in_progress", Total: 3, Completed: 1}) {
		t.Errorf("status: %+v %v", state, err)
	}
	if _, err := b.Results(ctx, id, batchAsked); !errors.Is(err, ErrBatchNotReady) {
		t.Errorf("results of a running batch: %v", err)
	}

	// answers out of order, in two files, a line of each kind and a broken one
	answers["GET /v1/batches/batch_1"] = `{"id":"batch_1","status":"completed","output_file_id":"file-out","error_file_id":"file-err","request_counts":{"total":3,"completed":1,"failed":1}}`
	answers["GET /v1/files/file-out/content"] = `{"custom_id":"z","response":{"status_code":200,"body":{"choices":[{"message":{"content":"other"}}]}},"error":null}
{"custom_id":"c","resp
{"custom_id":"a","response":{"status_code":200,"body":{"choices":[{"message":{"content":"one"}}]}},"error":null}
{"custom_id":"a","response":{"status_code":200,"body":{"choices":[{"message":{"content":"again"}}]}},"error":null}
`
	answers["GET /v1/files/file-err/content"] = `{"custom_id":"b","response":{"status_code":400,"body":{"error":{"message":"refused ` + batchKey + `"}}},"error":null}`
	r, err := b.Results(ctx, id, batchAsked)
	checkBatch(t, r, err)

	answers["GET /v1/batches/batch_1"] = `{"id":"batch_1","status":"failed","errors":{"data":[{"message":"bad file"}]}}`
	r, err = b.Results(ctx, id, batchAsked)
	if err == nil || !strings.Contains(err.Error(), "bad file") || !reflect.DeepEqual(r.Missing, batchAsked) {
		t.Errorf("failed batch: %+v %v", r, err)
	}
}

func TestM110BatchClaude(t *testing.T) {
	answers := map[string]string{
		"POST /v1/messages/batches":           `{"id":"msgbatch_1","processing_status":"in_progress"}`,
		"GET /v1/messages/batches/msgbatch_1": `{"id":"msgbatch_1","processing_status":"in_progress","request_counts":{"processing":3}}`,
	}
	address, got := batchServer(t, answers)
	b := newBatch(t, Config{Provider: "claude", Model: "claude-x", URL: address + "?region=a"})
	ctx := context.Background()
	id, err := b.Submit(ctx, batchPrompts)
	if err != nil || id != "msgbatch_1" {
		t.Fatalf("submit: %q %v", id, err)
	}
	var sent struct {
		Requests []struct {
			ID     string         `json:"custom_id"`
			Params map[string]any `json:"params"`
		} `json:"requests"`
	}
	json.Unmarshal([]byte(got["POST /v1/messages/batches"]), &sent)
	if len(sent.Requests) != 3 || sent.Requests[1].ID != "b" || sent.Requests[1].Params["model"] != "claude-x" || sent.Requests[1].Params["max_tokens"] == nil {
		t.Errorf("sent %+v", sent)
	}
	if _, err := b.Results(ctx, id, batchAsked); !errors.Is(err, ErrBatchNotReady) {
		t.Errorf("results of a running batch: %v", err)
	}
	// results_url is another host's: the key does not go there
	answers["GET /v1/messages/batches/msgbatch_1"] = `{"id":"msgbatch_1","processing_status":"ended","results_url":"https://elsewhere.invalid/r","request_counts":{"processing":0,"succeeded":1,"errored":1,"expired":1}}`
	answers["GET /v1/messages/batches/msgbatch_1/results"] = `{"custom_id":"z","result":{"type":"succeeded","message":{"content":[{"type":"text","text":"other"}]}}}
{"custom_id":"b","result":{"type":"errored","error":{"type":"error","error":{"message":"refused ` + batchKey + `"}}}}
{"custom_id":"a","result":{"type":"succeeded","message":{"content":[{"type":"text","text":"one"}]}}}`
	state, err := b.Status(ctx, id)
	if err != nil || state != (BatchState{ID: "msgbatch_1", State: "ended", Done: true, Total: 3, Completed: 1, Failed: 2}) {
		t.Errorf("status: %+v %v", state, err)
	}
	r, err := b.Results(ctx, id, batchAsked)
	checkBatch(t, r, err)
}

func TestM110BatchGemini(t *testing.T) {
	answers := map[string]string{
		"POST /v1beta/models/g:batchGenerateContent": `{"name":"batches/7","metadata":{"state":"BATCH_STATE_PENDING"}}`,
		"GET /v1beta/batches/7":                      `{"name":"batches/7","metadata":{"state":"BATCH_STATE_RUNNING"}}`,
	}
	address, got := batchServer(t, answers)
	b := newBatch(t, Config{Provider: "gemini", Model: "g", URL: address + "/v1beta?region=a"})
	ctx := context.Background()
	id, err := b.Submit(ctx, batchPrompts)
	if err != nil || id != "batches/7" {
		t.Fatalf("submit: %q %v", id, err)
	}
	var sent struct {
		Batch struct {
			Input struct {
				Requests struct {
					Requests []struct {
						Request  map[string]any    `json:"request"`
						Metadata map[string]string `json:"metadata"`
					} `json:"requests"`
				} `json:"requests"`
			} `json:"input_config"`
		} `json:"batch"`
	}
	json.Unmarshal([]byte(got["POST /v1beta/models/g:batchGenerateContent"]), &sent)
	if list := sent.Batch.Input.Requests.Requests; len(list) != 3 || list[2].Metadata["key"] != "c" || list[2].Request["contents"] == nil {
		t.Errorf("sent %+v", sent)
	}
	if _, err := b.Results(ctx, id, batchAsked); !errors.Is(err, ErrBatchNotReady) {
		t.Errorf("results of a running batch: %v", err)
	}
	answers["GET /v1beta/batches/7"] = `{"name":"batches/7","done":true,"metadata":{"state":"BATCH_STATE_SUCCEEDED","batchStats":{"requestCount":"3","successfulRequestCount":"1","failedRequestCount":2}},
		"response":{"inlinedResponses":{"inlinedResponses":[
		{"metadata":{"key":"z"},"response":{"candidates":[{"content":{"parts":[{"text":"other"}]}}]}},
		{"metadata":{"key":"b"},"error":{"code":400,"message":"refused ` + batchKey + `"}},
		{"metadata":{"key":"a"},"response":{"candidates":[{"content":{"parts":[{"text":"one"}]}}]}}]}}}`
	state, err := b.Status(ctx, id)
	if err != nil || state != (BatchState{ID: "batches/7", State: "BATCH_STATE_SUCCEEDED", Done: true, Total: 3, Completed: 1, Failed: 2}) {
		t.Errorf("status: %+v %v", state, err)
	}
	r, err := b.Results(ctx, id, batchAsked)
	checkBatch(t, r, err)
}

// batchKinds are the three Batch APIs, each with the address of a batch "1"
// and that batch finished with the error text of prompt "b" in it (%s).
var batchKinds = []struct{ provider, path, status, view, file, line string }{
	{"openai", "/v1", "/v1/batches/1", `{"id":"1","status":"completed","error_file_id":"f"}`,
		"/v1/files/f/content", `{"custom_id":"b","response":{"status_code":400,"body":{"error":"%s"}}}`},
	{"claude", "/v1", "/v1/messages/batches/1", `{"id":"1","processing_status":"ended"}`,
		"/v1/messages/batches/1/results", `{"custom_id":"b","result":{"type":"errored","error":{"message":"%s"}}}`},
	{"gemini", "/v1beta", "/v1beta/batches/1", `{"name":"batches/1","done":true,"response":{"inlinedResponses":{"inlinedResponses":[{"metadata":{"key":"b"},"error":{"message":"%s"}}]}}}`,
		"", ""},
}

// An address echoed in a refusal or in one prompt's error keeps its
// credentials out of both.
func TestM110BatchEchoedAddressScrubbed(t *testing.T) {
	for _, k := range batchKinds {
		refuse := true
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			echo := echoedAddress(r)
			switch {
			case refuse:
				w.WriteHeader(400)
				io.WriteString(w, echo)
			case r.URL.Path == k.status:
				io.WriteString(w, strings.Replace(k.view, "%s", echo, 1))
			case r.URL.Path == k.file:
				io.WriteString(w, strings.Replace(k.line, "%s", echo, 1))
			default:
				t.Errorf("unexpected call %s", r.URL.Path)
			}
		}))
		defer s.Close()
		b := newBatch(t, Config{Provider: k.provider, Model: "m", URL: strings.Replace(s.URL, "http://", "http://me:p%40w-secret@", 1) + k.path + "?" + echoQuery})
		_, err := b.Submit(context.Background(), batchPrompts)
		checkEcho(t, k.provider+" submit", err)
		_, err = b.Status(context.Background(), "1")
		checkEcho(t, k.provider+" status", err)
		refuse = false
		r, err := b.Results(context.Background(), "1", batchAsked)
		if err != nil {
			t.Errorf("%s: %v", k.provider, err)
		}
		checkEcho(t, k.provider+" item", r.Answers["b"].Err)
	}
}

// When the reading fails, every prompt without an answer is Missing and what
// was read before is kept.
func TestM110BatchUnreadIsMissing(t *testing.T) {
	for _, k := range batchKinds {
		broken := k.status
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case broken:
				w.WriteHeader(500)
			case k.status:
				io.WriteString(w, k.view)
			}
		}))
		defer s.Close()
		b := newBatch(t, Config{Provider: k.provider, Model: "m", URL: s.URL + k.path})
		none := func(name string) {
			t.Helper()
			r, err := b.Results(context.Background(), "1", batchAsked)
			if err == nil || len(r.Answers) != 0 || !reflect.DeepEqual(r.Missing, batchAsked) {
				t.Errorf("%s %s: %+v %v", k.provider, name, r, err)
			}
		}
		none("status refused")
		if k.file != "" {
			broken = k.file
			none("results refused")
		}
		s.Close()
		none("no connection")
	}

	// OpenAI: one of the two files lost; Claude: the file cut after a line
	const (
		openAILine = `{"custom_id":"a","response":{"status_code":200,"body":{"choices":[{"message":{"content":"one"}}]}}}`
		claudeLine = `{"custom_id":"a","result":{"type":"succeeded","message":{"content":[{"type":"text","text":"one"}]}}}`
	)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/batches/1":
			io.WriteString(w, `{"id":"1","status":"completed","output_file_id":"out","error_file_id":"lost"}`)
		case "/v1/files/out/content":
			io.WriteString(w, openAILine)
		case "/v1/messages/batches/1":
			io.WriteString(w, `{"id":"1","processing_status":"ended"}`)
		case "/v1/messages/batches/1/results":
			w.Header().Set("Content-Length", "4096") // more than is sent
			io.WriteString(w, claudeLine+"\n"+`{"custom_id":"b","res`)
		default:
			w.WriteHeader(500)
		}
	}))
	defer s.Close()
	for _, id := range []string{"openai", "claude"} {
		r, err := newBatch(t, Config{Provider: id, Model: "m", URL: s.URL + "/v1"}).Results(context.Background(), "1", batchAsked)
		if err == nil || len(r.Answers) != 1 || r.Answers["a"].Result.Content != "one" || !reflect.DeepEqual(r.Missing, []string{"b", "c"}) {
			t.Errorf("%s in part: %+v %v", id, r, err)
		}
	}
}

// Prompts whose answers could not be told apart are refused before any call,
// and a provider without a known Batch API gives no connection.
func TestM110BatchRefusals(t *testing.T) {
	address, _ := batchServer(t, nil) // any call fails the test
	b := newBatch(t, Config{Provider: "openai", Model: "m", URL: address})
	for _, prompts := range [][]BatchPrompt{nil, {{"", "x"}}, {{"a", "x"}, {"a", "y"}}} {
		if _, err := b.Submit(context.Background(), prompts); !errors.Is(err, ErrBatchPrompts) {
			t.Errorf("%v: %v", prompts, err)
		}
	}
	for _, id := range []string{"custom", "ollama", "vertex", "openrouter"} {
		if _, err := NewBatch(Config{Provider: id, Model: "m", URL: address, Key: "k"}); !errors.Is(err, ErrBatchUnsupported) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if _, err := NewBatch(Config{Provider: "openai", Model: "m"}); !errors.Is(err, ErrKeyRequired) {
		t.Errorf("no key: %v", err)
	}
}
