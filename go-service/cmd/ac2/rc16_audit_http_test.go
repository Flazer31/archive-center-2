package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC16DetailRejectedTargetHistoryAndTraceHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc16-target-meta"
	scope, rows := injectionSeed(t, h, chat)
	off := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	prior := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A report was filed.","effects":[
			{"about":"n1+%s","slot":"status","value":"Filed"}]},
		{"id":"m2","kind":"fact","about":"m1.1","body":"The report identifies the missing key."},
		{"id":"m3","kind":"event","body":"A code was recorded.","unlike":["m1.1"],
			"effects":[{"slot":"code","value":"PRIVATE43"}]}]}`, off["entities/0"]))
	viewer, basis, priorEffect := prior["entities/0"], prior["memories/1"], prior["memories/2"]+".1"
	current := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"The code changed.","effects":[
			{"slot":"code","before":"PRIVATE43","delta":"from PRIVATE43","value":"PUBLIC44"}]},
		{"id":"m2","kind":"fact","body":"The public record.","was":[%q]},
		{"id":"m3","kind":"view","owner":%q,"aspect":"belief","body":"The key can be found."}]}`, priorEffect, viewer))
	event, fact, view := current["memories/0"], current["memories/1"], current["memories/2"]
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	role := rc13HTTPRole(t, h, chat, viewer)
	for _, target := range []string{basis, priorEffect} {
		if !role.AllowsAwarenessTarget(target) || role.AllowsTargetMeta(target) {
			t.Fatalf("fixture needs a readable coordinate with rejected detail: %s", target)
		}
	}
	handler := rc2AuditHandler(h, h.st)
	for _, id := range []string{event, fact} {
		var detail store.MemoryDetail
		rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[2], id), &detail)
		if id == event && (len(detail.Memory.Effects) != 1 || detail.Memory.Effects[0].Before != "PRIVATE43") ||
			id == fact && !slices.Equal(detail.Memory.Was, []string{priorEffect}) {
			t.Fatalf("unrestricted detail lacks the history to redact: %+v", detail.Memory)
		}
	}

	// The saved line quotes a basis that never had a separate summary entry.
	memories, err := h.db.InjectedMemories("chat:"+chat, []string{view}, scope, nil)
	if err != nil || len(memories) != 1 {
		t.Fatalf("summary memories: %+v (%v)", memories, err)
	}
	const quoted = `The key can be found, based on "The report identifies the missing key."`
	const control = "The key can be found."
	basisLine := rc2AuditLine(0, view, quoted, false)
	basisLine.MemoryIDs = append(basisLine.MemoryIDs, basis)
	trace, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(),
		store.DeliverySummary{IDs: []string{view}, Memories: memories, LineMap: []store.DeliveryLineEntry{
			basisLine, rc2AuditLine(1, view, control, false),
		}}, quoted+"\n"+control, []store.TraceRow{{ID: view, Result: "taken"}})
	if err != nil {
		t.Fatal(err)
	}
	tracePath := fmt.Sprintf("/v2/memories/trace?chat_id=%s&delivery_id=%d", chat, trace)
	var traceResponse struct{ Delivery store.DeliveryTrace }
	rc10HTTPRead(t, handler, tracePath, &traceResponse)
	if traceResponse.Delivery.Block != quoted+"\n"+control {
		t.Fatalf("quote missing from unrestricted trace: %q", traceResponse.Delivery.Block)
	}
	rc2AuditRole(t, h, chat, viewer)

	t.Run("prior effect values", func(t *testing.T) {
		m := rc10ListedMemory(t, handler, chat, event)
		var detail store.MemoryDetail
		rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[2], event), &detail)
		for _, effects := range [][]memory.Effect{m.Effects, detail.Memory.Effects} {
			if len(effects) != 1 || effects[0].Value != "PUBLIC44" ||
				effects[0].Before != "" || effects[0].Delta != "" {
				t.Errorf("detail-rejected prior value survived projection: %+v", effects)
			}
		}
	})
	t.Run("top-level was", func(t *testing.T) {
		m := rc10ListedMemory(t, handler, chat, fact)
		var detail store.MemoryDetail
		rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[2], fact), &detail)
		if m.Body != "The public record." || detail.Memory.Body != m.Body || len(m.Was) != 0 || len(detail.Memory.Was) != 0 {
			t.Errorf("public fact should survive without concealed history: list=%+v detail=%+v", m, detail.Memory)
		}
	})
	t.Run("trace-only basis", func(t *testing.T) {
		var got struct{ Delivery store.DeliveryTrace }
		rc10HTTPRead(t, handler, tracePath, &got)
		if got.Delivery.Block != control || len(got.Delivery.Summary.LineMap) != 1 ||
			got.Delivery.Summary.LineMap[0].LineIndex != 0 {
			t.Errorf("trace must retain only the independent line: %q, %+v", got.Delivery.Block, got.Delivery.Summary.LineMap)
		}
	})
}

func TestRC16HiddenEffectOwnerPropHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc16-prop-owner"
	scope, rows := injectionSeed(t, h, chat)
	off := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	first := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"The ledger changed.",
			"effects":[{"about":"n1+%s","slot":"code","value":"Hidden"}]}]}`, off["entities/0"]))
	owner, viewer := first["memories/0"]+".1", first["entities/0"]
	injectionSave(t, h.db, scope[2].Source, `{"memories":[{"id":"m1","kind":"fact","body":"A public source."}]}`)
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	role := rc13HTTPRole(t, h, chat, viewer)
	if !role.Allows(owner) || role.AllowsTargetMeta(owner) {
		t.Fatal("fixture needs an owner readable by coordinate alone")
	}
	prop := rc16ArchiveAssistant(t, h, chat, scope[2].OwnSource().Turn, store.Prop{Title: "Archived report", OwnerRef: owner})
	handler := rc2AuditHandler(h, h.st)
	listPath := "/v2/props?chat_id=" + chat + "&include_secret=1"
	openPath := fmt.Sprintf("/v2/props/open?chat_id=%s&include_secret=1&id=%d", chat, prop.ID)
	var unrestricted struct{ Total int }
	rc10HTTPRead(t, handler, listPath, &unrestricted)
	if unrestricted.Total != 1 {
		t.Fatalf("unrestricted archive count: %d", unrestricted.Total)
	}
	rc2AuditGET(t, handler, openPath, 200)
	rc2AuditRole(t, h, chat, viewer)
	var restricted struct{ Total int }
	rc10HTTPRead(t, handler, listPath, &restricted)
	if restricted.Total != 0 {
		t.Errorf("hidden effect owner survived in archive list: %+v", restricted)
	}
	rc2AuditGET(t, handler, openPath, 403)
}

func TestRC16CompareSecretArchiveHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc16-compare-archive"
	scope, rows := injectionSeed(t, h, chat)
	rows[3] = memRow(3, "char", chat+"-a1", "g", "PRIVATE43")
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	if err := h.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
		t.Fatal(err)
	}
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","body":"A public record."}]}`)
	injectionSave(t, h.db, scope[1].Source, `{"memories":[{"id":"m1","kind":"fact","body":"Public notes were filed."}]}`)
	protectedTurn := scope[1].OwnSource().Turn
	prop := rc16ArchiveAssistant(t, h, chat, protectedTurn, store.Prop{Title: "Secret span", Secret: true})
	if !prop.Secret || prop.MemoryID != "" {
		t.Fatalf("expected an explicitly secret span without a memory: %+v", prop)
	}
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/chats/compare?left_chat_id=" + chat + "&right_chat_id=" + chat
	type comparison struct{ Left, Right store.ChatComparison }
	var unrestricted comparison
	rc10HTTPRead(t, handler, path, &unrestricted)
	if !slices.ContainsFunc(unrestricted.Left.Originals, func(o map[string]any) bool { return o["response"] == "PRIVATE43" }) {
		t.Fatalf("expected the archived response in unrestricted originals: %+v", unrestricted.Left.Originals)
	}
	rc2AuditRole(t, h, chat, first["entities/0"])
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("props_enabled=%t", enabled), func(t *testing.T) {
			rc14Post(t, handler, "/v2/props/settings", fmt.Sprintf(`{"enabled":%t}`, enabled), 200)
			var got comparison
			rc10HTTPRead(t, handler, path, &got)
			for _, side := range []store.ChatComparison{got.Left, got.Right} {
				if len(side.Originals) != 1 || side.Originals[0]["turn_id"] != float64(scope[0].OwnSource().Turn) {
					t.Errorf("expected only the ordinary processed turn: %+v", side.Originals)
				}
			}
		})
	}
}

func rc16ArchiveAssistant(t *testing.T, h *hud, chat string, turnID int, p store.Prop) store.Prop {
	t.Helper()
	if err := h.db.SetPropsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	rows, err := h.db.PropTurnRows(t.Context(), "chat:"+chat, turnID, true)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(row store.PropTurnRow) bool { return row.RowRole == "assistant" })
	if i < 0 {
		t.Fatalf("no assistant source for turn %d: %+v", turnID, rows)
	}
	row := rows[i]
	p.Locator = store.SourceLocator{ChatID: row.ChatID, TurnID: row.TurnID, Turn: row.Turn, JobID: row.JobID,
		SourceSession: row.SourceSession, SourceTurn: row.SourceTurn, SourceKey: row.SourceKey,
		RowRole: row.RowRole, RowKey: row.RowKey, SpanUnit: "rune", Start: 0, End: 1}
	prop, status, err := h.db.CreateProp(t.Context(), "chat:"+chat, p)
	if err != nil || status != store.SourceAvailable {
		t.Fatalf("create archive: %s (%v)", status, err)
	}
	return prop
}
