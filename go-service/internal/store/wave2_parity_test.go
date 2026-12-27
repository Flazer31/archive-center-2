package store

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"

	"github.com/go-sql-driver/mysql"
)

// wave2Print writes out everything a delivery decides: the records in order,
// every candidate with its lane, reason, rank, size and result, the bits of
// each similarity, each record's lines, and the hash of every text sent.
func wave2Print(d Delivery) string {
	var b strings.Builder
	hash := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	fmt.Fprintf(&b, "ids %q\nchars %d secret %d block %d body %d window %d %q ranked %q candidates %d recent %t %v\n",
		d.IDs, d.Chars, d.SecretChars, d.BlockChars, d.BodyChars, d.Window, d.WindowFrom, d.Ranked, d.Candidates, d.RecentQueryUsed, d.RecentQueryError)
	fmt.Fprintf(&b, "names %q secret names %q\nblock %s pdf %s retained %s\n", d.Names, d.SecretNames, hash(d.Block), hash(d.PDFBlock), hash(d.RetainedBlock))
	for _, r := range d.Trace {
		sim := "none"
		if r.Sim != nil {
			sim = fmt.Sprintf("%016x", math.Float64bits(*r.Sim))
		}
		fmt.Fprintf(&b, "%s turn %d %s sim %s rank %d parent %q secret %t size %d %s hold %q why %q\n",
			r.ID, r.Turn, r.Kind, sim, r.Rank, r.Parent, r.Secret, r.Size, r.Result, r.Hold, r.Why)
	}
	for i, id := range d.IDs {
		fmt.Fprintf(&b, "%s secret %t %q %q\n", id, d.SecretIDs[id], d.Lines[i], d.WholeLine(i))
	}
	return b.String()
}

// wave2Renders are the renders one preprocessed request asks for: the basic
// delivery, the wide list, and four chosen sets.
func wave2Renders(req DeliveryRequest, ids []string) []DeliveryRequest {
	wide := req
	wide.Chars, wide.Secret, wide.LazyWhole = 10000000, 10000000, true
	out := []DeliveryRequest{req, wide}
	for round := range 4 {
		chosen := req
		chosen.Only = map[string]bool{}
		for i, id := range ids {
			if (i+round)%3 != 0 {
				chosen.Only[id] = true
			}
		}
		out = append(out, chosen)
	}
	return out
}

type wave2Scene struct {
	name    string
	fixture func() *contrastFixture
	scope   []memory.ScopedTurn
	req     DeliveryRequest
}

// wave2Scenes are synthetic chats covering what the shared reads could get
// wrong: secrets, shared bases, facts completing an event, holds, equal
// similarities, near-equal ones, a recent query that disagrees, a request
// that shows the last turn and one that does not, and a contrast that
// removes records.
func wave2Scenes() []wave2Scene {
	var out []wave2Scene
	for seed := uint64(1); seed <= 24; seed++ {
		rng := rand.New(rand.NewPCG(seed, 20261224))
		const dim = 8
		unit := func() []float32 {
			v := make([]float32, dim)
			for i := range v {
				v[i] = float32(rng.NormFloat64())
			}
			return v
		}
		query, recent := unit(), unit()
		turns := 3 + rng.IntN(6)
		var mems []memory.Memory
		var jobs []int64
		vectors := map[int64][]float32{}
		holds := map[int64]string{}
		for i := range 12 + rng.IntN(28) {
			id := int64(i + 1)
			m := memory.Memory{Kind: []string{"event", "fact", "view"}[rng.IntN(3)], Scene: "S1",
				Body: fmt.Sprintf("대상 기록 %d %s", id, strings.Repeat("내용 ", rng.IntN(12)))}
			switch m.Kind {
			case "fact":
				m.About, m.Slot, m.Mode = "N1", fmt.Sprintf("항목%d", rng.IntN(6)), []string{"상태", "성향"}[rng.IntN(2)]
				if at := rng.IntN(i + 1); at > 0 && mems[at-1].Kind == "event" {
					m.At = fmt.Sprintf("M%d", at)
				}
			case "view":
				m.Owner = "N1"
				if ref := rng.IntN(i + 1); ref > 0 {
					m.Basis = &memory.Basis{Ref: fmt.Sprintf("M%d", ref)}
				}
			}
			if rng.IntN(4) == 0 {
				m.HideFrom = memory.Who{"N1"}
			}
			switch rng.IntN(14) {
			case 0:
				holds[id] = HoldPin
			case 1:
				holds[id] = HoldMute
			}
			switch rng.IntN(5) {
			case 0: // no stored vector
			case 1: // the same direction as an earlier record: a tie
				if v := vectors[int64(1+rng.IntN(i+1))]; v != nil {
					vectors[id] = v
				}
			case 2: // close to the query, within the relevance band of others
				v := slices.Clone(query)
				v[rng.IntN(dim)] += float32(rng.NormFloat64() * .05)
				vectors[id] = v
			default:
				vectors[id] = unit()
			}
			mems = append(mems, m)
			jobs = append(jobs, int64(1+rng.IntN(turns)))
		}
		var scope []memory.ScopedTurn
		for turn := range turns {
			scope = append(scope, memory.ScopedTurn{Confirmed: true, Source: memory.Source{Session: "synthetic", Turn: turn + 1,
				Members:   []memory.SourceMember{{Data: fmt.Sprintf("입력 %d", turn+1)}},
				Responses: []memory.SourceResponse{{Data: fmt.Sprintf("대상이 답한다 %d", turn+1)}}}})
		}
		req := DeliveryRequest{Input: "대상", Model: "synthetic", Query: query, Payload: []TextPrint{{Role: "user"}},
			Chars: 150 + rng.IntN(900), Secret: 100 + rng.IntN(600)}
		if seed%2 == 0 {
			req.Payload = printsOf(scope[turns-1].Source) // the request shows the last turn
		}
		if seed%3 != 0 {
			req.RecentQuery = recent
		}
		out = append(out, wave2Scene{name: fmt.Sprintf("seed%d", seed), scope: scope, req: req, fixture: func() *contrastFixture {
			return &contrastFixture{memories: mems, jobs: jobs, vectors: vectors, holds: holds}
		}})
	}
	// TestContrastOversizedRetainedRowContinues' chat: the contrast removes M1
	mems := []memory.Memory{
		{Kind: "fact", About: "N1", Mode: "상태", Body: "첫 생각", Basis: &memory.Basis{Ref: "M4"}, Scene: "S1"},
		{Kind: "view", Owner: "N1", Body: "둘째 생각", Basis: &memory.Basis{Ref: "M4"}, Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}, Scene: "S1"},
		{Kind: "fact", About: "N1", Mode: "상태", Body: "끝까지 전달할 기록", Scene: "S1"},
		{Kind: "view", Owner: "N1", Body: strings.Repeat("긴 근거 ", 100), Scene: "S1"},
	}
	scope, req := shownSubjectRequest()
	return append(out, wave2Scene{name: "contrast", scope: scope, req: req, fixture: func() *contrastFixture {
		return &contrastFixture{memories: mems, vectors: map[int64][]float32{1: {0, 1}, 2: {1, 0}, 3: {1, 0}, 4: {0, 1}}}
	}})
}

// One snapshot's renders are those separate reads give, whatever their order,
// and cost the statements of one delivery.
func TestWave2SharedRendersMatchSeparateReads(t *testing.T) {
	results, secrets := map[string]int{}, 0
	for _, sc := range wave2Scenes() {
		t.Run(sc.name, func(t *testing.T) {
			var ids []string
			for i := range sc.fixture().memories {
				ids = append(ids, fmt.Sprintf("M%d", i+1))
			}
			renders := wave2Renders(sc.req, ids)
			separate := sc.fixture()
			db := fixtureDB(t, separate)
			want := make([]string, len(renders))
			first := 0
			for i, r := range renders {
				d := bundleDelivery(t, db, sc.scope, r)
				want[i] = wave2Print(d)
				if i == 0 {
					first = len(separate.queries)
				}
				for _, row := range d.Trace {
					results[row.Result]++
				}
				secrets += len(d.SecretIDs)
			}
			forward := []int{0, 1, 2, 3, 4, 5}
			backward := []int{5, 4, 3, 2, 1, 0, 0, 5} // a render repeated is the same too
			for _, order := range [][]int{forward, backward} {
				shared := sc.fixture()
				db := fixtureDB(t, shared)
				snap := &DeliverySnapshot{}
				for _, i := range order {
					r := renders[i]
					r.Snapshot = snap
					if got := wave2Print(bundleDelivery(t, db, sc.scope, r)); got != want[i] {
						t.Fatalf("render %d of order %v differs\nshared:\n%s\nseparate:\n%s", i, order, got, want[i])
					}
				}
				if snap.Reads() != 1 || len(shared.queries) != first {
					t.Fatalf("order %v: reads %d, statements %d, one delivery takes %d", order, snap.Reads(), len(shared.queries), first)
				}
			}
			t.Logf("statements for %d renders: separate %d, shared %d", len(renders), len(separate.queries), first)
		})
	}
	t.Logf("candidates by result over all separate renders: %v, secret records %d", results, secrets)
	for _, result := range []string{"taken", "not_chosen", "contrast_removed"} {
		if results[result] == 0 {
			t.Errorf("no candidate ended %q: the scenes do not cover it", result)
		}
	}
	if secrets == 0 {
		t.Error("no secret record delivered: the scenes do not cover the secret lane")
	}
}

// A snapshot serves only the request it was read for, and only while no
// stored memory changed: a record made secret between two renders is read
// again, never shown from the earlier read.
func TestWave2SnapshotReadsAgainAfterChange(t *testing.T) {
	f := &contrastFixture{memories: []memory.Memory{
		{Kind: "fact", About: "N1", Mode: "상태", Body: "처음에는 공개된 기록"},
		{Kind: "fact", About: "N1", Mode: "성향", Body: "계속 공개된 기록"},
	}, vectors: map[int64][]float32{1: {1, 0}, 2: {0, 1}}}
	db := fixtureDB(t, f)
	scope, req := syntheticScope(), syntheticRequest()
	snap := &DeliverySnapshot{}
	req.Snapshot = snap
	d := bundleDelivery(t, db, scope, req)
	if !has(d.IDs, "M1") || d.SecretIDs["M1"] || snap.Reads() != 1 {
		t.Fatalf("fixture: %+v reads %d", d.Trace, snap.Reads())
	}
	f.memories[0].HideFrom = memory.Who{"N1"}
	db.invalidateKnown() // as every write of stored items does
	d = bundleDelivery(t, db, scope, req)
	if !d.SecretIDs["M1"] || snap.Reads() != 2 {
		t.Fatalf("a record made secret was served from the earlier read: %+v reads %d", d.Trace, snap.Reads())
	}
	bundleDelivery(t, db, scope, req)
	if snap.Reads() != 2 {
		t.Fatalf("nothing changed, yet read again: %d", snap.Reads())
	}
	reads := snap.Reads()
	for _, tc := range []struct {
		name   string
		change func(*DeliveryRequest)
	}{
		{"input", func(r *DeliveryRequest) { r.Input += " 다시" }},
		{"payload", func(r *DeliveryRequest) { r.Payload = append(slices.Clone(r.Payload), TextPrint{Len: 1, H: "x"}) }},
		{"query", func(r *DeliveryRequest) { r.Query = []float32{0, 1} }},
		{"recent query", func(r *DeliveryRequest) { r.RecentQuery = []float32{0, 1} }},
		{"no query", func(r *DeliveryRequest) { r.Query, r.RecentQuery = nil, nil }},
	} {
		tc.change(&req)
		got := wave2Print(bundleDelivery(t, db, scope, req))
		reads++
		alone := req
		alone.Snapshot = nil
		if want := wave2Print(bundleDelivery(t, db, scope, alone)); got != want || snap.Reads() != reads {
			t.Fatalf("%s: reads %d, want %d\ngot:\n%s\nwant:\n%s", tc.name, snap.Reads(), reads, got, want)
		}
	}
	bundleDelivery(t, db, syntheticScope(), req) // another scope value
	bundleDelivery(t, fixtureDB(t, f), scope, req)
	if snap.Reads() != reads+2 {
		t.Fatalf("another scope or database served from this one's read: %d, want %d", snap.Reads(), reads+2)
	}
}

// A failed read leaves the snapshot empty: the next call reads anew.
func TestWave2SnapshotKeepsNoFailedRead(t *testing.T) {
	f := &contrastFixture{memories: []memory.Memory{{Kind: "unknown kind", Body: "기록"}}}
	db := fixtureDB(t, f)
	scope := syntheticScope()
	scope[0].Source.Session = "another" // the fixture answers this with an error
	snap := &DeliverySnapshot{}
	req := syntheticRequest()
	req.Snapshot = snap
	if _, err := db.Deliver(scope, req); err == nil {
		t.Fatal("fixture: the read did not fail")
	}
	if snap.Reads() != 0 || snap.render != nil {
		t.Fatalf("a failed read was kept: %+v", snap)
	}
	bundleDelivery(t, db, syntheticScope(), req)
	if snap.Reads() != 1 {
		t.Fatalf("reads after the failure: %d", snap.Reads())
	}
}

func TestWave2SnapshotInPlaceInputsAndContrastRetry(t *testing.T) {
	f := &contrastFixture{
		memories: []memory.Memory{
			{Kind: "fact", About: "N1", Body: "first record", Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}},
			{Kind: "fact", About: "N1", Body: "second record"},
		},
		vectors:  map[int64][]float32{1: {0, 1}, 2: {1, 0}},
		failRead: 1,
	}
	db := fixtureDB(t, f)
	scope, req := syntheticScope(), syntheticRequest()
	snap := &DeliverySnapshot{}
	req.Snapshot = snap
	bundleDelivery(t, db, scope, req)
	if snap.Fresh() || f.vectorReads != 1 {
		t.Fatalf("failed contrast cached: fresh=%v reads=%d", snap.Fresh(), f.vectorReads)
	}
	check := func() {
		t.Helper()
		reads := snap.Reads()
		got := wave2Print(bundleDelivery(t, db, scope, req))
		alone := req
		alone.Snapshot = nil
		want := wave2Print(bundleDelivery(t, db, scope, alone))
		if got != want || snap.Reads() != reads+1 || !snap.Fresh() {
			t.Fatalf("stale snapshot: reads %d want %d\ngot %s\nwant %s", snap.Reads(), reads+1, got, want)
		}
	}
	check()
	req.Query[0] = 0
	req.Query[1] = 1
	check()
	scope[0].Source.Members[0].Data += " changed"
	check()
}

func TestWave2SnapshotVectorMutations(t *testing.T) {
	db := testDB(t)
	s := chatOf(t, [][2]string{{"first", "answer"}, {"second", "reply"}}, "question")
	_, items, _ := a24Save(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Alice","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","slot":"key","body":"Alice has a key"},{"id":"m2","kind":"fact","about":"n1","slot":"map","body":"Alice has a map"}]}`)
	if len(items.Memories) != 2 {
		t.Fatalf("fixture memories: %v", items.Memories)
	}
	id := items.Memories[0].ID
	model := "space:wave2-snapshot"
	ha, hb := TextHash("a"), TextHash("b")
	revisions := map[string]int64{id: 1}
	if err := db.SetSpaceDocHashes(model, map[string]string{id: ha}, revisions); err != nil {
		t.Fatal(err)
	}
	scope := memory.ScopeOf(s)
	req := DeliveryRequest{Input: "Alice", Model: model, Query: []float32{1, 0}, Chars: 2000, Secret: 2000, Snapshot: &DeliverySnapshot{}}
	bundleDelivery(t, db, scope, req)
	one, zero := 1.0, 0.0
	for _, tc := range []struct {
		name  string
		write func() error
		sim   *float64
	}{
		{"save", func() error { return db.SaveEmbeddings(model, []string{ha, hb}, [][]float32{{1, 0}, {0, 1}}) }, &one},
		{"link", func() error { return db.SetSpaceDocHashes(model, map[string]string{id: hb}, revisions) }, &zero},
		{"forget", func() error { return db.ForgetVectors(model, []string{hb}) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := req.Snapshot.Reads()
			if err := tc.write(); err != nil {
				t.Fatal(err)
			}
			if req.Snapshot.Fresh() {
				t.Fatal("write left snapshot fresh")
			}
			chosen := req
			chosen.Only = map[string]bool{id: true}
			delivered := bundleDelivery(t, db, scope, chosen)
			got := wave2Print(delivered)
			chosen.Snapshot = nil
			want := wave2Print(bundleDelivery(t, db, scope, chosen))
			if got != want || req.Snapshot.Reads() != reads+1 {
				t.Fatalf("stale vector render:\n%s\nwant:\n%s", got, want)
			}
			for _, row := range delivered.Trace {
				if row.ID == id {
					if !reflect.DeepEqual(row.Sim, tc.sim) {
						t.Fatalf("similarity for %s: %v, want %v", id, row.Sim, tc.sim)
					}
					return
				}
			}
			t.Fatalf("record %s missing from trace", id)
		})
	}
}

// wave2Meter opens the test's database once more through a handle that
// records every statement it reads with.
func wave2Meter(t *testing.T) (*DB, *traceReadMeter) {
	t.Helper()
	cfg, err := mysql.ParseDSN(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.InterpolateParams = true
	conn, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	meter := &traceReadMeter{}
	db := &DB{sql: sql.OpenDB(traceMeterConnector{conn, meter})}
	t.Cleanup(func() { db.Close() })
	return db, meter
}

func wave2ErrText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The settings read together are those each reader gives, errors included.
func TestWave2DeliverySettingsMatchTheirReaders(t *testing.T) {
	db := testDB(t)
	metered, meter := wave2Meter(t)
	individually := func() DeliverySettings {
		var s DeliverySettings
		s.TTL, s.TTLErr = metered.CacheTTLSettings()
		s.Chars, s.Secret, s.BudgetsErr = metered.MemoryBudgets()
		s.Body, s.BodyErr = metered.BodyTracking()
		s.Placement, s.Anchor, s.PlacementErr = metered.MemoryPlacement()
		s.Transport, s.TransportErr = metered.MemoryTransport()
		s.UserRole, _ = metered.UserRoleDelivery()
		s.Cache, _ = metered.CacheSettings()
		return s
	}
	check := func(name string, statements int) {
		t.Helper()
		*meter = traceReadMeter{}
		want := individually()
		before := len(meter.queries)
		*meter = traceReadMeter{}
		got := metered.DeliverySettings()
		after := len(meter.queries)
		errs := func(s DeliverySettings) []string {
			return []string{wave2ErrText(s.TTLErr), wave2ErrText(s.BudgetsErr), wave2ErrText(s.BodyErr), wave2ErrText(s.PlacementErr), wave2ErrText(s.TransportErr)}
		}
		if !slices.Equal(errs(got), errs(want)) {
			t.Fatalf("%s: errors %q, want %q", name, errs(got), errs(want))
		}
		got.TTLErr, got.BudgetsErr, got.BodyErr, got.PlacementErr, got.TransportErr = nil, nil, nil, nil, nil
		want.TTLErr, want.BudgetsErr, want.BodyErr, want.PlacementErr, want.TransportErr = nil, nil, nil, nil, nil
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %+v, want %+v", name, got, want)
		}
		if statements > 0 && after != statements {
			t.Fatalf("%s: %d statements, want %d", name, after, statements)
		}
		t.Logf("%s: statements %d -> %d", name, before, after)
	}
	set := func(name, value string) {
		t.Helper()
		if _, err := db.sql.Exec(`INSERT INTO settings (name,value) VALUES (?,?) ON DUPLICATE KEY UPDATE value=VALUES(value)`, name, value); err != nil {
			t.Fatal(err)
		}
	}
	check("nothing saved", 1)
	if err := db.SetMemorySettings(1234, 567, "auto", " 표지 ", "pdf"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetBodyTracking(body.Toggles{Cycle: true}); err != nil {
		t.Fatal(err)
	}
	set(ttlGuardSetting, "210")
	check("saved", 1)
	set(ttlWindowSetting, "3600")
	check("window saved", 1)
	set(userRoleSetting, "true")
	if !metered.DeliverySettings().UserRole {
		t.Fatal("the saved user role was not read")
	}
	check("user role saved", 1)
	if got := metered.DeliverySettings().Cache; got != (CacheSettings{}) {
		t.Fatalf("the cache choices are not off by default: %+v", got)
	}
	set(shiftCachePointSetting, "true")
	set(cacheInRateSetting, "2.5")
	set(cacheOutRateSetting, "no rate")
	if got := metered.DeliverySettings().Cache; got != (CacheSettings{ShiftTerminalCachePoint: true, CacheInputRatePer1M: 2.5}) {
		t.Fatalf("the saved cache choices: %+v", got)
	}
	check("cache choices saved", 1)
	set("memory_placement", "no such mode")
	set("memory_transport_mode", "no such mode")
	check("unknown modes", 1)
	for _, name := range []string{ttlGuardSetting, "memory_chars", "secret_chars", "body_tracking"} {
		var old string
		if err := db.sql.QueryRow(`SELECT value FROM settings WHERE name=?`, name).Scan(&old); err != nil {
			t.Fatal(err)
		}
		set(name, "not a value")
		check("bad "+name, 0)
		set(name, old)
	}
	if _, err := db.sql.Exec(`RENAME TABLE settings TO settings_away`); err != nil {
		t.Fatal(err)
	}
	check("unreadable", 0)
}

// The reads that looked up each turn's job by itself take as many statements
// for a long chat as for a short one (M-75). The per-turn lookups they made
// before are counted by running turnJobs over the same turns.
func TestWave2StatementsDoNotGrowWithTurns(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Cycle: true}); err != nil {
		t.Fatal(err)
	}
	metered, meter := wave2Meter(t)
	counts := map[string][]int{}
	for _, turns := range []int{3, 30} {
		chat := fmt.Sprintf("chat:w2-turns-%d", turns)
		var scope []memory.ScopedTurn
		for n := 1; n <= turns; n++ {
			raw := fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":"기록 %d","q":"장면"}]}`, n)
			if n == 1 {
				raw = `{"entities":[{"id":"n1","name":"소율","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"기록 1","q":"장면"}],` +
					`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"period_start","who":"n1"}]}`
			}
			src := c18Turn(chat, n, "2027/01/10")
			a24Save(t, db, src, raw)
			scope = append(scope, memory.ScopedTurn{Source: src, Confirmed: true})
		}
		// the first reads draw and keep the body model's start
		if _, err := db.BodyStates(chat, scope); err != nil {
			t.Fatal(err)
		}
		measure := func(name string, read func() (int, error), want int) {
			t.Helper()
			*meter = traceReadMeter{}
			got, err := read()
			if err != nil || got != want {
				t.Fatalf("%s of %d turns: %d rows, want %d: %v", name, turns, got, want, err)
			}
			counts[name] = append(counts[name], len(meter.queries))
		}
		measure("per-turn lookups", func() (int, error) {
			found := 0
			for _, turn := range scope {
				jobs, _, err := metered.turnJobs(turn)
				if err != nil {
					return 0, err
				}
				found += len(jobs)
			}
			return found, nil
		}, turns)
		measure("generationIdentities", func() (int, error) {
			tx, err := metered.sql.Begin()
			if err != nil {
				return 0, err
			}
			defer tx.Rollback()
			names, _, err := generationIdentities(tx, Job{Session: chat, Turn: turns + 1}, scope, true)
			return len(names), err
		}, 1)
		measure("bodyStates", func() (int, error) {
			states, err := metered.BodyStates(chat, scope)
			return len(states), err
		}, 1)
		measure("ChatMemoriesIn", func() (int, error) {
			list, err := metered.ChatMemoriesIn(chat, scope, scope)
			return len(list), err
		}, turns)
	}
	lookups := counts["per-turn lookups"]
	if !slices.Equal(lookups, []int{3, 30}) {
		t.Fatalf("fixture: %v lookups for 3 and 30 turns", lookups)
	}
	for _, name := range []string{"generationIdentities", "bodyStates", "ChatMemoriesIn"} {
		n := counts[name]
		if n[0] != n[1] {
			t.Errorf("%s: %d statements for 3 turns, %d for 30", name, n[0], n[1])
		}
		t.Logf("%s: %d statements for 3 turns, %d for 30; one pass of per-turn lookups alone took %d and %d", name, n[0], n[1], lookups[0], lookups[1])
	}
}

// A chat large enough for the two-stage vector reads (vectorInt8MinIDs) is
// delivered the same with the caches off, cold and warm: the same records,
// score bits, order, lanes and texts.
func TestWave2LargeDeliveryWithVectorCacheMatches(t *testing.T) {
	db := testDB(t)
	input := "리나는 무엇을 기억할까"
	s := chatOf(t, [][2]string{{"첫 장면", "첫 답"}, {"둘째 장면", "둘째 답"}, {"셋째 장면", "셋째 답"}, {"리나가 왔다", "리나가 앉았다"}}, input)
	rng := rand.New(rand.NewPCG(210, 2))
	const dim = 64
	query, recent := make([]float32, dim), make([]float32, dim)
	for i := range query {
		query[i], recent[i] = float32(rng.NormFloat64()), float32(rng.NormFloat64())
	}
	about, names := "n1", `"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"도윤","type":"person"}],`
	hashes := map[string]string{}
	var ids, hs []string
	var vs [][]float32
	for turn := range 3 {
		var ms []string
		for i := range 40 {
			hide := ""
			if i%9 == 0 {
				hide = `,"hide_from":["도윤"]`
			}
			ms = append(ms, fmt.Sprintf(`{"id":"m%d","kind":"fact","about":%q,"slot":"항목 %d-%d","mode":"상태","body":"리나의 기록 %d-%02d"%s}`, 2*i+1, about, turn, i, turn, i, hide))
			ms = append(ms, fmt.Sprintf(`{"id":"m%d","kind":"event","body":"항구의 등대 %d-%02d 불빛이 바뀌었다"}`, 2*i+2, turn, i))
		}
		_, it, _ := a24Save(t, db, turnSource(s, turn), `{`+names+`"memories":[`+strings.Join(ms, ",")+`]}`)
		if turn == 0 {
			about, names = it.Names[0].ID, ""
		}
		for _, m := range it.Memories {
			v := make([]float32, dim)
			near := float32(rng.Float64()) // from unrelated to close to the query
			for i := range v {
				v[i] = near*query[i] + float32(rng.NormFloat64())*(1.1-near)
			}
			if len(vs) > 0 && rng.IntN(10) == 0 {
				v = slices.Clone(vs[rng.IntN(len(vs))]) // an exact tie
			}
			h := TextHash("wave2 " + m.ID)
			hashes[m.ID] = h
			ids, hs, vs = append(ids, m.ID), append(hs, h), append(vs, v)
		}
	}
	if err := db.SetDocHashes(hashes); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings("m", hs, vs); err != nil {
		t.Fatal(err)
	}
	scope := memory.ScopeOf(s)
	req := DeliveryRequest{Input: input, Payload: append(printsOf(turnSource(s, 3)), textPrint(input)), Model: "m",
		Query: query, RecentQuery: recent, Chars: 1500, Secret: 600}
	run := func() []string {
		t.Helper()
		var out []string
		for _, r := range wave2Renders(req, ids) {
			out = append(out, wave2Print(bundleDelivery(t, db, scope, r)))
		}
		return out
	}
	want := run()
	results := map[string]int{}
	for _, row := range bundleDelivery(t, db, scope, req).Trace {
		results[row.Result+" "+row.Why]++
	}
	t.Logf("%d records, candidates by result and reason: %v", len(ids), results)
	db.SetKnownCache(true)
	db.SetVectorCache(true)
	for _, pass := range []string{"cold", "warm"} {
		for i, got := range run() {
			if got != want[i] {
				t.Fatalf("%s render %d\ncached:\n%s\nexact:\n%s", pass, i, got, want[i])
			}
		}
	}
	if len(db.vectors.entries) == 0 {
		t.Fatal("no vector was cached: the two-stage reads were not exercised")
	}
	t.Logf("vector cache: %d entries, %d bytes", len(db.vectors.entries), db.vectors.bytes)
}

// On the real database: the six renders of a preprocessed request, read
// apart, from one snapshot, and with the backend's caches on, are the same;
// the statements each takes are logged.
func TestWave2PreprocessRendersStatements(t *testing.T) {
	db, s, ids := deliverChat(t)
	scope := memory.ScopeOf(s)
	req := DeliveryRequest{Input: "리나에게 묻는다", Payload: append(printsOf(turnSource(s, 3)), textPrint("리나에게 묻는다")), Model: "m",
		Query: []float32{1, .5, .25}, RecentQuery: []float32{0, 1, .5}, Chars: 200, Secret: 4000}
	all := []string{ids["long"], ids["short"], ids["secret"], ids["recent"]}
	metered, meter := wave2Meter(t)
	run := func(shared bool) ([]string, int) {
		t.Helper()
		*meter = traceReadMeter{}
		var snap *DeliverySnapshot
		if shared {
			snap = &DeliverySnapshot{}
		}
		var out []string
		for _, r := range wave2Renders(req, all) {
			r.Snapshot = snap
			out = append(out, wave2Print(bundleDelivery(t, metered, scope, r)))
		}
		return out, len(meter.queries)
	}
	want, separate := run(false)
	same := func(name string, got []string) {
		t.Helper()
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: render %d\ngot:\n%s\nwant:\n%s", name, i, got[i], want[i])
			}
		}
	}
	got, shared := run(true)
	same("shared", got)
	if separate != 6*shared {
		t.Errorf("statements: six separate renders %d, one shared read %d", separate, shared)
	}
	metered.SetKnownCache(true)
	metered.SetVectorCache(true)
	got, cold := run(true)
	same("caches cold", got)
	got, warm := run(true)
	same("caches warm", got)
	got, warmSeparate := run(false)
	same("caches warm, read apart", got)
	if warm >= cold {
		t.Errorf("the warm caches saved no statement: cold %d, warm %d", cold, warm)
	}
	t.Logf("statements for 6 renders: separate %d, shared %d, caches cold %d, warm %d, warm and separate %d", separate, shared, cold, warm, warmSeparate)

	// a change made through the caching handle itself is seen at once
	if ok, err := metered.SetMemoryHold("chat:A", ids["short"], HoldMute); err != nil || !ok {
		t.Fatalf("mute: %v %v", ok, err)
	}
	fresh := bundleDelivery(t, db, scope, req)
	if now := bundleDelivery(t, metered, scope, req); wave2Print(now) != wave2Print(fresh) || has(now.IDs, ids["short"]) {
		t.Fatalf("a muted record came from the cache: %v", now.IDs)
	}
}
