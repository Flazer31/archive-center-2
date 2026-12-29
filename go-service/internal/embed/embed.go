// Package embed indexes stored memories as vectors. MariaDB keeps the
// memory; a vector is a derived copy: an indexing failure loses no memory,
// and indexing again never makes memory again.
package embed

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// Embedder is the vector provider. A contextualized model
// (provider.Contextual) embeds each turn's memories as one group, with the
// turn's input and response as their context.
type Embedder interface {
	Embed(ctx context.Context, texts []string, inputType string) (provider.Embedding, error)
	EmbedGroups(ctx context.Context, groups [][]string, inputType string) (provider.GroupEmbedding, error)
}

// Store is the part of store.DB indexing uses.
type Store interface {
	KnownOf(jobs []int64) (memory.Known, error)
	DocumentNames(job int64, ids []string) (map[string]string, error)
	SetSpaceDocHashes(model string, hashes map[string]string, expected map[string]int64) error
	JobSources(jobs []int64) (map[int64]memory.Source, error)
	HaveEmbeddings(model string, hashes []string) (map[string]bool, error)
	SaveEmbeddings(model string, hashes []string, vectors [][]float32) error
}

// Report counts one indexing run.
type Report struct {
	Memories int // memories of the jobs with a text to embed
	Reused   int // memories whose text already had a vector
	Embedded int // distinct texts sent
	Requests int
	Tokens   int
	// Shortened counts turns sent again with their context cut because
	// Voyage refused them as too long (1.3)
	Shortened int
}

// Index embeds the memories of the given jobs whose text has no vector of
// the model yet, batch texts per request (a contextualized model: a turn per
// request, indexGroups). On a provider failure it returns
// what it stored so far; the rest is found missing on a later run.
func Index(ctx context.Context, st Store, e Embedder, model string, jobs []int64, batch int) (Report, error) {
	var r Report
	st = withIndexContext(ctx, st)
	jobs, err := jobsNeedingVectorsContext(ctx, st, model, jobs)
	if err != nil || len(jobs) == 0 {
		return r, err
	}
	k, names, err := prepareKnown(ctx, st, jobs)
	if err != nil {
		return r, err
	}
	if provider.Contextual(model) {
		return indexGroups(ctx, st, e, model, k, names, r)
	}
	docHashes, hashes, text := prepareFlat(k, names)
	r.Memories = len(hashes)
	if err := st.SetSpaceDocHashes(model, docHashes, documentRevisions(k)); err != nil {
		return r, err
	}
	have, err := st.HaveEmbeddings(model, hashes)
	if err != nil {
		return r, err
	}
	var todo []string
	seen := map[string]bool{}
	for _, h := range hashes {
		switch {
		case have[h]:
			r.Reused++
		case !seen[h]:
			seen[h] = true
			todo = append(todo, h)
		}
	}
	for start := 0; start < len(todo); start += batch {
		part := todo[start:min(start+batch, len(todo))]
		texts := make([]string, len(part))
		for i, h := range part {
			texts[i] = text[h]
		}
		r.Requests++
		res, err := e.Embed(ctx, texts, "document")
		if err != nil {
			return r, err
		}
		r.Tokens += res.Tokens
		if err := st.SaveEmbeddings(model, part, res.Vectors); err != nil {
			return r, err
		}
		r.Embedded += len(part)
	}
	return r, nil
}

// indexGroups embeds, for a contextualized model, each turn with a memory
// that has no vector yet: the turn's input and response, then its memories,
// as one group in one request (as AC1 does). A memory's vector depends on
// the whole group, so its key is the group's content and its own text: a
// changed memory of the turn gives every memory of it a new key.
func indexGroups(ctx context.Context, st Store, e Embedder, model string, k memory.Known, names map[int64]map[string]string, r Report) (Report, error) {
	order, groups, docHashes, hashes, err := prepareGroups(st, k, names)
	if err != nil {
		return r, err
	}
	r.Memories = len(hashes)
	if err := st.SetSpaceDocHashes(model, docHashes, documentRevisions(k)); err != nil {
		return r, err
	}
	have, err := st.HaveEmbeddings(model, hashes)
	if err != nil {
		return r, err
	}
	for _, j := range order {
		g := groups[j]
		send := false
		for _, h := range g.keys {
			if have[h] {
				r.Reused++
			} else {
				send = true
			}
		}
		if !send {
			continue
		}
		// The first pass kept only memory text and keys. Read back context
		// for this cache miss and verify it still corresponds to those keys.
		sources, err := st.JobSources([]int64{j})
		if err != nil {
			return r, err
		}
		contextChunks := sourceChunks(sources[j])
		if store.TextHash(strings.Join(append(contextChunks, g.chunks...), "\x00")) != g.hash {
			return r, fmt.Errorf("job %d source changed while indexing", j)
		}
		memVecs, err := embedGroup(ctx, e, contextChunks, g.chunks, &r)
		if err != nil {
			return r, err
		}
		var keys []string
		var vectors [][]float32
		for i, h := range g.keys {
			if have[h] {
				continue
			}
			have[h] = true
			keys = append(keys, h)
			vectors = append(vectors, memVecs[i])
		}
		if err := st.SaveEmbeddings(model, keys, vectors); err != nil {
			return r, err
		}
		r.Embedded += len(keys)
	}
	return r, nil
}

// Documents uses the indexer's exact document keys without writes or provider
// calls, for maintenance target counts and invalidating the selected vectors.
func Documents(st Store, model string, jobs []int64) (map[string]string, error) {
	return DocumentsContext(context.Background(), st, model, jobs)
}

func DocumentsContext(ctx context.Context, st Store, model string, jobs []int64) (map[string]string, error) {
	return documents(ctx, st, model, jobs, false)
}

func LinkDocuments(st Store, model string, jobs []int64) (map[string]string, error) {
	return LinkDocumentsContext(context.Background(), st, model, jobs)
}

func LinkDocumentsContext(ctx context.Context, st Store, model string, jobs []int64) (map[string]string, error) {
	return documents(ctx, st, model, jobs, true)
}

func documents(ctx context.Context, st Store, model string, jobs []int64, link bool) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st = withIndexContext(ctx, st)
	k, names, err := prepareKnown(ctx, st, jobs)
	if err != nil {
		return nil, err
	}
	var docs map[string]string
	if provider.Contextual(model) {
		_, _, docs, _, err = prepareGroups(st, k, names)
	} else {
		docs, _, _ = prepareFlat(k, names)
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if link {
		err = st.SetSpaceDocHashes(model, docs, documentRevisions(k))
	}
	return docs, err
}

func documentRevisions(k memory.Known) map[string]int64 {
	out := make(map[string]int64, len(k.Memories))
	for _, m := range k.Memories {
		out[m.ID] = m.DocRevision
	}
	return out
}

func prepareKnown(ctx context.Context, st Store, jobs []int64) (memory.Known, map[int64]map[string]string, error) {
	k, err := st.KnownOf(jobs)
	if err != nil {
		return memory.Known{}, nil, err
	}
	// the names the memories use, whatever turn wrote them, so a memory
	// gives the same text however many jobs are indexed together
	refs := map[int64][]string{}
	for _, m := range k.Memories {
		refs[m.Job] = append(refs[m.Job], memory.NameRefs(m.Memory)...)
	}
	names, err := documentNamesBatchContext(ctx, st, refs)
	if err != nil {
		return memory.Known{}, nil, err
	}
	return k, names, nil
}
func prepareFlat(k memory.Known, names map[int64]map[string]string) (map[string]string, []string, map[string]string) {
	var hashes []string
	text := map[string]string{}
	docHashes := map[string]string{}
	for _, m := range k.Memories {
		t := memory.DocText(m, names[m.Job])
		if strings.TrimSpace(t) == "" {
			continue // nothing to embed (a record with no content of its own)
		}
		h := store.TextHash(t)
		docHashes[m.ID] = h
		hashes = append(hashes, h)
		text[h] = t
	}
	return docHashes, hashes, text
}

type documentGroup struct {
	chunks []string // memory text in document order
	ids    []string // memory ID of each chunk
	keys   []string // each memory's key
	hash   string   // the contextual group hash
}

func sourceChunks(src memory.Source) []string {
	var in, out, chunks []string
	for _, x := range src.Members {
		in = append(in, x.Data)
	}
	for _, x := range src.Responses {
		out = append(out, x.Data)
	}
	for _, c := range []string{strings.Join(in, "\n"), strings.Join(out, "\n")} {
		if strings.TrimSpace(c) != "" {
			chunks = append(chunks, c)
		}
	}
	return chunks
}

const sourceBatch = 16

func prepareGroups(st Store, k memory.Known, names map[int64]map[string]string) ([]int64, map[int64]*documentGroup, map[string]string, []string, error) {
	var order []int64
	groups := map[int64]*documentGroup{}
	for _, m := range k.Memories {
		t := memory.DocText(m, names[m.Job])
		if strings.TrimSpace(t) == "" {
			continue // nothing to embed (a record with no content of its own)
		}
		g := groups[m.Job]
		if g == nil {
			g = &documentGroup{}
			groups[m.Job] = g
			order = append(order, m.Job)
		}
		g.chunks = append(g.chunks, t)
		g.ids = append(g.ids, m.ID)
	}
	docHashes := map[string]string{}
	var hashes []string
	for part := range slices.Chunk(order, sourceBatch) {
		sources, err := st.JobSources(part)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		for _, j := range part {
			g := groups[j]
			chunks := append(sourceChunks(sources[j]), g.chunks...)
			g.hash = store.TextHash(strings.Join(chunks, "\x00"))
			for i, id := range g.ids {
				h := store.TextHash(g.hash + "\x00" + g.chunks[i])
				g.keys = append(g.keys, h)
				docHashes[id] = h
				hashes = append(hashes, h)
			}
		}
	}
	return order, groups, docHashes, hashes, nil
}

// documentLimit is the rune-size heuristic for splitting a refused turn's
// memories. A provider's explicit size refusal also permits splitting below it:
// rune counts do not guarantee that a document fits the provider's token limit.
var documentLimit = 32000

// embedGroup embeds a turn's memories with the turn as their context and
// returns a vector for each memory, in order. A turn Voyage refuses as sent
// (a document over its 32,000-token limit, 1.3 user report) is sent again
// with the context (the turn's input and response) cut to half its length,
// at most three times, then with none. Multiple memories are then sent in halves
// if their combined size exceeds documentLimit or the refusal indicates a size
// limit. A single memory, a non-size refusal of a short request, or any other
// error is returned as before.
func embedGroup(ctx context.Context, e Embedder, ctxChunks, mems []string, r *Report) ([][]float32, error) {
	size := 0
	for _, c := range ctxChunks {
		size += len([]rune(c))
	}
	return embedFitted(ctx, e, ctxChunks, size, mems, r)
}

func embedFitted(ctx context.Context, e Embedder, ctxChunks []string, keep int, mems []string, r *Report) ([][]float32, error) {
	cuts := 0
	for {
		chunks := append(cut(ctxChunks, keep), mems...)
		n := len(chunks) - len(mems)
		r.Requests++
		res, err := e.EmbedGroups(ctx, [][]string{chunks}, "document")
		if err == nil {
			r.Tokens += res.Tokens
			return res.Vectors[0][n:], nil
		}
		var rejected *provider.RejectedError
		if !errors.As(err, &rejected) || rejected.Status == http.StatusUnauthorized || rejected.Status == http.StatusForbidden {
			return nil, err
		}
		sizeRefusal := rejected.Status == http.StatusRequestEntityTooLarge
		body := strings.ToLower(rejected.Body)
		for _, term := range []string{"too large", "too long", "exceed", "maximum", "max tokens", "max_tokens", "token limit", "tokens limit", "context length", "input length", "input limit", "size limit", "length limit", "payload", "content length"} {
			if strings.Contains(body, term) {
				sizeRefusal = true
				break
			}
		}
		totalRunes := 0
		for _, c := range chunks {
			totalRunes += len([]rune(c))
		}
		if !sizeRefusal && totalRunes <= documentLimit {
			return nil, err
		}
		if keep > 0 {
			// Halved at most three times, then sent without context:
			// only size refusals or oversized requests reach this branch.
			r.Shortened++
			if cuts++; cuts > 3 {
				keep = 0
			} else {
				keep /= 2
			}
			continue
		}
		if len(mems) < 2 {
			return nil, err
		}
		half := len(mems) / 2
		a, err := embedFitted(ctx, e, nil, 0, mems[:half], r)
		if err != nil {
			return nil, err
		}
		b, err := embedFitted(ctx, e, nil, 0, mems[half:], r)
		if err != nil {
			return nil, err
		}
		return append(a, b...), nil
	}
}

// cut keeps the first keep characters of the context chunks, in order (the
// input before the response), dropping the chunks that end up empty.
func cut(chunks []string, keep int) []string {
	var out []string
	for _, c := range chunks {
		rs := []rune(c)
		if keep <= 0 {
			break
		}
		if len(rs) > keep {
			rs = rs[:keep]
		}
		keep -= len(rs)
		if strings.TrimSpace(string(rs)) != "" {
			out = append(out, string(rs))
		}
	}
	return out
}
