package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Batch APIs: many prompts handed in at once, answered within a day at the
// provider's batch price. Submit gives an id, Status is asked until Done,
// Results gives every answer by the prompt's own id.
//
// A batch is made only by a caller that asks for one (NewBatch): no setting,
// tier or failure turns an ordinary call into a batch or a batch into
// ordinary calls, and the chosen service tier is sent as it is. The provider
// answers for a tier it does not take in a batch, there is no fallback.

// BatchPrompt is one prompt. ID is the caller's: unique in the batch, and
// what its answer is found by.
type BatchPrompt struct {
	ID     string
	Prompt string
}

// BatchState is how far a batch has come. The counts are the provider's.
type BatchState struct {
	ID        string
	State     string // the provider's own word
	Done      bool   // nothing more is coming, whether it succeeded or not
	Total     int
	Completed int
	Failed    int
}

// BatchAnswer is one prompt's answer or why it has none.
type BatchAnswer struct {
	Result Result
	Err    error
}

// BatchResults are the answers by prompt id, whatever order they came in.
type BatchResults struct {
	Answers map[string]BatchAnswer
	Missing []string // asked for, but not in what the provider returned
	Unknown []string // returned, but not asked for
}

// Batcher is one provider's Batch API.
type Batcher interface {
	Submit(ctx context.Context, prompts []BatchPrompt) (id string, err error)
	Status(ctx context.Context, id string) (BatchState, error)
	// Results reads a finished batch; asked are the ids handed in. One
	// prompt's failure is its own BatchAnswer. When the reading itself
	// fails, what was read comes with the error and the rest is Missing. A
	// batch still running (ErrBatchNotReady) has no results, nor Missing.
	Results(ctx context.Context, id string, asked []string) (BatchResults, error)
}

var (
	ErrBatchUnsupported = errors.New("batch_unsupported")
	ErrBatchNotReady    = errors.New("batch_not_ready")
	ErrBatchPrompts     = errors.New("batch_bad_prompts") // none, or an id empty or used twice
)

// batchFormat is the Batch API a provider has ("" = none known here).
func batchFormat(id string) string {
	switch id {
	case "openai", "claude", "gemini":
		return id
	}
	return ""
}

// NewBatch makes the Batch API connection of a chat configuration; the
// model, reasoning and options are those of its ordinary calls.
func NewBatch(c Config) (Batcher, error) {
	if batchFormat(c.Provider) == "" {
		return nil, ErrBatchUnsupported
	}
	made, err := newChat(c)
	if err != nil {
		return nil, err
	}
	switch m := made.(type) {
	case openAIChat:
		return &openAIBatch{
			batchCall: batchCall{m.c, "chat", map[string]string{"Authorization": "Bearer " + m.c.Key}},
			root:      cutPath(m.endpoint, "/chat/completions"),
			path:      "/v1/chat/completions",
			body:      m.body,
			answer:    openAIAnswer,
		}, nil
	case responsesChat:
		return &openAIBatch{
			batchCall: batchCall{m.c, "responses", map[string]string{"Authorization": "Bearer " + m.c.Key}},
			root:      cutPath(m.endpoint, "/responses"),
			path:      "/v1/responses",
			body:      m.body,
			answer:    responsesAnswer,
		}, nil
	case claudeChat:
		return &claudeBatch{batchCall{m.c, "claude", map[string]string{"x-api-key": m.c.Key, "anthropic-version": "2023-06-01"}}, m}, nil
	case geminiChat:
		return &geminiBatch{batchCall{m.c, "gemini", map[string]string{"x-goog-api-key": m.c.Key}}, m}, nil
	}
	return nil, ErrBatchUnsupported
}

func cutPath(address, suffix string) string {
	return editPath(address, func(p string) string { return strings.TrimSuffix(p, suffix) })
}

func checkPrompts(prompts []BatchPrompt) error {
	seen := map[string]bool{}
	for _, p := range prompts {
		if p.ID == "" || seen[p.ID] {
			return ErrBatchPrompts
		}
		seen[p.ID] = true
	}
	if len(seen) == 0 {
		return ErrBatchPrompts
	}
	return nil
}

// batchGather puts answers with the prompts asked for.
type batchGather struct {
	asked []string
	known map[string]bool
	out   BatchResults
}

func gather(asked []string) *batchGather {
	g := &batchGather{asked: asked, known: map[string]bool{}, out: BatchResults{Answers: map[string]BatchAnswer{}}}
	for _, id := range asked {
		g.known[id] = true
	}
	return g
}

func (g *batchGather) add(id string, r Result, err error) {
	if !g.known[id] {
		g.out.Unknown = append(g.out.Unknown, id)
		return
	}
	if _, twice := g.out.Answers[id]; !twice { // the first one stands
		g.out.Answers[id] = BatchAnswer{Result: r, Err: err}
	}
}

func (g *batchGather) results() BatchResults {
	for _, id := range g.asked {
		if _, ok := g.out.Answers[id]; !ok {
			g.out.Missing = append(g.out.Missing, id)
		}
	}
	return g.out
}

// ---- the calls ----

// batchLimit bounds one JSON answer, and one line of a results file (a file
// itself is read line by line).
const batchLimit = 64 << 20

type batchCall struct {
	c         Config
	transport string
	auth      map[string]string
}

// request is a prompt's request body with the connection's options, as an
// ordinary call sends it.
func (b batchCall) request(body map[string]any) (map[string]any, error) {
	if err := applyOptions(b.c, b.transport, map[string]string{}, body); err != nil {
		return nil, err
	}
	delete(body, "stream")
	return body, nil
}

func (b batchCall) scrub(s string) string { return truncate(b.c.scrub(s), 8000) }

// open makes a call and returns its answer to read; an HTTP error is an error.
func (b batchCall) open(ctx context.Context, method, address, contentType string, body []byte) (io.ReadCloser, error) {
	headers := map[string]string{}
	for k, v := range b.auth {
		headers[k] = v
	}
	// the user's extra headers; the body's options are in each request
	if err := applyOptions(b.c, b.transport, headers, map[string]any{}); err != nil {
		return nil, err
	}
	secrets := append(append(credentials(headers), urlSecrets(address)...), b.c.Key)
	secrets = append(secrets, extraHeaderSecrets(b.c.ExtraHeadersJSON)...)
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return nil, requestError(err, secrets...)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := *httpClient // follows no redirect
	if b.c.CallTimeout() > 0 {
		client.Timeout = b.c.CallTimeout()
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, requestError(err, secrets...)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		defer res.Body.Close()
		raw, readErr := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		return nil, fmt.Errorf("provider %d: %s%s", res.StatusCode, truncate(scrub(string(raw), secrets...), 8000), readNote(readErr, secrets...))
	}
	return res.Body, nil
}

// call sends JSON (nil = none) and reads the JSON answer into out.
func (b batchCall) call(ctx context.Context, method, address string, in, out any) error {
	var body []byte
	contentType := ""
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
		contentType = "application/json"
	}
	res, err := b.open(ctx, method, address, contentType, body)
	if err != nil {
		return err
	}
	defer res.Close()
	return b.read(res, out)
}

func (b batchCall) read(res io.Reader, out any) error {
	raw, err := io.ReadAll(io.LimitReader(res, batchLimit+1))
	if err != nil {
		return errors.New(b.scrub(err.Error()))
	}
	if len(raw) > batchLimit {
		return errors.New("batch: answer too large")
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("batch: unreadable answer: %s", b.scrub(string(raw)))
	}
	return nil
}

// lines reads a results file, a JSON object per line in any order. A line
// that cannot be read costs only itself: its prompt stays Missing.
func (b batchCall) lines(ctx context.Context, address string, line func(raw []byte)) error {
	res, err := b.open(ctx, http.MethodGet, address, "", nil)
	if err != nil {
		return err
	}
	defer res.Close()
	scan := bufio.NewScanner(res)
	scan.Buffer(make([]byte, 0, 64<<10), batchLimit)
	for scan.Scan() {
		if raw := bytes.TrimSpace(scan.Bytes()); len(raw) > 0 {
			line(raw)
		}
	}
	if err := scan.Err(); err != nil {
		return errors.New("batch: results stopped: " + b.scrub(err.Error()))
	}
	return nil
}

// jsonSet reports a field that was there and not null.
func jsonSet(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }

// ---- OpenAI: a file of requests, a file of answers and one of errors ----

type openAIBatch struct {
	batchCall
	root   string // the API's address, …/v1
	path   string // the endpoint a request is for, as the batch names it
	body   func(prompt string) map[string]any
	answer func(raw []byte, c Config) (Result, error)
}

func (b *openAIBatch) Submit(ctx context.Context, prompts []BatchPrompt) (string, error) {
	if err := checkPrompts(prompts); err != nil {
		return "", err
	}
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	if err := w.WriteField("purpose", "batch"); err != nil {
		return "", err
	}
	file, err := w.CreateFormFile("file", "batch.jsonl")
	if err != nil {
		return "", err
	}
	lines := json.NewEncoder(file) // a line each
	for _, p := range prompts {
		body, err := b.request(b.body(p.Prompt))
		if err != nil {
			return "", err
		}
		if err := lines.Encode(map[string]any{"custom_id": p.ID, "method": "POST", "url": b.path, "body": body}); err != nil {
			return "", err
		}
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	res, err := b.open(ctx, http.MethodPost, appendPath(b.root, "/files"), w.FormDataContentType(), form.Bytes())
	if err != nil {
		return "", err
	}
	defer res.Close()
	var made struct {
		ID string `json:"id"`
	}
	if err := b.read(res, &made); err != nil {
		return "", err
	}
	if made.ID == "" {
		return "", errors.New("batch: the upload got no file id")
	}
	in := map[string]any{"input_file_id": made.ID, "endpoint": b.path, "completion_window": "24h"}
	made.ID = ""
	if err := b.call(ctx, http.MethodPost, appendPath(b.root, "/batches"), in, &made); err != nil {
		return "", err
	}
	if made.ID == "" {
		return "", errors.New("batch: no batch id")
	}
	return made.ID, nil
}

type openAIBatchView struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	OutputFile string `json:"output_file_id"`
	ErrorFile  string `json:"error_file_id"`
	Counts     struct {
		Total     int `json:"total"`
		Completed int `json:"completed"`
		Failed    int `json:"failed"`
	} `json:"request_counts"`
	Errors json.RawMessage `json:"errors"`
}

func (v openAIBatchView) state() BatchState {
	s := BatchState{ID: v.ID, State: v.Status, Total: v.Counts.Total, Completed: v.Counts.Completed, Failed: v.Counts.Failed}
	switch v.Status {
	case "completed", "failed", "expired", "cancelled":
		s.Done = true
	}
	return s
}

func (b *openAIBatch) view(ctx context.Context, id string) (openAIBatchView, error) {
	var v openAIBatchView
	err := b.call(ctx, http.MethodGet, appendPath(b.root, "/batches/"+url.PathEscape(id)), nil, &v)
	return v, err
}

func (b *openAIBatch) Status(ctx context.Context, id string) (BatchState, error) {
	v, err := b.view(ctx, id)
	return v.state(), err
}

func (b *openAIBatch) Results(ctx context.Context, id string, asked []string) (BatchResults, error) {
	g := gather(asked)
	v, err := b.view(ctx, id)
	if err != nil {
		return g.results(), err
	}
	if !v.state().Done {
		return BatchResults{}, ErrBatchNotReady
	}
	var first error
	// answers and refusals come in two files; losing one keeps the other
	for _, file := range []string{v.OutputFile, v.ErrorFile} {
		if file == "" {
			continue
		}
		err := b.lines(ctx, appendPath(b.root, "/files/"+url.PathEscape(file)+"/content"), func(raw []byte) {
			var l struct {
				ID       string `json:"custom_id"`
				Response *struct {
					Status int             `json:"status_code"`
					Body   json.RawMessage `json:"body"`
				} `json:"response"`
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(raw, &l) != nil || l.ID == "" {
				return
			}
			switch {
			case jsonSet(l.Error):
				g.add(l.ID, Result{}, fmt.Errorf("batch item: %s", b.scrub(string(l.Error))))
			case l.Response == nil:
				g.add(l.ID, Result{}, errors.New("batch item: no response"))
			case l.Response.Status < 200 || l.Response.Status >= 300:
				g.add(l.ID, Result{}, fmt.Errorf("provider %d: %s", l.Response.Status, b.scrub(string(l.Response.Body))))
			default:
				r, err := b.answer(l.Response.Body, b.c)
				g.add(l.ID, r, err)
			}
		})
		if err != nil && first == nil {
			first = err
		}
	}
	if first == nil && v.OutputFile == "" && v.ErrorFile == "" && v.Status != "completed" {
		first = fmt.Errorf("batch %s: %s", v.Status, b.scrub(string(v.Errors)))
	}
	return g.results(), first
}

// ---- Claude: Message Batches ----

type claudeBatch struct {
	batchCall
	chat claudeChat
}

func (b *claudeBatch) Submit(ctx context.Context, prompts []BatchPrompt) (string, error) {
	if err := checkPrompts(prompts); err != nil {
		return "", err
	}
	requests := make([]map[string]any, 0, len(prompts))
	for _, p := range prompts {
		body, err := b.request(b.chat.body(ctx, p.Prompt))
		if err != nil {
			return "", err
		}
		requests = append(requests, map[string]any{"custom_id": p.ID, "params": body})
	}
	var made struct {
		ID string `json:"id"`
	}
	if err := b.call(ctx, http.MethodPost, appendPath(b.chat.endpoint, "/batches"), map[string]any{"requests": requests}, &made); err != nil {
		return "", err
	}
	if made.ID == "" {
		return "", errors.New("batch: no batch id")
	}
	return made.ID, nil
}

func (b *claudeBatch) Status(ctx context.Context, id string) (BatchState, error) {
	var v struct {
		ID     string `json:"id"`
		Status string `json:"processing_status"`
		Counts struct {
			Processing int `json:"processing"`
			Succeeded  int `json:"succeeded"`
			Errored    int `json:"errored"`
			Canceled   int `json:"canceled"`
			Expired    int `json:"expired"`
		} `json:"request_counts"`
	}
	if err := b.call(ctx, http.MethodGet, appendPath(b.chat.endpoint, "/batches/"+url.PathEscape(id)), nil, &v); err != nil {
		return BatchState{}, err
	}
	n := v.Counts
	failed := n.Errored + n.Canceled + n.Expired
	return BatchState{ID: v.ID, State: v.Status, Done: v.Status == "ended", Total: n.Processing + n.Succeeded + failed, Completed: n.Succeeded, Failed: failed}, nil
}

func (b *claudeBatch) Results(ctx context.Context, id string, asked []string) (BatchResults, error) {
	g := gather(asked)
	s, err := b.Status(ctx, id)
	if err != nil {
		return g.results(), err
	}
	if !s.Done {
		return BatchResults{}, ErrBatchNotReady
	}
	// the batch's own address, not the results_url of the answer: the key
	// goes only to the address set
	err = b.lines(ctx, appendPath(b.chat.endpoint, "/batches/"+url.PathEscape(id)+"/results"), func(raw []byte) {
		var l struct {
			ID     string `json:"custom_id"`
			Result struct {
				Type    string          `json:"type"`
				Message json.RawMessage `json:"message"`
				Error   json.RawMessage `json:"error"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &l) != nil || l.ID == "" {
			return
		}
		if l.Result.Type != "succeeded" {
			g.add(l.ID, Result{}, fmt.Errorf("batch item %s: %s", l.Result.Type, b.scrub(string(l.Result.Error))))
			return
		}
		r, err := claudeAnswer(l.Result.Message, b.c)
		g.add(l.ID, r, err)
	})
	return g.results(), err
}

// ---- Gemini: inline requests ----

type geminiBatch struct {
	batchCall
	chat geminiChat
}

func (b *geminiBatch) Submit(ctx context.Context, prompts []BatchPrompt) (string, error) {
	if err := checkPrompts(prompts); err != nil {
		return "", err
	}
	requests := make([]map[string]any, 0, len(prompts))
	for _, p := range prompts {
		body, err := b.request(b.chat.body(p.Prompt))
		if err != nil {
			return "", err
		}
		requests = append(requests, map[string]any{"request": body, "metadata": map[string]string{"key": p.ID}})
	}
	address := editPath(b.chat.endpoint, func(p string) string {
		return regexp.MustCompile(`:[a-zA-Z]+$`).ReplaceAllString(p, ":batchGenerateContent")
	})
	in := map[string]any{"batch": map[string]any{"display_name": "archive-center",
		"input_config": map[string]any{"requests": map[string]any{"requests": requests}}}}
	var made struct {
		Name string `json:"name"`
	}
	if err := b.call(ctx, http.MethodPost, address, in, &made); err != nil {
		return "", err
	}
	if made.Name == "" {
		return "", errors.New("batch: no batch id")
	}
	return made.Name, nil
}

type geminiBatchView struct {
	Name     string `json:"name"`
	Done     bool   `json:"done"`
	Metadata struct {
		State string   `json:"state"`
		Stats struct { // counts, written as text by the API
			Total     json.Number `json:"requestCount"`
			Completed json.Number `json:"successfulRequestCount"`
			Failed    json.Number `json:"failedRequestCount"`
		} `json:"batchStats"`
	} `json:"metadata"`
	Error    json.RawMessage `json:"error"`
	Response struct {
		Inlined struct {
			Responses []struct {
				Response json.RawMessage `json:"response"`
				Error    json.RawMessage `json:"error"`
				Metadata struct {
					Key string `json:"key"`
				} `json:"metadata"`
			} `json:"inlinedResponses"`
		} `json:"inlinedResponses"`
	} `json:"response"`
}

func (v geminiBatchView) state() BatchState {
	count := func(n json.Number) int { i, _ := n.Int64(); return int(i) }
	s := BatchState{ID: v.Name, State: v.Metadata.State, Done: v.Done, Total: count(v.Metadata.Stats.Total),
		Completed: count(v.Metadata.Stats.Completed), Failed: count(v.Metadata.Stats.Failed)}
	for _, end := range []string{"_SUCCEEDED", "_FAILED", "_CANCELLED", "_EXPIRED"} {
		s.Done = s.Done || strings.HasSuffix(s.State, end)
	}
	return s
}

func (b *geminiBatch) view(ctx context.Context, id string) (geminiBatchView, error) {
	address := editPath(b.chat.endpoint, func(p string) string {
		if at := strings.LastIndex(p, "/models/"); at >= 0 {
			p = p[:at]
		}
		return p + "/batches/" + url.PathEscape(strings.TrimPrefix(id, "batches/"))
	})
	var v geminiBatchView
	err := b.call(ctx, http.MethodGet, address, nil, &v)
	return v, err
}

func (b *geminiBatch) Status(ctx context.Context, id string) (BatchState, error) {
	v, err := b.view(ctx, id)
	return v.state(), err
}

func (b *geminiBatch) Results(ctx context.Context, id string, asked []string) (BatchResults, error) {
	g := gather(asked)
	v, err := b.view(ctx, id)
	if err != nil {
		return g.results(), err
	}
	if !v.state().Done {
		return BatchResults{}, ErrBatchNotReady
	}
	for _, l := range v.Response.Inlined.Responses {
		if jsonSet(l.Error) || !jsonSet(l.Response) {
			g.add(l.Metadata.Key, Result{}, fmt.Errorf("batch item: %s", b.scrub(string(l.Error))))
			continue
		}
		r, err := geminiAnswer(l.Response, b.c, "")
		g.add(l.Metadata.Key, r, err)
	}
	if jsonSet(v.Error) {
		return g.results(), fmt.Errorf("batch %s: %s", v.Metadata.State, b.scrub(string(v.Error)))
	}
	return g.results(), nil
}
