package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC15DetailAndGraphConcealLinkEndpoints(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc15-link-meta"
	scope, rows := injectionSeed(t, h, chat)
	off := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	prior := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[
		{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A document was filed.","effects":[
		{"about":"n1+%s","slot":"code","value":"Hidden effect"},
		{"about":"n1","slot":"status","value":"filed"}]}]}`, off["entities/0"]))
	viewer, priorID := prior["entities/0"], prior["memories/0"]
	hidden, visible := priorID+".1", priorID+".2"
	current := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","body":"The public record.","was":[%q,%q]},
		{"id":"m2","kind":"view","owner":%q,"aspect":"belief","body":"A masked view.","unlike":[%q]},
		{"id":"m3","kind":"event","body":"A masked effect parent.","unlike":[%q],
		"effects":[{"slot":"status","value":"resolved"}]}],"links":[
		{"id":"l1","from":"m1","to":"m2","rel":"causes","q":"private bare link"},
		{"id":"l2","from":"m1","to":"m3.1","rel":"causes","q":"private dotted link"},
		{"id":"l3","from":"m1","to":%q,"rel":"causes","q":"public effect link"}]}`, hidden, visible, viewer, hidden, hidden, visible))
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	public, view, parent := current["memories/0"], current["memories/1"], current["memories/2"]
	detailPath := rc13DetailPath(chat, scope[2], public)
	var raw store.MemoryDetail
	rc10HTTPRead(t, handler, detailPath, &raw)
	for _, target := range []string{view, parent + ".1", visible} {
		if !slices.ContainsFunc(raw.Related, func(node store.DetailRelated) bool {
			return node.Link != nil && slices.ContainsFunc(node.Endpoints, func(end store.DetailEndpoint) bool {
				return end.ID == target && end.Locator != nil
			})
		}) {
			t.Fatalf("unrestricted detail needs link and locator for %s: %+v", target, raw.Related)
		}
	}
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	for _, target := range []string{view, parent + ".1"} {
		if !role.AllowsAwarenessTarget(target) || role.AllowsTargetMeta(target) {
			t.Fatalf("fixture needs coordinate access without detail access for %s", target)
		}
	}
	for _, path := range []string{detailPath, "/v2/memories/graph?chat_id=" + chat} {
		raw := rc2AuditGET(t, handler, path, 200)
		for _, private := range []string{strconv.Quote(view), strconv.Quote(parent), strconv.Quote(parent + ".1"), "private bare link", "private dotted link", "A masked view.", "A masked effect parent."} {
			if strings.Contains(raw, private) {
				t.Errorf("%s exposed %s: %s", path, private, raw)
			}
		}
		if !strings.Contains(raw, strconv.Quote(public)) {
			t.Errorf("%s omitted the public record: %s", path, raw)
		}
	}
	var projected store.MemoryDetail
	rc10HTTPRead(t, handler, detailPath, &projected)
	var links []string
	for _, node := range projected.Related {
		if node.Link != nil {
			links = append(links, node.Link.Q)
		}
	}
	if !slices.Equal(links, []string{"public effect link"}) {
		t.Errorf("detail should retain only the public link: %v", links)
	}
}

func TestRC15DetailCompactsWasFields(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc15-was-fields"
	scope, rows := injectionSeed(t, h, chat)
	off := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	prior := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[
		{"id":"n1","name":"Viewer","type":"person"}],"memories":[
		{"id":"m1","kind":"event","body":"A document was filed.",
		"effects":[{"about":"n1+%s","slot":"code","value":"Hidden effect"},{"slot":"status","value":"filed"}]}]}`, off["entities/0"]))
	parent, viewer := prior["memories/0"], prior["entities/0"]
	hidden, visible := parent+".1", parent+".2"
	id := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":"The public record.",
		"was":[%q,%q]}]}`, hidden, visible))["memories/0"]
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	path := rc13DetailPath(chat, scope[2], id)
	read := func(want []string, field string) {
		t.Helper()
		var detail store.MemoryDetail
		rc10HTTPRead(t, handler, path, &detail)
		if !slices.Equal(detail.Memory.Was, want) || !slices.ContainsFunc(detail.Related, func(node store.DetailRelated) bool {
			return node.ID == visible && node.Field == field
		}) {
			t.Fatalf("want history %v and field %s: %+v", want, field, detail)
		}
	}
	read([]string{hidden, visible}, "was.1")
	rc2AuditRole(t, h, chat, viewer)
	read([]string{visible}, "was.0")
}

func TestRC15GraphConcealedAliasKeepsObligationOpen(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc15-graph-alias"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Scout","type":"person"},
		{"id":"n3","name":"Courier","type":"person","same_as":"n2","how":"alias","hide_from":["n1"]}],
		"memories":[{"id":"m1","kind":"fact","mode":"의무","about":"n2","body":"The key must be returned."}]}`)
	obligation := first["memories/0"]
	second := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":%q,"body":"The other key was left at the gate.","was":[%q]}]}`, first["entities/2"], obligation))
	replacement := second["memories/0"]
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/memories/graph?chat_id=" + chat
	read := func(want int) {
		t.Helper()
		var graph struct {
			Records         []graphRecord
			OpenObligations int `json:"open_obligations"`
		}
		rc10HTTPRead(t, handler, path, &graph)
		if graph.OpenObligations != want || !slices.ContainsFunc(graph.Records, func(record graphRecord) bool { return record.ID == obligation }) ||
			!slices.ContainsFunc(graph.Records, func(record graphRecord) bool { return record.ID == replacement }) {
			t.Fatalf("want both records and %d open obligations: %+v", want, graph)
		}
	}
	read(0)
	rc2AuditRole(t, h, chat, first["entities/0"])
	read(1)
}

func TestRC15SpoilerBulkDedupAppliesPreview(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc15-bulk-dedup"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Mina","type":"person"},
		{"id":"n3","name":"Mina alternate","type":"person"},
		{"id":"n4","name":"Private Mina","type":"person","hide_from":["n1"]},
		{"id":"n5","name":"Private Mina alternate","type":"person"}],"memories":[
		{"id":"m1","kind":"fact","about":"n2","body":"Public first use."},
		{"id":"m2","kind":"fact","about":"n2","body":"Concealed usage.","hide_from":["n1"]},
		{"id":"m3","kind":"fact","about":"n3","body":"Public second use."}]}`)
	viewer, mina, duplicate, hidden := ids["entities/0"], ids["entities/1"], ids["entities/2"], ids["entities/3"]
	sql := rc2AuditSQL(t)
	if _, err := sql.Exec(`UPDATE names SET name=CASE WHEN CONCAT('N',id)=? THEN 'Mina' ELSE 'Private Mina' END
		WHERE CONCAT('N',id) IN (?,?)`, duplicate, duplicate, ids["entities/4"]); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	body := fmt.Sprintf(`{"chat_id":%q}`, chat)
	var unrestricted store.DedupPreview
	unmasked := rc14Post(t, handler, "/v2/names/dedup/preview", body, 200)
	if err := json.Unmarshal([]byte(unmasked), &unrestricted); err != nil || len(unrestricted.ExactGroups) != 1 ||
		unrestricted.ExactGroups[0].Keep.Memories != 2 || unrestricted.Summary.SkippedGroupCount != 1 {
		t.Fatalf("unrestricted preview must see both Mina uses and skip the concealed group: %s (%v)", unmasked, err)
	}
	rc2AuditRole(t, h, chat, viewer)
	raw := rc14Post(t, handler, "/v2/names/dedup/preview", body, 200)
	var plan store.DedupPreview
	if err := json.Unmarshal([]byte(raw), &plan); err != nil || len(plan.ExactGroups) != 1 || plan.PlanToken == "" {
		t.Fatalf("expected one visible duplicate group and a token: %s (%v)", raw, err)
	}
	group := plan.ExactGroups[0]
	if group.Keep.ID != mina || group.Keep.Memories != 1 || len(group.Merges) != 1 ||
		group.Merges[0].ID != duplicate || group.Merges[0].Memories != 1 ||
		plan.Summary.SkippedGroupCount != 0 || strings.Contains(raw, strconv.Quote(hidden)) {
		t.Fatalf("plan must exclude concealed names and uses: %s", raw)
	}
	raw = rc14Post(t, handler, "/v2/names/dedup", fmt.Sprintf(`{"chat_id":%q,"plan_token":%q}`, chat, plan.PlanToken), 200)
	var result store.DedupResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil || !result.OK || result.MergedGroups != 1 || result.MergedCount != 1 {
		t.Fatalf("apply did not merge the visible duplicate: %s (%v)", raw, err)
	}
	var merged int
	if err := sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE how='user_alias' AND name_ref=? AND same_as=?`, duplicate, mina).Scan(&merged); err != nil || merged != 1 {
		t.Fatalf("visible alias was not stored: count=%d (%v)", merged, err)
	}
	if err := sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE how='user_alias' AND name_ref=?`, hidden).Scan(&merged); err != nil || merged != 0 {
		t.Fatalf("concealed name was merged: count=%d (%v)", merged, err)
	}
}

func TestRC15TraceRebuildsProjectedLanes(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, body, secretBody = "rc15-trace-lanes", "The ledger changed.", "A confidential meeting took place."
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"The ledger changed.","effects":[{"slot":"code","value":"Hidden code"}]},
		{"id":"m2","kind":"event","body":"A confidential meeting took place.","hide_from":["n2"],"knows":[{"who":"n1"}]}]}`)
	public, secret := ids["memories/0"], ids["memories/1"]
	viewer, guard := ids["entities/0"], ids["entities/1"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, public+".1", guard))
	injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q}]}]}`, public, viewer))
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	if !role.Allows(public) || !role.Allows(secret) || role.ProjectedMemorySecret(public) || !role.ProjectedMemorySecret(secret) ||
		role.AllowsAwarenessTarget(public+".1") {
		t.Fatal("fixture needs a projected-public parent and a visible secret")
	}
	memories, err := h.db.InjectedMemories("chat:"+chat, []string{public, secret}, scope, map[string]bool{public: true})
	if err != nil || len(memories) != 2 {
		t.Fatalf("trace fixture: %+v (%v)", memories, err)
	}
	for i := range memories {
		memories[i].Effects, memories[i].EffectRefs = nil, nil
	}
	lines := []store.DeliveryLineEntry{rc2AuditLine(0, public, body, true), rc2AuditLine(1, secret, secretBody, false)}
	lines[0].Lane, lines[1].Lane = "secret", "general"
	summary := store.DeliverySummary{IDs: []string{public, secret}, SecretIDs: []string{public}, Memories: memories, LineMap: lines}
	id, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(), summary, body+"\n"+secretBody,
		[]store.TraceRow{{ID: public, Secret: true, Why: "secret", Result: "taken"}, {ID: secret, Result: "taken"}})
	if err != nil {
		t.Fatal(err)
	}
	var response struct{ Delivery store.DeliveryTrace }
	rc10HTTPRead(t, rc2AuditHandler(h, h.st), fmt.Sprintf("/v2/memories/trace?chat_id=%s&delivery_id=%d", chat, id), &response)
	got := response.Delivery
	if !slices.Equal(got.Summary.SecretIDs, []string{secret}) || len(got.Trace) != 2 ||
		got.Trace[0].Secret || got.Trace[0].Why != "" || !got.Trace[1].Secret ||
		len(got.Summary.LineMap) != 2 || got.Summary.LineMap[0].Secret || got.Summary.LineMap[0].Lane != "general" ||
		!got.Summary.LineMap[1].Secret || got.Summary.LineMap[1].Lane != "secret" ||
		got.Summary.Chars != len(body) || got.Summary.SecretChars != len(secretBody) {
		t.Errorf("trace and line map disagree with projected protection: %+v", got)
	}
}

func TestRC15CompareOffOriginalsAndRawAliasCounts(t *testing.T) {
	h := hudFixture(t, "", 0)
	const left, right = "rc15-compare-left", "rc15-compare-right"
	var rows []string
	for i, text := range []string{"Public dialogue", "Public unprocessed", "Public third turn", "Secret fourth turn"} {
		rows = append(rows, memRow(2*i, "user", fmt.Sprintf("u%d", i), "", text), memRow(2*i+1, "char", fmt.Sprintf("a%d", i), "g", text+" reply"))
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(1, "load", left, rows...)}); err != nil {
		t.Fatal(err)
	}
	var scope []memory.ScopedTurn
	if err := h.pipe.WithSession("chat:"+left, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
		t.Fatal(err)
	}
	leftIDs := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","body":"Public result."}]}`)
	injectionSave(t, h.db, scope[3].Source, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":"Sensitive result.","hide_from":[%q]}]}`, leftIDs["entities/0"]))
	other, _ := injectionSeed(t, h, right)
	rightIDs := injectionSave(t, h.db, other[0].Source, `{"entities":[
		{"id":"n1","name":"Right Viewer","type":"person"},{"id":"n2","name":"Scout","type":"person"},
		{"id":"n3","name":"Courier","type":"person","same_as":"n2","how":"alias"},
		{"id":"n4","name":"Messenger","type":"person","same_as":"n2","how":"alias"}]}`)
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/chats/compare?left_chat_id=" + left + "&right_chat_id=" + right
	type comparison struct{ Left, Right store.ChatComparison }
	var before, on, off comparison
	rc10HTTPRead(t, handler, path, &before)
	if before.Right.Names != 4 || len(before.Left.Originals) != 4 {
		t.Fatalf("unrestricted fixture needs four raw names and four turns: %+v", before)
	}
	rc2AuditRole(t, h, left, leftIDs["entities/0"])
	rc2AuditRole(t, h, right, rightIDs["entities/0"])
	rc10HTTPRead(t, handler, path, &on)
	for i := range rows[6:] {
		rows[i+6] = strings.TrimSuffix(rows[i+6], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", left, rows...)}); err != nil {
		t.Fatal(err)
	}
	rc10HTTPRead(t, handler, path, &off)
	for _, got := range []comparison{on, off} {
		if got.Right.Names != before.Right.Names || len(got.Left.Originals) != 1 || got.Left.Originals[0]["input"] != "Public dialogue" {
			t.Errorf("compare changed the raw alias count or exposed off/unscoped originals: %+v", got)
		}
	}
}
