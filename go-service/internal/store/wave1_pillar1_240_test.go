package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"github.com/go-sql-driver/mysql"
)

func TestWave1SourceSpanCoordinates(t *testing.T) {
	for _, tc := range []struct {
		unit       string
		start, end int
		want       string
	}{
		{"rune", 1, 3, "😀글"}, {"utf16", 1, 4, "😀글"}, {"utf16", 2, 4, ""},
		{"utf16", 1, 2, ""}, {"rune", 0, 4, ""}, {"byte", 0, 1, ""},
		{"rune", -1, 2, ""}, {"rune", 1, 1, ""},
	} {
		got, ok := sourceSpanText("한😀글", tc.unit, tc.start, tc.end)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%+v resolved as %q, %t", tc, got, ok)
		}
	}
	if got := sourceHash("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(got)
	}
}

func TestWave1SourceLocatorMariaDB(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	config, err := mysql.ParseDSN(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	config.InterpolateParams = true
	connector, err := mysql.NewConnector(config)
	if err != nil {
		t.Fatal(err)
	}
	meter := &traceReadMeter{}
	locatorDB := &DB{sql: sql.OpenDB(traceMeterConnector{connector, meter})}
	t.Cleanup(func() { locatorDB.Close() })
	const original = "한😀글 DISCARDED ORIGINAL"
	turn := detailFixtureTurn(7, "original")
	turn.Responses[0].Revisions[0].Data = original
	turn.Members[0].Data = "한😀글 user"
	s := lifecycle.Restore("chat:wave1-locator", []*lifecycle.Turn{turn}, nil)
	detailSaveSession(t, db, s)
	src := memory.SourceOf(s.Key, turn)
	job, _ := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"event","body":"Locator controls"}]}`)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.sql.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO raw_observations (received_at,receive_seq,chat_id,event) VALUES(NOW(),1,?,?)`, s.Key, `{"data":"`+original+`"}`)
	base := SourceLocator{ChatID: s.Key, TurnID: 7, Turn: 999, JobID: job.ID, SourceSession: s.Key, SourceTurn: 7, SourceKey: src.Key(),
		RowRole: "assistant", RowKey: turn.Responses[0].Key, SpanUnit: "rune", Start: 1, End: 3}
	anchor := func(draft SourceLocator) SourceLocator {
		t.Helper()
		loc, status, err := locatorDB.LocateSourceSpan(ctx, draft.ChatID, draft)
		if status != SourceAvailable || err != nil {
			t.Fatalf("anchor %+v: %s, %v", draft, status, err)
		}
		return loc
	}
	resolve := func(chat string, loc SourceLocator, status SourceLocatorStatus, text string) {
		t.Helper()
		got, err := locatorDB.ResolveSourceLocator(ctx, chat, loc)
		if err != nil || got != (SourceLocatorResult{Status: status, Text: text}) {
			t.Fatalf("resolve %s/%s: %+v, %v, want %s %q", chat, loc.RevisionID, got, err, status, text)
		}
	}
	runeLoc := anchor(base)
	if runeLoc.Turn != 1 || runeLoc.TurnID != 7 {
		t.Fatalf("display ordinal and persistent turn were conflated: %+v", runeLoc)
	}
	resolve(s.Key, runeLoc, SourceAvailable, "😀글")
	utfDraft := base
	utfDraft.SpanUnit, utfDraft.End = "utf16", 4
	utfLoc := anchor(utfDraft)
	resolve(s.Key, utfLoc, SourceAvailable, "😀글")
	if runeLoc.ContentHash != utfLoc.ContentHash || runeLoc.RevisionID == "" {
		t.Fatalf("unit binding: %+v / %+v", runeLoc, utfLoc)
	}
	wire, err := json.Marshal(runeLoc)
	if err != nil || strings.Contains(string(wire), "😀") || strings.Contains(string(wire), "DISCARDED") {
		t.Fatalf("locator contains source text: %s, %v", wire, err)
	}
	wrongOffset := utfLoc
	wrongOffset.Start = 2
	resolve(s.Key, wrongOffset, SourceUnverified, "")
	wrongHash := runeLoc
	wrongHash.ContentHash = sourceHash("unrelated")
	resolve(s.Key, wrongHash, SourceUnverified, "")
	resolve("chat:someone-else", runeLoc, SourceOutOfScope, "")
	foreign := runeLoc
	foreign.ChatID = "chat:someone-else"
	resolve(foreign.ChatID, foreign, SourceOutOfScope, "")

	// The child may read its own authorized copy, using the child's row key.
	childTurn := detailFixtureTurn(12, "original")
	childTurn.Members[0].Data = turn.Members[0].Data
	childTurn.Responses[0].Revisions[0].Data = original
	child := lifecycle.Restore("chat:wave1-child", []*lifecycle.Turn{childTurn}, nil)
	child.BranchOf = [2]string{s.Key, turn.Responses[1].Key}
	copySource, _ := json.Marshal(src)
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{12: {Own: memory.WholeSourceOf(child.Key, childTurn).Key(), Source: string(copySource)}})
	detailSaveSession(t, db, child)
	childDraft := base
	childDraft.ChatID, childDraft.TurnID, childDraft.RowKey, childDraft.Inherited = child.Key, childTurn.ID, childTurn.Responses[0].Key, true
	childLoc := anchor(childDraft)
	resolve(child.Key, childLoc, SourceAvailable, "😀글")

	userDraft := base
	userDraft.RowRole, userDraft.RowKey = "user", turn.Members[0].Key
	userLoc := anchor(userDraft)
	resolve(s.Key, userLoc, SourceAvailable, "😀글")
	turn.Responses[0].Off = true
	detailSaveSession(t, db, s)
	resolve(s.Key, runeLoc, SourceOutOfScope, "")
	turn.Responses[0].Off = false
	turn.Members[0].Data = "한😎말 user"
	turn.Responses[0].Revisions = append(turn.Responses[0].Revisions, lifecycle.Revision{Seq: 2, Data: "한😎말 SAME OFFSET EDIT", GenerationID: "g1"})
	detailSaveSession(t, db, s)
	resolve(s.Key, userLoc, SourceRevised, "")
	resolve(s.Key, runeLoc, SourceRevised, "")
	resolve(child.Key, childLoc, SourceAvailable, "😀글")

	for i, tc := range []struct{ generation, body string }{{"reroll-1", original}, {"reroll-2", original}, {"reroll-3", "a different reply"}} {
		row := turn.Responses[0]
		row.Gen = tc.generation
		row.Revisions = append(row.Revisions, lifecycle.Revision{Seq: len(row.Revisions) + 1, Data: tc.body, GenerationID: row.Gen})
		detailSaveSession(t, db, s)
		resolve(s.Key, runeLoc, SourceRerolled, "")
		if i == 0 {
			current := memory.SourceOf(s.Key, turn)
			activeJob, _ := detailSave(t, db, current, `{"memories":[{"id":"m1","kind":"event","body":"A repeat of the anchored reply"}]}`)
			currentLoc := base
			currentLoc.JobID, currentLoc.SourceKey = activeJob.ID, current.Key()
			runeLoc = anchor(currentLoc)
		}
	}
	turn.Inactive = true
	detailSaveSession(t, db, s)
	resolve(s.Key, runeLoc, SourceDeleted, "")
	var raw string
	if err := db.sql.QueryRow(`SELECT event FROM raw_observations WHERE chat_id=?`, s.Key).Scan(&raw); err != nil || !strings.Contains(raw, original) {
		t.Fatalf("discarded raw text control: %q, %v", raw, err)
	}
	for _, q := range meter.queries {
		if strings.Contains(q, "raw_observations") || strings.Contains(q, "gen_job_payloads") || strings.Contains(q, "SELECT source FROM gen_jobs") {
			t.Fatalf("locator consulted historical text storage: %s", q)
		}
	}
	if len(meter.queries) == 0 {
		t.Fatal("locator query trace is empty")
	}
}

func TestWave1DetailReferenceFields(t *testing.T) {
	m := memory.Memory{At: "M7", About: "N1+N2,M3.1", Basis: &memory.Basis{Ref: "M2", From: "N6, M8, N4"},
		Was: memory.Refs{"M9"}, Scene: "S1", Effects: []memory.Effect{{Was: memory.Refs{"M12.2"}}}}
	want := []detailRef{{"at", "M7"}, {"basis.ref", "M2"}, {"was.0", "M9"}, {"scene", "S1"}, {"effects", "M11.1"},
		{"effects.1.was.0", "M12.2"}, {"about", "N1"}, {"about", "N2"}, {"about", "M3.1"},
		{"basis.from", "N6"}, {"basis.from", "M8"}, {"basis.from", "N4"}}
	if got := detailRefs("M11", m); !slices.Equal(got, want) {
		t.Fatalf("refs: %+v, want %+v", got, want)
	}
}

func TestWave1DetailRetiredProvenanceMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, original := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Theo"}],"memories":[{"id":"m1","kind":"fact","about":"Depot","slot":"code","body":"Original violet cipher.","hide_from":["n1"]}]}`)
	root := original.Memories[0]
	_, intermediate := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"Courier","slot":"route","body":"Original marsh rendezvous.","hide_from":["Mira"],"basis":{"ref":%q}}]}`, root.ID))
	mid := intermediate.Memories[0]
	_, pinned := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Sera","about":%q,"body":"The courier is still expected.","basis":{"ref":%q,"from":[%q,%q],"via":"hearsay"}},
		{"id":"m2","kind":"view","owner":"Sera","body":"Check the courier's directions.","basis":{"ref":%q}}]}`,
		root.ID+","+original.Names[0].ID, mid.ID, root.ID, mid.ID, mid.ID))
	leaf := pinned.Memories[0]
	bridge := pinned.Memories[1]
	for _, m := range pinned.Memories {
		if _, err := db.SetMemoryHold(s.Key, m.ID, HoldPin); err != nil {
			t.Fatal(err)
		}
	}
	check := func(status string) {
		t.Helper()
		d := detailGet(t, db, s.Key, turnSource(s, 2).Turn, leaf.ID)
		if !d.Secret {
			t.Fatalf("lost inherited protection: %+v", d)
		}
		for _, want := range []struct{ id, field, status string }{
			{root.ID, "about", "available"}, {root.ID, "basis.from", "available"}, {mid.ID, "basis.ref", status}, {mid.ID, "basis.from", status},
		} {
			i := slices.IndexFunc(d.Related, func(r DetailRelated) bool { return r.ID == want.id && r.Field == want.field })
			if i < 0 || d.Related[i].Status != want.status || !d.Related[i].Secret {
				t.Fatalf("want %+v in %+v", want, d.Related)
			}
			if r := d.Related[i]; r.Status == "retired" && (r.Memory != nil || r.Effect != nil || r.Locator != nil) {
				t.Fatalf("retired evidence exposed readable text: %+v", r)
			}
		}
		out := p1Delivery(t, db, s, 4000, leaf, bridge)
		p1Want(t, out, leaf, 4000, true)
		p1Want(t, out, bridge, 4000, true)
		if line := lineOf(out, bridge.ID); !strings.Contains(line, "Mira") || status == "retired" && strings.Contains(line, mid.Body) {
			t.Fatalf("retired path dropped its audience or exposed the old body: %q", line)
		}
	}
	check("available")
	p1Remake(t, db, turnSource(s, 1), `{"memories":[{"id":"m1","kind":"fact","about":"Courier","slot":"route","body":"A new hillside rendezvous.","hide_from":["Mira"]}]}`)
	check("retired")
}

func TestWave1AtomicDeliveryBudgets(t *testing.T) {
	for _, tc := range []struct {
		body   string
		secret bool
	}{
		{"Cross the checkpoint only if Mina approves, except during the night watch.", false},
		{"문을 열어도 된다. 다만 경비의 허락이 없으면 출입 금지.", true},
	} {
		m := memory.Memory{Kind: "event", Body: tc.body, Roles: &memory.Roles{Speaker: memory.Who{"Mina"}, Listener: memory.Who{"Guard"}}}
		if tc.secret {
			m.Awareness.HideFrom = memory.Who{"Visitor"}
		}
		for _, lazy := range []bool{false, true} {
			f := &contrastFixture{memories: []memory.Memory{m}, jobs: []int64{1}, holds: map[int64]string{1: HoldPin}}
			db := fixtureDB(t, f)
			req := DeliveryRequest{Chars: 4000, Secret: 4000, LazyWhole: lazy}
			wide := bundleDelivery(t, db, ledgerScope(1), req)
			size := wide.Chars
			if tc.secret {
				size = wide.SecretChars
			}
			if size == 0 || len(wide.IDs) != 1 {
				t.Fatalf("fixture selected no line: %+v", wide)
			}
			for delta := -1; delta <= 1; delta++ {
				if tc.secret {
					req.Secret = size + delta
				} else {
					req.Chars = size + delta
				}
				got := bundleDelivery(t, db, ledgerScope(1), req)
				if delta < 0 {
					if len(got.Lines) != 0 || got.WholeLine(0) != "" || strings.Contains(got.Block, strings.Fields(tc.body)[0]) {
						t.Fatalf("emitted a fragment at %d: %+v", size+delta, got)
					}
					continue
				}
				for _, line := range []string{got.Block, got.WholeLine(0)} {
					if !strings.Contains(line, tc.body) || !strings.Contains(line, "speaker Mina listener Guard") {
						t.Fatalf("lost atomic context at %d: %q", size+delta, line)
					}
				}
				if got.Chars > req.Chars || got.SecretChars > req.Secret || got.SecretIDs["M1"] != tc.secret {
					t.Fatalf("wrong lane or charge: %+v", got)
				}
			}
		}
	}
}

func TestWave1ConfirmedDedupLineMap(t *testing.T) {
	anchor := memory.Memory{Kind: "event", Body: "Mina waited at the gate."}
	statement := memory.Memory{Kind: "fact", At: "M1", About: "Mina", Body: "Mina will open it only if Guard agrees.",
		Roles: &memory.Roles{Speaker: memory.Who{"Mina"}, Listener: memory.Who{"Guard"}}}
	quote, hearsay, reversed, hidden, otherAt := statement, statement, statement, statement, statement
	quote.Q = "Direct quote"
	hearsay.Basis = &memory.Basis{From: "Courier, Witness", Via: "hearsay"}
	reversed.Roles = &memory.Roles{Speaker: memory.Who{"Guard"}, Listener: memory.Who{"Mina"}}
	hidden.Awareness.HideFrom = memory.Who{"Visitor"}
	otherAt.At = "M10"
	f := &contrastFixture{memories: []memory.Memory{anchor, statement, statement, quote, hearsay, reversed, hidden, hidden, otherAt, anchor,
		{Kind: "fact", Body: "No new information."}, {Kind: "event", Body: "... !"}, statement},
		jobs: []int64{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2}, holds: map[int64]string{}}
	for i := range f.memories {
		f.holds[int64(i+1)] = HoldPin
	}
	d := bundleDelivery(t, fixtureDB(t, f), ledgerScope(2), DeliveryRequest{Input: "What did Mina say?", Chars: 5000, Secret: 5000,
		Body: []string{"   ", "...", "No relevant information", "body fixture"}})
	wave0CheckLineCoverage(t, d)
	for _, want := range []struct {
		ids    []string
		secret bool
	}{{[]string{"M2", "M3"}, false}, {[]string{"M7", "M8"}, true}} {
		for _, block := range []string{"block", "retained_block"} {
			if block == "retained_block" && !want.secret {
				continue
			}
			if !slices.ContainsFunc(d.LineMap, func(e DeliveryLineEntry) bool {
				return e.Block == block && e.Kind == "memory" && e.Secret == want.secret && e.SourceTurn == 1 &&
					len(e.MemoryIDs) == 2 && slices.Contains(e.MemoryIDs, want.ids[0]) && slices.Contains(e.MemoryIDs, want.ids[1])
			}) {
				t.Fatalf("missing merged provenance %v in %s: %+v", want.ids, block, d.LineMap)
			}
		}
	}
	for _, id := range []string{"M4", "M5", "M6", "M9", "M13"} {
		if !slices.Contains(d.IDs, id) {
			t.Errorf("distinct record %s was merged or dropped: %v", id, d.IDs)
		}
	}
	if !strings.Contains(d.Block, "speaker Mina listener Guard") || !strings.Contains(lineOf(d, "M6"), "speaker Guard listener Mina") || !strings.Contains(lineOf(d, "M5"), "from Courier, Witness") ||
		strings.Contains(d.Block, "No new information") || strings.Contains(d.Block, "...") || !strings.Contains(d.Block, "body fixture") {
		t.Fatalf("minimum context or boilerplate: %s", d.Block)
	}
}

func TestWave1DedupPerspectives(t *testing.T) {
	parent := &memory.KnownMemory{ID: "M1", Memory: memory.Memory{Kind: "event"}}
	base := memory.KnownMemory{ID: "M2", Job: 1, Memory: memory.Memory{Kind: "view", At: " M01 ", About: "N04+N5", Body: "It was a  warning.", Owner: "N1"}}
	byID := map[string]*memory.KnownMemory{parent.ID: parent}
	key := func(m *memory.KnownMemory) string {
		return confirmedDeliveryKey(m, renderedRecord{}, m.Body, false, byID)
	}
	copy := base
	copy.ID, copy.At, copy.About, copy.Body = "M3", "M1", "N4, N5", "It was a warning."
	if key(&base) == "" || key(&base) != key(&copy) {
		t.Fatal("identical normalized source, event, subjects and body were not confirmed")
	}
	for _, mutate := range []func(*memory.KnownMemory){
		func(m *memory.KnownMemory) { m.Owner = "N2" },
		func(m *memory.KnownMemory) { m.Unlike = memory.Refs{"M2"} },
		func(m *memory.KnownMemory) { m.Basis = &memory.Basis{From: "N5"} },
		func(m *memory.KnownMemory) { m.Q = "A direct quotation" },
		func(m *memory.KnownMemory) { m.To = memory.Who{"N6"} },
	} {
		other := copy
		mutate(&other)
		if key(&other) == key(&base) {
			t.Fatalf("distinct viewpoint or evidence accepted: %+v", other)
		}
	}
}

func TestWave1DedupMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, items := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Mina"}],"memories":[
		{"id":"m1","kind":"event","body":"Mina approached the gate."},
		{"id":"m2","kind":"fact","at":"m1","about":"n1","body":"Mina holds the gate key."},
		{"id":"m3","kind":"fact","at":"m1","about":"n1","body":"Mina holds the gate key."},
		{"id":"m4","kind":"fact","at":"m1","about":"n1","body":"Mina holds the gate key.","q":"I hold the gate key"}]}`)
	if len(items.Memories) != 4 {
		t.Fatalf("expected four stored records: %+v", items.Memories)
	}
	for _, m := range items.Memories {
		if _, err := db.SetMemoryHold(s.Key, m.ID, HoldPin); err != nil {
			t.Fatal(err)
		}
	}
	d := p1Delivery(t, db, s, 4000, items.Memories...)
	wave0CheckLineCoverage(t, d)
	a, b, quote := items.Memories[1].ID, items.Memories[2].ID, items.Memories[3].ID
	if !slices.ContainsFunc(d.LineMap, func(e DeliveryLineEntry) bool {
		return e.Block == "block" && e.Kind == "memory" && len(e.MemoryIDs) == 2 && slices.Contains(e.MemoryIDs, a) && slices.Contains(e.MemoryIDs, b)
	}) || !slices.Contains(d.IDs, quote) || len(d.IDs) != 3 {
		t.Fatalf("dedup of persisted records: %v, %+v\n%s", d.IDs, d.LineMap, d.Block)
	}
}

func TestWave1SupplementSafety(t *testing.T) {
	const longCondition = "Access to the eastern warehouse is granted on weekdays unless the owner withdraws consent."
	const koreanCondition = "협회 회원에게만 동쪽 창고를 개방한다는 방침을 공식으로 여러 차례 공지했다. 다만 관리자의 별도 허락 없이는 출입 금지."
	for _, body := range []string{longCondition, koreanCondition} {
		if clipRunes(body) != "" {
			t.Fatalf("clipped a qualifier: %q", clipRunes(body))
		}
	}
	prior := memory.KnownMemory{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "fact", Body: longCondition}}
	cur := memory.KnownMemory{ID: "M2", Turn: 2, Memory: memory.Memory{Kind: "fact", Body: "The opening hours changed.", Was: memory.Refs{"M1"}}}
	byID, sup := map[string]*memory.KnownMemory{"M1": &prior}, map[string]bool{"M1": true}
	secret := []memory.KnownAwareness{hiddenFrom("M1", "Theo", 1)}
	protection := func(string) ([]memory.KnownAwareness, bool) { return secret, len(secret) > 0 }
	if got := formerlyText(cur, secret, byID, sup, nil, protection, nil); got != "" {
		t.Errorf("formerly truncated a consent clause: %q", got)
	}
	prior.Body = "Open only if Mina agrees."
	if got := formerlyText(cur, secret, byID, sup, nil, protection, nil); !strings.Contains(got, prior.Body) {
		t.Errorf("complete, same-audience formerly clause is missing: %q", got)
	}
	for _, tc := range []struct {
		holds map[string]string
		rows  []memory.KnownAwareness
	}{
		{map[string]string{"M1": HoldMute}, secret},
		{nil, []memory.KnownAwareness{hiddenFrom("M2", "Mira", 2)}},
		{nil, nil},
	} {
		if got := formerlyText(cur, tc.rows, byID, sup, tc.holds, protection, nil); got != "" {
			t.Errorf("unauthorized formerly: %q", got)
		}
	}
	prior.To = memory.Who{"Mina"}
	if got := formerlyText(cur, secret, byID, sup, nil, protection, nil); got != "" {
		t.Fatalf("formerly separated a statement from its recipient: %q", got)
	}
	base := ledgerEvent("M1", 1, "예산을 확인했다", memory.Effect{About: "N1", Slot: "고료", Value: "450만 원"})
	middle := ledgerEvent("M2", 2, "일부를 송금했다", memory.Effect{About: "N1", Slot: "고료", Value: "410만 원", Before: "450만 원", Delta: "-40만 원"})
	latest := ledgerEvent("M3", 3, "잔금을 송금했다", memory.Effect{About: "N1", Slot: "고료", Value: "390만 원", Before: "410만 원", Delta: "-20만 원", Was: memory.Refs{"M2.1"}})
	latest.Was = memory.Refs{"M1.1"}
	k := memory.Known{Memories: []memory.KnownMemory{base, middle, latest}}
	if e := ledgerOf(k, 1, "세아 고료", map[string]string{"M2": HoldMute}); len(e) != 0 {
		t.Fatalf("numeric bridge crossed a muted intermediate: %+v", e)
	}
	k.Memories[2].Effects[0].Was = memory.Refs{"M1.1"}
	k.Memories[2].Was = memory.Refs{"M2.1"}
	if e := ledgerOf(k, 2, "세아 고료", nil); slices.ContainsFunc(e, func(e ledgerEntry) bool { return e.missingResult || strings.Contains(e.said, "410만 원") }) {
		t.Fatalf("conflicting effect-level was admitted history from the wrong slot: %+v", e)
	}
	k.Memories[2].Effects[0].Delta = longCondition
	if e := ledgerOf(k, 3, "세아 고료", nil); slices.ContainsFunc(e, func(e ledgerEntry) bool { return e.latest == "M3" }) {
		t.Fatalf("ledger admitted a partial conditional delta: %+v", e)
	}
}

func TestWave1FormerlyClauseBudget(t *testing.T) {
	const prior = "Open only if Mina agrees."
	for _, secret := range []bool{false, true} {
		f := &contrastFixture{memories: []memory.Memory{
			{Kind: "fact", About: "N1", Slot: "status", Body: prior},
			{Kind: "fact", About: "N1", Slot: "status", Body: "The opening hours changed.", Was: memory.Refs{"M1"}},
		}, jobs: []int64{1, 2}, holds: map[int64]string{2: HoldPin}}
		if secret {
			f.memories[0].Awareness.HideFrom = memory.Who{"Theo"}
			f.memories[1].Awareness.HideFrom = memory.Who{"Theo"}
		}
		db := fixtureDB(t, f)
		req := DeliveryRequest{Input: "What are the opening hours?", Chars: 4000, Secret: 4000, LazyWhole: true}
		wide := bundleDelivery(t, db, ledgerScope(2), req)
		if len(wide.IDs) != 1 || !strings.Contains(wide.WholeLine(0), "(formerly T1: "+prior+")") {
			t.Fatalf("formerly control, secret=%t: %s", secret, wide.Block)
		}
		for delta := -1; delta <= 1; delta++ {
			if secret {
				req.Secret = wide.SecretChars + delta
			} else {
				req.Chars = wide.Chars + delta
			}
			d := bundleDelivery(t, db, ledgerScope(2), req)
			line := d.WholeLine(0)
			if len(d.IDs) != 1 || strings.Contains(line, "formerly") != (delta >= 0) || strings.Contains(line, prior) != (delta >= 0) ||
				strings.Contains(d.Block, prior) != (delta >= 0) || d.Chars > req.Chars || d.SecretChars > req.Secret {
				t.Fatalf("secret=%t, delta=%d: %q; %s", secret, delta, line, d.Block)
			}
		}
	}
}

func TestWave1SupplementSafetyMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, first := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Mina","type":"person"}],"memories":[{"id":"m1","kind":"event","body":"Mina checked the safe.","effects":[{"about":"n1","slot":"balance","value":"420 credits"}]}]}`)
	prior, name := first.Memories[0].ID, first.Names[0].ID
	_, second := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":%q,"effects":[{"about":%q,"slot":"balance","before":"420 credits","value":"380 credits","delta":"-40 credits","was":[%q]}]}]}`,
		strings.Repeat("Mina reviewed the bank transaction. ", 40), name, prior+".1"))
	latest := second.Memories[0].ID
	scope := memory.ScopeOf(s)
	req := DeliveryRequest{Input: "Mina balance", Payload: printsOf(turnSource(s, 8)), Chars: 400, Secret: 0, LazyWhole: true}
	control := bundleDelivery(t, db, scope, req)
	if !strings.Contains(strings.Join(control.Ledger, "\n"), "formerly T1: 420 credits") {
		t.Fatalf("expected a readable ledger control: %+v\n%s", control.Ledger, control.Block)
	}
	if _, err := db.SetMemoryHold(s.Key, prior, HoldMute); err != nil {
		t.Fatal(err)
	}
	for _, chars := range []int{400, 4000} {
		req.Chars = chars
		got := bundleDelivery(t, db, scope, req)
		if len(got.SecretLedger) != 0 || got.SecretChars != 0 || strings.Contains(got.Block, "420 credits") {
			t.Fatalf("muted value leaked at %d: %s", chars, got.Block)
		}
		if i := slices.Index(got.IDs, latest); chars == 4000 && (i < 0 || strings.Contains(got.WholeLine(i), "420 credits")) {
			t.Fatalf("WholeLine did not preserve the active-value boundary: %q", got.WholeLine(i))
		}
	}
}

func TestWave1AwarenessPlacement(t *testing.T) {
	k := memory.Known{Memories: []memory.KnownMemory{
		{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Body: "Mira closed the depot."}},
		{ID: "M2", Turn: 1, Memory: memory.Memory{Kind: "fact", Body: "The key is gone.", At: "M1"}},
	}, Awareness: []memory.KnownAwareness{hiddenFrom("M1", "Theo", 1)}}
	e := NewAwarenessEvaluator(k, nil)
	for _, p := range []AwarenessPlacement{{}, {AlongsideParent: true}, {Completes: "M1"}, {Pinned: true}} {
		got, ok := e.RecordProtection("M2", p)
		if !ok || !got.Retained || !got.Protected() || got.SecretLane != (p.Completes != "" || p.Pinned) || got.Inherited == got.SecretLane {
			t.Fatalf("placement %+v: %+v", p, got)
		}
	}
	if _, ok := e.RecordProtection("M99", AwarenessPlacement{}); ok {
		t.Fatal("unscoped ID was evaluated as a record")
	}
}

func TestWave1AwarenessMatchesDeliverMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, items := detailSave(t, db, turnSource(s, 0), `{"entities":[
		{"id":"n1","name":"Theo","type":"person"}, {"id":"n2","name":"Night Courier","same_as":"n1","how":"disguise","unaware":["Visitor"]},
		{"id":"n3","name":"Raven","hide_from":["n1"]}],"memories":[
		{"id":"m1","kind":"event","body":"Mina hid the depot key.","hide_from":["n1"]},
		{"id":"m2","kind":"fact","at":"m1","body":"The brass key is under the bench."},
		{"id":"m3","kind":"view","owner":"Mina","body":"The search should start near the depot.","basis":{"ref":"m2"}},
		{"id":"m4","kind":"fact","about":"n3","body":"Raven moved to the southern wharf."},
		{"id":"m5","kind":"event","body":"The town bell sounded at noon."}]}`)
	root, source, view, protectedName, public := items.Memories[0], items.Memories[1], items.Memories[2], items.Memories[3], items.Memories[4]
	holds := map[string]string{source.ID: HoldMute, root.ID: HoldPin, view.ID: HoldPin, protectedName.ID: HoldPin, public.ID: HoldPin}
	for id, hold := range holds {
		if _, err := db.SetMemoryHold(s.Key, id, hold); err != nil {
			t.Fatal(err)
		}
	}
	scope := memory.ScopeOf(s)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	e := NewAwarenessEvaluator(k, holds)
	theo, alias := e.PersonKey("Theo"), e.PersonKey("Night Courier")
	if theo == alias {
		t.Fatal("concealed identities were fused")
	}
	for _, budget := range []int{0, 4000} {
		d := p1Delivery(t, db, s, budget, root, source, view, protectedName, public)
		for _, m := range []StoredMemory{root, view, protectedName, public} {
			protection, ok := e.RecordProtection(m.ID, AwarenessPlacement{})
			people, evaluated := e.PersonAwareness(m.ID, []string{theo, alias}, nil, AwarenessPlacement{})
			want := m.ID != public.ID
			shown := slices.Contains(d.IDs, m.ID)
			if !ok || !evaluated || protection.Retained != want || protection.Protected() != want ||
				(people[theo] == "concealed") != want || people[alias] == "concealed" || shown != (!want || budget > 0) ||
				shown && d.SecretIDs[m.ID] != protection.Retained {
				t.Fatalf("budget %d, %s: protection %+v, awareness %+v, shown %t, lane %t\n%s", budget, m.ID, protection, people, shown, d.SecretIDs[m.ID], d.Block)
			}
		}
		for i := range d.IDs {
			if strings.Contains(d.WholeLine(i), source.Body) {
				t.Fatalf("muted basis appeared in WholeLine: %q", d.WholeLine(i))
			}
		}
	}
}

func TestWave1AwarenessParentCompletionMariaDB(t *testing.T) {
	db := testDB(t)
	const input = "리나가 진홍인장을 떠올렸다"
	s := chatOf(t, [][2]string{{"처음", "첫 답"}, {"둘째", "두 번째 답"}, {"셋째", "세 번째 답"}, {"오늘", "마지막 답"}}, input)
	_, items := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"리나"},{"id":"n2","name":"세계 규칙"},{"id":"n3","name":"도윤"}],"memories":[
		{"id":"m1","kind":"event","at":"m3","body":"진홍인장의 해제법을 리나가 밝혔다"},
		{"id":"m2","kind":"fact","about":"n2","at":"m1","body":"봉인은 같은 등급의 열쇠로만 열린다"},
		{"id":"m3","kind":"fact","mode":"정체","about":"n1","body":"리나는 진홍인장 해제법을 도윤에게 숨긴다","hide_from":["n3"]}]}`)
	parent, child := items.Memories[0].ID, items.Memories[1].ID
	scope := memory.ScopeOf(s)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	e := NewAwarenessEvaluator(k, nil)
	for _, alongside := range []bool{true, false} {
		placement := AwarenessPlacement{AlongsideParent: true}
		var only map[string]bool
		if !alongside {
			placement.Completes = parent
			only = map[string]bool{child: true}
		}
		p, ok := e.RecordProtection(child, placement)
		if !ok || !p.Retained || !p.Protected() {
			t.Fatalf("completion placement %+v: %+v", placement, p)
		}
		for _, secret := range []int{0, 4000} {
			d := bundleDelivery(t, db, scope, DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 3)), Chars: 2000, Secret: secret, Only: only})
			if !slices.ContainsFunc(d.Trace, func(row TraceRow) bool { return row.ID == child && row.Parent == parent }) {
				t.Fatalf("fixture did not exercise parent completion: %+v", d.Trace)
			}
			if slices.Contains(d.IDs, parent) != (alongside && secret > 0) || slices.Contains(d.IDs, child) != (!p.Retained || secret > 0) ||
				(secret > 0 && d.SecretIDs[child] != p.Retained) || strings.Contains(d.PDFBlock, items.Memories[1].Body) {
				t.Fatalf("placement %+v, budget %d, evaluator protection %+v, delivery %v\n%s", placement, secret, p, d.IDs, d.Block)
			}
		}
	}
}
