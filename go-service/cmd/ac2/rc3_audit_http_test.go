package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestWave3RC3ScrubPreservesLineMapMemoryIDs(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc3-scrub"
	const retired = "2"
	scope, rows := injectionSeed(t, h, chat)
	rows[5] = memRow(5, "char", chat+"-a2", "g", retired)
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "beforeRequest", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	items := []string{`{"id":"m1","kind":"event","body":"Public line"}`}
	for i := 2; i < 12; i++ {
		items = append(items, fmt.Sprintf(`{"id":"m%d","kind":"event","body":"Filler %d"}`, i, i))
	}
	items = append(items, `{"id":"m12","kind":"event","body":"Hidden line","hide_from":["n1"]}`)
	ids := injectionSave(t, h.db, scope[0].Source,
		`{"entities":[{"id":"n1","type":"person","name":"Viewer"}],"memories":[`+strings.Join(items, ",")+`]}`)
	public, hidden := ids["memories/0"], ids["memories/11"]
	if public != "M1" || hidden != "M12" {
		t.Fatalf("fixture needs colliding provenance after scrub: %s, %s", public, hidden)
	}
	hiddenIDs := []string{hidden}
	trace := &store.PreprocessTrace{
		BasicIDs: hiddenIDs, WideIDs: hiddenIDs, AskedIDs: hiddenIDs, DecisionAskedIDs: hiddenIDs, AIAskedIDs: hiddenIDs,
		ReusedIDs: hiddenIDs, CappedIDs: hiddenIDs, StaleIDs: hiddenIDs, ModelRejectedIDs: hiddenIDs, OnlyIDs: hiddenIDs, FinalIDs: hiddenIDs,
		SceneGap: &store.SceneGapDiag{MissingSceneIDMemories: hiddenIDs, UnmarkedSceneMemoryIDs: hiddenIDs, PrioritizedIDs: hiddenIDs},
	}
	// The line's recorded lane is public. The role must use its memory ID
	// to discover the hidden source.
	block := "Public line\nHidden line"
	sum := store.DeliverySummary{Input: retired, IDs: []string{public, hidden}, SecretIDs: hiddenIDs,
		LineMap:    []store.DeliveryLineEntry{rc2AuditLine(0, public, "Public line", false), rc2AuditLine(1, hidden, "Hidden line", false)},
		Preprocess: &store.PreprocessRecord{Trace: trace}}
	id, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(), sum, block,
		[]store.TraceRow{{ID: public, Result: "taken"}, {ID: hidden, Result: "taken", Secret: true}})
	if err != nil {
		t.Fatal(err)
	}
	rc2AuditRole(t, h, chat, ids["entities/0"])
	rows[5] = memRow(5, "char", chat+"-a2", "g", "Replacement reply")
	if _, err := h.pipe.Process([]observe.Record{memEvent(3, "beforeRequest", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	after, err := h.db.ReadSpoilerTrace("chat:"+chat, id)
	if err != nil || after == nil || after.Summary.Input != "" || after.Block != block ||
		!reflect.DeepEqual(after.Summary.LineMap, sum.LineMap) ||
		!slices.Equal(after.Summary.IDs, sum.IDs) || !slices.Equal(after.Summary.SecretIDs, hiddenIDs) ||
		after.Summary.Preprocess == nil || !reflect.DeepEqual(after.Summary.Preprocess.Trace, trace) {
		t.Fatalf("scrub changed provenance or missed retired text: %+v (%v)", after, err)
	}
	handler := rc2AuditHandler(h, newStatus(h.db, h.st.mods, h.worker))
	for _, path := range []string{
		"/v2/deliveries/latest?chat_id=" + chat,
		fmt.Sprintf("/v2/memories/trace?chat_id=%s&delivery_id=%d", chat, id),
	} {
		raw := rc2AuditGET(t, handler, path, 200)
		if !strings.Contains(raw, "Public line") || strings.Contains(raw, "Hidden line") || strings.Contains(raw, strconv.Quote(hidden)) {
			t.Fatalf("%s disclosed hidden provenance or lost public line: %s", path, raw)
		}
	}
}

func TestWave3RC3FreeFormViaAndExtentRedacted(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc3-evidence"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","type":"person","name":"Learner"},{"id":"n2","type":"person","name":"Player"}],
		"memories":[{"id":"m1","kind":"event","body":"The gate is unlocked","hide_from":["n1"],
		"knows":[{"who":"n2","via":"direct","extent":"full"}]}]}`)
	person, target := ids["entities/0"], ids["memories/0"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[
		{"who":%q,"via":"report quoting SECRET_VIA_999","extent":"SECRET_EXTENT_999"}]}]}`, target, person))
	rc2AuditRole(t, h, chat, ids["entities/1"])
	handler := rc2AuditHandler(h, h.st)
	query := "?chat_id=" + chat
	for _, path := range []string{
		"/v2/memories/graph" + query,
		"/v2/awareness/character" + query + "&person_ref=" + person,
		fmt.Sprintf("/v2/awareness/turn-diff%s&turn_id=%d", query, scope[1].OwnSource().Turn),
	} {
		raw := rc2AuditGET(t, handler, path, 200)
		if strings.Contains(raw, "SECRET_VIA_999") || strings.Contains(raw, "SECRET_EXTENT_999") ||
			!strings.Contains(raw, strconv.Quote(target)) || !strings.Contains(raw, `"via":"other"`) ||
			!strings.Contains(raw, `"extent":"other"`) {
			t.Fatalf("%s did not classify the learner's evidence: %s", path, raw)
		}
	}
}

func TestWave3RC3CharacterAuditRedactsHiddenTargetCoords(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, preview = "rc3-character", "HIDDEN_TARGET_PREVIEW"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","type":"person","name":"Learner"},{"id":"n2","type":"person","name":"Player"}],
		"memories":[{"id":"m1","kind":"event","body":"HIDDEN_TARGET_PREVIEW","hide_from":["n1","n2"]}]}`)
	person, target := ids["entities/0"], ids["memories/0"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"direct","extent":"whole"}]}]}`, target, person))
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/awareness/character?chat_id=" + chat + "&person_ref=" + person + "&include_secret=1"
	read := func() (string, store.CharacterSecret) {
		t.Helper()
		raw := rc2AuditGET(t, handler, path, 200)
		var reply struct {
			Known []store.CharacterSecret `json:"known_secrets"`
		}
		if err := json.Unmarshal([]byte(raw), &reply); err != nil || len(reply.Known) != 1 || reply.Known[0].State != "confirmed" {
			t.Fatalf("learner's confirmed state missing: %s (%v)", raw, err)
		}
		return raw, reply.Known[0]
	}
	rc2AuditRole(t, h, chat, person)
	_, control := read()
	if control.TargetID != target || control.Turn != 2 || control.Locator == nil ||
		control.Locator.TurnID != scope[1].OwnSource().Turn || control.Preview != preview {
		t.Fatalf("authorized fixture: %+v", control)
	}
	rc2AuditRole(t, h, chat, ids["entities/1"])
	raw, masked := read()
	if masked.TargetID != "" || masked.Turn != 0 || masked.Locator != nil || masked.Preview != "" ||
		strings.Contains(raw, strconv.Quote(target)) || strings.Contains(raw, control.Locator.SourceKey) ||
		strings.Contains(raw, `"turn_id"`) || strings.Contains(raw, `"source_turn"`) || strings.Contains(raw, preview) {
		t.Fatalf("character audit disclosed target coordinates: %s", raw)
	}
}

func TestWave3RC3NamesCountExcludesHiddenMemories(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc3-names"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","type":"person","name":"Mina"},{"id":"n2","type":"person","name":"Viewer"}]}`)
	person, viewer := ids["entities/0"], ids["entities/1"]
	rc2AuditRole(t, h, chat, viewer)
	handler := rc2AuditHandler(h, h.st)
	path := "/v2/names?chat_id=" + chat
	count := func(names []store.ListedName) int {
		t.Helper()
		for _, name := range names {
			if name.ID == person {
				return name.Memories
			}
		}
		t.Fatalf("visible name missing: %+v", names)
		return -1
	}
	read := func() int {
		t.Helper()
		raw := rc2AuditGET(t, handler, path, 200)
		var reply struct{ Names []store.ListedName }
		if err := json.Unmarshal([]byte(raw), &reply); err != nil {
			t.Fatal(err)
		}
		return count(reply.Names)
	}
	baseline := read()
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":%q,"slot":"status","body":"Hidden status","hide_from":[%q]}]}`, person, viewer))
	unmasked, err := h.db.ChatNames("chat:"+chat, scope)
	if err != nil || count(unmasked) != 1 {
		t.Fatalf("hidden memory fixture: %+v (%v)", unmasked, err)
	}
	if got := read(); baseline != 0 || got != baseline {
		t.Fatalf("visible name count changed from %d to %d after adding a hidden memory", baseline, got)
	}
}
