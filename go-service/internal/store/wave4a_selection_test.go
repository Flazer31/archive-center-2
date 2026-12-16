package store

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestWave4ALexicalProjection(t *testing.T) {
	k := memory.Known{Memories: []memory.KnownMemory{
		{ID: "M1", Date: "2026-05-07", Memory: memory.Memory{Body: "compass compass", Slot: "compass", Time: "2026-05-02"}},
		{ID: "M2", Date: "2026-06-07", Memory: memory.Memory{Body: "compass", Q: "map", Effects: []memory.Effect{{Slot: "compass", Value: "map"}}}},
		{ID: "M3", Date: "2026-04-03", Memory: memory.Memory{Body: "map", Time: "invalid 2026-04-31"}},
	}}
	for _, input := range []string{"compass map", "May 2026 compass"} {
		l := newLexicon(k, input, "")
		wantDF := map[string]int{}
		total := 0
		for _, m := range k.Memories {
			full := l.documentWords(m.Memory, m.Date)
			var want []string
			seen := map[string]bool{}
			for _, entry := range full {
				want = append(want, entry.Value)
				if !seen[entry.Value] {
					wantDF[entry.Value]++
					seen[entry.Value] = true
				}
			}
			total += len(want)
			if got := l.wordsOf(&m); !reflect.DeepEqual(got, want) {
				t.Fatalf("%q %s: projected words %v, want %v", input, m.ID, got, want)
			}
			cs := []candidate{{id: m.ID, mem: &m}}
			for range 2 {
				if got, legacy := l.lexical(cs)[m.ID], l.scoreWords(want); math.Float64bits(got) != math.Float64bits(legacy) {
					t.Fatalf("%q %s: cached score %g, want %g", input, m.ID, got, legacy)
				}
			}
		}
		if !reflect.DeepEqual(l.df, wantDF) || l.avgLen != float64(total)/float64(len(k.Memories)) {
			t.Fatalf("%q: corpus DF or average length differs", input)
		}
	}
}

func TestWave4AFusedVectorScores(t *testing.T) {
	db, _, ids := deliverChat(t)
	stored := map[string][]float32{
		ids["short"]:  {2.3, 1.2, -0.034},
		ids["long"]:   {-1, 0.23, 7.56},
		ids["secret"]: {0, 0, 0},
		ids["recent"]: {0.016, 21.7, 0.234},
	}
	// Include an all-missing page before the page containing stored vectors.
	docs := make([]string, 500, 504)
	for i := range docs {
		docs[i] = fmt.Sprintf("M%d", i+1000)
	}
	for id, v := range stored {
		setVector(t, db, id, v)
		docs = append(docs, id)
	}
	q, rq := []float32{0.43, 0.0144, -0.295}, []float32{-0.33, 0.012, 0.091}
	p, r, err, recentErr := db.deliverySimilarities("m", q, rq, docs)
	if err != nil || recentErr != nil || len(p) != 3 || len(r) != 3 {
		t.Fatalf("fused scores: primary %v recent %v errors %v / %v", p, r, err, recentErr)
	}
	cosine := func(vector, query []float32) float64 {
		var dot, qnorm, norm float64
		for i, v := range vector {
			q := float64(query[i])
			dot += float64(v) * q
			norm += float64(v) * float64(v)
			qnorm += q * q
		}
		return dot / (math.Sqrt(norm) * math.Sqrt(qnorm))
	}
	for id, v := range stored {
		if id == ids["secret"] {
			continue
		}
		if math.Float64bits(p[id]) != math.Float64bits(cosine(v, q)) ||
			math.Float64bits(r[id]) != math.Float64bits(cosine(v, rq)) {
			t.Fatalf("%s: cosine bits differ", id)
		}
	}
	_, missing, err, recentErr := db.deliverySimilarities("m", q, []float32{0.2, -0.4}, docs)
	if err != nil || recentErr != nil || len(missing) != 0 {
		t.Fatalf("missing dimension: %v %v %v", missing, err, recentErr)
	}
	primary, _, err, recentErr := db.deliverySimilarities("m", q, []float32{float32(math.NaN()), 1, 1}, docs)
	if err != nil || recentErr == nil || !reflect.DeepEqual(primary, p) {
		t.Fatalf("invalid recent vector affected primary: %v %v %v", primary, err, recentErr)
	}
}

func TestWave4AConcurrentDelivery(t *testing.T) {
	db, a, _ := deliverChat(t)
	b := lifecycle.NewSession("chat:B")
	b.Apply(lsnap(lifecycle.SourceOutputEvent, lrow("b1", "user", "", "Mina holds a compass"), lrow("b2", "char", "b1", "Mina checks the compass")))
	a24Save(t, db, turnSource(b, 0), `{"entities":[{"id":"n1","name":"Mina","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","slot":"equipment","body":"Mina holds a compass"}]}`)
	scopes := [][]memory.ScopedTurn{memory.ScopeOf(a), memory.ScopeOf(b)}
	req := DeliveryRequest{Input: "리나 Mina compass", Model: "m", Chars: 2000, Secret: 4000,
		Query: []float32{1, 0.1, 0.2}, RecentQuery: []float32{0.1, 1, 0.1}}
	want := make([]Delivery, len(scopes))
	for i, scope := range scopes {
		var err error
		want[i], err = db.Deliver(scope, req)
		if err != nil || len(want[i].IDs) == 0 {
			t.Fatalf("chat %d: fixture delivery %+v, err %v", i, want[i], err)
		}
	}
	if strings.Join(want[0].IDs, ",") == strings.Join(want[1].IDs, ",") {
		t.Fatal("fixture must deliver different records for the two chats")
	}
	const workers = 8
	start := make(chan struct{})
	results := make(chan error, workers)
	for worker := range workers {
		go func() {
			<-start
			chat := worker % len(scopes)
			got, err := db.Deliver(scopes[chat], req)
			if err == nil && (got.Block != want[chat].Block || !reflect.DeepEqual(got.IDs, want[chat].IDs) ||
				got.Chars != want[chat].Chars || got.SecretChars != want[chat].SecretChars || got.Candidates != want[chat].Candidates) {
				err = fmt.Errorf("chat %d: concurrent delivery changed (%v, %v)", chat, got.IDs, want[chat].IDs)
			}
			results <- err
		}()
	}
	close(start)
	for range workers {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}
