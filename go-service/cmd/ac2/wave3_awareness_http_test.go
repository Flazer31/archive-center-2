package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestWave3AwarenessHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	db := h.db
	const chat = "wave3-http"
	const secretBody = "EMBER_CIPHER"
	const secretQuote = "HIDDEN_QUOTATION"
	const secretName = "Silent Archivist"
	const publicBody = "Everyone heard the noon bell."
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, db, scope[0].Source, `{"entities":[
		{"id":"n1","type":"person","name":"Rowan"},{"id":"n2","type":"person","name":"Tess"},
		{"id":"n3","type":"person","name":"Silent Archivist","hide_from":["n1"]}],"memories":[
		{"id":"m1","kind":"fact","body":"EMBER_CIPHER","q":"HIDDEN_QUOTATION","hide_from":["n1","n2"]},
		{"id":"m2","kind":"event","body":"Everyone heard the noon bell."},
		{"id":"m3","kind":"fact","body":"The Silent Archivist rang the evening bell.","about":"n3"}]}`)
	secret, public := ids["memories/0"], ids["memories/1"]
	protectedName := ids["memories/2"]
	rowan, tess := ids["entities/0"], ids["entities/1"]
	injectionSave(t, db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"ref":%q,"knows":[{"who":%q,"via":"직접","extent":"전부","q":"HIDDEN_QUOTATION"}]}]}`, secret, tess))
	for _, id := range []string{secret, public, protectedName} {
		if id == "" {
			t.Fatal("missing generated IDs")
		}
		if _, err := db.SetMemoryHold("chat:"+chat, id, store.HoldPin); err != nil {
			t.Fatal(err)
		}
	}
	server := func(st *status) http.Handler {
		s := observe.NewServer(store.RawSink{DB: db})
		s.DatabaseReady = (store.RawSink{DB: db}).Ready
		s.Token = observe.FixedToken("wave3-fixture")
		registerDatabaseRoutes(s, newRelayBroker(), h, &maintenance{db: db, pipe: h.pipe, mods: h.st.mods, worker: h.worker, server: s, status: st})
		return s.Public()
	}
	handler := server(h.st)
	call := func(method, path, body string, code int) memAnswer {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(observe.TokenHeader, "wave3-fixture")
		handler.ServeHTTP(w, req)
		answer := memAnswer{Code: w.Code, Raw: w.Body.String()}
		if answer.Code != code || json.Unmarshal(w.Body.Bytes(), &answer.V) != nil {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, answer.Code, answer.Raw, code)
		}
		return answer
	}
	get := func(path string) memAnswer {
		t.Helper()
		return call("GET", path, "", 200)
	}
	setViews := func(enabled bool) {
		t.Helper()
		call("POST", "/v2/awareness/settings", fmt.Sprintf(`{"enabled":%t}`, enabled), 200)
	}
	setRole := func(ref string) memAnswer {
		t.Helper()
		return call("POST", "/v2/awareness/spoiler-role", fmt.Sprintf(`{"chat_id":%q,"player_refs":[%q]}`, chat, ref), 200)
	}
	assertHidden := func(raw string) {
		t.Helper()
		for _, value := range []string{secretBody, secretQuote, secretName, fmt.Sprintf("%q", secret), fmt.Sprintf("%q", protectedName)} {
			if strings.Contains(raw, value) {
				t.Fatalf("hidden %q in %s", value, raw)
			}
		}
	}
	query := "?chat_id=" + chat
	list := "/v2/memories" + query
	graph := "/v2/memories/graph" + query
	latest := "/v2/deliveries/latest" + query
	trace := "/v2/memories/trace" + query
	props := "/v2/props" + query
	rolePath := "/v2/awareness/spoiler-role" + query
	diffPath := "/v2/awareness/turn-diff" + query
	detail := fmt.Sprintf("/v2/memories/detail%s&turn_id=%d&id=%s", query, scope[0].OwnSource().Turn, secret)
	baseline := get(list).Raw
	if !strings.Contains(baseline, secretBody) {
		t.Fatalf("missing hidden fixture in OFF list: %s", baseline)
	}
	graphBaseline := get(graph).Raw
	if off := get(diffPath); off.V["enabled"] != false || len(off.V) != 3 || len(off.V["items"].([]any)) != 0 {
		t.Fatalf("OFF diff: %s", off.Raw)
	}
	if current := setRole(rowan); current.V["active"] != false || !strings.Contains(current.Raw, rowan) {
		t.Fatalf("saved OFF role: %s", current.Raw)
	}
	if err := db.SetPropsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	turnID := scope[0].OwnSource().Turn
	propRows, err := db.PropTurnRows(t.Context(), "chat:"+chat, turnID, true)
	if err != nil || len(propRows) == 0 {
		t.Fatalf("prop source rows: %+v %v", propRows, err)
	}
	row := propRows[0]
	loc := store.SourceLocator{ChatID: row.ChatID, TurnID: row.TurnID, Turn: row.Turn, JobID: row.JobID,
		SourceSession: row.SourceSession, SourceTurn: row.SourceTurn, SourceKey: row.SourceKey, Inherited: row.Inherited,
		RowRole: row.RowRole, RowKey: row.RowKey, SpanUnit: "rune", Start: 0, End: 1}
	prop, state, err := db.CreateProp(t.Context(), "chat:"+chat, store.Prop{Title: secretBody, Locator: loc, MemoryID: secret})
	if err != nil || state != store.SourceAvailable {
		t.Fatalf("create prop: %+v %s %v", prop, state, err)
	}
	open := fmt.Sprintf("/v2/props/open%s&id=%d", query, prop.ID)

	srv := observe.NewServer(store.RawSink{DB: db})
	before := injectionRequest(t, srv, h, chat)
	if !strings.Contains(before.V["block"].(string), secretBody) || !strings.Contains(before.V["block"].(string), publicBody) {
		t.Fatalf("delivery fixture missing a lane: %s", before.Raw)
	}
	setViews(true)
	if current := get(rolePath); current.V["active"] != true {
		t.Fatalf("role is not active: %s", current.Raw)
	}
	if !strings.Contains(get("/v2/settings").Raw, `"awareness_views_enabled":true`) {
		t.Fatal("v2 settings omitted awareness")
	}

	for _, path := range []string{list, "/memory/list" + query} {
		empty := get(path + "&q=nonexistent-77&limit=1&offset=8")
		hidden := get(path + "&q=" + secretBody + "&limit=1&offset=8")
		if empty.Raw != hidden.Raw || hidden.V["total"] != float64(0) || hidden.V["offset"] != float64(0) {
			t.Fatalf("secret contributes to search: %s / %s", hidden.Raw, empty.Raw)
		}
		assertHidden(get(path).Raw)
	}
	for _, path := range []string{detail, strings.Replace(detail, "/v2/memories/detail", "/memory/detail", 1)} {
		if got := get(path); got.V["spoiler_masked"] != true || strings.Contains(got.Raw, secretBody) || strings.Contains(got.Raw, "source") {
			t.Fatalf("masked detail: %s", got.Raw)
		}
		if got := get(path + "&unmask_spoiler=1"); !strings.Contains(got.Raw, secretBody) {
			t.Fatalf("reveal detail: %s", got.Raw)
		}
	}
	graphView := get(graph)
	assertHidden(graphView.Raw)
	if graphView.V["entity_counts"].(map[string]any)["person"] != float64(2) {
		t.Fatalf("graph counted a hidden person: %s", graphView.Raw)
	}
	if got := get(props + "&include_secret=1"); got.V["total"] != float64(0) {
		t.Fatalf("prop count leaked: %s", got.Raw)
	}
	call("GET", open+"&include_secret=1", "", 403)
	call("GET", open+"&unmask_spoiler=1", "", 403)
	if got := get(open + "&include_secret=1&unmask_spoiler=1"); !strings.Contains(got.Raw, secretBody) {
		t.Fatalf("prop reveal: %s", got.Raw)
	}
	diff := get(fmt.Sprintf("%s&turn_id=%d", diffPath, scope[1].OwnSource().Turn))
	if strings.Contains(diff.Raw, secretBody) || strings.Contains(diff.Raw, secretQuote) || strings.Contains(diff.Raw, `"q"`) ||
		len(diff.V["items"].([]any)) != 1 || diff.V["items"].([]any)[0].(map[string]any)["after_state"] != "confirmed" {
		t.Fatalf("diff: %s", diff.Raw)
	}
	audit := "/v2/awareness/character" + query
	for _, ref := range []string{rowan, tess} {
		got := get(audit + "&include_secret=1&person_ref=" + ref)
		if strings.Contains(got.Raw, secretBody) || strings.Contains(got.Raw, secretQuote) {
			t.Fatalf("audit preview leaked: %s", got.Raw)
		}
		if ref == rowan && !strings.Contains(got.Raw, `"state":"concealed"`) {
			t.Fatalf("concealed missing: %s", got.Raw)
		}
	}
	after := injectionRequest(t, srv, h, chat)
	for _, key := range []string{"block", "ids", "chars", "secret_chars"} {
		a, _ := json.Marshal(before.V[key])
		b, _ := json.Marshal(after.V[key])
		if string(a) != string(b) {
			t.Fatalf("/memory/inject changed %s when enabled", key)
		}
	}
	id := int64(get(latest).V["delivery"].(map[string]any)["delivery_id"].(float64))
	candidates := fmt.Sprintf("/v2/deliveries/candidates%s&delivery_id=%d&row_limit=1", query, id)
	for _, st := range []*status{h.st, newStatus(db, h.st.mods, nil)} {
		handler = server(st)
		for _, path := range []string{latest, "/v2/turn" + query, trace, trace + "&view=index", trace + "&view=changes",
			trace + "&summary=never_selected", trace + fmt.Sprintf("&delivery_id=%d", id), candidates} {
			assertHidden(get(path).Raw)
		}
		got := get(candidates).V["delivery"].(map[string]any)
		rows := got["trace"].([]any)
		if got["row_total"] != float64(1) || got["next_cursor"] != nil || len(rows) != 1 || rows[0].(map[string]any)["id"] != public {
			t.Fatalf("candidate page counted hidden rows: %+v", got)
		}
		if got := get(latest); !strings.Contains(got.Raw, publicBody) {
			t.Fatalf("public delivery missing: %s", got.Raw)
		}
	}
	setRole(tess)
	if !strings.Contains(get(list).Raw, secretBody) || !strings.Contains(get(latest).Raw, secretBody) {
		t.Fatal("role switch did not reveal confirmed memory")
	}
	for _, include := range []bool{false, true} {
		value := "0"
		if include {
			value = "1"
		}
		got := get(audit + "&person_ref=" + tess + "&include_secret=" + value)
		if strings.Contains(got.Raw, secretBody) != include {
			t.Fatalf("include_secret=%t: %s", include, got.Raw)
		}
	}
	setRole(rowan)
	setViews(false)
	var refs struct {
		PlayerRefs []string `json:"player_refs"`
	}
	got := get(rolePath)
	_ = json.Unmarshal([]byte(got.Raw), &refs)
	if got.V["active"] != false || !slices.Equal(refs.PlayerRefs, []string{rowan}) || get(list).Raw != baseline || get(graph).Raw != graphBaseline {
		t.Fatalf("OFF response changed or removed role: %s", got.Raw)
	}
}

func TestWave3GraphSharedEvaluatorMariaDB(t *testing.T) {
	h := hudFixture(t, "", 0)
	db := h.db
	const chat = "wave3-graph"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Theo","type":"person"},
		{"id":"n2","name":"Night Courier","type":"person","same_as":"n1","how":"disguise","unaware":["Visitor"]},
		{"id":"n3","name":"Raven","type":"person","hide_from":["n1"]}],"memories":[
		{"id":"m1","kind":"event","body":"Mina hid the depot key.","hide_from":["n1"]},
		{"id":"m2","kind":"fact","at":"m1","body":"The brass key is under the bench."},
		{"id":"m3","kind":"view","owner":"Mina","body":"Search near the depot.","basis":{"ref":"m2"}},
		{"id":"m4","kind":"fact","about":"n3","body":"Someone moved to the southern wharf."},
		{"id":"m5","kind":"event","body":"The town bell sounded at noon."}]}`)
	for pos, hold := range []string{store.HoldPin, store.HoldMute, store.HoldPin, store.HoldPin, store.HoldPin} {
		if _, err := db.SetMemoryHold("chat:"+chat, ids[fmt.Sprintf("memories/%d", pos)], hold); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetAwarenessViewsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	srv := observe.NewServer(store.RawSink{DB: db})
	injectionRequest(t, srv, h, chat)
	latest, err := db.DeliveryTraces("chat:"+chat, 1)
	if err != nil || len(latest) != 1 {
		t.Fatalf("expected DB.Deliver trace: %+v %v", latest, err)
	}
	answer := callMem(t, v2Graph(h.pipe, db), "GET", "/v2/memories/graph?chat_id="+chat, "")
	var graph struct {
		Records []graphRecord `json:"records"`
	}
	if answer.Code != 200 || json.Unmarshal([]byte(answer.Raw), &graph) != nil || len(graph.Records) != 5 {
		t.Fatalf("graph fixture: %s", answer.Raw)
	}
	got := map[string]graphRecord{}
	for _, record := range graph.Records {
		got[record.ID] = record
	}
	for _, id := range latest[0].Summary.IDs {
		record, found := got[id]
		protected := slices.Contains(latest[0].Summary.SecretIDs, id)
		if !found || record.Protected != protected ||
			(record.PersonAwareness[ids["entities/0"]] == "concealed") != protected ||
			record.PersonAwareness[ids["entities/1"]] == "concealed" {
			t.Fatalf("graph vs delivered lane for %s: %+v, protected %t", id, record, protected)
		}
	}
	if len(latest[0].Summary.IDs) != 4 || !got[ids["memories/1"]].Protected {
		t.Fatalf("fixture did not exercise muted basis and inherited protection: %+v", latest[0].Summary)
	}
}
