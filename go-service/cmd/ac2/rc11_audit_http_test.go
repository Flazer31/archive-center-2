package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC11ConcealedLinkQuoteHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc11-link-quote"
	scope, _ := injectionSeed(t, h, chat)
	initial := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Raven Vale","type":"person","hide_from":["n1"]}],
		"memories":[{"id":"m1","kind":"event","body":"The door unlocked."},{"id":"m2","kind":"event","body":"The door opened."}]}`)
	id := initial["memories/0"]
	link := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"links":[
		{"id":"l1","from":%q,"to":%q,"rel":"causes","q":"Raven Vale opened it."},
		{"id":"l2","from":%q,"to":%q,"rel":"condition_of","q":"The door was unlocked."}]}`,
		id, initial["memories/1"], id, initial["memories/1"]))
	path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[0].OwnSource().Turn, id)
	handler := rc2AuditHandler(h, h.st)
	var original store.MemoryDetail
	rc10HTTPRead(t, handler, path, &original)
	if !slices.ContainsFunc(original.Related, func(n store.DetailRelated) bool {
		return n.ID == link["links/0"] && n.Link != nil && n.Link.Q == "Raven Vale opened it."
	}) {
		t.Fatalf("fixture needs the original quoted link: %+v", original.Related)
	}
	rc2AuditRole(t, h, chat, initial["entities/0"])
	raw := rc2AuditGET(t, handler, path, 200)
	if strings.Contains(raw, "Raven Vale") || strings.Contains(raw, `"`+link["links/0"]+`"`) ||
		!strings.Contains(raw, `"`+link["links/1"]+`"`) {
		t.Fatalf("expected only the public link: %s", raw)
	}
}

func TestRC11OffTurnEffectSubjectsHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc11-off-turn-subject"
	scope, rows := injectionSeed(t, h, chat)
	initial := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n5","name":"Off-turn Witness","type":"person"}]}`)
	foreign := initial["entities/0"]
	current := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m9","kind":"event","body":"A public balance changed.","effects":[
		{"about":%q,"slot":"balance","value":"PRIVATE42"},
		{"about":"n1+%s","slot":"team","value":"PRIVATE43"},
		{"about":"n1","slot":"status","value":"PUBLIC44"}]}]}`, foreign, foreign))
	id, viewer := current["memories/0"], current["entities/0"]
	later := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"id":"m10","kind":"event","body":"A public follow-up.","was":[%q,%q]}]}`, id+".1", id+".3"))
	parentPath := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[1].OwnSource().Turn, id)
	laterPath := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[2].OwnSource().Turn, later["memories/0"])
	rc2AuditRole(t, h, chat, viewer)
	handler := rc2AuditHandler(h, h.st)
	if m := rc10ListedMemory(t, handler, chat, id); len(m.Effects) != 3 {
		t.Fatalf("fixture needs all effects visible before the turn is disabled: %+v", m.Effects)
	}
	var original store.MemoryDetail
	rc10HTTPRead(t, handler, laterPath, &original)
	if !slices.ContainsFunc(original.Related, func(n store.DetailRelated) bool {
		return n.ID == id+".1" && n.Effect != nil && n.Effect.About == foreign
	}) {
		t.Fatalf("fixture needs the related foreign effect: %+v", original)
	}
	for i := range rows[:2] {
		rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
	}
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	if m := rc10ListedMemory(t, handler, chat, id); len(m.Effects) != 1 || m.Effects[0].Value != "PUBLIC44" {
		t.Fatalf("list must keep only the effect with a visible subject: %+v", m.Effects)
	}
	for _, path := range []string{parentPath, laterPath} {
		raw := rc2AuditGET(t, handler, path, 200)
		if strings.Contains(raw, "PRIVATE42") || strings.Contains(raw, "PRIVATE43") ||
			strings.Contains(raw, "Off-turn Witness") || !strings.Contains(raw, "PUBLIC44") {
			t.Fatalf("detail must keep public effects and omit effects with an off-turn subject: %s", raw)
		}
	}
}

func TestRC11EffectOnlyConcealedNameHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc11-effect-only-name"
	scope, _ := injectionSeed(t, h, chat)
	initial := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Raven Vale","type":"person","hide_from":["n2"]}]}`)
	viewer, raven := initial["entities/0"], initial["entities/2"]
	current := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m9","kind":"event","body":"A public ledger changed.","knows":[{"who":%q}],
		"effects":[{"about":%q,"slot":"code","value":"PRIVATE42"},{"about":%q,"slot":"status","value":"PUBLIC43"}]}]}`, viewer, raven, viewer))
	id := current["memories/0"]
	later := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"id":"m10","kind":"event","body":"A public follow-up.","was":%q}]}`, id+".1"))
	path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[2].OwnSource().Turn, later["memories/0"])
	handler := rc2AuditHandler(h, h.st)
	if raw := rc2AuditGET(t, handler, path, 200); !strings.Contains(raw, "Raven Vale") || !strings.Contains(raw, "PRIVATE42") {
		t.Fatalf("fixture needs the named effect in unmasked detail: %s", raw)
	}
	rc2AuditRole(t, h, chat, viewer)
	snapshot, err := h.db.ReadAwareness(t.Context(), "chat:"+chat)
	if err != nil {
		t.Fatal(err)
	}
	role := store.NewSpoilerRole(snapshot.Evaluator, []string{viewer})
	if !role.Allows(id) || role.Allows(id+".1") || !role.Allows(id+".2") {
		t.Fatalf("parent, concealed effect, public sibling access = %t, %t, %t", role.Allows(id), role.Allows(id+".1"), role.Allows(id+".2"))
	}
	parentPath := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[1].OwnSource().Turn, id)
	rc12AssertPublicMemoryViews(t, handler, chat, id, parentPath)
	if raw := rc2AuditGET(t, handler, parentPath, 200); strings.Contains(raw, "Raven Vale") ||
		strings.Contains(raw, "PRIVATE42") || !strings.Contains(raw, "PUBLIC43") {
		t.Fatalf("parent detail must keep the public sibling without exposing the concealed effect: %s", raw)
	}
	if raw := rc2AuditGET(t, handler, path, 200); strings.Contains(raw, "Raven Vale") || strings.Contains(raw, "PRIVATE42") {
		t.Fatalf("detail exposes a concealed subject through a prior effect: %s", raw)
	}
}

func TestRC11RoleFilteredReplacementAndSecretHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc11-list-metadata"
	scope, _ := injectionSeed(t, h, chat)
	initial := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","slot":"vault_profile","body":"The old vault profile."},
		{"id":"m2","kind":"fact","about":"n1","slot":"badge","body":"The old badge."},
		{"id":"m3","kind":"fact","about":"n1","slot":"public_notice","body":"The old notice."}]}`)
	profile, badge, notice := initial["memories/0"], initial["memories/1"], initial["memories/2"]
	viewer, guard := initial["entities/0"], initial["entities/1"]
	changed := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"A routine update.","knows":[{"who":%q}],"effects":[
		{"about":%q,"slot":"vault_code","value":"AX17","was":%q},
		{"about":%q,"slot":"escape_route","value":"North","was":%q},
		{"about":%q,"slot":"badge","value":"Silver","was":%q},
		{"about":%q,"slot":"public_notice","value":"Posted","was":%q}]}]}`, viewer, viewer, profile, viewer, profile, viewer, badge, viewer, notice))
	id := changed["memories/0"]
	injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"ref":%q,"hide_from":[%q]},{"ref":%q,"hide_from":[%q]},{"ref":%q,"hide_from":[%q]}]}`,
		id+".1", guard, id+".2", guard, id+".3", guard))
	handler := rc2AuditHandler(h, h.st)
	if m := rc10ListedMemory(t, handler, chat, profile); !slices.Equal(m.Changed, []string{"vault_code", "escape_route"}) || m.Replaced {
		t.Fatalf("fixture needs a partially changed predecessor: %+v", m)
	}
	if m := rc10ListedMemory(t, handler, chat, badge); !m.Replaced {
		t.Fatalf("fixture needs a replaced predecessor: %+v", m)
	}
	if m := rc10ListedMemory(t, handler, chat, id); !m.Secret {
		t.Fatalf("fixture needs the unrestricted secret flag: %+v", m)
	}
	rc2AuditRole(t, h, chat, viewer)
	for _, predecessor := range []string{profile, badge} {
		if m := rc10ListedMemory(t, handler, chat, predecessor); m.Replaced || len(m.Changed) != 0 {
			t.Fatalf("concealed successors altered the public predecessor: %+v", m)
		}
	}
	if m := rc10ListedMemory(t, handler, chat, notice); !m.Replaced {
		t.Fatalf("a visible successor must still replace its predecessor: %+v", m)
	}
	path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[1].OwnSource().Turn, id)
	rc12AssertPublicMemoryViews(t, handler, chat, id, path)
	if m := rc10ListedMemory(t, handler, chat, id); m.Secret || len(m.Effects) != 1 || m.Effects[0].Slot != "public_notice" {
		t.Fatalf("the readable parent must omit the concealed effects and their secret flag: %+v", m)
	}
}
