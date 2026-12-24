package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
)

func TestEmbeddingSpacesIsolateDeploymentsAndDimensions(t *testing.T) {
	connect := func(url, deployment string) string {
		t.Helper()
		e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "custom", Model: "same", URL: url, DeploymentID: deployment})
		if err != nil {
			t.Fatal(err)
		}
		return e.SpaceKey()
	}
	a := connect("https://one.example/v1", "")
	b := connect("https://two.example/v1", "")
	if a == b {
		t.Fatal("distinct origins share a space")
	}
	if connect("https://one.example/v1", "deployment") != connect("https://mirror.example/v1", "deployment") {
		t.Fatal("explicit mirror changed space")
	}
	db := testDB(t)
	h := TextHash("same document")
	j, err := db.JobFor(memory.Source{Session: "chat:space", Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveGeneration(j, Generation{Output: parse(t, `{"memories":[{"id":"m1","kind":"fact","body":"same document"}]}`)}); err != nil {
		t.Fatal(err)
	}
	k, err := db.KnownOf([]int64{j.ID})
	if err != nil || len(k.Memories) != 1 {
		t.Fatalf("fixture %v %v", k, err)
	}
	m := k.Memories[0]
	hashes := map[string]string{m.ID: h}
	revisions := map[string]int64{m.ID: m.DocRevision}
	if err := db.SetSpaceDocHashes(a, hashes, revisions); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings(a, []string{h}, [][]float32{{1, 0, 0}}); err != nil {
		t.Fatal(err)
	}
	if have, err := db.HaveEmbeddings(b, []string{h}); err != nil || have[h] {
		t.Fatalf("deployment reused: %v %v", have, err)
	}
	if err := db.SaveEmbeddings(b, []string{h}, [][]float32{{0, 1, 0}}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.VectorsWaiting(b); err != nil || n != 1 {
		t.Fatalf("unlinked space waiting: %d %v", n, err)
	}
	if got, err := db.similarities(b, []float32{1, 0, 0}, []string{m.ID}); err != nil || len(got) != 0 {
		t.Fatalf("unlinked space scored: %v %v", got, err)
	}
	if err := db.SetSpaceDocHashes(b, hashes, revisions); err != nil {
		t.Fatal(err)
	}
	if n, err := db.VectorsWaiting(b); err != nil || n != 0 {
		t.Fatalf("linked space waiting: %d %v", n, err)
	}
	for _, tc := range []struct {
		space string
		score float64
	}{{a, 1}, {b, 0}} {
		got, err := db.similarities(tc.space, []float32{1, 0, 0}, []string{m.ID})
		if err != nil || len(got) != 1 || got[m.ID] != tc.score {
			t.Fatalf("space similarity: %v %v", got, err)
		}
	}
	for _, tc := range []struct {
		key  string
		want []float32
	}{{a, []float32{1, 0, 0}}, {b, []float32{0, 1, 0}}} {
		if got, ok, err := db.Embedding(tc.key, h); err != nil || !ok || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("space %s: %v %t %v", tc.key, got, ok, err)
		}
	}
	if err := db.SaveEmbeddings(a, []string{h}, [][]float32{{1, 0}}); err != nil {
		t.Fatal(err)
	}
	if key, dim, err := db.EmbeddingSpace(a); err != nil || key != "" || dim != 0 {
		t.Fatalf("ambiguous dimension: %q %d %v", key, dim, err)
	}
	if count(t, db, "embedding_models") != 3 || count(t, db, "embedding_vectors_3") != 2 || count(t, db, "embedding_vectors_2") != 1 {
		t.Fatal("space/dimension storage collision")
	}
}

func TestEmbeddingLegacyBackfill(t *testing.T) {
	db := testDB(t)
	h := TextHash("legacy document")
	if err := db.SaveEmbeddings("legacy-model", []string{h}, [][]float32{{1, 0}}); err != nil {
		t.Fatal(err)
	}
	legacyV20Fixture(t, db)
	migrated, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if got, ok, err := migrated.Embedding("legacy-model", h); err != nil || !ok || !reflect.DeepEqual(got, []float32{1, 0}) {
		t.Fatalf("legacy vector: %v %t %v", got, ok, err)
	}
	var storedKey string
	if err := migrated.sql.QueryRow(`SELECT space_key FROM embedding_models WHERE model='legacy-model'`).Scan(&storedKey); err != nil || storedKey != embeddingSpaceKey("legacy-model", 2) || !strings.HasPrefix(storedKey, "legacy:") {
		t.Fatalf("legacy namespace %q %v", storedKey, err)
	}
	e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "custom", Model: "legacy-model", URL: "https://new.example/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if have, err := migrated.HaveEmbeddings(e.SpaceKey(), []string{h}); err != nil || have[h] {
		t.Fatalf("unproven legacy deployment inherited: %v %v", have, err)
	}
}

func TestAdoptCanonicalLegacySpace(t *testing.T) {
	db, session, ids := deliverChat(t)
	e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "voyageai", Model: "voyage-context-4", Key: "synthetic"})
	if err != nil || !e.CanonicalLegacyEligible() {
		t.Fatalf("canonical Voyage fixture: %v", err)
	}
	var hashes, memoryIDs []string
	var vectors [][]float32
	for name, id := range ids {
		hash := TextHash("doc " + name)
		v, ok, err := db.Embedding("m", hash)
		if err != nil || !ok {
			t.Fatalf("fixture vector %s: %t %v", name, ok, err)
		}
		hashes = append(hashes, hash)
		memoryIDs = append(memoryIDs, id)
		vectors = append(vectors, v)
	}
	if err := db.SaveEmbeddings(e.VectorModel(), hashes, vectors); err != nil {
		t.Fatal(err)
	}
	v20Exec(t, db, `INSERT INTO settings(name,value) VALUES ('embed_provider','voyageai'),('embed_url','https://api.voyageai.com/v1/contextualizedembeddings'),('embed_model','voyage-context-4')`)
	legacyV20Fixture(t, db)
	migrated, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if count(t, migrated, "memory_embedding_links") != 0 {
		t.Fatal("migration unexpectedly populated canonical links")
	}
	space := e.SpaceKey()
	req := DeliveryRequest{Input: "리나에게 묻는다", Payload: printsOf(turnSource(session, 3)), Model: space, Query: []float32{1, 0, 0}, RecentQuery: []float32{1, 0, 0}, Chars: 2000}
	before, err := migrated.Deliver(memory.ScopeOf(session), req)
	if err != nil || before.Ranked != "recency" || before.RecentQueryError == nil {
		t.Fatalf("before adoption: ranked=%s recent_error=%v err=%v", before.Ranked, before.RecentQueryError, err)
	}
	if adopted, err := migrated.AdoptCanonicalLegacySpace(e, false); err != nil || !adopted {
		t.Fatalf("adoption: %t %v", adopted, err)
	}
	have, err := migrated.HaveEmbeddings(space, hashes)
	if err != nil || len(have) != len(hashes) {
		t.Fatalf("adopted vectors: %v %v", have, err)
	}
	for i, h := range hashes {
		if got, ok, err := migrated.Embedding(space, h); err != nil || !ok || !reflect.DeepEqual(got, vectors[i]) {
			t.Fatalf("vector changed: %v %t %v", got, ok, err)
		}
	}
	if n, err := migrated.VectorsWaiting(space); err != nil || n != 0 {
		t.Fatalf("waiting after adoption: %d %v", n, err)
	}
	var links int
	if err := migrated.sql.QueryRow(`SELECT COUNT(*) FROM memory_embedding_links l JOIN memories m ON m.id=l.memory_id AND m.doc_hash=l.doc_hash AND m.doc_revision=l.doc_revision WHERE l.space_key=?`, space).Scan(&links); err != nil || links != len(ids) || count(t, migrated, "memory_embedding_links") != len(ids) {
		t.Fatalf("current document links: %d %v", links, err)
	}
	if have, err := migrated.HaveEmbeddings(e.VectorModel(), hashes); err != nil || len(have) != 0 {
		t.Fatalf("legacy vectors remaining: %v %v", have, err)
	}
	if count(t, migrated, "embedding_models") != 2 || count(t, migrated, "embedding_vectors_3") != 2*len(ids) {
		t.Fatal("adoption did not move vectors or altered another model")
	}
	scores, err := migrated.similarities(space, req.Query, memoryIDs)
	if err != nil || len(scores) != len(ids) || scores[ids["long"]] != 1 || scores[ids["short"]] != 0 {
		t.Fatalf("cosine similarities: %v %v", scores, err)
	}
	after, err := migrated.Deliver(memory.ScopeOf(session), req)
	if err != nil || after.Ranked != "similarity+recency" || !after.RecentQueryUsed || after.RecentQueryError != nil || len(after.IDs) != 1 || after.IDs[0] != ids["long"] {
		t.Fatalf("after adoption: ranked=%s ids=%v recent_used=%t recent_error=%v err=%v", after.Ranked, after.IDs, after.RecentQueryUsed, after.RecentQueryError, err)
	}
	if adopted, err := migrated.AdoptCanonicalLegacySpace(e, false); err != nil || adopted {
		t.Fatalf("repeated adoption: %t %v", adopted, err)
	}
}

func TestLegacyEmbeddingProvenance(t *testing.T) {
	for _, tc := range []struct {
		name, sourceProvider, sourceURL, sourceModel, deployment string
		currentProvider, currentModel                            string
		provenanceOverride                                       string
		missing, saved, adopt                                    bool
		sourceKey, saveBeforeRestart                             bool
	}{
		{name: "proxy switch", sourceProvider: "openai", sourceURL: "https://proxy.example/v1", sourceModel: "text-embedding-3-small", currentProvider: "openai", currentModel: "text-embedding-3-small", saved: true},
		{name: "proxy restart", sourceProvider: "openai", sourceURL: "https://proxy.example/v1", sourceModel: "text-embedding-3-small", currentProvider: "openai", currentModel: "text-embedding-3-small"},
		{name: "official default", sourceProvider: "voyageai", sourceModel: "voyage-context-4", currentProvider: "voyageai", currentModel: "voyage-context-4", adopt: true},
		{name: "empty captured record", currentProvider: "voyageai", currentModel: "voyage-context-4", provenanceOverride: `{"has_settings":true}`},
		{name: "contradictory scrubbed record", currentProvider: "voyageai", currentModel: "voyage-context-4", provenanceOverride: `{"has_settings":false,"provider":"openai","url":"https://proxy.example/v1","deployment_id":"proxy"}`},
		{name: "OpenAI default model", sourceProvider: "openai", currentProvider: "openai", currentModel: "text-embedding-3-small", adopt: true},
		{name: "OpenAI non-default model", sourceProvider: "openai", currentProvider: "openai", currentModel: "text-embedding-3-large"},
		{name: "official Gemini", sourceProvider: "gemini", sourceModel: "gemini-embedding-001", currentProvider: "gemini", currentModel: "gemini-embedding-001", adopt: true},
		{name: "official Neuralwatt", sourceProvider: "neuralwatt", sourceURL: "https://api.neuralwatt.com/v1", sourceModel: "nw-embed", currentProvider: "neuralwatt", currentModel: "nw-embed", adopt: true},
		{name: "Neuralwatt proxy", sourceProvider: "neuralwatt", sourceURL: "https://proxy.example/v1", sourceModel: "nw-embed", currentProvider: "neuralwatt", currentModel: "nw-embed"},
		{name: "1.11 default Voyage key only", sourceKey: true, currentProvider: "voyageai", currentModel: "voyage-context-4", adopt: true},
		{name: "1.11 default Voyage model only", sourceModel: "voyage-context-4", currentProvider: "voyageai", currentModel: "voyage-context-4", adopt: true},
		{name: "1.11 default Voyage proxy", sourceURL: "https://proxy.example/v1", currentProvider: "voyageai", currentModel: "voyage-context-4"},
		{name: "deployment", sourceProvider: "voyageai", sourceModel: "voyage-context-4", deployment: "other-deployment", currentProvider: "voyageai", currentModel: "voyage-context-4"},
		{name: "other provider", sourceProvider: "custom", sourceURL: "https://api.openai.com/v1", sourceModel: "text-embedding-3-small", currentProvider: "openai", currentModel: "text-embedding-3-small"},
		{name: "other model", sourceProvider: "voyageai", sourceModel: "voyage-4-large", currentProvider: "voyageai", currentModel: "voyage-context-4"},
		{name: "scrubbed startup", currentProvider: "voyageai", currentModel: "voyage-context-4", adopt: true},
		{name: "scrubbed OpenAI startup", currentProvider: "openai", currentModel: "text-embedding-3-small"},
		{name: "scrubbed interactive", currentProvider: "voyageai", currentModel: "voyage-context-4", saved: true},
		{name: "test1 official startup", sourceProvider: "openai", sourceModel: "text-embedding-3-small", currentProvider: "openai", currentModel: "text-embedding-3-small", missing: true},
		{name: "test1 proxy startup", sourceProvider: "openai", sourceURL: "https://proxy.example/v1", sourceModel: "text-embedding-3-small", currentProvider: "openai", currentModel: "text-embedding-3-small", missing: true},
		{name: "test1 proxy save and restart", sourceProvider: "openai", sourceURL: "https://proxy.example/v1", sourceModel: "text-embedding-3-small", currentProvider: "openai", currentModel: "text-embedding-3-small", missing: true, saveBeforeRestart: true},
		{name: "test1 no settings startup", currentProvider: "voyageai", currentModel: "voyage-context-4", missing: true},
		{name: "test1 interactive", sourceProvider: "voyageai", sourceModel: "voyage-context-4", currentProvider: "voyageai", currentModel: "voyage-context-4", missing: true, saved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _, ids := deliverChat(t)
			info, _ := provider.FindEmbed(tc.currentProvider)
			e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: tc.currentProvider, Model: tc.currentModel, URL: info.DefaultURL, Key: "synthetic"})
			if err != nil {
				t.Fatal(err)
			}
			var hashes []string
			var vectors [][]float32
			for name := range ids {
				hashes = append(hashes, TextHash("doc "+name))
				vectors = append(vectors, []float32{1, 2, 3})
			}
			if err := db.SaveEmbeddings(e.VectorModel(), hashes, vectors); err != nil {
				t.Fatal(err)
			}
			v20Exec(t, db, `DELETE FROM settings`)
			if tc.sourceKey {
				v20Exec(t, db, `INSERT INTO settings(name,value) VALUES ('embed_key','synthetic')`)
			}
			if tc.sourceProvider != "" || tc.sourceURL != "" || tc.sourceModel != "" || tc.deployment != "" {
				if _, err := db.sql.Exec(`INSERT INTO settings(name,value) VALUES ('embed_provider',?),('embed_url',?),('embed_model',?),('embed_deployment',?)`, tc.sourceProvider, tc.sourceURL, tc.sourceModel, tc.deployment); err != nil {
					t.Fatal(err)
				}
			}
			legacyV20Fixture(t, db)
			migrated, err := Open(dbDSNForTest(t))
			if err != nil {
				t.Fatal(err)
			}
			defer migrated.Close()
			var raw string
			if err := migrated.sql.QueryRow(`SELECT value FROM settings WHERE name=?`, legacyEmbedProvenanceSetting).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var p legacyEmbedProvenance
			hasSettings := tc.sourceKey || tc.sourceProvider != "" || tc.sourceURL != "" || tc.sourceModel != "" || tc.deployment != ""
			if err := json.Unmarshal([]byte(raw), &p); err != nil || p.HasSettings == nil || *p.HasSettings != hasSettings || p.Provider != tc.sourceProvider || p.URL != tc.sourceURL || p.Model != tc.sourceModel || p.DeploymentID != tc.deployment || p.HasKey != tc.sourceKey {
				t.Fatalf("captured provenance: %+v %v", p, err)
			}
			if tc.provenanceOverride != "" {
				if _, err := migrated.sql.Exec(`UPDATE settings SET value=? WHERE name=?`, tc.provenanceOverride, legacyEmbedProvenanceSetting); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missing {
				v20Exec(t, migrated, `DELETE FROM settings WHERE name='legacy_embed_provenance'`)
			}
			if tc.saveBeforeRestart || (!tc.missing && (tc.saved || tc.name == "proxy restart")) {
				// 2.0 saves the new endpoint before apply; the captured source stays intact.
				if err := migrated.SetModelSettings(nil, ModelSettings{EmbedProvider: tc.currentProvider, EmbedURL: info.DefaultURL, EmbedModel: tc.currentModel}); err != nil {
					t.Fatal(err)
				}
				if tc.saveBeforeRestart {
					if adopted, err := migrated.AdoptCanonicalLegacySpace(e, true); err != nil || adopted {
						t.Fatalf("adopted after save=%t: %v", adopted, err)
					}
				}
				reopened, err := Open(dbDSNForTest(t))
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				var after string
				if err := reopened.sql.QueryRow(`SELECT value FROM settings WHERE name=?`, legacyEmbedProvenanceSetting).Scan(&after); err != nil || after != raw {
					t.Fatalf("provenance changed: %s %v", after, err)
				}
				migrated = reopened
			}
			if adopted, err := migrated.AdoptCanonicalLegacySpace(e, tc.saved); err != nil || adopted != tc.adopt {
				t.Fatalf("adopted=%t want=%t: %v", adopted, tc.adopt, err)
			}
			wantCanonical, wantLegacy := 0, len(hashes)
			if tc.adopt {
				wantCanonical, wantLegacy = len(hashes), 0
			}
			canonical, err := migrated.HaveEmbeddings(e.SpaceKey(), hashes)
			if err != nil || len(canonical) != wantCanonical {
				t.Fatalf("canonical vectors: %v %v", canonical, err)
			}
			legacy, err := migrated.HaveEmbeddings(e.VectorModel(), hashes)
			if err != nil || len(legacy) != wantLegacy {
				t.Fatalf("legacy vectors: %v %v", legacy, err)
			}
			wantLinks := 0
			if tc.adopt {
				wantLinks = len(ids)
				if n, err := migrated.VectorsWaiting(e.SpaceKey()); err != nil || n != 0 {
					t.Fatalf("waiting after adoption: %d %v", n, err)
				}
			}
			if links := count(t, migrated, "memory_embedding_links"); links != wantLinks {
				t.Fatalf("links=%d want=%d", links, wantLinks)
			}
		})
	}
}

// partialReembed is a migrated 1.11 Neuralwatt database whose vectors
// ({1,2,3}) are all in the legacy cache, with the document hash of each
// memory.
func partialReembed(t *testing.T) (*DB, *provider.Embedder, map[string]string, []string) {
	t.Helper()
	db, _, ids := deliverChat(t)
	e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "neuralwatt", Model: "nw-embed", URL: "https://api.neuralwatt.com/v1", Key: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{}
	var hashes []string
	var vectors [][]float32
	for name, id := range ids {
		h := TextHash("doc " + name)
		docs[id] = h
		hashes = append(hashes, h)
		vectors = append(vectors, []float32{1, 2, 3})
	}
	if err := db.SaveEmbeddings(e.VectorModel(), hashes, vectors); err != nil {
		t.Fatal(err)
	}
	v20Exec(t, db, `DELETE FROM settings`,
		`INSERT INTO settings(name,value) VALUES ('embed_provider','neuralwatt'),('embed_url','https://api.neuralwatt.com/v1'),('embed_model','nw-embed')`)
	legacyV20Fixture(t, db)
	migrated, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { migrated.Close() })
	return migrated, e, docs, hashes
}

// 2.0.0 had begun embedding everything again: the vectors it made stay, the
// rest come from the legacy cache.
func TestAdoptLegacyIntoPartlyReembeddedSpace(t *testing.T) {
	db, e, docs, hashes := partialReembed(t)
	space := e.SpaceKey()
	remade := []float32{7, 8, 9}
	if err := db.SaveEmbeddings(space, hashes[:1], [][]float32{remade}); err != nil {
		t.Fatal(err)
	}
	for id, h := range docs {
		if h != hashes[0] {
			continue
		}
		var revision int64
		if err := db.sql.QueryRow(`SELECT doc_revision FROM memories WHERE id=?`, strings.TrimPrefix(id, "M")).Scan(&revision); err != nil {
			t.Fatal(err)
		}
		if err := db.SetSpaceDocHashes(space, map[string]string{id: h}, map[string]int64{id: revision}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.VectorsWaiting(space); err != nil || n != len(hashes)-1 {
		t.Fatalf("waiting before adoption: %d %v", n, err)
	}
	if adopted, err := db.AdoptCanonicalLegacySpace(e, false); err != nil || !adopted {
		t.Fatalf("adoption: %t %v", adopted, err)
	}
	for i, h := range hashes {
		want := []float32{1, 2, 3}
		if i == 0 {
			want = remade
		}
		if got, ok, err := db.Embedding(space, h); err != nil || !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("vector %d: %v %t %v, want %v", i, got, ok, err, want)
		}
	}
	if n, err := db.VectorsWaiting(space); err != nil || n != 0 {
		t.Fatalf("waiting after adoption: %d %v", n, err)
	}
	if links := count(t, db, "memory_embedding_links"); links != len(hashes) {
		t.Fatalf("links=%d want=%d", links, len(hashes))
	}
	if key, dim, err := db.EmbeddingSpace(e.VectorModel()); err != nil || key != "" || dim != 0 {
		t.Fatalf("legacy model remaining: %q %d %v", key, dim, err)
	}
	var left int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM embedding_vectors_3 WHERE space_key=?`, embeddingSpaceKey(e.VectorModel(), 3)).Scan(&left); err != nil || left != 0 {
		t.Fatalf("legacy vectors remaining: %d %v", left, err)
	}
	if adopted, err := db.AdoptCanonicalLegacySpace(e, false); err != nil || adopted {
		t.Fatalf("repeated adoption: %t %v", adopted, err)
	}
}

// A link left at an older document revision advances with the adoption; one at
// the current or a newer revision stays as it is.
func TestAdoptLegacyAdvancesOnlyStaleLinks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		offset   int64 // the link's revision from the memory's
		advanced bool
	}{{"stale", -1, true}, {"current", 0, false}, {"newer", 1, false}} {
		t.Run(tc.name, func(t *testing.T) {
			db, e, docs, hashes := partialReembed(t)
			space, linked := e.SpaceKey(), TextHash("linked earlier")
			if err := db.SaveEmbeddings(space, []string{linked}, [][]float32{{7, 8, 9}}); err != nil {
				t.Fatal(err)
			}
			var id, current string
			for id, current = range docs {
				break
			}
			row := strings.TrimPrefix(id, "M")
			if _, err := db.sql.Exec(`UPDATE memories SET doc_revision=5 WHERE id=?`, row); err != nil {
				t.Fatal(err)
			}
			if _, err := db.sql.Exec(`INSERT INTO memory_embedding_links(memory_id,space_key,doc_hash,doc_revision) VALUES (?,?,?,?)`, row, space, linked, 5+tc.offset); err != nil {
				t.Fatal(err)
			}
			if adopted, err := db.AdoptCanonicalLegacySpace(e, false); err != nil || !adopted {
				t.Fatalf("adoption: %t %v", adopted, err)
			}
			wantHash, wantRevision := linked, 5+tc.offset
			if tc.advanced {
				wantHash, wantRevision = current, 5
			}
			var hash string
			var revision int64
			if err := db.sql.QueryRow(`SELECT doc_hash,doc_revision FROM memory_embedding_links WHERE memory_id=? AND space_key=?`, row, space).Scan(&hash, &revision); err != nil || hash != wantHash || revision != wantRevision {
				t.Fatalf("link %s at %d, want %s at %d: %v", hash, revision, wantHash, wantRevision, err)
			}
			if links := count(t, db, "memory_embedding_links"); links != len(hashes) {
				t.Fatalf("links=%d want=%d", links, len(hashes))
			}
			if tc.advanced {
				if n, err := db.VectorsWaiting(space); err != nil || n != 0 {
					t.Fatalf("waiting after adoption: %d %v", n, err)
				}
			}
		})
	}
}

func TestAdoptLegacyRefusesAnotherDimension(t *testing.T) {
	db, e, _, hashes := partialReembed(t)
	space := e.SpaceKey()
	remade := []float32{6, 7, 8, 9}
	if err := db.SaveEmbeddings(space, hashes[:1], [][]float32{remade}); err != nil {
		t.Fatal(err)
	}
	if adopted, err := db.AdoptCanonicalLegacySpace(e, false); err != nil || adopted {
		t.Fatalf("adopted across dimensions: %t %v", adopted, err)
	}
	if key, dim, err := db.EmbeddingSpace(space); err != nil || key != embeddingSpaceKey(space, 4) || dim != 4 {
		t.Fatalf("canonical space changed: %q %d %v", key, dim, err)
	}
	if got, ok, err := db.Embedding(space, hashes[0]); err != nil || !ok || !reflect.DeepEqual(got, remade) {
		t.Fatalf("canonical vector changed: %v %t %v", got, ok, err)
	}
	if have, err := db.HaveEmbeddings(space, hashes); err != nil || len(have) != 1 {
		t.Fatalf("canonical vectors: %v %v", have, err)
	}
	for _, h := range hashes {
		if got, ok, err := db.Embedding(e.VectorModel(), h); err != nil || !ok || !reflect.DeepEqual(got, []float32{1, 2, 3}) {
			t.Fatalf("legacy vector changed: %v %t %v", got, ok, err)
		}
	}
	if links := count(t, db, "memory_embedding_links"); links != 0 {
		t.Fatalf("links=%d", links)
	}
}

func TestLegacyAdoptionRefusal(t *testing.T) {
	e, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "openai", Model: "text-embedding-3-small", Key: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	set, unset := true, false
	for _, tc := range []struct {
		name                         string
		p                            legacyEmbedProvenance
		captured, saved, wantRefusal bool
	}{
		{"incomplete JSON", legacyEmbedProvenance{}, true, false, true},
		{"captured official", legacyEmbedProvenance{HasSettings: &set, Provider: "openai", Model: e.VectorModel()}, true, true, false},
		{"captured proxy", legacyEmbedProvenance{HasSettings: &set, Provider: "openai", URL: "https://proxy.example/v1"}, true, false, true},
		{"captured deployment", legacyEmbedProvenance{HasSettings: &set, Provider: "openai", DeploymentID: "deployment"}, true, false, true},
		{"captured provider mismatch", legacyEmbedProvenance{HasSettings: &set, Provider: "gemini"}, true, false, true},
		{"captured model mismatch", legacyEmbedProvenance{HasSettings: &set, Provider: "openai", Model: "text-embedding-3-large"}, true, false, true},
		{"scrubbed OpenAI startup", legacyEmbedProvenance{HasSettings: &unset}, true, false, true},
		{"scrubbed interactive", legacyEmbedProvenance{HasSettings: &unset}, true, true, true},
		{"test1 official startup", legacyEmbedProvenance{HasSettings: &set, Provider: "openai"}, false, false, true},
		{"captured default model", legacyEmbedProvenance{HasSettings: &set, Provider: "openai"}, true, false, false},
		{"test1 proxy startup", legacyEmbedProvenance{HasSettings: &set, Provider: "openai", URL: "https://proxy.example/v1"}, false, false, true},
		{"test1 interactive", legacyEmbedProvenance{HasSettings: &set, Provider: "openai"}, false, true, true},
		{"test1 no settings startup", legacyEmbedProvenance{HasSettings: &unset}, false, false, true},
		{"test1 frozen proxy after save", legacyEmbedProvenance{HasSettings: &set, Provider: "openai", URL: "https://proxy.example/v1"}, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if reason := legacyAdoptionRefusal(tc.p, tc.captured, tc.saved, e); (reason != "") != tc.wantRefusal {
				t.Fatalf("refusal=%q, want refusal=%t", reason, tc.wantRefusal)
			}
		})
	}
	voyage, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "voyageai", Model: "voyage-context-4", Key: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                  string
		p                     legacyEmbedProvenance
		captured, wantRefusal bool
	}{
		{"default Voyage key only", legacyEmbedProvenance{HasSettings: &set, HasKey: true}, true, false},
		{"empty captured record", legacyEmbedProvenance{HasSettings: &set}, true, true},
		{"contradictory scrubbed record", legacyEmbedProvenance{HasSettings: &unset, Provider: "openai", URL: "https://proxy.example/v1", DeploymentID: "proxy"}, true, true},
		{"contradictory key", legacyEmbedProvenance{HasSettings: &unset, HasKey: true}, true, true},
		{"default Voyage model only", legacyEmbedProvenance{HasSettings: &set, Model: "voyage-context-4"}, true, false},
		{"default Voyage proxy", legacyEmbedProvenance{HasSettings: &set, URL: "https://proxy.example/v1"}, true, true},
		{"scrubbed Voyage startup", legacyEmbedProvenance{HasSettings: &unset}, true, false},
		{"test1 scrubbed Voyage startup", legacyEmbedProvenance{HasSettings: &unset}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if reason := legacyAdoptionRefusal(tc.p, tc.captured, false, voyage); (reason != "") != tc.wantRefusal {
				t.Fatalf("refusal=%q, want refusal=%t", reason, tc.wantRefusal)
			}
		})
	}
	large, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "openai", Model: "text-embedding-3-large", Key: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	if reason := legacyAdoptionRefusal(legacyEmbedProvenance{HasSettings: &set, Provider: "openai"}, true, false, large); reason == "" {
		t.Fatal("adopted a non-default OpenAI model without captured model")
	}
	gemini, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "gemini", Model: "gemini-embedding-001", Key: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	if reason := legacyAdoptionRefusal(legacyEmbedProvenance{HasSettings: &set, Provider: "gemini", Model: "gemini-embedding-001"}, true, false, gemini); reason != "" {
		t.Fatalf("refused official Gemini: %s", reason)
	}
}

func TestMariaDBMinimumVersion(t *testing.T) {
	for _, version := range []string{"10.5.27-MariaDB", "10.6.8-MariaDB", "10.6.17-MariaDB", "10.6", "10.11.7-MariaDB", "11.3.2-MariaDB", "11.4.1-MariaDB", "11.5.1-MariaDB", "10.4.34-MariaDB", "9.8.1", "", "unknown"} {
		t.Run(version, func(t *testing.T) {
			err := checkMariaDBVersion(version)
			if err == nil || !strings.Contains(err.Error(), MinimumMariaDB) || !strings.Contains(err.Error(), version) {
				t.Fatalf("must report required and actual versions for %q: %v", version, err)
			}
			// typed, so the start window can name the version (it holds no credentials)
			var old VersionError
			if !errors.As(err, &old) || old.Version != version {
				t.Fatalf("not a VersionError for %q: %v", version, err)
			}
		})
	}
	// 1.1: vectors are compared in Go; the floor is each series' first release with snapshot isolation
	for _, version := range []string{"10.6.18-MariaDB", "10.6.20-MariaDB", "10.11.8-MariaDB", "10.11.14-MariaDB-0ubuntu0.24.04.1", "11.0.6-MariaDB", "11.1.5-MariaDB", "11.2.4-MariaDB", "11.4.2-MariaDB", "11.5.2-MariaDB", "11.6.0-MariaDB", "11.8", "11.4.10-MariaDB", "11.8.9-MariaDB-ubu2404", "12.3.2-MariaDB"} {
		t.Run(version, func(t *testing.T) {
			if err := checkMariaDBVersion(version); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEmbeddingVectorColumnAndCosine(t *testing.T) {
	db := testDB(t)
	var version string
	if err := db.sql.QueryRow(`SELECT VERSION()`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("actual MariaDB version: %s", version)
	a, b := []float32{1, 2, -3}, []float32{4, -2, 1}
	ha, hb := TextHash("문서 하나"), TextHash("문서 둘")
	if have, err := db.HaveEmbeddings("m", []string{ha}); err != nil || len(have) != 0 {
		t.Fatalf("unknown model: %v %v", have, err)
	}
	var tables int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name LIKE 'embedding_vectors_%'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("vector tables must be lazy: %d %v", tables, err)
	}
	if err := db.SaveEmbeddings("m", []string{ha, hb}, [][]float32{a, b}); err != nil {
		t.Fatal(err)
	}
	// 1.1: plain bytes, compared in Go (no MariaDB vector type needed)
	var columnType string
	if err := db.sql.QueryRow(`SELECT column_type FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='embedding_vectors_3' AND column_name='vector'`).Scan(&columnType); err != nil || strings.ToLower(columnType) != "mediumblob" {
		t.Fatalf("stored type %q, %v", columnType, err)
	}
	var indexes int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='embedding_vectors_3' AND index_name<>'PRIMARY'`).Scan(&indexes); err != nil || indexes != 0 {
		t.Fatalf("unexpected vector index: %d %v", indexes, err)
	}
	got, ok, err := db.Embedding("m", ha)
	if err != nil || !ok || !reflect.DeepEqual(got, a) {
		t.Fatalf("binary readback %v %v %v", got, ok, err)
	}
	have, err := db.HaveEmbeddings("m", []string{ha, hb, TextHash("missing")})
	if err != nil || len(have) != 2 || !have[ha] || !have[hb] {
		t.Fatalf("have %v %v", have, err)
	}
	if err := db.SaveEmbeddings("m", []string{ha}, [][]float32{b}); err != nil {
		t.Fatal(err)
	}
	got, ok, err = db.Embedding("m", ha)
	if err != nil || !ok || !reflect.DeepEqual(got, a) {
		t.Fatalf("existing vector overwritten %v %v %v", got, ok, err)
	}
	if err := db.SaveEmbeddings("other", []string{ha}, [][]float32{{7, 8}}); err != nil {
		t.Fatal(err)
	}
	got, ok, err = db.Embedding("other", ha)
	if err != nil || !ok || !reflect.DeepEqual(got, []float32{7, 8}) {
		t.Fatalf("different model/dimension %v %v %v", got, ok, err)
	}
	if _, ok, err := db.Embedding("absent", ha); err != nil || ok {
		t.Fatalf("unknown model read: %v %v", ok, err)
	}
}

func TestEmbeddingRejectsDimensionChange(t *testing.T) {
	db := testDB(t)
	hash, fresh := TextHash("original"), TextHash("fresh")
	original := []float32{1, 2}
	if err := db.SaveEmbeddings("m", []string{hash}, [][]float32{original}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings("m", []string{hash, fresh}, [][]float32{{3, 4, 5}, {6, 7, 8}}); err == nil {
		t.Fatal("accepted another dimension for the same model")
	}
	got, ok, err := db.Embedding("m", hash)
	if err != nil || !ok || !reflect.DeepEqual(got, original) {
		t.Fatalf("dimension failure changed original: %v %v %v", got, ok, err)
	}
	if _, ok, err := db.Embedding("m", fresh); err != nil || ok {
		t.Fatalf("dimension failure saved new vector: %v %v", ok, err)
	}
	if err := db.SaveEmbeddings("new", []string{hash, fresh}, [][]float32{{1, 2}, {3, 4, 5}}); err == nil {
		t.Fatal("accepted mixed dimensions in first batch")
	}
	if err := db.SaveEmbeddings("new", []string{hash}, [][]float32{{9, 8, 7}}); err != nil {
		t.Fatalf("failed batch registered a model: %v", err)
	}
}
