package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC14GraphOmitsConcealedFields(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc14-graph"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Raven Vale","type":"person","hide_from":["n2"]}],"memories":[
		{"id":"m1","kind":"fact","mode":"의무","body":"A concealed comparison obligation.","unlike":["Raven Vale's account"],"roles":{"actor":["n1","n2"]}},
		{"id":"m2","kind":"event","body":"The ledger was delivered.","outcome":"Raven Vale intervened.","roles":{"actor":["n1","n2"]},"knows":[{"who":"n1"}]},
		{"id":"m3","kind":"fact","mode":"의무","body":"A public obligation.","roles":{"actor":["n1","n2"]}}]}`)
	viewer := ids["entities/0"]
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/memories/graph?chat_id=" + chat
	var graph struct {
		Records         []graphRecord
		Edges           []graphEdge
		OpenObligations int `json:"open_obligations"`
	}
	rc10HTTPRead(t, handler, path, &graph)
	if len(graph.Records) != 3 || graph.OpenObligations != 2 {
		t.Fatalf("fixture needs three records and two open obligations: %+v", graph)
	}
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	if role.Allows(ids["memories/0"]) {
		t.Fatal("concealed prose Unlike must block the obligation coordinate")
	}
	if !role.Allows(ids["memories/1"]) {
		t.Fatal("the event with a concealed outcome needs an accessible coordinate")
	}
	rc10HTTPRead(t, handler, path, &graph)
	public := ids["memories/2"]
	if len(graph.Records) != 1 || graph.Records[0].ID != public || graph.OpenObligations != 1 {
		t.Errorf("graph admitted concealed fields or lost the public obligation: %+v", graph)
	}
	if len(graph.Edges) != 1 || !slices.Equal(graph.Edges[0].Shared, []string{public}) ||
		len(graph.Edges[0].Partial) != 0 || len(graph.Edges[0].Concealment) != 0 {
		t.Errorf("graph edges must contain only the public obligation: %+v", graph.Edges)
	}
}

func TestRC14DetailOmitsIndirectHiddenEffect(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc14-detail"
	scope, rows := injectionSeed(t, h, chat)
	off := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	prior := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],"memories":[
		{"id":"m1","kind":"event","body":"The ledger changed.","effects":[
		{"about":"n1+%s","slot":"code","value":"HIDDEN EFFECT"},{"about":"n1","slot":"status","value":"filed"}]}]}`, off["entities/0"]))
	viewer, parent := prior["entities/0"], prior["memories/0"]
	hidden, visible := parent+".1", parent+".2"
	current := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":%q,"aspect":"belief","body":"Indirect comparison.","unlike":[%q]},
		{"id":"m2","kind":"fact","body":"The public record.","was":[%q,%q]}],"links":[
		{"id":"l1","from":"m2","to":%q,"rel":"causes","q":"hidden endpoint"},
		{"id":"l2","from":"m2","to":%q,"rel":"causes","q":"public endpoint"}]}`, viewer, hidden, hidden, visible, hidden, visible))
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	viewPath := rc13DetailPath(chat, scope[2], current["memories/0"])
	linkPath := rc13DetailPath(chat, scope[2], current["memories/1"])
	var raw store.MemoryDetail
	rc10HTTPRead(t, handler, viewPath, &raw)
	if !slices.Equal(raw.Memory.Unlike, []string{hidden}) {
		t.Fatalf("fixture needs the hidden effect reference stored: %+v", raw.Memory)
	}
	rc10HTTPRead(t, handler, linkPath, &raw)
	hasEndpoint := func(nodes []store.DetailRelated, endpoint string) bool {
		return slices.ContainsFunc(nodes, func(node store.DetailRelated) bool {
			return node.Link != nil && slices.ContainsFunc(node.Endpoints, func(end store.DetailEndpoint) bool { return end.ID == endpoint })
		})
	}
	if !hasEndpoint(raw.Related, hidden) || !hasEndpoint(raw.Related, visible) || !slices.Equal(raw.Memory.Was, []string{hidden, visible}) {
		t.Fatalf("fixture needs both links: %+v", raw.Related)
	}
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	if !role.Allows(hidden) || role.AllowsAwarenessTarget(hidden) || !role.AllowsAwarenessTarget(visible) {
		t.Fatal("fixture needs a coordinate readable until the effect visibility check")
	}
	if got := rc2AuditGET(t, handler, viewPath, 200); !strings.Contains(got, `"spoiler_masked":true`) || strings.Contains(got, "Indirect comparison.") {
		t.Errorf("detail exposed a view with a hidden effect reference: %s", got)
	}
	var detail store.MemoryDetail
	rc10HTTPRead(t, handler, linkPath, &detail)
	if hasEndpoint(detail.Related, hidden) || !hasEndpoint(detail.Related, visible) || !slices.Equal(detail.Memory.Was, []string{visible}) {
		t.Errorf("detail must retain the public link and history while omitting the hidden effect: was=%v related=%+v", detail.Memory.Was, detail.Related)
	}
}

func TestRC14CompareAndMergePreviewUseSavedRoles(t *testing.T) {
	h := hudFixture(t, "", 0)
	const left, right, raven = "rc14-left", "rc14-right", "Raven Vale"
	rows := []string{
		memRow(0, "user", "u1", "", "Public first input"), memRow(1, "char", "a1", "g", "Public first response"),
		memRow(2, "user", "u2", "", "Hidden job input"), memRow(3, "char", "a2", "g", "Hidden job response"),
		memRow(4, "user", "u3", "", "Public second input"), memRow(5, "char", "a3", "g", "Public second response"),
		memRow(6, "user", "u4", "", "Hidden text input"), memRow(7, "char", "a4", "g", strings.Repeat("x", 501)+" "+raven),
		memRow(8, "user", "u5", "", raven+" made another entry"),
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(1, "beforeRequest", left, rows...)}); err != nil {
		t.Fatal(err)
	}
	var scope []memory.ScopedTurn
	if err := h.pipe.WithSession("chat:"+left, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
		t.Fatal(err)
	}
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Viewer","type":"person"},
		{"id":"n2","name":"Scout","type":"person"}],"memories":[{"id":"m1","kind":"fact","body":"Public first memory"}]}`)
	viewer, scout := first["entities/0"], first["entities/1"]
	private := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":%q,"type":"person","hide_from":[%q]}],
		"memories":[{"id":"m1","kind":"event","body":"Hidden memory body","hide_from":[%q],"roles":{"actor":[%q]}}]}`, raven, viewer, viewer, scout))
	second := injectionSave(t, h.db, scope[2].Source, `{"memories":[{"id":"m1","kind":"event","body":"Public second memory"}]}`)
	other, _ := injectionSeed(t, h, right)
	rightIDs := injectionSave(t, h.db, other[0].Source, `{"entities":[{"id":"n1","name":"Right Viewer","type":"person"},
		{"id":"n2","name":"Right Guard","type":"person"}],"memories":[
		{"id":"m1","kind":"fact","body":"Right known secret","hide_from":["n2"],"knows":[{"who":"n1"}]}]}`)
	rc2AuditRole(t, h, left, viewer)
	rc2AuditRole(t, h, right, rightIDs["entities/0"])
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/chats/compare?left_chat_id=" + left + "&right_chat_id=" + right + "&left_limit=1"
	read := func(path string) (store.ChatComparison, store.ChatComparison) {
		t.Helper()
		raw := rc2AuditGET(t, handler, path, 200)
		for _, concealed := range []string{raven, "Hidden memory body", "Hidden job input", "Hidden job response", "Hidden text input"} {
			if strings.Contains(raw, concealed) {
				t.Errorf("compare exposed %q: %s", concealed, raw)
			}
		}
		var out struct{ Left, Right store.ChatComparison }
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out.Left, out.Right
	}
	l, r := read(path)
	wantCounts := map[string]int{"fact": 1, "event": 1, "view": 0, "total": 2}
	if l.Names != 2 || !maps.Equal(l.Memories, wantCounts) || len(l.Originals) != 1 || l.Originals[0]["input"] != "Public first input" ||
		len(l.MemoryPreview) != 1 || l.MemoryPreview[0]["id"] != first["memories/0"] || l.NextTurn == nil || l.NextMemory == nil {
		t.Fatalf("first page missed visible rows, counts, or cursors: %+v", l)
	}
	if r.Names != 2 || r.Memories["total"] != 1 || len(r.MemoryPreview) != 1 ||
		r.MemoryPreview[0]["id"] != rightIDs["memories/0"] || r.MemoryPreview[0]["secret"] != true {
		t.Errorf("right comparison must use the right chat's role: %+v", r)
	}
	l, _ = read(fmt.Sprintf("%s&left_turn_after=%d&left_memory_after=%d", path, *l.NextTurn, *l.NextMemory))
	if l.Names != 2 || !maps.Equal(l.Memories, wantCounts) || len(l.Originals) != 1 || l.Originals[0]["input"] != "Public second input" ||
		len(l.MemoryPreview) != 1 || l.MemoryPreview[0]["id"] != second["memories/0"] || l.NextTurn != nil || l.NextMemory != nil {
		t.Errorf("second page must step over concealed rows without yielding extra cursors: %+v", l)
	}
	mergePath := "/v2/names/merge/preview"
	for _, pair := range [][2]string{{viewer, private["entities/0"]}, {private["entities/0"], viewer}} {
		res := rc14Post(t, handler, mergePath, fmt.Sprintf(`{"chat_id":%q,"keep":%q,"merge":%q}`, left, pair[0], pair[1]), 404)
		if !strings.Contains(res, "name_not_found") {
			t.Errorf("hidden name must behave as missing: %s", res)
		}
	}
	raw := rc14Post(t, handler, mergePath, fmt.Sprintf(`{"chat_id":%q,"keep":%q,"merge":%q}`, left, viewer, scout), 200)
	var merge store.NameMergePreview
	if err := json.Unmarshal([]byte(raw), &merge); err != nil {
		t.Fatal(err)
	}
	if n := merge.Counts["memories"].Count; n == nil || *n != 0 {
		t.Errorf("merge preview counted a role-hidden memory referencing Scout: %s", raw)
	}
}

func TestRC14ProjectedParentProtectionAcrossEndpoints(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, body = "rc14-secret-projection", "The ledger changed."
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"}],"memories":[
		{"id":"m1","kind":"event","body":"The ledger changed.","effects":[
		{"about":"n2","slot":"code","value":"PRIVATE43"},{"about":"n1","slot":"status","value":"filed"}]}]}`)
	id, viewer, guard := first["memories/0"], first["entities/0"], first["entities/1"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, id+".1", guard))
	injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"direct","extent":"whole"}]}]}`, id, viewer))
	ids := []string{id}
	memories, err := h.db.InjectedMemories("chat:"+chat, ids, scope, map[string]bool{id: true})
	if err != nil || len(memories) != 1 {
		t.Fatalf("trace fixture: %+v (%v)", memories, err)
	}
	// This recorded line renders only the parent body, with no effect text.
	memories[0].Effects, memories[0].EffectRefs = nil, nil
	block := "- " + body
	summary := store.DeliverySummary{IDs: ids, SecretIDs: ids, Memories: memories, LineMap: []store.DeliveryLineEntry{rc2AuditLine(0, id, block, true)}}
	deliveryID, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(), summary, block, []store.TraceRow{{ID: id, Secret: true, Result: "taken"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetAwarenessViewsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	query := "?chat_id=" + chat
	diffPath := fmt.Sprintf("/v2/awareness/turn-diff%s&turn_id=%d", query, scope[2].OwnSource().Turn)
	characterPath := "/v2/awareness/character" + query + "&person_ref=" + viewer
	var diff store.TurnAwarenessDiff
	var character struct {
		Known   []store.CharacterSecret `json:"known_secrets"`
		Unknown []store.CharacterSecret `json:"unknown_secrets"`
	}
	rc10HTTPRead(t, handler, diffPath, &diff)
	rc10HTTPRead(t, handler, characterPath, &character)
	if !slices.ContainsFunc(diff.Items, func(item store.TurnAwarenessItem) bool { return item.TargetID == id && item.PersonRef == viewer }) ||
		!slices.ContainsFunc(character.Known, func(item store.CharacterSecret) bool { return item.TargetID == id }) {
		t.Fatalf("fixture needs an unprojected protected parent in both responses: %+v %+v", diff.Items, character)
	}
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	if !role.Allows(id) || role.AllowsAwarenessTarget(id+".1") {
		t.Fatal("fixture needs a known parent with a hidden sibling effect")
	}
	rc10HTTPRead(t, handler, diffPath, &diff)
	rc10HTTPRead(t, handler, characterPath, &character)
	if slices.ContainsFunc(diff.Items, func(item store.TurnAwarenessItem) bool { return item.TargetID == id }) ||
		slices.ContainsFunc(slices.Concat(character.Known, character.Unknown), func(item store.CharacterSecret) bool { return item.TargetID == id }) {
		t.Errorf("awareness classified the projected parent as protected: %+v %+v", diff.Items, character)
	}
	var detail store.MemoryDetail
	rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[0], id), &detail)
	if detail.Secret || rc10ListedMemory(t, handler, chat, id).Secret || rc12GraphMemory(t, handler, chat, id).Protected {
		t.Error("list, detail and graph must agree on the projected public parent")
	}
	var response struct{ Delivery store.DeliveryTrace }
	rc10HTTPRead(t, handler, fmt.Sprintf("/v2/memories/trace%s&delivery_id=%d", query, deliveryID), &response)
	trace := response.Delivery
	if len(trace.Trace) != 1 || trace.Trace[0].ID != id || trace.Trace[0].Secret || len(trace.Summary.SecretIDs) != 0 ||
		len(trace.Summary.Memories) != 1 || trace.Summary.Memories[0].Secret ||
		trace.Block != block || len(trace.Summary.LineMap) != 1 || trace.Summary.LineMap[0].Secret ||
		trace.Summary.SecretChars != 0 || trace.Summary.Chars != utf8.RuneCountInString(block) {
		t.Errorf("trace did not project the parent as public throughout: %+v", trace)
	}
}

func TestRC14AwarenessRedactsConcealedUnlikeTarget(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, preview = "rc14-unlike-awareness", "A comparison was recorded."
	scope, _ := injectionSeed(t, h, chat)
	prior := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Witness","type":"person"},
		{"id":"n3","name":"Guard","type":"person"}],"memories":[
		{"id":"m1","kind":"fact","body":"A concealed result.","hide_from":["n1"]}]}`)
	viewer, guard, hidden := prior["entities/0"], prior["entities/2"], prior["memories/0"]
	view := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":%q,"aspect":"belief","body":%q,"hide_from":[%q],"unlike":[%q]}]}`,
		viewer, preview, guard, hidden))["memories/0"]
	turnID := scope[2].OwnSource().Turn
	injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"ref":%q,"knows":[{"who":%q,"via":"direct","extent":"whole"}]}]}`, view, viewer))
	if err := h.db.SetAwarenessViewsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	characterPath := "/v2/awareness/character?chat_id=" + chat + "&person_ref=" + viewer + "&include_secret=1"
	diffPath := fmt.Sprintf("/v2/awareness/turn-diff?chat_id=%s&turn_id=%d", chat, turnID)
	read := func() (store.CharacterSecret, store.TurnAwarenessItem) {
		t.Helper()
		var character struct {
			Known []store.CharacterSecret `json:"known_secrets"`
		}
		var diff store.TurnAwarenessDiff
		rc10HTTPRead(t, handler, characterPath, &character)
		rawDiff := rc2AuditGET(t, handler, diffPath, 200)
		if err := json.Unmarshal([]byte(rawDiff), &diff); err != nil {
			t.Fatalf("decode turn diff: %v", err)
		}
		if strings.Contains(rawDiff, preview) {
			t.Errorf("turn diff disclosed the view preview: %s", rawDiff)
		}
		if len(character.Known) != 1 || character.Known[0].TargetKind != "view" || character.Known[0].State != "confirmed" ||
			len(diff.Items) != 1 || diff.Items[0].TargetKind != "view" || diff.Items[0].PersonRef != viewer || diff.Items[0].AfterState != "confirmed" {
			t.Fatalf("expected the viewer's knowledge of the view in both responses: %+v %+v", character.Known, diff.Items)
		}
		return character.Known[0], diff.Items[0]
	}
	character, advance := read()
	if character.TargetID != view || character.Locator == nil || character.Preview != preview ||
		advance.TargetID != view || advance.Locator == (store.DetailLocator{}) {
		t.Fatalf("unrestricted responses must show the view metadata: %+v %+v", character, advance)
	}
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	if !role.AllowsAwarenessTarget(view) {
		t.Fatal("fixture needs an accessible view coordinate with a concealed comparison")
	}
	character, advance = read()
	if character.TargetID != "" || character.Locator != nil || character.Preview != "" {
		t.Errorf("character disclosed the view metadata: %+v", character)
	}
	if advance.TargetID != "" || advance.Locator != (store.DetailLocator{}) {
		t.Errorf("turn diff disclosed the view metadata: %+v", advance)
	}
}

func TestRC14DedupPreviewCountsOnlyVisibleUses(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc14-dedup"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Viewer","type":"person"},
		{"id":"n2","name":"Mina","type":"person"},{"id":"n3","name":"mina","type":"person"}],"memories":[
		{"id":"m1","kind":"fact","about":"n2","body":"Public Mina memory."},
		{"id":"m2","kind":"fact","about":"n2","body":"Concealed Mina memory.","hide_from":["n1"]},
		{"id":"m3","kind":"fact","about":"n3","body":"Public lowercase memory."}]}`)
	handler := rc2AuditHandler(h, h.st)
	read := func() map[string]int {
		t.Helper()
		raw := rc14Post(t, handler, "/v2/names/dedup/preview", fmt.Sprintf(`{"chat_id":%q}`, chat), 200)
		var out store.DedupPreview
		if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out.CaseCandidates) != 1 {
			t.Fatalf("expected one case group: %s (%v)", raw, err)
		}
		counts := map[string]int{}
		for _, item := range out.CaseCandidates[0].Items {
			counts[item.Name] = item.Memories
		}
		return counts
	}
	if got := read(); !maps.Equal(got, map[string]int{"Mina": 2, "mina": 1}) {
		t.Fatalf("fixture should count both Mina usages without a role: %+v", got)
	}
	rc2AuditRole(t, h, chat, first["entities/0"])
	if got := read(); !maps.Equal(got, map[string]int{"Mina": 1, "mina": 1}) {
		t.Errorf("dedup must exclude the hidden Mina usage: %+v", got)
	}
}

func rc14Post(t *testing.T, handler http.Handler, path, body string, status int) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set(observe.TokenHeader, "rc2-audit")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s: got %d, want %d: %s", path, w.Code, status, w.Body)
	}
	return w.Body.String()
}
