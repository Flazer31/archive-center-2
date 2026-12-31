package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC17PropLinkedMemoryBodyHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc17-prop-memory"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},
		{"id":"n2","name":"Guard","type":"person"},
		{"id":"n3","name":"Raven Vale","type":"person","hide_from":["n2"]}],
		"memories":[{"id":"m1","kind":"fact","body":"Raven Vale filed the report.","knows":[{"who":"n1"}]}]}`)
	viewer, id := first["entities/0"], first["memories/0"]
	injectionSave(t, h.db, scope[2].Source, `{"memories":[{"id":"m1","kind":"fact","body":"An unrelated public turn."}]}`)
	role := rc13HTTPRole(t, h, chat, viewer)
	if !role.AllowsAwarenessTarget(id) || role.AllowsTargetMeta(id) || role.Allows(first["entities/2"]) {
		t.Fatal("fixture needs a known memory whose body names a concealed person")
	}
	prop := rc16ArchiveAssistant(t, h, chat, scope[2].OwnSource().Turn, store.Prop{Title: "Archived report", MemoryID: id})
	handler := rc2AuditHandler(h, h.st)
	rc17AssertPropList(t, handler, chat, "&include_secret=1", prop.ID)
	rc2AuditGET(t, handler, rc17OpenPropPath(chat, prop.ID, "&include_secret=1"), 200)
	rc2AuditRole(t, h, chat, viewer)
	rc17AssertPropList(t, handler, chat, "&include_secret=1")
	rc2AuditGET(t, handler, rc17OpenPropPath(chat, prop.ID, "&include_secret=1"), 403)
}

func TestRC17OverlappingPropArchivesHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc17-prop-overlap"
	_, rows := injectionSeed(t, h, chat)
	rows[3] = memRow(3, "char", chat+"-a1", "g", "😀😀PRIVATE43 public")
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	var scope []memory.ScopedTurn
	if err := h.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
		t.Fatal(err)
	}
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Viewer","type":"person"}]}`)
	injectionSave(t, h.db, scope[1].Source, `{"memories":[{"id":"m1","kind":"fact","body":"Public notes were filed."}]}`)
	seed := rc16ArchiveAssistant(t, h, chat, scope[1].OwnSource().Turn, store.Prop{Title: "Independent prefix"})
	archive := func(title, unit string, start, end int, secret bool) int64 {
		t.Helper()
		loc := seed.Locator
		loc.SpanUnit, loc.Start, loc.End = unit, start, end
		p, status, err := h.db.CreateProp(t.Context(), "chat:"+chat, store.Prop{Title: title, Secret: secret, Locator: loc})
		if err != nil || status != store.SourceAvailable || p.MemoryID != "" {
			t.Fatalf("create %s: %s (%v), %+v", title, status, err, p)
		}
		return p.ID
	}
	secret := archive("Private selection", "utf16", 4, 13, true)
	duplicate := archive("Public duplicate", "utf16", 4, 13, false)
	overlap := archive("Partial overlap", "utf16", 5, 13, false)
	mixed := archive("Overlap in runes", "rune", 2, 3, false)
	disjoint := archive("Public suffix", "rune", 11, 18, false)
	handler := rc2AuditHandler(h, h.st)
	rc17AssertPropList(t, handler, chat, "&include_secret=1", seed.ID, secret, duplicate, overlap, mixed, disjoint)
	if raw := rc2AuditGET(t, handler, rc17OpenPropPath(chat, duplicate, "&include_secret=1"), 200); !strings.Contains(raw, "PRIVATE43") {
		t.Fatalf("public duplicate must point at the same private text: %s", raw)
	}
	for _, query := range []string{"", "&include_secret=1"} {
		if query != "" {
			rc2AuditRole(t, h, chat, first["entities/0"])
		}
		rc17AssertPropList(t, handler, chat, query, seed.ID, disjoint)
		for _, id := range []int64{secret, duplicate, overlap, mixed} {
			rc2AuditGET(t, handler, rc17OpenPropPath(chat, id, query), 403)
		}
		var opened store.OpenPropResult
		rc10HTTPRead(t, handler, rc17OpenPropPath(chat, disjoint, query), &opened)
		if opened.Status != store.SourceAvailable || opened.Text != " public" {
			t.Errorf("adjacent public span should remain available: %+v", opened)
		}
	}
}

func rc17OpenPropPath(chat string, id int64, query string) string {
	return fmt.Sprintf("/v2/props/open?chat_id=%s&id=%d%s", chat, id, query)
}

func rc17AssertPropList(t *testing.T, handler http.Handler, chat, query string, want ...int64) {
	t.Helper()
	var list struct {
		Total int
		Props []store.PropListItem
	}
	rc10HTTPRead(t, handler, "/v2/props?chat_id="+chat+query, &list)
	var ids []int64
	for _, p := range list.Props {
		ids = append(ids, p.ID)
	}
	if list.Total != len(want) || !slices.Equal(ids, want) {
		t.Errorf("list %q: got %v (total %d), want %v", query, ids, list.Total, want)
	}
}

func TestRC17PreprocessCharacterOverflow(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "rc17-preprocess-runes")
	last := scope[2].Source
	quote := last.Responses[0].Data
	injectionSave(t, h.db, last, fmt.Sprintf(`{"scenes":[{"id":"s1","change":"open","q":%q}],
		"memories":[{"id":"m1","kind":"event","scene":"s1","q":%q,"body":"The latest scene starts."}]}`, quote, quote))
	setPrepRestCaps(t, 192, 64000)
	const candidates = 150
	var wide store.Delivery
	order := make([]int, candidates)
	for i := range candidates {
		id, turn := fmt.Sprintf("M%d", i+1), 1
		if i >= 145 {
			turn = 3
		}
		order[i] = i
		wide.IDs = append(wide.IDs, id)
		wide.Whole = append(wide.Whole, strings.Repeat("界", 500))
		wide.Trace = append(wide.Trace, store.TraceRow{ID: id, Turn: turn})
	}
	lastIDs := wide.IDs[145:]
	unprioritized := readPrepRest(wide, order)
	if len(unprioritized.lines) != 128 || unprioritized.chars != 64000 || slices.Contains(unprioritized.ids[0], lastIDs[0]) {
		t.Fatalf("fixture must exceed only the rune ceiling and initially omit the recent scene: %d candidates, %d runes", len(unprioritized.lines), unprioritized.chars)
	}
	rec := &store.PreprocessRecord{Trace: &store.PreprocessTrace{}}
	reading := readWidePrepRest(t.Context(), h.db, scope, store.Delivery{}, wide, rec)
	gap := rec.Trace.SceneGap
	if gap.PrioritizationReason != "prioritized" || len(gap.PrioritizedScenes) != 1 || !slices.Equal(gap.PrioritizedIDs, lastIDs) ||
		len(reading.ids[0]) < len(lastIDs) || !slices.Equal(reading.ids[0][:len(lastIDs)], lastIDs) ||
		rec.ReadCandidates != 128 || rec.ReadChars != 64000 || rec.CappedRest != 22 {
		t.Errorf("character overflow did not prioritize the latest scene within the ceiling: %+v, %+v", gap, rec)
	}
}
