package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestNamesDedupHTTP(t *testing.T) {
	db, pipe, srcs := u3Fixture(t)
	j := u3Save(t, db, srcs[0], `{"entities":[{"id":"n1","name":"Bob  Lee","type":"person"},{"id":"n2","name":"Bob Lee","type":"person"},{"id":"n3","name":"Academy","type":"place"},{"id":"n4","name":"academy","type":"place"}],"memories":[{"id":"m1","kind":"fact","about":"n2","body":"one"},{"id":"m2","kind":"fact","about":"n2","body":"two"},{"id":"m3","kind":"fact","about":"n1","body":"three"}]}`)
	ids, err := db.ItemIDs(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := namesDedupHandler(pipe, db, nil)
	a := callMem(t, h, "POST", "/names/dedup/preview", `{"chat_id":"U3"}`)
	if a.Code != 200 {
		t.Fatalf("%d %s", a.Code, a.Raw)
	}
	var p store.DedupPreview
	if err = json.Unmarshal([]byte(a.Raw), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.ExactGroups) != 1 || p.ExactGroups[0].Keep.ID != ids["entities/1"] || p.ExactGroups[0].Merges[0].ID != ids["entities/0"] || p.Summary.MergeCount != 1 || p.PlanToken == "" {
		t.Fatal(a.Raw)
	}
	for _, field := range []string{`"skipped_groups":[]`, `"warnings":[]`, `"case_candidates":[{"type":"place"`, `"inherited":false`, `"status":"available"`} {
		if !strings.Contains(a.Raw, field) {
			t.Fatalf("missing %s in %s", field, a.Raw)
		}
	}
	// the light mode reads the same plan without the counts
	light := callMem(t, h, "POST", "/names/dedup/preview", `{"chat_id":"U3","include_counts":false}`)
	var lp store.DedupPreview
	if err = json.Unmarshal([]byte(light.Raw), &lp); err != nil || light.Code != 200 || lp.PlanToken != p.PlanToken || len(lp.ExactGroups) != 1 || len(lp.CaseCandidates) != 1 || lp.Summary.MergeCount != 1 || lp.Summary.Memories.Status != "deferred" || lp.Summary.Memories.Count != nil || lp.Summary.OtherSessions.Status != "deferred" || lp.Summary.FlatDocuments.Status != "deferred" || lp.Summary.ContextualDocuments.Status != "deferred" {
		t.Fatal(light.Raw, err)
	}
	if full := callMem(t, h, "POST", "/names/dedup/preview", `{"chat_id":"U3","include_counts":true}`); !strings.Contains(full.Raw, `"status":"available"`) || strings.Contains(full.Raw, `"deferred"`) {
		t.Fatal(full.Raw)
	}
	for _, c := range []struct {
		method, path, body string
		status             int
		code               string
	}{
		{"GET", "/names/dedup/preview", "", 405, "method_not_allowed"},
		{"GET", "/names/dedup", "", 405, "method_not_allowed"},
		{"POST", "/names/dedup/preview", "{", 400, "bad_request"},
		{"POST", "/names/dedup/preview", `{}`, 400, "chat_required"},
		{"POST", "/names/dedup", `{"chat_id":"U3"}`, 400, "plan_token_required"},
		{"POST", "/names/dedup", `{"plan_token":"x"}`, 400, "chat_required"},
		{"POST", "/names/dedup", `{"chat_id":"U3","plan_token":"stale"}`, 409, "dedup_plan_changed"},
	} {
		v := callMem(t, h, c.method, c.path, c.body)
		if v.Code != c.status || !strings.Contains(v.Raw, c.code) {
			t.Fatalf("%+v: %d %s", c, v.Code, v.Raw)
		}
	}
	// the auth boundary is observe.Server's token, as for /names/merge
	srv := observe.NewServer(store.RawSink{DB: db})
	srv.Routes = map[string]http.HandlerFunc{}
	registerV2(srv, map[string]http.HandlerFunc{"/names/dedup/preview": h, "/names/dedup": h}, &hud{}, &status{}, &maintenance{})
	srv.Token, _, err = observe.LoadToken(filepath.Join(t.TempDir(), "dedup-synthetic-token"))
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := srv.Token.Rotate()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v2/names/dedup/preview", "/v2/names/dedup"} {
		for _, v := range []string{"", "wrong"} {
			r := httptest.NewRequest("POST", path, strings.NewReader(fmt.Sprintf(`{"chat_id":"U3","plan_token":%q}`, p.PlanToken)))
			r.Header.Set(observe.TokenHeader, v)
			w := httptest.NewRecorder()
			srv.Public().ServeHTTP(w, r)
			if w.Code != 401 || strings.Contains(w.Body.String(), "merge") {
				t.Fatal("auth boundary failed", path, w.Code, w.Body.String())
			}
		}
	}
	r := httptest.NewRequest("POST", "/v2/names/dedup", strings.NewReader(fmt.Sprintf(`{"chat_id":"U3","plan_token":%q}`, p.PlanToken)))
	r.Header.Set(observe.TokenHeader, token)
	w := httptest.NewRecorder()
	srv.Public().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var res map[string]any
	if err = json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res["ok"] != true || res["merged_groups"] != float64(1) || res["merged_count"] != float64(1) || len(res["merge_ids"].([]any)) != 1 || res["reindexed_sessions"] != float64(1) {
		t.Fatal(w.Body.String())
	}
	if _, leaked := res["Sessions"]; leaked {
		t.Fatal("internal session list serialized", w.Body.String())
	}
	// the merge is listed as an ordinary, individually undoable merge
	listedNames := callMem(t, namesHandler(pipe, db, nil), "GET", "/names?chat_id=U3", "")
	if listedNames.Code != 200 || len(listedNames.V["merges"].([]any)) != 1 {
		t.Fatal(listedNames.Raw)
	}
	b := callMem(t, h, "POST", "/names/dedup/preview", `{"chat_id":"U3"}`)
	var empty store.DedupPreview
	if err = json.Unmarshal([]byte(b.Raw), &empty); err != nil || len(empty.ExactGroups) != 0 || !strings.Contains(b.Raw, `"exact_groups":[]`) {
		t.Fatal(b.Raw, err)
	}
	if v := callMem(t, h, "POST", "/names/dedup", fmt.Sprintf(`{"chat_id":"U3","plan_token":%q}`, empty.PlanToken)); v.Code != 409 || !strings.Contains(v.Raw, "nothing_to_merge") {
		t.Fatal(v.Raw)
	}
}
