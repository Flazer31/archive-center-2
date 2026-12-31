package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func rc10HTTPRead(t *testing.T, handler http.Handler, path string, out any) {
	t.Helper()
	raw := rc2AuditGET(t, handler, path, 200)
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func rc10ListedMemory(t *testing.T, handler http.Handler, chat, id string) store.ListedMemory {
	t.Helper()
	var result struct{ Memories []store.ListedMemory }
	rc10HTTPRead(t, handler, "/v2/memories?chat_id="+chat, &result)
	for _, m := range result.Memories {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("memory %s missing from list: %+v", id, result.Memories)
	return store.ListedMemory{}
}

func TestRC10F5ConcealedEffectAwarenessMetadataHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc10-effect-audience"
	scope, _ := injectionSeed(t, h, chat)
	saved := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Scout","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"The ledger changed.","about":"n3","knows":[{"who":"n1"}],
		"effects":[{"about":"n3","slot":"code","value":"AX17"},{"about":"n3","slot":"status","value":"read"}]}]}`)
	id, viewer, guard := saved["memories/0"], saved["entities/0"], saved["entities/1"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, id+".1", guard))
	if err := h.db.SetAwarenessViewsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	check := func(wantBoundary bool) {
		t.Helper()
		listed := rc10ListedMemory(t, handler, chat, id)
		hasBoundary := slices.ContainsFunc(listed.Aware, func(a store.ListedAwareness) bool {
			return a.Kind == "hide_from" && a.Who == "Guard"
		})
		if hasBoundary != wantBoundary {
			t.Fatalf("list awareness: %+v", listed.Aware)
		}
		var graph struct {
			Records []graphRecord
			Edges   []graphEdge
		}
		rc10HTTPRead(t, handler, "/v2/memories/graph?chat_id="+chat, &graph)
		i := slices.IndexFunc(graph.Records, func(m graphRecord) bool { return m.ID == id })
		if i < 0 {
			t.Fatalf("missing graph parent %s: %+v", id, graph.Records)
		}
		row := graph.Records[i]
		hasEdge := slices.ContainsFunc(graph.Edges, func(e graphEdge) bool { return slices.Contains(e.Concealment, id) })
		if slices.Contains(row.HiddenFrom, guard) != wantBoundary || hasEdge != wantBoundary ||
			(row.PersonAwareness[guard] == "concealed") != wantBoundary || (len(row.Boundaries) != 0) != wantBoundary {
			t.Fatalf("graph concealment metadata: %+v, concealment edge %t", row, hasEdge)
		}
	}
	check(true)
	rc2AuditRole(t, h, chat, viewer)
	check(false)
}

func TestRC10F6DetailOmitsHiddenEffectPredecessorHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc10-effect-detail"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Predecessor Witness","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":"n3","body":"Predecessor record."}]}`)
	predecessor, label := first["memories/0"], first["entities/2"]
	viewer, guard := first["entities/0"], first["entities/1"]
	second := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"Public ledger update.","knows":[{"who":%q}],
		"effects":[{"about":%q,"slot":"code","value":"new","was":[%q]},{"about":%q,"slot":"status","value":"read"}]}]}`,
		viewer, viewer, predecessor, viewer))
	id := second["memories/0"]
	injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, id+".1", guard))
	handler := rc2AuditHandler(h, h.st)
	path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[1].OwnSource().Turn, id)
	var original store.MemoryDetail
	rc10HTTPRead(t, handler, path, &original)
	if original.Labels[label] != "Predecessor Witness" ||
		!slices.ContainsFunc(original.Related, func(n store.DetailRelated) bool {
			return n.ID == predecessor && n.Field == "effects.1.was.0"
		}) {
		t.Fatalf("fixture missing predecessor or label: %+v", original)
	}
	rc2AuditRole(t, h, chat, viewer)
	visible := false
	for next := path + "&limit=1"; next != ""; {
		var page store.MemoryDetail
		rc10HTTPRead(t, handler, next, &page)
		if _, ok := page.Labels[label]; ok || slices.ContainsFunc(page.Related, func(n store.DetailRelated) bool {
			return n.ID == predecessor || n.ID == id+".1" || strings.HasPrefix(n.Field, "effects.1.")
		}) {
			t.Fatalf("detail leaks the concealed effect's association: %+v", page)
		}
		visible = visible || slices.ContainsFunc(page.Related, func(n store.DetailRelated) bool { return n.ID == id+".2" })
		next = ""
		if page.NextCursor != nil {
			next = path + "&limit=1&cursor=" + url.QueryEscape(*page.NextCursor)
		}
	}
	if !visible {
		t.Fatal("the public sibling effect must remain visible")
	}
}

func TestRC10P2AOffTurnEffectSubjectHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc10-off-turn-subject"
	scope, rows := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	second := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A public balance changed.",
		"effects":[{"about":%q,"slot":"balance","value":"PRIVATE42"},{"about":"n1","slot":"status","value":"PUBLIC43"}]}]}`, first["entities/0"]))
	id := second["memories/0"]
	rc2AuditRole(t, h, chat, second["entities/0"])
	handler := rc2AuditHandler(h, h.st)
	if m := rc10ListedMemory(t, handler, chat, id); len(m.Effects) != 2 || m.Effects[0].About != "Off-turn Witness" {
		t.Fatalf("the effect must initially render its subject: %+v", m.Effects)
	}
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	m := rc10ListedMemory(t, handler, chat, id)
	if len(m.Effects) != 1 || m.Effects[0].Value != "PUBLIC43" {
		t.Fatalf("the off-turn effect must be removed and the public sibling preserved: %+v", m.Effects)
	}
}
