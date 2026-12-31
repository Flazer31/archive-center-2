package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC13OffTurnShortPriorAndAwarenessHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc13-off-turn"
	scope, rows := injectionSeed(t, h, chat)
	off := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
	prior := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Reader","type":"person"},
		{"id":"n3","name":"Messenger","type":"person"}],"memories":[
		{"id":"m1","kind":"event","body":"A ledger entry was made.","roles":{"actor":["n1"]},
		"effects":[{"about":"n1+%s","slot":"code","value":"731"},{"about":"n1","slot":"status","value":"filed"}]}]}`,
		off["entities/0"]))
	viewer, reader, messenger, priorID := prior["entities/0"], prior["entities/1"], prior["entities/2"], prior["memories/0"]
	current := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"ref":%q,"knows":[{"who":%q,"via":"direct","extent":"whole"}]},
		{"ref":%q,"knows":[{"who":%q,"via":"direct","extent":"whole"}]},
		{"id":"m1","kind":"event","body":"The code changed.",
		"effects":[{"about":%q,"slot":"code","before":"731","delta":"from 731","value":"PUBLIC44"}]}]}`,
		priorID+".1", reader, priorID+".2", messenger, viewer))
	currentID := current["memories/2"]
	handler := rc2AuditHandler(h, h.st)
	rc2AuditRole(t, h, chat, viewer)
	if m := rc10ListedMemory(t, handler, chat, currentID); len(m.Effects) != 1 || m.Effects[0].Before != "731" ||
		m.Effects[0].Delta != "from 731" || len(m.Effects[0].Was) != 0 {
		t.Fatalf("fixture needs readable history without a was edge: %+v", m.Effects)
	}
	if g := rc12GraphMemory(t, handler, chat, priorID); !slices.Contains(g.Participants, reader) {
		t.Fatalf("fixture needs the visible effect's learner: %+v", g)
	}
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	role := rc13HTTPRole(t, h, chat, viewer)
	if !role.Allows(priorID+".1") || role.AllowsAwarenessTarget(priorID+".1") || !role.AllowsAwarenessTarget(priorID+".2") {
		t.Error("the first effect must be hidden by its subject even though its coordinate is readable")
	}
	listed := rc10ListedMemory(t, handler, chat, currentID)
	var detail store.MemoryDetail
	rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[2], currentID), &detail)
	for _, effects := range [][]memory.Effect{listed.Effects, detail.Memory.Effects} {
		if len(effects) != 1 || effects[0].Value != "PUBLIC44" || effects[0].Before != "" || effects[0].Delta != "" {
			t.Errorf("current effect must survive without the off-turn prior value: %+v", effects)
		}
	}
	priorView := rc10ListedMemory(t, handler, chat, priorID)
	if len(priorView.Effects) != 1 || priorView.Effects[0].Value != "filed" || len(priorView.Aware) != 1 || priorView.Aware[0].Who != "Messenger" {
		t.Errorf("list must keep only the visible effect and its learner: %+v", priorView)
	}
	var names struct{ Names []store.ListedName }
	rc10HTTPRead(t, handler, "/v2/names?chat_id="+chat, &names)
	for id, want := range map[string]int{viewer: 2, reader: 0, messenger: 1} {
		i := slices.IndexFunc(names.Names, func(n store.ListedName) bool { return n.ID == id })
		if i < 0 || names.Names[i].Memories != want {
			t.Errorf("name %s must have %d visible memory uses: %+v", id, want, names.Names)
		}
	}
	graph := rc12GraphMemory(t, handler, chat, priorID)
	if slices.Contains(graph.Participants, reader) || !slices.Contains(graph.Participants, messenger) ||
		!slices.Contains(graph.Participants, viewer) || graph.PersonAwareness[reader] != "absent" {
		t.Errorf("graph must exclude the hidden effect's learner and keep the public participants: %+v", graph)
	}
}

func TestRC13ConcealedOutcomeAspectAffectHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, secret = "rc13-rendered-fields", "Raven Vale"
	scope, _ := injectionSeed(t, h, chat)
	saved := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Raven Vale","type":"person","hide_from":["n2"]}],"memories":[
		{"id":"m1","kind":"event","body":"The ledger was delivered.","outcome":"Raven Vale intervened.","roles":{"actor":["n2"]},"knows":[{"who":"n1"}]},
		{"id":"m2","kind":"view","body":"The ledger is safe.","owner":"n2","aspect":"Raven Vale's influence","knows":[{"who":"n1"}]},
		{"id":"m3","kind":"view","body":"The news was surprising.","owner":"n2","aspect":"emotion","affect":{"intensity":"Raven Vale"},"knows":[{"who":"n1"}]},
		{"id":"m4","kind":"view","body":"The news was welcome.","owner":"n2","aspect":"emotion","affect":{"persistence":"Until Raven Vale arrives"},"knows":[{"who":"n1"}]},
		{"id":"m5","kind":"view","body":"The ledgers seem complete.","owner":"n2","aspect":"belief","affect":{"intensity":"mild","persistence":"brief"}}]}`)
	viewer, guard, raven := saved["entities/0"], saved["entities/1"], saved["entities/2"]
	handler := rc2AuditHandler(h, h.st)
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	if role.Allows(raven) {
		t.Fatal("fixture must conceal the name")
	}
	for i, field := range []string{"outcome", "aspect", "intensity", "persistence"} {
		id := saved[fmt.Sprintf("memories/%d", i)]
		if !role.Allows(id) {
			t.Fatalf("fixture needs the %s memory coordinate to be readable", field)
		}
		unfiltered, err := h.db.MemoryDetail("chat:"+chat, scope[0].OwnSource().Turn, id, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		m := unfiltered.Memory
		texts := map[string]string{"outcome": m.Outcome, "aspect": m.Aspect}
		if m.Affect != nil {
			texts["intensity"], texts["persistence"] = m.Affect.Intensity, m.Affect.Persistence
		}
		if !strings.Contains(texts[field], secret) {
			t.Fatalf("fixture did not store the %s text: %+v", field, m)
		}
		if raw := rc2AuditGET(t, handler, rc13DetailPath(chat, scope[0], id), 200); !strings.Contains(raw, `"spoiler_masked":true`) || strings.Contains(raw, secret) {
			t.Errorf("detail must mask the %s memory: %s", field, raw)
		}
	}
	var list struct{ Memories []store.ListedMemory }
	rc10HTTPRead(t, handler, "/v2/memories?chat_id="+chat, &list)
	if len(list.Memories) != 1 || list.Memories[0].ID != saved["memories/4"] || list.Memories[0].Affect == nil ||
		list.Memories[0].Affect.Intensity != "mild" || list.Memories[0].Affect.Persistence != "brief" {
		t.Errorf("list must keep only the view with public fields: %+v", list.Memories)
	}
	var names struct{ Names []store.ListedName }
	rc10HTTPRead(t, handler, "/v2/names?chat_id="+chat, &names)
	if i := slices.IndexFunc(names.Names, func(n store.ListedName) bool { return n.ID == guard }); i < 0 || names.Names[i].Memories != 1 {
		t.Errorf("names must count only the public memory: %+v", names.Names)
	}
}

func TestRC13WhenOmitsMaskedEventTimeHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, privateTime = "rc13-derived-when", "When Raven Vale arrived"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Raven Vale","type":"person","hide_from":["n2"]}],"memories":[
		{"id":"e1","kind":"event","body":"The meeting began.","time":"When Raven Vale arrived","knows":[{"who":"n1"}]},
		{"id":"m1","kind":"fact","body":"The ledger was open.","at":"e1","knows":[{"who":"n1"}]}]}`)
	viewer, event, child := ids["entities/0"], ids["memories/0"], ids["memories/1"]
	handler := rc2AuditHandler(h, h.st)
	if m := rc10ListedMemory(t, handler, chat, child); m.At != event || m.When.Text != privateTime || m.When.From != "at" {
		t.Fatalf("fixture needs a child inheriting the concealed event time: %+v", m)
	}
	rc2AuditRole(t, h, chat, viewer)
	if m := rc10ListedMemory(t, handler, chat, child); m.At != event || m.When.Text != m.Date || m.When.From == "at" {
		t.Errorf("public child must fall back to its own recorded date: %+v", m)
	}
	if raw := rc2AuditGET(t, handler, "/v2/memories?chat_id="+chat, 200); strings.Contains(raw, privateTime) {
		t.Errorf("list leaked the masked event time: %s", raw)
	}
	if raw := rc2AuditGET(t, handler, rc13DetailPath(chat, scope[0], event), 200); !strings.Contains(raw, `"spoiler_masked":true`) {
		t.Errorf("fixture needs the parent event to be masked: %s", raw)
	}
}

func TestRC13RelatedEffectSecretHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc13-effect-secret"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"}],"memories":[
		{"id":"m1","kind":"event","body":"The ledger changed.","knows":[{"who":"n1"}],"effects":[
		{"about":"n2","slot":"code","value":"PRIVATE43"},{"about":"n1","slot":"status","value":"filed"},
		{"about":"n1","slot":"place","value":"shelf"},{"about":"n1","slot":"copy","value":"paper"}]},
		{"id":"m2","kind":"event","body":"A confidential review.","hide_from":["n2"],"knows":[{"who":"n1"}],
		"effects":[{"about":"n1","slot":"status","value":"read"}]}]}`)
	viewer, guard, id := ids["entities/0"], ids["entities/1"], ids["memories/0"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, id+".1", guard))
	path := rc13DetailPath(chat, scope[0], id)
	handler := rc2AuditHandler(h, h.st)
	var raw store.MemoryDetail
	rc10HTTPRead(t, handler, path, &raw)
	if !raw.Secret || !slices.ContainsFunc(raw.Related, func(n store.DetailRelated) bool { return n.ID == id+".2" && n.Effect != nil && n.Secret }) {
		t.Fatalf("fixture needs raw parent-wide protection on the public sibling: %+v", raw)
	}
	rc2AuditRole(t, h, chat, viewer)
	check := func(wantRoot, wantFourth bool) {
		t.Helper()
		var projected store.MemoryDetail
		rc10HTTPRead(t, handler, path, &projected)
		if projected.Secret != wantRoot || len(projected.Memory.Effects) != 3 ||
			slices.ContainsFunc(projected.Related, func(n store.DetailRelated) bool { return n.ID == id+".1" }) {
			t.Errorf("root secret=%t and only visible siblings expected: %+v", wantRoot, projected)
		}
		for suffix, secret := range map[string]bool{".2": false, ".3": false, ".4": wantFourth} {
			if !slices.ContainsFunc(projected.Related, func(n store.DetailRelated) bool {
				return n.ID == id+suffix && n.Effect != nil && n.Secret == secret
			}) {
				t.Errorf("expected effect %s to carry secret=%t: %+v", id+suffix, secret, projected.Related)
			}
		}
	}
	check(false, false)
	injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"ref":%q,"hide_from":[%q],"knows":[{"who":%q,"via":"direct","extent":"whole"}]}]}`, id+".4", guard, viewer))
	check(true, true)
	var protectedParent store.MemoryDetail
	otherID := ids["memories/1"]
	rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[0], otherID), &protectedParent)
	if !protectedParent.Secret || !slices.ContainsFunc(protectedParent.Related, func(n store.DetailRelated) bool {
		return n.ID == otherID+".1" && n.Effect != nil && n.Secret
	}) {
		t.Errorf("visible effect must retain its parent's genuine protection: %+v", protectedParent)
	}
}

func TestRC13UnlikeCoordinatesAndProseHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc13-unlike"
	scope, _ := injectionSeed(t, h, chat)
	prior := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Raven Vale","type":"person","hide_from":["n1"]}],"memories":[
		{"id":"m1","kind":"fact","body":"A concealed result.","hide_from":["n1"]},
		{"id":"m2","kind":"fact","body":"A public result."}]}`)
	viewer, hidden, public := prior["entities/0"], prior["memories/0"], prior["memories/1"]
	ids := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":%q,"aspect":"belief","body":"A private comparison.","unlike":[%q]},
		{"id":"m2","kind":"view","owner":%q,"aspect":"belief","body":"A public comparison.","unlike":[%q]},
		{"id":"m3","kind":"view","owner":%q,"aspect":"belief","body":"A prose comparison.","unlike":["Raven Vale's account"]}]}`,
		viewer, hidden, viewer, public, viewer))
	handler := rc2AuditHandler(h, h.st)
	for i, want := range []string{hidden, public, "Raven Vale's account"} {
		var detail store.MemoryDetail
		rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[1], ids[fmt.Sprintf("memories/%d", i)]), &detail)
		if !slices.Equal(detail.Memory.Unlike, []string{want}) {
			t.Fatalf("fixture needs the persisted unlike %q: %+v", want, detail.Memory)
		}
	}
	rc2AuditRole(t, h, chat, viewer)
	role := rc13HTTPRole(t, h, chat, viewer)
	for _, i := range []int{0, 2} {
		id := ids[fmt.Sprintf("memories/%d", i)]
		if i == 0 && !role.Allows(id) {
			t.Fatalf("coordinate Unlike needs a readable view coordinate: %s", id)
		}
		if i == 2 && role.Allows(id) {
			t.Fatalf("concealed prose Unlike must block the view coordinate: %s", id)
		}
		raw := rc2AuditGET(t, handler, rc13DetailPath(chat, scope[1], id), 200)
		if !strings.Contains(raw, `"spoiler_masked":true`) || strings.Contains(raw, strconv.Quote(hidden)) || strings.Contains(raw, "Raven Vale") {
			t.Errorf("detail exposed a private comparison: %s", raw)
		}
	}
	raw := rc2AuditGET(t, handler, "/v2/memories?chat_id="+chat, 200)
	if strings.Contains(raw, strconv.Quote(hidden)) || strings.Contains(raw, "A private comparison.") || strings.Contains(raw, "A prose comparison.") {
		t.Errorf("list exposed a private comparison: %s", raw)
	}
	var detail store.MemoryDetail
	rc10HTTPRead(t, handler, rc13DetailPath(chat, scope[1], ids["memories/1"]), &detail)
	if !slices.Equal(detail.Memory.Unlike, []string{public}) || rc10ListedMemory(t, handler, chat, ids["memories/1"]).Body != "A public comparison." {
		t.Errorf("public comparison must stay readable: %+v", detail.Memory)
	}
}

func rc13DetailPath(chat string, turn memory.ScopedTurn, id string) string {
	return fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, turn.OwnSource().Turn, id)
}

func rc13HTTPRole(t *testing.T, h *hud, chat, viewer string) *store.SpoilerRole {
	t.Helper()
	snapshot, err := h.db.ReadAwareness(t.Context(), "chat:"+chat)
	if err != nil {
		t.Fatal(err)
	}
	return store.NewSpoilerRole(snapshot.Evaluator, []string{viewer})
}
