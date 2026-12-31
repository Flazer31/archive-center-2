package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/store"
)

func TestWave3RC9InheritedEffectTraceAndPropRows(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc9-inherited-effect"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Player","type":"person"},{"id":"n2","name":"Guard","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"Player picked up the key.","hide_from":["n2"],
		"knows":[{"who":"n1","via":"direct","extent":"whole"}],
		"effects":[{"about":"n1","slot":"item","value":"key"}]}]}`)
	id, player := first["memories/0"], first["entities/0"]
	ids := []string{id}
	memories, err := h.db.InjectedMemories("chat:"+chat, ids, scope, map[string]bool{id: true})
	if err != nil || len(memories) != 1 || len(memories[0].Effects) != 1 {
		t.Fatalf("trace fixture: %+v (%v)", memories, err)
	}
	effect := id + ".1"
	block := "- Player picked up the key. [item: key]"
	sum := store.DeliverySummary{IDs: ids, SecretIDs: ids, Memories: memories,
		LineMap: []store.DeliveryLineEntry{rc2AuditLine(0, id, block, true)}}
	sum.LineMap[0].MemoryIDs = append(sum.LineMap[0].MemoryIDs, effect)
	deliveryID, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(), sum, block,
		[]store.TraceRow{{ID: id, Result: "taken", Secret: true}})
	if err != nil {
		t.Fatal(err)
	}
	rc2AuditRole(t, h, chat, player)
	handler := rc2AuditHandler(h, h.st)
	tracePath := fmt.Sprintf("/v2/memories/trace?chat_id=%s&delivery_id=%d", chat, deliveryID)
	if raw := rc2AuditGET(t, handler, tracePath, 200); !strings.Contains(raw, block) {
		t.Fatalf("player's line was masked: %s", raw)
	}
	snapshot, err := h.db.ReadAwareness(t.Context(), "chat:"+chat)
	if err != nil {
		t.Fatal(err)
	}
	role := store.NewSpoilerRole(snapshot.Evaluator, []string{player})
	if err := h.db.SetPropsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	rows, err := h.db.PropTurnRows(t.Context(), "chat:"+chat, scope[0].OwnSource().Turn, true, role)
	if err != nil || len(rows) == 0 {
		t.Fatalf("player's turn rows: %+v (%v)", rows, err)
	}
}

func TestWave3RC9ConcealedEffectMetadata(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc9-concealed-effect-metadata"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Keeper","type":"person"},{"id":"n4","name":"Scout","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"The ledger changed.","knows":[{"who":"n1"}],
		"effects":[{"about":"n3","slot":"code","value":"AX17"},{"about":"n4","slot":"status","value":"read"}]}]}`)
	id, viewer, keeper, scout := first["memories/0"], first["entities/0"], first["entities/2"], first["entities/3"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`,
		id+".1", first["entities/1"]))
	handler := rc2AuditHandler(h, h.st)
	query := "?chat_id=" + chat
	detail := fmt.Sprintf("/v2/memories/detail%s&turn_id=%d&id=%s", query, scope[0].OwnSource().Turn, id)
	get := func(path string, target any) {
		t.Helper()
		raw := rc2AuditGET(t, handler, path, 200)
		if err := json.Unmarshal([]byte(raw), target); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	check := func(keeperVisible bool) {
		t.Helper()
		var names struct{ Names []store.ListedName }
		get("/v2/names"+query, &names)
		for _, ref := range []string{keeper, scout} {
			i := slices.IndexFunc(names.Names, func(n store.ListedName) bool { return n.ID == ref })
			want := 1
			if ref == keeper && !keeperVisible {
				want = 0
			}
			if i < 0 || names.Names[i].Memories != want {
				t.Fatalf("name %s count want %d: %+v", ref, want, names.Names)
			}
		}
		var graph struct{ Records []graphRecord }
		get("/v2/memories/graph"+query, &graph)
		i := slices.IndexFunc(graph.Records, func(record graphRecord) bool { return record.ID == id })
		if i < 0 || !slices.Contains(graph.Records[i].Participants, scout) ||
			slices.Contains(graph.Records[i].Participants, keeper) != keeperVisible {
			t.Fatalf("graph participants: %+v", graph.Records)
		}
		var page store.MemoryDetail
		get(detail, &page)
		_, hasKeeper := page.Labels[keeper]
		if hasKeeper != keeperVisible || page.Labels[scout] != "Scout" {
			t.Fatalf("projected detail labels: %+v", page.Labels)
		}
	}
	check(true)
	rc2AuditRole(t, h, chat, viewer)
	check(false)
}
