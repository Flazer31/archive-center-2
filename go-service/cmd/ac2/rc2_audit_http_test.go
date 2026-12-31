package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func rc2AuditHandler(h *hud, st *status) http.Handler {
	srv := observe.NewServer(store.RawSink{DB: h.db})
	srv.DatabaseReady = (store.RawSink{DB: h.db}).Ready
	srv.Token = observe.FixedToken("rc2-audit")
	st.observe = srv
	registerDatabaseRoutes(srv, newRelayBroker(), h, &maintenance{
		db: h.db, pipe: h.pipe, mods: st.mods, worker: h.worker, server: srv, status: st,
	})
	return srv.Public()
}

func rc2AuditGET(t *testing.T, handler http.Handler, path string, status int) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set(observe.TokenHeader, "rc2-audit")
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s: got %d, want %d: %s", path, w.Code, status, w.Body)
	}
	return w.Body.String()
}

func rc2AuditRole(t *testing.T, h *hud, chat, ref string) {
	t.Helper()
	if err := h.db.SetSpoilerPlayerRefs(t.Context(), "chat:"+chat, []string{ref}); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetAwarenessViewsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
}

func rc2AuditSQL(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("mysql", os.Getenv("AC2_TEST_MARIADB_DSN")+"ac2_test_models?parseTime=true")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func rc2AuditLine(i int, id, text string, secret bool) store.DeliveryLineEntry {
	return store.DeliveryLineEntry{Block: "block", Kind: "memory", LineIndex: i,
		MemoryIDs: []string{id}, Secret: secret, Runes: utf8.RuneCountInString(text)}
}

func TestWave3RC2PriorValueMaskedAcrossReads(t *testing.T) {
	testPriorValueMaskedAcrossReads(t, "n1", "balance", "EMBER42", "EMBER42", "from EMBER42")
}

func TestWave3RC3EmbeddedPriorValueMasked(t *testing.T) {
	testPriorValueMaskedAcrossReads(t, "n1", "balance", "EMBER42", "EMBER42 (old)", "from EMBER42")
}

func TestWave3RC4SubjectlessEmbeddedPriorValueMasked(t *testing.T) {
	testPriorValueMaskedAcrossReads(t, "", "balance", "EMBER42", "EMBER42 (old)", "from EMBER42")
}

func TestWave3RC5CrossSlotPriorValueMasked(t *testing.T) {
	testPriorValueMaskedAcrossReads(t, "n1", "position", "EMBER42 VALUE", "old EMBER42 VALUE (legacy)", "from EMBER42 VALUE")
}

func TestWave3RC5SlotCasePriorValueMasked(t *testing.T) {
	testPriorValueMaskedAcrossReads(t, "n1", "Balance", "IX3", "old IX3 (legacy)", "from IX3")
}

func TestWave3RC6CompositeSubjectEquivalentPriorMaskedHTTP(t *testing.T) {
	testPriorValueMaskedAcrossReads(t, "n1+n2", "position", "EMBER42 VALUE", "from EMBER42 VALUE", "moved", "n2,n1")
}

func TestWave3RC6KoreanParticleCrossSlotPriorMaskedHTTP(t *testing.T) {
	testPriorValueMaskedAcrossReads(t, "n1", "position", "EMBER42 VALUE", "이전 EMBER42 VALUE에서 이동", "EMBER42 VALUE로부터 변경")
}

func TestWave3RC7NameProtectedRelatedEffectHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc7-related-effect"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Scout"},{"id":"n3","name":"Keeper"},
		{"id":"n4","name":"Porter"},{"id":"n5","name":"Herald"},{"id":"n6","name":"Guide"},
		{"id":"n7","name":"Raven Vale","hide_from":["n1"]}],"memories":[
		{"id":"m1","kind":"event","body":"The bell rang."},
		{"id":"m2","kind":"event","body":"The scout arrived."},
		{"id":"m3","kind":"event","body":"The porter left."},
		{"id":"m4","kind":"event","body":"The guide sat down."},
		{"id":"m5","kind":"event","body":"The door moved.","effects":[
			{"about":"n3","slot":"상태","value":"Raven Vale이 열어 둠"}]}]}`)
	effect := first["memories/4"] + ".1"
	next := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m6","kind":"event","body":"The bell fell silent."},
		{"id":"m7","kind":"event","body":"The scout departed."},
		{"id":"m8","kind":"event","body":"The guide stood up."},
		{"id":"m9","kind":"fact","about":%q,"slot":"상태","body":"The door is shut.","was":[%q]}]}`,
		first["entities/2"], effect))
	id := next["memories/3"]
	path := fmt.Sprintf("/v2/memories/detail?chat_id=%s&turn_id=%d&id=%s", chat, scope[1].OwnSource().Turn, id)
	handler := rc2AuditHandler(h, h.st)
	raw := rc2AuditGET(t, handler, path, 200)
	if !strings.Contains(raw, `"id":`+strconv.Quote(effect)) || !strings.Contains(raw, "Raven Vale이 열어 둠") {
		t.Fatalf("unfiltered detail is missing the linked effect: %s", raw)
	}
	viewer := first["entities/0"]
	snapshot, err := h.db.ReadAwareness(t.Context(), "chat:"+chat)
	if err != nil {
		t.Fatal(err)
	}
	role := store.NewSpoilerRole(snapshot.Evaluator, []string{viewer})
	if role.Allows(effect) {
		t.Fatalf("player %s can read name-protected effect %s", viewer, effect)
	}
	rc2AuditRole(t, h, chat, viewer)
	raw = rc2AuditGET(t, handler, path, 200)
	if !strings.Contains(raw, `"spoiler_masked":true`) || strings.Contains(raw, effect) || strings.Contains(raw, "Raven Vale") {
		t.Fatalf("player detail exposed the linked effect: %s", raw)
	}
}

func testPriorValueMaskedAcrossReads(t *testing.T, about, slot, hidden, before, delta string, currentSubjects ...string) {
	t.Helper()
	h := hudFixture(t, "", 0)
	const chat = "rc2-balance"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, fmt.Sprintf(`{"entities":[{"id":"n1","type":"person","name":"Mina"},
		{"id":"n2","type":"person","name":"Observer"}],"memories":[
		{"id":"m1","kind":"event","body":"Initial balance","hide_from":["n2"],
		 "effects":[{"about":%q,"slot":"balance","value":%q}]}]}`, about, hidden))
	if len(currentSubjects) > 0 {
		refs := map[string]string{"n1": first["entities/0"], "n2": first["entities/1"]}
		about = memory.MapAboutParts(currentSubjects[0], func(_ int, ref string) string { return refs[ref] })
	} else if about != "" {
		about = first["entities/0"]
	}
	change := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"Public balance changed","effects":[
		 {"about":%q,"slot":%q,"before":%q,"delta":%q,"value":"PUBLIC43"}]}]}`, about, slot, before, delta))
	id := change["memories/0"]
	dr := r18Request()
	dr.Input = "What changed with the public balance?"
	dr.Secret = 0
	delivery, err := h.db.Deliver(scope, dr)
	if err != nil {
		t.Fatal(err)
	}
	for _, rendered := range []string{delivery.Block, delivery.WholeLine(slices.Index(delivery.IDs, id))} {
		if strings.Contains(rendered, hidden) || !strings.Contains(rendered, "PUBLIC43") {
			t.Fatalf("public delivery lost public value or disclosed prior value: %q (trace: %+v)", rendered, delivery.Trace)
		}
	}
	// A trace may have been written before delivery itself masked the prior.
	block := fmt.Sprintf("- Public balance changed: %s -> PUBLIC43 (%s)", before, delta)
	rows := []store.TraceRow{{ID: id, Turn: 2, Kind: "event", Result: "taken"}}
	ids := []string{id}
	memories, err := h.db.InjectedMemories("chat:"+chat, ids, scope, nil)
	if err != nil || len(memories) != 1 || len(memories[0].Effects) != 1 ||
		memories[0].Effects[0].Before != before || memories[0].Effects[0].Delta != delta || len(memories[0].Effects[0].Was) != 0 ||
		(about == "" && memories[0].Effects[0].About != "") {
		t.Fatalf("raw memory fixture: %+v %v", memories, err)
	}
	sum := store.DeliverySummary{IDs: ids, Memories: memories, LineMap: []store.DeliveryLineEntry{rc2AuditLine(0, id, block, false)}}
	deliveryID, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(), sum, block, rows)
	if err != nil {
		t.Fatal(err)
	}
	in := h.st.injected(chat, store.Delivery{IDs: ids, Block: block}, "", 1000, 0, 0, nil, false, nil, scope...)
	rc2AuditRole(t, h, chat, first["entities/1"])
	query := "?chat_id=" + chat
	handler := rc2AuditHandler(h, h.st)
	list := "/v2/memories" + query
	absent := rc2AuditGET(t, handler, list+"&q=NONEXISTENT_XYZ", 200)
	if got := rc2AuditGET(t, handler, list+"&q="+url.QueryEscape(hidden), 200); got != absent {
		t.Fatalf("hidden search differs from no matches: %s vs %s", got, absent)
	}
	detail := fmt.Sprintf("/v2/memories/detail%s&turn_id=%d&id=%s", query, scope[1].OwnSource().Turn, id)
	for _, path := range []string{list + "&q=PUBLIC43", detail} {
		raw := rc2AuditGET(t, handler, path, 200)
		if strings.Contains(raw, hidden) || !strings.Contains(raw, "PUBLIC43") {
			t.Fatalf("%s lost public value or disclosed prior value: %s", path, raw)
		}
	}
	raw := rc2AuditGET(t, handler, "/v2/deliveries/latest"+query, 200)
	if strings.Contains(raw, hidden) || !strings.Contains(raw, "PUBLIC43") {
		t.Fatalf("RAM delivery lost public value or disclosed prior value: %s", raw)
	}
	in.DeliveryID = deliveryID
	for _, st := range []*status{h.st, newStatus(h.db, h.st.mods, h.worker)} {
		handler := rc2AuditHandler(h, st)
		for _, path := range []string{"/v2/deliveries/latest" + query, fmt.Sprintf("/v2/memories/trace%s&delivery_id=%d", query, deliveryID)} {
			raw := rc2AuditGET(t, handler, path, 200)
			if strings.Contains(raw, hidden) || !strings.Contains(raw, "PUBLIC43") {
				t.Fatalf("%s lost public value or disclosed prior value: %s", path, raw)
			}
		}
	}
}

func TestWave3RC4ShortHiddenBalanceDoesNotSuppressUnrelatedLocation(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc4-location"
	scope, _ := injectionSeed(t, h, chat)
	first := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","type":"person","name":"Mina"},
		{"id":"n2","type":"person","name":"Observer"}],"memories":[
		{"id":"m1","kind":"event","body":"Initial balance","hide_from":["n2"],
		 "effects":[{"about":"n1","slot":"balance","value":"1"}]}]}`)
	change := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"Public location changed","effects":[
		 {"about":%q,"slot":"location","before":"Platform 12","value":"Platform 24"}]}]}`, first["entities/0"]))
	id := change["memories/0"]
	dr := r18Request()
	dr.Input = "What changed with Mina's public location?"
	dr.Secret = 0
	delivery, err := h.db.Deliver(scope, dr)
	if err != nil {
		t.Fatal(err)
	}
	line := delivery.WholeLine(slices.Index(delivery.IDs, id))
	if !strings.Contains(delivery.Block, "Platform 12") || !strings.Contains(line, "Platform 12") {
		t.Fatalf("public delivery lost the previous location: %q / %q (trace: %+v)", delivery.Block, line, delivery.Trace)
	}
	const traceLine = "Public location changed: Platform 12 -> Platform 24"
	in := h.st.injected(chat, store.Delivery{IDs: []string{id}, Block: traceLine}, "", dr.Chars, 0, 0, nil, false, nil, scope...)
	sum := store.DeliverySummary{IDs: []string{id}, Memories: in.Memories, LineMap: []store.DeliveryLineEntry{rc2AuditLine(0, id, traceLine, false)}}
	deliveryID, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(), sum, traceLine, []store.TraceRow{{ID: id, Result: "taken"}})
	if err != nil {
		t.Fatal(err)
	}
	in.DeliveryID = deliveryID
	rc2AuditRole(t, h, chat, first["entities/1"])
	query := "?chat_id=" + chat
	handler := rc2AuditHandler(h, h.st)
	for _, path := range []string{
		"/v2/memories" + query + "&q=Platform%2012",
		fmt.Sprintf("/v2/memories/detail%s&turn_id=%d&id=%s", query, scope[1].OwnSource().Turn, id),
	} {
		if raw := rc2AuditGET(t, handler, path, 200); !strings.Contains(raw, "Platform 12") {
			t.Fatalf("%s lost the previous location: %s", path, raw)
		}
	}
	for _, st := range []*status{h.st, newStatus(h.db, h.st.mods, h.worker)} {
		handler := rc2AuditHandler(h, st)
		for _, path := range []string{"/v2/deliveries/latest" + query, fmt.Sprintf("/v2/memories/trace%s&delivery_id=%d", query, deliveryID)} {
			raw := rc2AuditGET(t, handler, path, 200)
			var reply struct {
				Delivery struct {
					Block string `json:"block"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(raw), &reply); err != nil || reply.Delivery.Block != traceLine {
				t.Fatalf("%s lost the location trace line: %s (%v)", path, raw, err)
			}
		}
	}
}

func TestWave3RC2ScrubInvalidatesPersistedLineMap(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc2-scrub"
	const retired = "Retired line A1\nRetired line A2"
	scope, rows := injectionSeed(t, h, chat)
	rows[5] = memRow(5, "char", chat+"-a2", "g", retired)
	if _, err := h.pipe.Process([]observe.Record{memEvent(2, "beforeRequest", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","type":"person","name":"Viewer"}],"memories":[
		{"id":"m1","kind":"event","body":"Public A"},{"id":"m2","kind":"event","body":"Public B"},
		{"id":"m3","kind":"event","body":"Secret C","hide_from":["n1"]}]}`)
	a, b, c := ids["memories/0"], ids["memories/1"], ids["memories/2"]
	lines := []string{"Public A " + retired, "Public B", "Secret C"}
	block := strings.Join(lines, "\n")
	physical := strings.Split(block, "\n")
	sum := store.DeliverySummary{IDs: []string{a, b, c}, SecretIDs: []string{c},
		LineMap: []store.DeliveryLineEntry{rc2AuditLine(0, a, physical[0], false),
			rc2AuditLine(1, a, physical[1], false), rc2AuditLine(2, b, physical[2], false), rc2AuditLine(3, c, physical[3], true)},
		LineStats: &store.DeliveryLineStats{General: &store.DeliveryLaneStats{MemoryLines: 3}}}
	rowTrace := []store.TraceRow{{ID: a, Result: "taken"}, {ID: b, Result: "taken"}, {ID: c, Result: "taken", Secret: true}}
	id, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now(), sum, block, rowTrace)
	if err != nil {
		t.Fatal(err)
	}
	rc2AuditRole(t, h, chat, ids["entities/0"])
	query := "?chat_id=" + chat
	latest := "/v2/deliveries/latest" + query
	before := rc2AuditGET(t, rc2AuditHandler(h, h.st), latest, 200)
	if !strings.Contains(before, "Public B") || strings.Contains(before, "Secret C") {
		t.Fatalf("valid map control: %s", before)
	}

	rows[5] = memRow(5, "char", chat+"-a2", "g", "Replacement reply")
	if _, err := h.pipe.Process([]observe.Record{memEvent(3, "beforeRequest", chat, rows...)}); err != nil {
		t.Fatal(err)
	}
	after, err := h.db.ReadSpoilerTrace("chat:"+chat, id)
	if err != nil || after == nil || after.Block != "Public A \nPublic B\nSecret C" ||
		len(after.Summary.LineMap) != 0 || after.Summary.LineStats != nil {
		t.Fatalf("scrub did not invalidate persisted line metadata: %+v %v", after, err)
	}
	restarted := rc2AuditHandler(h, newStatus(h.db, h.st.mods, h.worker))
	assertMasked := func(id int64) {
		t.Helper()
		for _, path := range []string{latest, fmt.Sprintf("/v2/memories/trace%s&delivery_id=%d", query, id)} {
			raw := rc2AuditGET(t, restarted, path, 200)
			if strings.Contains(raw, "Secret C") || strings.Contains(raw, "Public B") {
				t.Fatalf("unverified physical lines escaped at %s: %s", path, raw)
			}
		}
	}
	assertMasked(id)
	// Emulate a trace written before transactional invalidation existed.
	staleID, err := h.db.SaveDeliveryTrace("chat:"+chat, time.Now().Add(time.Second), sum, after.Block, rowTrace)
	if err != nil {
		t.Fatal(err)
	}
	assertMasked(staleID)
	// Same physical count, with one out-of-date rune count.
	stale := slices.Clone(sum.LineMap)
	stale[2].Runes--
	if verifiedBlockMap(physical, stale) != nil {
		t.Fatal("stale rune count accepted")
	}
}

func TestWave2RC2PropRoleCannotOpenLockedVeil(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc2-props"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","type":"person","name":"Player"},{"id":"n2","type":"person","name":"Guard"}],
		"memories":[{"id":"m1","kind":"event","body":"The archive is sealed","hide_from":["n2"],
			"knows":[{"who":"n1","via":"direct","extent":"whole"}]}]}`)
	if err := h.db.SetPropsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	turnID := scope[0].OwnSource().Turn
	rows, err := h.db.PropTurnRows(t.Context(), "chat:"+chat, turnID, true)
	if err != nil || len(rows) != 2 {
		t.Fatalf("two source rows needed: %+v %v", rows, err)
	}
	props := []store.Prop{}
	for i, row := range rows {
		loc := store.SourceLocator{ChatID: row.ChatID, TurnID: row.TurnID, Turn: row.Turn, JobID: row.JobID,
			SourceSession: row.SourceSession, SourceTurn: row.SourceTurn, SourceKey: row.SourceKey,
			RowRole: row.RowRole, RowKey: row.RowKey, SpanUnit: "rune", Start: 0, End: 1}
		p, status, err := h.db.CreateProp(t.Context(), "chat:"+chat, store.Prop{
			Title: "Protected archive " + row.RowRole, MemoryID: ids["memories/0"], Secret: i == 0, Locator: loc})
		if err != nil || status != store.SourceAvailable {
			t.Fatalf("create %s: %s %v", row.RowRole, status, err)
		}
		props = append(props, p)
	}
	rc2AuditRole(t, h, chat, ids["entities/0"])
	handler := rc2AuditHandler(h, h.st)
	for _, include := range []bool{false, true} {
		flag, code, total := "0", 403, "0"
		if include {
			flag, code, total = "1", 200, "2"
		}
		query := "?chat_id=" + chat + "&include_secret=" + flag
		list := rc2AuditGET(t, handler, "/v2/props"+query, 200)
		turns := rc2AuditGET(t, handler, "/v2/props/turn-rows"+query+"&turn_id="+strconv.Itoa(turnID), 200)
		if !strings.Contains(list, `"total":`+total) || strings.Contains(list, "Protected archive") != include ||
			strings.Contains(turns, `"row_role":"user"`) != include || strings.Contains(turns, `"row_role":"assistant"`) != include {
			t.Fatalf("veil %s list: %s rows: %s", flag, list, turns)
		}
		for _, p := range props {
			raw := rc2AuditGET(t, handler, fmt.Sprintf("/v2/props/open%s&id=%d", query, p.ID), code)
			if strings.Contains(raw, p.Title) != include || strings.Contains(raw, `"text":`) != include {
				t.Fatalf("veil %s prop %d: %s", flag, p.ID, raw)
			}
		}
	}
}

func TestWave3RC2HiddenNameAndViaHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc2-name"
	const protected = "Hidden Librarian"
	const privateVia = "SECRET_QUOTE_999"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","type":"person","name":"Viewer"},{"id":"n2","type":"person","name":"Guard"},
		{"id":"n3","type":"person","name":"Hidden Librarian","hide_from":["n1"]},
		{"id":"n4","type":"person","name":"Disclosed Name"},
		{"id":"n5","type":"person","name":"Hidden Alias","hide_from":["n1"]}],
		"memories":[
		{"id":"m1","kind":"fact","body":"The meeting moved","hide_from":["n2","n3"]},
		{"id":"m2","kind":"fact","body":"A second meeting moved","hide_from":["n1","n2"]}]}`)
	viewer, learner, target := ids["entities/0"], ids["entities/2"], ids["memories/1"]
	keep, alias := ids["entities/3"], ids["entities/4"]
	if _, err := h.db.MergeNames("chat:"+chat, keep, alias); err != nil {
		t.Fatal(err)
	}
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[
		{"ref":%q,"knows":[{"who":%q,"via":"report citing SECRET_QUOTE_999","extent":"whole"}]},
		{"ref":%q,"knows":[{"who":%q,"via":"report citing SECRET_QUOTE_999","extent":"whole"}]}]}`, ids["memories/0"], learner, target, viewer))
	query := "?chat_id=" + chat
	names := "/v2/names" + query
	handler := rc2AuditHandler(h, h.st)
	before := rc2AuditGET(t, handler, names, 200)
	if !strings.Contains(before, protected) || !strings.Contains(before, "Hidden Alias") ||
		!strings.Contains(before, `"merge":`+strconv.Quote(alias)) {
		t.Fatalf("names, aliases and merge fixture missing: %s", before)
	}
	rc2AuditRole(t, h, chat, viewer)
	turnID := scope[1].OwnSource().Turn
	unmaskedDiff, err := h.db.ReadTurnAwarenessDiff(t.Context(), "chat:"+chat, turnID)
	if err != nil || len(unmaskedDiff.Items) != 2 {
		s, readErr := h.db.ReadAwareness(t.Context(), "chat:"+chat)
		t.Fatalf("unfiltered learner fixture: %+v %v; refs: %v; known: %+v (%v)", unmaskedDiff, err, ids, s.Known.Awareness, readErr)
	}
	diff := fmt.Sprintf("/v2/awareness/turn-diff%s&turn_id=%d", query, turnID)
	audit := "/v2/awareness/character" + query + "&person_ref="
	for _, path := range []string{names, diff, audit + viewer + "&include_secret=0", audit + viewer + "&include_secret=1"} {
		raw := rc2AuditGET(t, handler, path, 200)
		for _, hidden := range []string{protected, "Hidden Alias", privateVia, strconv.Quote(learner), strconv.Quote(alias)} {
			if strings.Contains(raw, hidden) {
				t.Fatalf("%s leaked %q: %s", path, hidden, raw)
			}
		}
		if path != names && (!strings.Contains(raw, `"via":"other"`) || !strings.Contains(raw, target)) {
			t.Fatalf("%s lost the visible advance: %s", path, raw)
		}
	}
	rc2AuditGET(t, handler, audit+learner, 404)
}

func TestWave3RC2GraphCharacterTurnDiffAgreeOnPartial(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc2-partial"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","type":"person","name":"Mina"}],
		"memories":[{"id":"m1","kind":"event","body":"The gate is unlocked","hide_from":["n1"]}]}`)
	person, target := ids["entities/0"], ids["memories/0"]
	injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"guess","extent":"partial"}]}]}`, target, person))
	if err := h.db.SetAwarenessViewsEnabled(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	query := "?chat_id=" + chat
	for _, check := range []struct{ path, want string }{
		{"/v2/memories/graph" + query, strconv.Quote(person) + `:"partial"`},
		{"/v2/awareness/character" + query + "&person_ref=" + person, `"state":"partial"`},
		{fmt.Sprintf("/v2/awareness/turn-diff%s&turn_id=%d", query, scope[1].OwnSource().Turn), `"after_state":"partial"`},
	} {
		raw := rc2AuditGET(t, handler, check.path, 200)
		if !strings.Contains(raw, target) || !strings.Contains(raw, check.want) {
			t.Fatalf("%s gave a different classification: %s", check.path, raw)
		}
	}
}

func TestWave3RC2RuntimeOmitsPreprocessTrace(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc2-runtime"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","type":"person","name":"Viewer"}],
		"memories":[{"id":"m1","kind":"event","body":"Hidden runtime fixture","hide_from":["n1"]}]}`)
	id := ids["memories/0"]
	rc2AuditRole(t, h, chat, ids["entities/0"])
	record := &store.PreprocessRecord{Ran: store.PreprocessJev, Added: 1, Trace: &store.PreprocessTrace{
		WideIDs: []string{id}, SceneGap: &store.SceneGapDiag{PrioritizedIDs: []string{id}},
	}}
	in := h.st.injected(chat, store.Delivery{Preprocess: record}, "", 1000, 1000, 0, nil, false, nil, scope...)
	raw := rc2AuditGET(t, rc2AuditHandler(h, h.st), "/v2/runtime?chat_id="+chat, 200)
	if !strings.Contains(raw, `"ran":"jev"`) || strings.Contains(raw, strconv.Quote(id)) || strings.Contains(raw, "prioritized_ids") || in.Preprocess.Trace == nil {
		t.Fatalf("runtime summary or underlying detailed trace is wrong: %s", raw)
	}
}

func TestWave2RC2DisabledPropsSkipAwarenessRead(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc2-disabled-props"
	scope, _ := injectionSeed(t, h, chat)
	ids := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","type":"person","name":"Viewer"}]}`)
	rc2AuditRole(t, h, chat, ids["entities/0"])
	conn := rc2AuditSQL(t)
	// Any attempt to resolve the role (and then hydrate it) now fails.
	if _, err := conn.Exec("DROP TABLE chat_spoiler_roles"); err != nil {
		t.Fatal(err)
	}
	handler := rc2AuditHandler(h, h.st)
	query := "?chat_id=" + chat
	if raw := rc2AuditGET(t, handler, "/v2/props"+query, 200); !strings.Contains(raw, `"enabled":false`) {
		t.Fatal(raw)
	}
	rc2AuditGET(t, handler, "/v2/props/open"+query+"&id=1", 409)
	rc2AuditGET(t, handler, fmt.Sprintf("/v2/props/turn-rows%s&turn_id=%d", query, scope[0].OwnSource().Turn), 409)
}
