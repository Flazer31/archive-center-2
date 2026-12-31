package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/store"
)

func TestWave3RC8EmbeddedEffectsUseExactCoordinates(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc8-embedded-effects"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Keeper","type":"person"},{"id":"n4","name":"Scout","type":"person"}],
		"memories":[{"id":"m5","kind":"event","body":"The ledger changed.","knows":[{"who":"n1"}],
		"effects":[{"about":"n3","slot":"code","value":"EMBER42"},{"about":"n4","slot":"status","value":"PUBLIC43"}]}]}`)
	viewer, guard, id := first["entities/0"], first["entities/1"], first["memories/0"]
	effect := id + ".1"
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"ref":%q,"hide_from":[%q]}]}`, effect, guard))
	next := injectionSave(t, h.db, scope[2].Source, fmt.Sprintf(`{"memories":[
		{"id":"m6","kind":"fact","body":"The ledger is now closed.","at":%q,"knows":[{"who":%q}]}]}`, id, viewer))
	path := func(turn int, ref string) string {
		return fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[turn].OwnSource().Turn, ref)
	}
	handler := rc2AuditHandler(h, h.st)
	nested := path(2, next["memories/0"])
	for _, url := range []string{"/v2/memories?chat_id=" + chat, path(0, id), nested} {
		if raw := rc2AuditGET(t, handler, url, 200); !strings.Contains(raw, "EMBER42") {
			t.Fatalf("unrestricted fixture missing effect for %s: %s", url, raw)
		}
	}
	snapshot, err := h.db.ReadAwareness(t.Context(), "chat:"+chat)
	if err != nil {
		t.Fatal(err)
	}
	role := store.NewSpoilerRole(snapshot.Evaluator, []string{viewer})
	if !role.Allows(id) || role.Allows(effect) || !role.RedactsPriorValues(id) {
		t.Fatalf("expected visible %s, concealed %s and redacted historical prose", id, effect)
	}
	rc2AuditRole(t, h, chat, viewer)
	for _, url := range []string{"/v2/memories?chat_id=" + chat, path(0, id), nested} {
		raw := rc2AuditGET(t, handler, url, 200)
		if strings.Contains(raw, "EMBER42") || strings.Contains(raw, strconv.Quote(effect)) || !strings.Contains(raw, "PUBLIC43") {
			t.Fatalf("effect projection for %s: %s", url, raw)
		}
	}
	byPerson := "/v2/memories?chat_id=" + chat + "&kind=person&person="
	if raw := rc2AuditGET(t, handler, byPerson+first["entities/3"], 200); !strings.Contains(raw, "PUBLIC43") || strings.Contains(raw, "EMBER42") {
		t.Fatalf("the visible effect must appear under Scout: %s", raw)
	}
	if raw := rc2AuditGET(t, handler, byPerson+first["entities/2"], 200); !strings.Contains(raw, `"changes":[]`) {
		t.Fatalf("the hidden effect must leave no changes under Keeper: %s", raw)
	}
}

func TestWave3RC8NamesDoNotFoldConcealedAlias(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc8-concealed-alias"
	scope, _ := injectionSeed(t, h, chat)
	refs := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Lady Vale","type":"person"},
		{"id":"n4","name":"Mask","same_as":"n2","how":"alias","hide_from":["n1"]}]}`)
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/names?chat_id=" + chat
	aliases := func() []string {
		t.Helper()
		raw := rc2AuditGET(t, handler, path, 200)
		var reply struct{ Names []store.ListedName }
		if err := json.Unmarshal([]byte(raw), &reply); err != nil {
			t.Fatal(err)
		}
		for _, row := range reply.Names {
			if row.Name == "Lady Vale" {
				return row.Aliases
			}
		}
		t.Fatalf("Lady Vale missing: %s", raw)
		return nil
	}
	if got := aliases(); !slices.Contains(got, "Mask") {
		t.Fatalf("unrestricted fixture missing alias: %v", got)
	}
	rc2AuditRole(t, h, chat, refs["entities/0"])
	if got := aliases(); slices.Contains(got, "Mask") {
		t.Fatalf("player view folded a concealed alias: %v", got)
	}
}
