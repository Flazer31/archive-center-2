package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// Voyage calls the Voyage AI embeddings endpoint. The key comes from the
// process environment (never stored or logged here).
type Voyage struct {
	URL   string // default https://api.voyageai.com/v1/embeddings
	Model string // e.g. voyage-4-large
	Key   string
	HTTP  *http.Client
}

// Embedding is one batch's vectors, in input order, with the token count
// the provider reported. An input the provider gave an empty vector for is
// nil, the others kept; an answer without any vector is an error.
type Embedding struct {
	Vectors [][]float32
	Tokens  int
}

// Contextual reports whether the model is embedded through the contextualized
// endpoint (Voyage's voyage-context-* models).
func Contextual(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "voyage-context-") || strings.HasPrefix(model, "space:context:")
}

// GroupEmbedding is one request's vectors: per group, per chunk, in input
// order, with the token count the provider reported (nil for an empty vector,
// as in Embedding).
type GroupEmbedding struct {
	Vectors [][][]float32
	Tokens  int
}

func (v Voyage) client() *http.Client {
	client := http.Client{Timeout: 2 * time.Minute}
	if v.HTTP != nil {
		client = *v.HTTP
	}
	client.CheckRedirect = noRedirect
	return &client
}

// EmbedGroups embeds groups of chunks in one request to the contextualized
// endpoint: each chunk's vector is conditioned on the other chunks of its group.
func (v Voyage) EmbedGroups(ctx context.Context, groups [][]string, inputType string) (GroupEmbedding, error) {
	url := voyageContextEndpoint(v.URL)
	secrets := append(urlSecrets(url), v.Key)
	b, _ := json.Marshal(map[string]any{"model": v.Model, "inputs": groups, "input_type": inputType})
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
	if err != nil {
		return GroupEmbedding{}, requestError(err, secrets...)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+v.Key)
	res, err := v.client().Do(req)
	if err != nil {
		return GroupEmbedding{}, requestError(err, secrets...)
	}
	defer res.Body.Close()
	raw, readErr := io.ReadAll(res.Body)
	cut := readNote(readErr, secrets...) // said by every error below
	if res.StatusCode >= 300 {
		return GroupEmbedding{}, statusError(res.StatusCode, truncate(scrub(string(raw), secrets...), 8000), cut)
	}
	var out struct {
		Data []struct {
			Index *int `json:"index"`
			Data  []struct {
				Index     *int      `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
		} `json:"data"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return GroupEmbedding{}, fmt.Errorf("voyage: %v%s", err, cut)
	}
	if len(out.Data) != len(groups) {
		return GroupEmbedding{}, fmt.Errorf("voyage: %d groups for %d inputs%s", len(out.Data), len(groups), cut)
	}
	vecs := make([][][]float32, len(groups))
	seenGroups := make([]bool, len(groups))
	asked, made := 0, 0
	for _, group := range out.Data {
		if group.Index == nil {
			return GroupEmbedding{}, fmt.Errorf("voyage: missing group index%s", cut)
		}
		gi := *group.Index
		if gi < 0 || gi >= len(groups) || seenGroups[gi] {
			return GroupEmbedding{}, fmt.Errorf("voyage: bad group index %d%s", gi, cut)
		}
		if len(group.Data) != len(groups[gi]) {
			return GroupEmbedding{}, fmt.Errorf("voyage: %d vectors for %d inputs in group %d%s", len(group.Data), len(groups[gi]), gi, cut)
		}
		vecs[gi] = make([][]float32, len(groups[gi]))
		seenChunks := make([]bool, len(groups[gi]))
		for _, chunk := range group.Data {
			if chunk.Index == nil {
				return GroupEmbedding{}, fmt.Errorf("voyage: missing chunk index in group %d%s", gi, cut)
			}
			ci := *chunk.Index
			if ci < 0 || ci >= len(groups[gi]) || seenChunks[ci] {
				return GroupEmbedding{}, fmt.Errorf("voyage: bad chunk index %d in group %d%s", ci, gi, cut)
			}
			asked++
			if len(chunk.Embedding) > 0 { // an empty one stays nil: no vector
				vecs[gi][ci] = chunk.Embedding
				made++
			}
			seenChunks[ci] = true
		}
		seenGroups[gi] = true
	}
	if asked > 0 && made == 0 {
		return GroupEmbedding{}, fmt.Errorf("voyage: %w in the answer%s", ErrNoVector, cut)
	}
	if cut != "" { // the answer itself had arrived whole: it is kept
		log.Printf("voyage %d: answer kept%s", res.StatusCode, cut)
	}
	return GroupEmbedding{Vectors: vecs, Tokens: out.Usage.TotalTokens}, nil
}

// Embed embeds documents (inputType "document") or queries ("query").
func (v Voyage) Embed(ctx context.Context, texts []string, inputType string) (Embedding, error) {
	url := voyageEmbedEndpoint(v.URL)
	secrets := append(urlSecrets(url), v.Key)
	b, _ := json.Marshal(map[string]any{"model": v.Model, "input": texts, "input_type": inputType})
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
	if err != nil {
		return Embedding{}, requestError(err, secrets...)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+v.Key)
	res, err := v.client().Do(req)
	if err != nil {
		return Embedding{}, requestError(err, secrets...)
	}
	defer res.Body.Close()
	raw, readErr := io.ReadAll(res.Body)
	cut := readNote(readErr, secrets...) // said by every error below
	if res.StatusCode >= 300 {
		return Embedding{}, statusError(res.StatusCode, truncate(scrub(string(raw), secrets...), 8000), cut)
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
			Index     int       `json:"index"`
		} `json:"data"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Embedding{}, fmt.Errorf("voyage: %v%s", err, cut)
	}
	if len(out.Data) != len(texts) {
		return Embedding{}, fmt.Errorf("voyage: %d vectors for %d inputs%s", len(out.Data), len(texts), cut)
	}
	vecs := make([][]float32, len(texts))
	seen := make([]bool, len(texts))
	made := 0
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(texts) || seen[d.Index] {
			return Embedding{}, fmt.Errorf("voyage: bad index %d%s", d.Index, cut)
		}
		seen[d.Index] = true
		if len(d.Embedding) > 0 { // an empty one stays nil: no vector
			vecs[d.Index] = d.Embedding
			made++
		}
	}
	if len(texts) > 0 && made == 0 {
		return Embedding{}, fmt.Errorf("voyage: %w in the answer%s", ErrNoVector, cut)
	}
	if cut != "" { // the answer itself had arrived whole: it is kept
		log.Printf("voyage %d: answer kept%s", res.StatusCode, cut)
	}
	return Embedding{Vectors: vecs, Tokens: out.Usage.TotalTokens}, nil
}

// truncate shortens an upstream body for an error message and keeps it on
// one line, so a body can never look like a new log record.
func truncate(s string, n int) string {
	if len(s) > n {
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return oneLine.Replace(s) // one log record: a body's lines never start records
}

var oneLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

// voyageEmbedEndpoint and voyageContextEndpoint complete an address as AC1
// does (normalizeVoyageEmbeddingEndpoint, normalizeVoyageContextualized-
// EmbeddingEndpoint): a typed full address of the request's kind is used as
// it is, one of the other kind is turned into it, a base gets the path.
func voyageEmbedEndpoint(endpoint string) string {
	return voyageEndpoint(endpoint, "/embeddings")
}

func voyageContextEndpoint(endpoint string) string {
	return voyageEndpoint(endpoint, "/contextualizedembeddings")
}

func voyageEndpoint(endpoint, kind string) string {
	endpoint = trimAddress(endpoint)
	if endpoint == "" {
		endpoint = "https://api.voyageai.com/v1"
	}
	return editPath(endpoint, func(p string) string {
		return strings.TrimSuffix(strings.TrimSuffix(p, "/contextualizedembeddings"), "/embeddings") + kind
	})
}

// RejectedError is a request Voyage refused as it was sent (a 4xx other
// than a timeout or a rate limit): the same request fails again, whether or
// not the connection works (1.3: a turn over the 32,000-token document limit
// read as a connection problem).
type RejectedError struct {
	Status int
	Body   string
	Cut    string // why the body was not read to its end ("" = it was)
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("voyage %d: %s%s", e.Status, e.Body, e.Cut)
}

// Rejected reports an error that is a refused request (RejectedError).
func Rejected(err error) bool {
	var r *RejectedError
	return errors.As(err, &r)
}

func statusError(status int, body, cut string) error {
	if status >= 400 && status < 500 && status != 408 && status != 429 {
		return &RejectedError{Status: status, Body: body, Cut: cut}
	}
	return fmt.Errorf("voyage %d: %s%s", status, body, cut)
}
