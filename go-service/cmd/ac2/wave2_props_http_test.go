package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestWave2PropsHTTP(t *testing.T) {
	db := modelsDB(t)
	srv := &observe.Server{Routes: map[string]http.HandlerFunc{}, Token: observe.FixedToken("wave2-fixture-token")}
	ops := map[string]http.HandlerFunc{}
	for _, path := range []string{"/settings/models", "/models/presets", "/settings/decision", "/settings/preprocess",
		"/settings/narrative", "/settings/prompt", "/settings/publisher-prompt", "/settings/hud"} {
		ops[path] = func(w http.ResponseWriter, _ *http.Request) { v2JSON(w, map[string]any{}) }
	}
	if err := db.SetMemoryBudgets(2400, 1200); err != nil {
		t.Fatal(err)
	}
	ops["/settings/memory"] = settingsHandler(db)
	mods := &models{db: db}
	registerV2(srv, ops, &hud{}, newStatus(db, mods, nil), &maintenance{db: db, mods: mods})
	handler := srv.Public()
	type data = map[string]any
	call := func(method, url string, body any, token string, status int, out any) string {
		t.Helper()
		var encoded []byte
		if body != nil {
			var err error
			encoded, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, url, strings.NewReader(string(encoded)))
		if token != "" {
			req.Header.Set(observe.TokenHeader, token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s: got %d %s, want %d", method, url, rec.Code, rec.Body.String(), status)
		}
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("unmarshal %s %s: %v", url, rec.Body.String(), err)
			}
		}
		return rec.Body.String()
	}
	const token = "wave2-fixture-token"
	const listPath = "/v2/props?chat_id=props"
	const rowsPath = "/v2/props/turn-rows?chat_id=props&turn_id=9"
	var list struct {
		Enabled bool                 `json:"enabled"`
		Chat    string               `json:"chat"`
		Total   int                  `json:"total"`
		Props   []store.PropListItem `json:"props"`
	}
	call("GET", listPath, nil, token, 200, &list)
	if list.Enabled || list.Chat != "props" || list.Total != 0 || list.Props == nil {
		t.Fatalf("disabled response: %+v", list)
	}
	var settings struct {
		PropsEnabled bool `json:"props_enabled"`
		Memory       struct {
			General int `json:"memory_chars"`
			Secret  int `json:"secret_chars"`
		} `json:"memory"`
	}
	call("GET", "/v2/settings", nil, token, 200, &settings)
	if settings.PropsEnabled || settings.Memory.General != 2400 || settings.Memory.Secret != 1200 {
		t.Fatalf("settings default: %+v", settings)
	}
	call("POST", "/v2/props/settings", data{}, token, 400, nil)
	call("POST", "/v2/props/settings", data{"enabled": true}, token, 200, nil)
	call("GET", "/v2/settings", nil, token, 200, &settings)
	if !settings.PropsEnabled || settings.Memory.General != 2400 || settings.Memory.Secret != 1200 {
		t.Fatalf("settings enabled: %+v", settings)
	}
	call("GET", listPath+"&include_secret=1", nil, "", 401, nil)
	call("PUT", "/v2/props", data{}, token, 405, nil)
	const original = "한😀글 HTTP LIVE SOURCE"
	turn := &lifecycle.Turn{ID: 9, Confirmed: true,
		Members: []*lifecycle.Member{{Key: "user-key", Data: "user selection", State: lifecycle.Active}},
		Responses: []*lifecycle.ResponseRow{{Key: "reply-key", Gen: "g1", State: lifecycle.Active,
			Revisions: []lifecycle.Revision{{Seq: 1, Data: original, GenerationID: "g1"}}}}}
	s := lifecycle.Restore("chat:props", []*lifecycle.Turn{turn}, nil)
	if err := db.SaveSession(s, nil, nil); err != nil {
		t.Fatal(err)
	}
	src := memory.SourceOf(s.Key, turn)
	job, err := db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	const raw = `{"entities":[{"id":"n1","name":"Hidden Owner","hide_from":["Guard"]}],"memories":[{"id":"m1","kind":"fact","body":"Private memory","hide_from":["Guard"]}]}`
	output, notes := memory.Parse(raw)
	if _, err := db.SaveGeneration(job, store.Generation{Output: output, Response: raw, Notes: notes}); err != nil {
		t.Fatal(err)
	}
	items, err := db.ItemsOf([]int64{job.ID})
	if err != nil || len(items.Names) != 1 || len(items.Memories) != 1 {
		t.Fatalf("privacy fixture: %+v %v", items, err)
	}
	var turnRows struct{ Rows []store.PropTurnRow }
	call("GET", rowsPath+"&include_secret=1", nil, token, 200, &turnRows)
	if len(turnRows.Rows) != 2 || turnRows.Rows[0].RowRole != "user" || turnRows.Rows[1].Text != original {
		t.Fatalf("turn rows: %+v", turnRows)
	}
	row := turnRows.Rows[1]
	loc := store.SourceLocator{ChatID: row.ChatID, TurnID: row.TurnID, Turn: row.Turn, JobID: row.JobID, SourceSession: row.SourceSession,
		SourceTurn: row.SourceTurn, SourceKey: row.SourceKey, Inherited: row.Inherited, RowRole: row.RowRole, RowKey: row.RowKey, SpanUnit: "utf16", Start: 1, End: 4}
	bad := loc
	bad.ChatID = "chat:foreign"
	var failure struct{ Status string }
	call("POST", "/v2/props", data{"chat_id": "props", "title": "invalid", "locator": bad}, token, 409, &failure)
	if failure.Status != "out_of_scope" {
		t.Fatalf("invalid source: %+v", failure)
	}
	for _, c := range []struct {
		title, kind, memoryID, ownerRef string
		secret                          bool
	}{
		{"Public label", "public-kind", "", "", false},
		{"Explicit protected label", "protected-kind", "", "", true},
		{"Memory protected label", "memory-kind", items.Memories[0].ID, "", false},
		{"Owner protected label", "owner-kind", "", items.Names[0].ID, false},
	} {
		var sealed store.PropListItem
		body := call("POST", "/v2/props", data{"chat_id": "props", "title": c.title, "kind": c.kind, "memory_id": c.memoryID,
			"owner_ref": c.ownerRef, "secret": c.secret, "locator": loc}, token, 200, &sealed)
		if sealed.Status != store.SourceAvailable || sealed.ID == 0 || sealed.Locator.ContentHash == "" || strings.Contains(body, "HTTP LIVE SOURCE") {
			t.Fatalf("create: %s", body)
		}
	}
	publicJSON := call("GET", listPath+"&include_secret=0", nil, token, 200, &list)
	if !list.Enabled || list.Total != 0 || len(list.Props) != 0 || strings.Contains(publicJSON, "label") || strings.Contains(publicJSON, "😀글") {
		t.Fatalf("public list leaks archives from a protected source: %s", publicJSON)
	}
	call("GET", listPath+"&include_secret=1", nil, token, 200, &list)
	if list.Total != 4 || len(list.Props) != 4 {
		t.Fatalf("authorized list: %+v", list)
	}
	public := list.Props[0]
	openPath := func(id int64) string { return fmt.Sprintf("/v2/props/open?chat_id=props&id=%d", id) }
	for _, p := range list.Props {
		body := call("GET", openPath(p.ID)+"&include_secret=0", nil, token, 403, nil)
		if !strings.Contains(body, "secret_hidden") || strings.Contains(body, p.Title) || strings.Contains(body, p.Kind) || strings.Contains(body, "😀글") {
			t.Fatalf("secret error leaks: %s", body)
		}
		var opened store.OpenPropResult
		call("GET", openPath(p.ID)+"&include_secret=1", nil, token, 200, &opened)
		if opened.Prop.ID != p.ID || opened.Status != store.SourceAvailable || opened.Text != "😀글" {
			t.Fatalf("authorized open: %+v", opened)
		}
	}
	call("GET", rowsPath, nil, token, 200, &turnRows)
	if len(turnRows.Rows) != 0 {
		t.Fatalf("protected source leaked from turn rows: %+v", turnRows)
	}
	call("POST", "/v2/props/update", data{"chat_id": "props", "id": public.ID, "title": "New public title", "locator": bad}, token, 200, nil)
	var opened store.OpenPropResult
	call("GET", openPath(public.ID)+"&include_secret=1", nil, token, 200, &opened)
	if opened.Prop.Title != "New public title" || opened.Prop.Locator != public.Locator || opened.Text != "😀글" {
		t.Fatalf("metadata-only HTTP edit: %+v", opened)
	}
	call("POST", "/v2/props/settings", data{"enabled": false}, token, 200, nil)
	list.Props = nil
	call("GET", listPath+"&include_secret=1", nil, token, 200, &list)
	if list.Enabled || list.Total != 0 || list.Props == nil || len(list.Props) != 0 {
		t.Fatalf("disabled list: %+v", list)
	}
	var disabled struct{ Status, Code string }
	call("POST", "/v2/props", data{"chat_id": "props", "title": "Disabled create", "locator": loc}, token, http.StatusConflict, &disabled)
	if disabled.Status != "error" || disabled.Code != "props_disabled" {
		t.Fatalf("disabled create: %+v", disabled)
	}
	disabled.Status, disabled.Code = "", ""
	call("GET", openPath(public.ID), nil, token, http.StatusConflict, &disabled)
	if disabled.Status != "error" || disabled.Code != "props_disabled" {
		t.Fatalf("disabled open: %+v", disabled)
	}
	call("POST", "/v2/props/settings", data{"enabled": true}, token, 200, nil)
	call("GET", listPath+"&include_secret=1", nil, token, 200, &list)
	if !list.Enabled || list.Total != 4 || len(list.Props) != 4 {
		t.Fatalf("re-enabled list: %+v", list)
	}
	var restored store.OpenPropResult
	call("GET", openPath(public.ID)+"&include_secret=1", nil, token, 200, &restored)
	if restored.Status != store.SourceAvailable || restored.Text != "😀글" || restored.Prop != opened.Prop {
		t.Fatalf("prop changed after re-enable: got %+v, want %+v", restored, opened)
	}
	turn.Responses[0].Revisions = append(turn.Responses[0].Revisions, lifecycle.Revision{Seq: 2, Data: "same span 😀글", GenerationID: "g1"})
	if err := db.SaveSession(s, nil, nil); err != nil {
		t.Fatal(err)
	}
	call("GET", openPath(public.ID)+"&include_secret=1", nil, token, 200, &opened)
	if opened.Status != store.SourceRevised || opened.Text != "" {
		t.Fatalf("revision leaked text: %+v", opened)
	}
	call("POST", "/v2/props/delete", data{"chat_id": "wrong", "id": public.ID}, token, 404, nil)
	call("POST", "/v2/props/delete", data{"chat_id": "props", "id": public.ID}, token, 200, nil)
	call("GET", openPath(public.ID), nil, token, 404, nil)
}
