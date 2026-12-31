package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC12OffTurnCompositeEffectHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc12-off-turn-composite"
	scope, rows := injectionSeed(t, h, chat)
	off := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	prior := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[
		{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A ledger entry was made.",
		"effects":[{"about":"n1+%s","slot":"code","value":"PRIVATE43"}]}]}`, off["entities/0"]))
	viewer, priorID := prior["entities/0"], prior["memories/0"]
	current := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"The code changed.",
		"effects":[{"about":%q,"slot":"code","before":"PRIVATE43","delta":"from PRIVATE43","value":"PUBLIC44"}]}]}`, viewer))
	currentID := current["memories/0"]
	path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[2].OwnSource().Turn, currentID)
	handler := rc2AuditHandler(h, h.st)
	rc2AuditRole(t, h, chat, viewer)
	if m := rc10ListedMemory(t, handler, chat, currentID); len(m.Effects) != 1 || m.Effects[0].Before != "PRIVATE43" || m.Effects[0].Delta != "from PRIVATE43" || len(m.Effects[0].Was) != 0 {
		t.Fatalf("fixture needs repeated history without a was edge: %+v", m.Effects)
	}
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}

	t.Run("prior history", func(t *testing.T) {
		m := rc10ListedMemory(t, handler, chat, currentID)
		var detail store.MemoryDetail
		rc10HTTPRead(t, handler, path, &detail)
		for _, got := range [][]memory.Effect{m.Effects, detail.Memory.Effects} {
			if len(got) != 1 || got[0].Value != "PUBLIC44" || got[0].Before != "" || got[0].Delta != "" {
				t.Errorf("expected the current value without concealed history: %+v", got)
			}
		}
	})
	t.Run("name count and graph participants", func(t *testing.T) {
		var names struct{ Names []store.ListedName }
		rc10HTTPRead(t, handler, "/v2/names?chat_id="+chat, &names)
		if i := slices.IndexFunc(names.Names, func(n store.ListedName) bool { return n.ID == viewer }); i < 0 || names.Names[i].Memories != 1 {
			t.Errorf("expected one name use from the current effect: %+v", names.Names)
		}
		record := rc12GraphMemory(t, handler, chat, priorID)
		if len(record.Participants) != 0 || len(record.EntityRefs) != 0 {
			t.Errorf("hidden composite must contribute no participants: %+v", record)
		}
	})
}

func TestRC12ConcealedMemoryFieldsHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc12-concealed-fields"
	scope, _ := injectionSeed(t, h, chat)
	saved := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Raven Vale","type":"person","hide_from":["n2"]}],
		"memories":[
		{"id":"m1","kind":"event","body":"A ledger was delivered.","roles":{"actor":["n3"]},"knows":[{"who":"n1"}]},
		{"id":"m2","kind":"event","body":"The meeting began.","setting":"Raven Vale's office","knows":[{"who":"n1"}]},
		{"id":"m3","kind":"fact","body":"The ledger may be retrieved.","terms":"Ask Raven Vale first.","knows":[{"who":"n1"}]},
		{"id":"m4","kind":"event","body":"The door opened."}]}`)
	viewer, raven := saved["entities/0"], saved["entities/2"]
	handler := rc2AuditHandler(h, h.st)
	rc2AuditRole(t, h, chat, viewer)
	snapshot, err := h.db.ReadAwareness(t.Context(), "chat:"+chat)
	if err != nil {
		t.Fatal(err)
	}
	role := store.NewSpoilerRole(snapshot.Evaluator, []string{viewer})
	if role.Allows(raven) {
		t.Fatal("fixture viewer must lack access to the concealed name")
	}
	var list struct{ Memories []store.ListedMemory }
	rc10HTTPRead(t, handler, "/v2/memories?chat_id="+chat, &list)
	if len(list.Memories) != 1 || list.Memories[0].ID != saved["memories/3"] {
		t.Errorf("list must keep only the record with public fields: %+v", list.Memories)
	}
	for _, key := range []string{"memories/0", "memories/1", "memories/2"} {
		id := saved[key]
		if !role.Allows(id) {
			t.Fatalf("fixture needs knowledge of the parent %s without knowledge of its fields", id)
		}
		path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[0].OwnSource().Turn, id)
		if raw := rc2AuditGET(t, handler, path, 200); !strings.Contains(raw, `"spoiler_masked":true`) || strings.Contains(raw, "Raven Vale") {
			t.Errorf("detail must mask %s for its concealed field: %s", id, raw)
		}
	}
}

func TestRC12RelatedMemorySecretHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc12-related-secret"
	scope, _ := injectionSeed(t, h, chat)
	saved := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Raven Vale","type":"person","hide_from":["n2"]}],
		"memories":[{"id":"m1","kind":"event","body":"A ledger changed.","knows":[{"who":"n1"}],
		"effects":[{"about":"n3","slot":"code","value":"PRIVATE43"},{"about":"n1","slot":"status","value":"PUBLIC44"}]}]}`)
	id := saved["memories/0"]
	later := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"The ledger was checked.","was":%q,"knows":[{"who":%q}]}]}`, id, saved["entities/0"]))
	injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, id+".1", saved["entities/1"]))
	handler := rc2AuditHandler(h, h.st)
	path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[1].OwnSource().Turn, later["memories/0"])
	var detail store.MemoryDetail
	rc10HTTPRead(t, handler, path, &detail)
	if !slices.ContainsFunc(detail.Related, func(n store.DetailRelated) bool { return n.ID == id && n.Memory != nil && n.Secret }) {
		t.Fatalf("fixture needs the unfiltered secret related memory: %+v", detail.Related)
	}
	rc2AuditRole(t, h, chat, saved["entities/0"])
	detail = store.MemoryDetail{}
	rc10HTTPRead(t, handler, path, &detail)
	if !slices.ContainsFunc(detail.Related, func(n store.DetailRelated) bool {
		return n.ID == id && n.Memory != nil && !n.Secret && len(n.Memory.Effects) == 1 && n.Memory.Effects[0].Value == "PUBLIC44"
	}) {
		t.Fatalf("related memory must keep only the public effect with secret=false: %+v", detail.Related)
	}
}

func rc12GraphMemory(t *testing.T, handler http.Handler, chat, id string) graphRecord {
	t.Helper()
	var graph struct{ Records []graphRecord }
	rc10HTTPRead(t, handler, "/v2/memories/graph?chat_id="+chat, &graph)
	for _, record := range graph.Records {
		if record.ID == id {
			return record
		}
	}
	t.Fatalf("graph missing memory %s: %+v", id, graph.Records)
	return graphRecord{}
}

func rc12AssertPublicMemoryViews(t *testing.T, handler http.Handler, chat, id, detailPath string) {
	t.Helper()
	if m := rc10ListedMemory(t, handler, chat, id); m.Secret {
		t.Errorf("list reports hidden effect protection: %+v", m)
	}
	if record := rc12GraphMemory(t, handler, chat, id); record.Protected || len(record.Boundaries) != 0 {
		t.Errorf("graph reports hidden effect protection: %+v", record)
	}
	var detail struct {
		Secret *bool `json:"secret"`
	}
	rc10HTTPRead(t, handler, detailPath, &detail)
	if detail.Secret == nil {
		t.Error("detail omitted the secret flag")
	} else if *detail.Secret {
		t.Error("detail reports hidden effect protection")
	}
}
