// Package provider calls generation models. Go owns the provider settings;
// the settings screen comes later (step 9).
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

// Ollama calls an Ollama /api/chat endpoint (local, or cloud models through
// the local Ollama).
type Ollama struct {
	Options
	URL   string // e.g. http://127.0.0.1:11434
	Model string // e.g. deepseek-v4.1-flash:cloud
	Think any    // reasoning setting passed as "think": false, true or "low"
	Key   string // optional: sent as a Bearer token (Ollama's cloud API)
	HTTP  *http.Client
}

// Result is one model answer with what the provider reported.
type Result struct {
	Content              string
	Thinking             string
	PromptTokens         int
	PromptTokenCount     *int
	OutputTokenCount     *int
	OutputTokens         int
	CacheReadTokens      int
	CacheReadTokenCount  *int
	CacheWriteTokens     int
	CacheWriteTokenCount *int
	Seconds              float64
}

// endpoint is the native address called.
func (o Ollama) endpoint() string {
	base := trimAddress(o.URL)
	if base == "" {
		p, _ := Find("ollama")
		base = p.DefaultURL
	}
	return appendPath(base, "/api/chat")
}

func (o Ollama) Chat(ctx context.Context, prompt string) (Result, error) {
	body := map[string]any{"model": o.Model, "stream": false, "messages": []map[string]string{{"role": "user", "content": prompt}}}
	if o.Think != nil {
		body["think"] = o.Think
	}
	headers := map[string]string{}
	if o.Key != "" {
		headers["Authorization"] = "Bearer " + o.Key
	}
	if err := applyOptions(Config{Options: o.Options}, "ollama", headers, body); err != nil {
		return Result{}, err
	}
	hint := addLocalHints(Config{Provider: "ollama", URL: o.endpoint(), Options: o.Options}, "ollama", body)
	secrets := append(append(credentials(headers), urlSecrets(o.URL)...), o.Key)
	secrets = append(secrets, extraHeaderSecrets(o.ExtraHeadersJSON)...)
	client := o.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}
	if o.CallTimeout() > 0 {
		copy := *client
		copy.Timeout = o.CallTimeout()
		client = &copy
	}
	started := time.Now()
	status, raw, readErr, err := o.post(ctx, client, headers, body)
	if err != nil {
		return Result{}, requestError(err, secrets...) // the address can hold a key
	}
	if hint != "" && refusesJSONHint(status, raw, hint) {
		delete(body, hint)
		if status, raw, readErr, err = o.post(ctx, client, headers, body); err != nil {
			return Result{}, requestError(err, secrets...)
		}
	}
	cut := readNote(readErr, secrets...)
	var out struct {
		Error   string `json:"error"`
		Message struct {
			Content  string `json:"content"`
			Thinking string `json:"thinking"`
		} `json:"message"`
		PromptEvalCount *int `json:"prompt_eval_count"`
		EvalCount       *int `json:"eval_count"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Result{}, fmt.Errorf("ollama %d: %s%s", status, truncate(scrub(string(raw), secrets...), 8000), cut)
	}
	if out.Error != "" {
		return Result{}, fmt.Errorf("ollama %d: %s%s", status, truncate(scrub(out.Error, secrets...), 8000), cut)
	}
	if status >= 300 {
		return Result{}, fmt.Errorf("ollama %d: %s%s", status, truncate(scrub(string(raw), secrets...), 8000), cut)
	}
	if cut != "" { // the answer itself had arrived whole: it is kept
		log.Printf("ollama %d: answer kept%s", status, cut)
	}
	return Result{Content: out.Message.Content, Thinking: out.Message.Thinking, PromptTokens: tokenValue(out.PromptEvalCount), OutputTokens: tokenValue(out.EvalCount), PromptTokenCount: out.PromptEvalCount, OutputTokenCount: out.EvalCount, Seconds: time.Since(started).Seconds()}, nil
}

// post sends one request. readErr is an answer that broke off while it was
// read (what arrived is in raw); err is a request that got no answer.
func (o Ollama) post(ctx context.Context, client *http.Client, headers map[string]string, body map[string]any) (status int, raw []byte, readErr, err error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint(), bytes.NewReader(b))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	raw, readErr = io.ReadAll(res.Body)
	return res.StatusCode, raw, readErr, nil
}

func tokenValue(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}
