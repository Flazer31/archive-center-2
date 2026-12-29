package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// --- M-74: IN lists in bounded statements ---

func sqlCacheJobs(n int) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = int64(i + 1)
	}
	return out
}

func TestInJobChunksBoundEveryStatement(t *testing.T) {
	// a list used four times in one statement, beside fixed values
	if 4*sqlInBatch+1000 > 65535 {
		t.Fatalf("a batch of %d leaves no room to use it again", sqlInBatch)
	}
	for _, n := range []int{0, 1, sqlInBatch - 1, sqlInBatch, sqlInBatch + 1, 32766, 32767, 65535, 65536, 100000} {
		jobs := sqlCacheJobs(n)
		var read []int64
		calls := 0
		err := inJobChunks(jobs, func(in string, args []any) error {
			calls++
			if len(args) > sqlInBatch {
				t.Fatalf("%d jobs: a statement binds %d values", n, len(args))
			}
			if n == 0 {
				if in != "(NULL)" || args != nil {
					t.Fatalf("no job: %q with %v", in, args)
				}
				return nil
			}
			if strings.Count(in, "?") != len(args) || !strings.HasPrefix(in, "(?") || !strings.HasSuffix(in, "?)") {
				t.Fatalf("%d jobs: %d places for %d values", n, strings.Count(in, "?"), len(args))
			}
			for _, a := range args {
				read = append(read, a.(int64))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if want := max(1, (n+sqlInBatch-1)/sqlInBatch); calls != want {
			t.Fatalf("%d jobs: %d statements, want %d", n, calls, want)
		}
		if len(read) != n || !slices.Equal(read, jobs) {
			t.Fatalf("%d jobs: %d read, or in another order", n, len(read))
		}
	}
}

func TestInJobChunksAskOnceAndStopAtAnError(t *testing.T) {
	var got [][]any
	keep := func(_ string, args []any) error {
		got = append(got, args)
		return nil
	}
	if err := inJobChunksOf([]int64{1, 2, 1, 3, 4, 2, 5}, 3, keep); err != nil {
		t.Fatal(err)
	}
	want := [][]any{{int64(1), int64(2), int64(3)}, {int64(4), int64(5)}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// one statement binds the list as inJobs gives it
	got = nil
	if err := inJobChunksOf([]int64{7, 7, 8}, 3, keep); err != nil {
		t.Fatal(err)
	}
	if want := [][]any{{int64(7), int64(7), int64(8)}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	stop, calls := errors.New("stop"), 0
	if err := inJobChunksOf(sqlCacheJobs(10), 3, func(string, []any) error {
		calls++
		return stop
	}); err != stop || calls != 1 {
		t.Fatalf("error %v after %d calls", err, calls)
	}
}

func TestSortByIDIsNumericAndStable(t *testing.T) {
	ids, rows := []int64{10, 2, 9, 2}, []string{"M10", "M2 first", "M9", "M2 second"}
	sortByID(ids, rows)
	if !slices.Equal(ids, []int64{2, 2, 9, 10}) || !slices.Equal(rows, []string{"M2 first", "M2 second", "M9", "M10"}) {
		t.Fatalf("%v %v", ids, rows)
	}
	sortByID(nil, []string{"b", "a"}) // rows whose ids were not read stay
}

func TestWave2AwarenessEditChunksJobsAndRefs(t *testing.T) {
	db := testDB(t)
	jobs := sqlCacheJobs(sqlInBatch)
	refs := make([]string, 60535)
	for i := range refs {
		refs[i] = fmt.Sprintf("M7.%d", i+1)
	}
	refs[0], refs[len(refs)-1] = "M7", "M7 "
	for _, row := range []struct {
		job    int64
		target string
	}{
		{5000, "M7 "}, {1, "M7.2501"}, {3000, "M7"},
	} {
		if _, err := db.sql.Exec(`INSERT INTO awareness(session_key,job_id,target,kind,who,part,q) VALUES ('chat:W2REFS',?,?,'hide_from','N1','','')`, row.job, row.target); err != nil {
			t.Fatal(err)
		}
	}
	want, err := db.awarenessEditRows([]int64{1, 3000, 5000}, []string{"M7", "M7.2501"})
	if err != nil || len(want) != 3 {
		t.Fatalf("fixture: %v %v", want, err)
	}
	metered, meter := wave2Meter(t)
	got, err := metered.awarenessEditRows(jobs, refs)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("chunked: %v want %v (%v)", got, want, err)
	}
	if len(meter.queries) < 2 {
		t.Fatal("no chunking")
	}
	for _, q := range meter.queries {
		if n := strings.Count(q, "?"); n > 5000 {
			t.Fatalf("statement binds %d parameters", n)
		}
	}
}

func TestWave2ComparePaddedAwarenessTarget(t *testing.T) {
	db := testDB(t)
	s, made := sqlCacheChat(t, db, "chat:W2PAD")
	id := made[0].Memories[0].ID
	if _, err := db.sql.Exec(`UPDATE awareness SET target=CONCAT(target,' ') WHERE target=? AND kind='hide_from'`, id); err != nil {
		t.Fatal(err)
	}
	r, err := db.beginChatRead(context.Background(), s.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer r.tx.Rollback()
	jobs, _, err := r.jobs()
	if err != nil {
		t.Fatal(err)
	}
	want, err := r.previewMemories(jobs, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range want {
		if fmt.Sprintf("M%d", m.id) == id {
			found = m.secret
		}
	}
	if !found {
		t.Fatal("padded target did not match in SQL")
	}
	sqlCacheBatch(1, func() {
		got, err := r.previewMemories(jobs, 0, 100)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("chunked: %v want %v (%v)", got, want, err)
		}
	})
}

func TestWave2AliasMemoLongChainAndCycle(t *testing.T) {
	aliases, memo := map[string]string{}, map[string]string{}
	for i := 1; i < 5000; i++ {
		aliases[fmt.Sprintf("N%d", i)] = fmt.Sprintf("N%d", i+1)
	}
	start := time.Now()
	if got := canonicalAliasMemo(aliases, memo, "N1"); got != "N5000" || len(memo) != 5000 {
		t.Fatalf("first walk: %s, memo %d", got, len(memo))
	}
	for i := 1; i <= 5000; i++ {
		if got := canonicalAliasMemo(aliases, memo, fmt.Sprintf("N%d", i)); got != "N5000" {
			t.Fatal(got)
		}
	}
	if time.Since(start) > time.Second {
		t.Fatalf("long chain: %s", time.Since(start))
	}
	aliases = map[string]string{"N1": "N9", "N9": "N8", "N8": "N10", "N10": "N9"}
	clear(memo)
	for _, id := range []string{"N1", "N8", "N9", "N10"} {
		if got := canonicalAliasMemo(aliases, memo, id); got != "N10" || got != canonicalAlias(aliases, id) {
			t.Fatalf("%s resolves to %s", id, got)
		}
	}
}

func TestWave2KnownSizeConservativeAllocations(t *testing.T) {
	base := sqlCacheKnown("")
	padded := sqlCacheKnown(strings.Repeat("x", 1537))
	if got := knownSize(padded) - knownSize(base); got < 1792 {
		t.Fatalf("string allocation charged %d", got)
	}
	room := base
	room.Names = make([]memory.KnownName, len(base.Names), 1000)
	copy(room.Names, base.Names)
	if knownSize(room) <= knownSize(base)+1000*16 {
		t.Fatal("slice capacity omitted")
	}
	if knownSize(memory.Known{}) < 4096 {
		t.Fatal("map and bookkeeping omitted")
	}
	d := &DB{}
	d.SetKnownCache(true)
	for i := range 32 {
		d.known.put(sqlCacheKey(i), d.knownEpoch(), room)
		if d.known.bytes > knownCacheBytes {
			t.Fatalf("cache bytes %d", d.known.bytes)
		}
	}
}

// sqlCacheBatch runs fn with statements of at most n jobs.
func sqlCacheBatch(n int, fn func()) {
	before := inBatch
	defer func() { inBatch = before }()
	inBatch = n
	fn()
}

// sqlCacheChat is a chat of five made turns: the second is made again, so its
// rows come after those of later turns, and the last turn hides the first
// turn's first memory from its first person.
func sqlCacheChat(t *testing.T, db *DB, key string) (*lifecycle.Session, []Items) {
	t.Helper()
	s := u2Session(t, db, key, "하나", "둘", "셋", "넷", "다섯")
	made := make([]Items, 5)
	turn := func(i int, note string) string {
		return fmt.Sprintf(`{"entities":[{"id":"n1","name":"인물%[1]d","type":"person","q":"인물%[1]d"}],"scenes":[{"id":"s1","change":"open","q":"장면%[1]d"}],
			"memories":[{"id":"m1","kind":"fact","body":"사실 %[1]d%[2]s","about":"n1","q":"사실 %[1]d%[2]s"},
			{"id":"m2","kind":"event","body":"사건 %[1]d%[2]s","q":"사건 %[1]d%[2]s","roles":{"actor":["n1"]},"knows":["n1"]}],
			"links":[{"id":"l1","from":"m1","to":"m2","rel":"causes","q":"%[2]s"}]}`, i, note)
	}
	_, made[0] = u2Save(t, db, s, 0, u2Output)
	for i := 1; i < 4; i++ {
		_, made[i] = u2Save(t, db, s, i, turn(i, ""))
	}
	_, made[4] = u2Save(t, db, s, 4, fmt.Sprintf(`{"memories":[{"ref":%q,"q":"나중에 숨겼다","hide_from":[%q]},{"id":"m1","kind":"fact","body":"마지막 사실","q":"마지막 사실"}]}`,
		made[0].Memories[0].ID, made[0].Names[0].ID))
	if err := db.RemakeGeneration(turnSource(s, 1)); err != nil {
		t.Fatal(err)
	}
	_, made[1] = u2Save(t, db, s, 1, turn(1, " 다시"))
	if _, err := db.EditName(key, made[2].Names[0].ID, "고친 이름"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetMemoryHold(key, made[3].Memories[0].ID, HoldPin); err != nil {
		t.Fatal(err)
	}
	return s, made
}

// sqlCacheReads is everything read over the chat's job list.
func sqlCacheReads(t *testing.T, db *DB, s *lifecycle.Session, first string) map[string]any {
	t.Helper()
	out := map[string]any{}
	keep := func(name string, v any, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = v
	}
	var sources []memory.Source
	for i := range s.ActiveTurns() {
		sources = append(sources, turnSource(s, i))
	}
	jobs, err := db.CurrentJobs(sources)
	keep("jobs", jobs, err)
	if slices.IsSorted(jobs) {
		t.Fatalf("jobs %v: the turn made again does not come out of order", jobs)
	}
	items, err := db.ItemsOf(jobs)
	keep("items", items, err)
	read, err := db.JobSources(jobs)
	keep("sources", read, err)
	holds, err := db.holdsOf(jobs)
	keep("holds", holds, err)
	turn, date, err := db.jobDates(jobs, nil, map[int64]string{}, jobs[0])
	keep("dates", []any{turn, date}, err)
	hud, err := db.HUDJobSources(jobs)
	slices.SortFunc(hud, func(a, b HUDJobSource) int { return a.Turn - b.Turn })
	keep("hud", hud, err)
	own, scope := memory.Own(s), memory.ScopeOf(s)
	counts, err := db.MemoryCounts(own)
	keep("counts", counts, err)
	list, err := db.ChatMemories(s.Key, own)
	keep("list", list, err)
	names, err := db.ChatNames(s.Key, scope)
	keep("names", names, err)
	known, err := db.CurrentKnown(s)
	keep("known", known, err)
	aware, err := db.MemoryAwarenessEdit(s.Key, first, scope)
	keep("awareness", aware, err)

	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	last := sources[len(sources)-1]
	prior, visible, err := generationIdentities(tx, Job{Session: s.Key, Turn: last.Turn}, scope, true)
	keep("identities", []any{prior, visible}, err)

	var pages []ChatComparison
	page := [2]ComparePage{{Limit: 2}, {Limit: 2}}
	for {
		v, err := db.CompareChats(context.Background(), s.Key, s.Key, page)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, v[0])
		if v[0].NextMemory == nil {
			break
		}
		if len(pages) > 50 {
			t.Fatal("the pages do not end")
		}
		page[0].MemoryAfter = *v[0].NextMemory
	}
	out["compare"] = pages
	return out
}

// However few jobs a statement holds, every read gives what one statement
// gives: the same rows, in the same order, with what one job's rows say of
// another's.
func TestChunkedReadsMatchOneStatement(t *testing.T) {
	db := testDB(t)
	s, made := sqlCacheChat(t, db, "chat:W2READ")
	first := made[0].Memories[0].ID
	want := sqlCacheReads(t, db, s, first)

	secret, total := false, 0
	for _, p := range want["compare"].([]ChatComparison) {
		for _, m := range p.MemoryPreview {
			total++
			if m["id"] == first {
				secret = m["secret"].(bool)
			}
		}
	}
	if listed := len(want["list"].([]ListedMemory)); !secret || total != listed || total < 5 {
		t.Fatalf("compared %d of %d memories, the hidden one secret: %t", total, listed, secret)
	}
	for _, n := range []int{1, 2, 3, 4} {
		sqlCacheBatch(n, func() {
			got := sqlCacheReads(t, db, s, first)
			for name := range want {
				if !reflect.DeepEqual(got[name], want[name]) {
					t.Errorf("%d jobs a statement: %s\n got %+v\nwant %+v", n, name, got[name], want[name])
				}
			}
		})
	}
}

// A chat is copied the same way however few jobs a statement holds.
func TestChunkedCopyMatchesOneStatement(t *testing.T) {
	db := testDB(t)
	s, made := sqlCacheChat(t, db, "chat:W2FROM")
	if _, err := db.MergeNames(s.Key, made[2].Names[0].ID, made[3].Names[0].ID); err != nil {
		t.Fatal(err)
	}
	copied := func(key string) (ChatOpResult, []string) {
		t.Helper()
		d := u2Session(t, db, key, "하나", "둘", "셋", "넷", "다섯")
		res, err := db.ChatOperation("copy", s.Key, key, false)
		if err != nil {
			t.Fatal(err)
		}
		list, err := db.ChatMemories(key, memory.Own(d))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		place := map[string]string{} // a record's id differs in each copy: its place does not
		for i, m := range list {
			place[m.ID] = fmt.Sprintf("record %d", i)
		}
		for _, m := range list {
			about := m.About
			if p := place[about]; p != "" {
				about = p
			}
			out = append(out, fmt.Sprintf("%d %s %q about=%q secret=%t aware=%v hold=%q person=%q", m.Turn, m.Kind, m.Body, about, m.Secret, m.Aware, m.Hold, m.Person))
		}
		names, err := db.ChatNames(key, memory.ScopeOf(d))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			out = append(out, fmt.Sprintf("%q %s memories=%d aliases=%q", n.Name, n.Type, n.Memories, n.Aliases))
		}
		merges, err := db.NameMerges(key)
		if err != nil {
			t.Fatal(err)
		}
		res.Changed = nil // the copy's own key
		return res, append(out, fmt.Sprintf("merges=%d", len(merges)))
	}
	wantResult, want := copied("chat:W2ONE")
	if wantResult.CopiedTurns != 5 {
		t.Fatalf("copied %+v", wantResult)
	}
	for _, n := range []int{1, 2} {
		sqlCacheBatch(n, func() {
			result, got := copied(fmt.Sprintf("chat:W2MANY%d", n))
			if !reflect.DeepEqual(result, wantResult) || !slices.Equal(got, want) {
				t.Errorf("%d jobs a statement:\n got %+v\n%s\nwant %+v\n%s", n, result, strings.Join(got, "\n"), wantResult, strings.Join(want, "\n"))
			}
		})
	}
}

// turnJobsBatch answers for every turn as turnJobs does for one: a branch's
// copy reads its parent's memory, else its own, else nothing.
func TestTurnJobsBatchMatchesTurnJobs(t *testing.T) {
	db := testDB(t)
	p := u2Session(t, db, "chat:W2PARENT", "과거", "다음")
	child := c26Branch(t, db, p, "chat:W2CHILD")
	check := func(when string, wantJobs int) {
		t.Helper()
		scope := append(memory.Own(child), memory.Own(p)...)
		jobs, sources, err := db.turnJobsBatch(scope)
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) != len(scope) || len(sources) != len(scope) {
			t.Fatalf("%s: %d jobs and %d sources for %d turns", when, len(jobs), len(sources), len(scope))
		}
		n := 0
		for i, turn := range scope {
			want, src, err := db.turnJobs(turn)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(jobs[i], want) || !reflect.DeepEqual(sources[i], src) {
				t.Fatalf("%s: turn %d: %v of %+v, want %v of %+v", when, i, jobs[i], sources[i], want, src)
			}
			n += len(want)
		}
		if n != wantJobs {
			t.Fatalf("%s: %d jobs, want %d", when, n, wantJobs)
		}
	}
	check("nothing made", 0)
	u2Save(t, db, child, 0, `{"memories":[{"kind":"fact","body":"분기가 만든 것"}]}`)
	check("the branch's own", 1)
	u2Save(t, db, p, 0, `{"memories":[{"kind":"fact","body":"원본이 만든 것"}]}`)
	check("the parent's", 2)
	if jobs, sources, err := db.turnJobsBatch(nil); err != nil || len(jobs) != 0 || len(sources) != 0 {
		t.Fatalf("no turn: %v %v %v", jobs, sources, err)
	}
}

// Rows written together keep their order, over more rows than one statement
// takes.
func TestAwarenessWrittenTogetherKeepsItsOrder(t *testing.T) {
	db := testDB(t)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var a memory.Awareness
	for i := range 2*insertRowsBatch + 7 {
		a.Knows = append(a.Knows, memory.Knows{Who: fmt.Sprintf("사람%d", i), Q: "q"})
	}
	a.HideFrom = memory.Who{"가", "나"}
	if err := db.saveAwareness(tx, Job{ID: 77, Session: "chat:W2"}, "M1", a); err != nil {
		t.Fatal(err)
	}
	if err := db.saveAwareness(tx, Job{ID: 77, Session: "chat:W2"}, "M2", memory.Awareness{}); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := eachOn(tx, `SELECT target,kind,who,q FROM awareness WHERE job_id=? AND session_key=? ORDER BY id`, []any{77, "chat:W2"}, func(rows *sql.Rows) error {
		var target, kind, who, q string
		if err := rows.Scan(&target, &kind, &who, &q); err != nil {
			return err
		}
		got = append(got, target+" "+kind+" "+who+" "+q)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, k := range a.Knows {
		want = append(want, "M1 knows "+k.Who+" q")
	}
	want = append(want, "M1 hide_from 가 ", "M1 hide_from 나 ")
	if !slices.Equal(got, want) {
		t.Fatalf("%d rows, want %d\n%v", len(got), len(want), got)
	}
}

// --- the known cache ---

// sqlCacheFill sets every field of a value: a pointer to something, a list of
// one, each number and text. A kind cloneKnown does not know of fails.
func sqlCacheFill(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		sqlCacheFill(t, v.Elem(), path)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		sqlCacheFill(t, v.Index(0), path+"[0]")
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() {
				t.Fatalf("%s.%s is not exported: check cloneKnown", path, f.Name)
			}
			sqlCacheFill(t, v.Field(i), path+"."+f.Name)
		}
	case reflect.String:
		v.SetString("글")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(3)
	case reflect.Float64:
		v.SetFloat(4)
	default:
		t.Fatalf("%s is a %s: check cloneKnown", path, v.Kind())
	}
}

// sqlCacheShared lists the lists and pointers two filled values share.
func sqlCacheShared(a, b reflect.Value, path string) []string {
	var out []string
	switch a.Kind() {
	case reflect.Pointer:
		if a.Pointer() == b.Pointer() {
			return []string{path}
		}
		return sqlCacheShared(a.Elem(), b.Elem(), path)
	case reflect.Slice:
		if a.Pointer() == b.Pointer() {
			out = append(out, path)
		}
		for i := range a.Len() {
			out = append(out, sqlCacheShared(a.Index(i), b.Index(i), path+"[]")...)
		}
	case reflect.Struct:
		for i := range a.NumField() {
			out = append(out, sqlCacheShared(a.Field(i), b.Field(i), path+"."+a.Type().Field(i).Name)...)
		}
	}
	return out
}

func TestCloneKnownSharesNothing(t *testing.T) {
	var k memory.Known
	sqlCacheFill(t, reflect.ValueOf(&k).Elem(), "Known")
	c := cloneKnown(k)
	if !reflect.DeepEqual(c, k) {
		t.Fatalf("the copy differs:\n got %+v\nwant %+v", c, k)
	}
	if shared := sqlCacheShared(reflect.ValueOf(k), reflect.ValueOf(c), "Known"); len(shared) > 0 {
		t.Fatalf("the copy shares %v", shared)
	}
	// nil stays nil and an empty list stays one, as they were read
	k = memory.Known{Names: []memory.KnownName{}, Memories: []memory.KnownMemory{{BodyWords: []string{}}, {}}}
	if c := cloneKnown(k); !reflect.DeepEqual(c, k) {
		t.Fatalf("empty lists: got %#v, want %#v", c, k)
	}
}

func sqlCacheKnown(text string) memory.Known {
	return memory.Known{Memories: []memory.KnownMemory{{ID: "M1", Memory: memory.Memory{Kind: "fact", Body: text, Was: memory.Refs{"M0"}}}}}
}

func sqlCacheKey(n int) knownKey {
	return knownKeyOf([]int64{int64(n)}, nil, nil, body.Day{}, false)
}

func TestKnownCacheIsOffUntilTurnedOn(t *testing.T) {
	d := &DB{}
	epoch := d.knownEpoch()
	d.known.put(sqlCacheKey(1), epoch, sqlCacheKnown("가"))
	if _, ok := d.known.get(sqlCacheKey(1)); ok {
		t.Fatal("the zero value keeps reads")
	}
	d.invalidateKnown()
	if d.knownEpoch() == epoch {
		t.Fatal("an invalidation of a cache that is off does not move the epoch")
	}
	d.SetKnownCache(true)
	d.known.put(sqlCacheKey(1), d.knownEpoch(), sqlCacheKnown("가"))
	if _, ok := d.known.get(sqlCacheKey(1)); !ok {
		t.Fatal("the cache keeps nothing")
	}
	d.SetKnownCache(false)
	if _, ok := d.known.get(sqlCacheKey(1)); ok {
		t.Fatal("a cache turned off still answers")
	}
	var none *DB
	none.invalidateKnown()
	none.SetKnownCache(true)
	if none.knownEpoch() != 0 {
		t.Fatal("no handle has an epoch")
	}
}

func TestKnownCacheKeepsNoOvertakenRead(t *testing.T) {
	d := &DB{}
	d.SetKnownCache(true)
	epoch := d.knownEpoch() // a read begins,
	d.invalidateKnown()     // a write commits,
	d.known.put(sqlCacheKey(1), epoch, sqlCacheKnown("쓰기 전"))
	if _, ok := d.known.get(sqlCacheKey(1)); ok {
		t.Fatal("what was read before the write is kept")
	}
	d.known.put(sqlCacheKey(1), d.knownEpoch(), sqlCacheKnown("쓰기 뒤"))
	if k, ok := d.known.get(sqlCacheKey(1)); !ok || k.Memories[0].Body != "쓰기 뒤" {
		t.Fatalf("read %v %+v", ok, k)
	}
	d.invalidateKnown()
	if _, ok := d.known.get(sqlCacheKey(1)); ok || d.known.bytes != 0 || d.known.order.Len() != 0 {
		t.Fatal("a write leaves entries")
	}
}

func TestKnownCacheBounds(t *testing.T) {
	d := &DB{}
	d.SetKnownCache(true)
	epoch := d.knownEpoch()
	has := func(n int) bool {
		_, ok := d.known.get(sqlCacheKey(n))
		return ok
	}
	for n := range knownCacheEntries {
		d.known.put(sqlCacheKey(n), epoch, sqlCacheKnown("가"))
	}
	if !has(0) { // read again: the second is now the oldest
		t.Fatal("an entry within the bound is gone")
	}
	d.known.put(sqlCacheKey(knownCacheEntries), epoch, sqlCacheKnown("가"))
	if len(d.known.entries) != knownCacheEntries || d.known.order.Len() != knownCacheEntries || has(1) || !has(0) || !has(knownCacheEntries) {
		t.Fatalf("%d entries; the least recently used one is not the one dropped", len(d.known.entries))
	}
	// the same key again takes the entry's place
	size := knownSize(sqlCacheKnown("가"))
	d.known.put(sqlCacheKey(0), epoch, sqlCacheKnown("가"))
	if len(d.known.entries) != knownCacheEntries || d.known.bytes != knownCacheEntries*size {
		t.Fatalf("%d entries of %d bytes", len(d.known.entries), d.known.bytes)
	}

	d.invalidateKnown()
	epoch = d.knownEpoch()
	large := sqlCacheKnown(strings.Repeat("a", 3<<20))
	for n := range 12 {
		d.known.put(sqlCacheKey(n), epoch, large)
		if d.known.bytes > knownCacheBytes {
			t.Fatalf("%d bytes kept", d.known.bytes)
		}
	}
	if len(d.known.entries) != knownCacheBytes/knownSize(large) || has(0) || !has(11) {
		t.Fatalf("%d large entries of %d bytes", len(d.known.entries), d.known.bytes)
	}
	before := len(d.known.entries)
	d.known.put(sqlCacheKey(99), epoch, sqlCacheKnown(strings.Repeat("a", knownCacheEntryMax)))
	if has(99) || len(d.known.entries) != before {
		t.Fatal("an entry over the bound is kept, or drops the others")
	}
}

func TestKnownCacheCountsEffectHow(t *testing.T) {
	d := &DB{}
	d.SetKnownCache(true)
	known := sqlCacheKnown("carrier")
	known.Memories[0].Effects = []memory.Effect{{About: "M1", Status: "fulfilled"}}
	base := knownSize(known)
	how := strings.Repeat("a", knownCacheEntryMax)
	known.Memories[0].Effects[0].How = how
	if got := knownSize(known) - base; got != allocationBytes(len(how)) {
		t.Fatalf("effect how charged %d bytes, want %d", got, allocationBytes(len(how)))
	}
	key := sqlCacheKey(0)
	d.known.put(key, d.knownEpoch(), known)
	if _, ok := d.known.get(key); ok {
		t.Fatal("cached an entry whose closure evidence puts it over the byte limit")
	}
}

func TestKnownKeysAreTheWholeInput(t *testing.T) {
	jobs := []int64{1, 2}
	turn, date := map[int64]int{1: 1, 2: 2}, map[int64]string{1: "a", 2: "b"}
	day := body.Day{Axis: "calendar", N: 3}
	base := knownKeyOf(jobs, turn, date, day, false)
	if knownKeyOf([]int64{1, 2}, map[int64]int{2: 2, 1: 1}, map[int64]string{2: "b", 1: "a"}, day, false) != base {
		t.Fatal("the same input has another key")
	}
	for name, key := range map[string]knownKey{
		"order":        knownKeyOf([]int64{2, 1}, turn, date, day, false),
		"job":          knownKeyOf([]int64{1, 3}, map[int64]int{1: 1, 3: 2}, map[int64]string{1: "a", 3: "b"}, day, false),
		"fewer jobs":   knownKeyOf([]int64{1}, turn, date, day, false),
		"turn":         knownKeyOf(jobs, map[int64]int{1: 1, 2: 3}, date, day, false),
		"date":         knownKeyOf(jobs, turn, map[int64]string{1: "a", 2: "c"}, day, false),
		"date's place": knownKeyOf(jobs, turn, map[int64]string{1: "ab"}, day, false),
		"day":          knownKeyOf(jobs, turn, date, body.Day{Axis: "calendar", N: 4}, false),
		"day's axis":   knownKeyOf(jobs, turn, date, body.Day{Axis: "day", N: 3}, false),
		"no day":       knownKeyOf(jobs, turn, date, body.Day{}, false),
		"mentions":     knownKeyOf(jobs, turn, date, day, true),
	} {
		if key == base {
			t.Errorf("another %s has the same key", name)
		}
	}
}

// A read again with nothing written reads which jobs the chat has, and none
// of their items; what a caller did to the first answer is not in the second.
// Without the cache every read reads all.
func TestKnownCacheReadsItemsOnce(t *testing.T) {
	f := &contrastFixture{memories: []memory.Memory{{Kind: "event", Body: "사건", Q: "사건", Was: memory.Refs{"M9"}}}}
	db := fixtureDB(t, f)
	scope := []memory.ScopedTurn{{Source: memory.Source{Session: "synthetic", Turn: 1}}}
	read := func() (memory.Known, int) {
		t.Helper()
		from := len(f.queries)
		k, _, err := db.knownScope(scope, false)
		if err != nil {
			t.Fatal(err)
		}
		items := 0
		for _, q := range f.queries[from:] {
			if strings.Contains(q, " FROM memories ") || strings.Contains(q, " FROM names ") || strings.Contains(q, " FROM awareness ") {
				items++
			}
		}
		if len(f.queries) == from {
			t.Fatal("the chat's jobs are not read")
		}
		return k, items
	}
	want, all := read()
	if _, items := read(); all == 0 || items != all || len(want.Memories) != 1 {
		t.Fatalf("without the cache: %d item reads, then %d", all, items)
	}
	db.SetKnownCache(true)
	first, items := read()
	if items != all || !reflect.DeepEqual(first, want) {
		t.Fatalf("the first read: %d item reads, %+v", items, first)
	}
	first.Memories[0].Body, first.Memories[0].Was[0], first.Names[0].Name = "바뀜", "M8", "바뀜"
	second, items := read()
	if items != 0 || !reflect.DeepEqual(second, want) {
		t.Fatalf("the second read: %d item reads, %+v", items, second)
	}
	second.Memories[0].Was[0] = "M7"
	if third, _ := read(); !reflect.DeepEqual(third, want) {
		t.Fatalf("the third read: %+v", third)
	}
	db.invalidateKnown()
	if _, items := read(); items != all {
		t.Fatalf("after a write: %d item reads, want %d", items, all)
	}
}

// Whatever changes a stored memory, the next read shows it: with the cache on
// it is what a handle without one reads (a memory made a secret is never
// delivered as it was before).
func TestKnownCacheIsFreshAfterEveryChange(t *testing.T) {
	db := testDB(t)
	s, made := sqlCacheChat(t, db, "chat:W2FRESH")
	db.SetKnownCache(true)
	plain := &DB{sql: db.sql} // the same database, no cache
	read := func(d *DB) memory.Known {
		t.Helper()
		k, err := d.CurrentKnown(s)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}

	// it is the cache that answers: a row changed behind it is not seen
	before := read(db)
	if _, err := db.sql.Exec(`UPDATE memories SET detail=JSON_SET(detail,'$.body','뒤에서 바꿈') WHERE id=?`, strings.TrimPrefix(made[3].Memories[0].ID, "M")); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read(db), before) || reflect.DeepEqual(read(plain), before) {
		t.Fatal("the read does not come from the cache")
	}
	db.invalidateKnown()

	change := func(name string, fn func() error) {
		t.Helper()
		read(db)
		before := read(db)
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := read(plain)
		if reflect.DeepEqual(want, before) {
			t.Fatalf("%s changes nothing", name)
		}
		if got := read(db); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: a read from before it\n got %+v\nwant %+v", name, got, want)
		}
	}
	fact, person := made[3].Memories[0].ID, made[2].Names[0].ID
	change("edit", func() error {
		text := "고친 사실"
		return db.EditMemory(s.Key, fact, &text, nil)
	})
	change("secret", func() error {
		_, err := db.EditMemoryAwareness(s.Key, fact, nil, nil, nil, []AwarenessOp{{Op: "add", Kind: "hide_from", PersonID: person}}, memory.ScopeOf(s))
		return err
	})
	change("rename", func() error {
		_, err := db.EditName(s.Key, made[3].Names[0].ID, "다른 이름")
		return err
	})
	change("merge", func() error {
		_, err := db.MergeNames(s.Key, person, made[3].Names[0].ID)
		return err
	})
	change("delete", func() error { return db.DeleteMemory(s.Key, made[2].Memories[0].ID) })
	change("remake", func() error { return db.RemakeGeneration(turnSource(s, 4)) })
	change("save", func() error {
		j, err := db.JobFor(turnSource(s, 4))
		if err != nil {
			return err
		}
		_, err = db.SaveGeneration(j, Generation{Output: parse(t, fmt.Sprintf(`{"memories":[{"ref":%q,"q":"다시 숨겼다","hide_from":[%q]}]}`, made[0].Memories[1].ID, person))})
		return err
	})

	// a hold is read beside the cache, and drops it all the same
	epoch := db.knownEpoch()
	if _, err := db.SetMemoryHold(s.Key, fact, HoldMute); err != nil {
		t.Fatal(err)
	}
	if db.knownEpoch() == epoch {
		t.Fatal("a hold keeps the reads from before it")
	}

	epoch = db.knownEpoch()
	if err := db.ResetData(context.Background()); err != nil {
		t.Fatal(err)
	}
	if k := read(db); db.knownEpoch() == epoch || len(k.Memories) != 0 || len(k.Names) != 0 {
		t.Fatalf("after a reset: %+v", k)
	}
}

// The backend's own handle keeps read memories, and reads what every writer
// left: a warm read is dropped by ApplyDedupNames, UnmergeNames and a
// SaveSession that clears a dropped text.
func TestBackendHandleReadsWhatEveryWriterLeft(t *testing.T) {
	db := testDB(t)
	const chat = "chat:W2BACKEND"
	_, scope := dedupMultiFixture(t, db, chat)
	backend, err := OpenWithOptions(dbDSNForTest(t), OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	if _, on := backend.known.enabled(); !on {
		t.Fatal("the backend's handle keeps no read memories")
	}
	plain := &DB{sql: backend.sql} // the same database, no cache
	read := func(d *DB) memory.Known {
		t.Helper()
		k, _, err := d.knownScope(scope, false)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	change := func(name string, fn func() error) {
		t.Helper()
		read(backend)
		if len(backend.known.entries) == 0 {
			t.Fatalf("%s: the read before it is not kept", name)
		}
		before := read(backend)
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want := read(plain)
		if reflect.DeepEqual(want, before) {
			t.Fatalf("%s changes nothing", name)
		}
		if got := read(backend); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: a read from before it\n got %+v\nwant %+v", name, got, want)
		}
	}
	var merged DedupResult
	change("dedup", func() error {
		p, err := backend.PreviewDedupNames(chat, scope, false)
		if err != nil {
			return err
		}
		names, err := backend.ChatNames(chat, scope)
		if err != nil {
			return err
		}
		merged, err = backend.ApplyDedupNames(chat, names, p.PlanToken)
		return err
	})
	if len(merged.MergeIDs) == 0 {
		t.Fatalf("nothing merged: %+v", merged)
	}
	change("unmerge", func() error {
		_, err := backend.UnmergeNames(chat, merged.MergeIDs[0])
		return err
	})

	// a rewritten reply: its old text is cleared from the stored rows of the
	// jobs that read it, so nothing read before may be kept
	s := u2Session(t, backend, "chat:W2SCRUB", "하나", "둘")
	u2Save(t, backend, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"둘째","q":"둘 답"}]}`)
	// a save that drops nothing changes no stored item and keeps the reads
	epoch := backend.knownEpoch()
	if err := backend.SaveSession(s, nil, nil); err != nil {
		t.Fatal(err)
	}
	if backend.knownEpoch() != epoch {
		t.Fatal("a save that drops no text drops the reads")
	}
	scope = memory.Own(s) // a request that began before the rewrite
	s.Apply(lsnap(lifecycle.SourceOutputEvent,
		lrow(s.Key+"u0", "user", "", "하나"), lrow(s.Key+"a0", "char", "", "하나 답"),
		lrow(s.Key+"u1", "user", "", "둘"), lrow(s.Key+"a1", "char", "", "다시 쓴 답")))
	if len(s.PrunedTexts()) == 0 {
		t.Fatal("the rewritten reply drops no text")
	}
	if k := read(backend); len(k.Memories) != 1 || k.Memories[0].Q != "둘 답" {
		t.Fatalf("before the save: %+v", k.Memories)
	}
	change("dropped text", func() error { return backend.SaveSession(s, s.TakeEvents(), nil) })
	if k := read(backend); len(k.Memories) != 1 || k.Memories[0].Q != "" {
		t.Fatalf("the dropped text is still read: %+v", k.Memories)
	}
}

// A body scan reads the same however few jobs a statement holds, and with
// more jobs than one statement can bind.
func TestChunkedBodyScanMatchesOneStatement(t *testing.T) {
	db := testDB(t)
	s, made := sqlCacheChat(t, db, "chat:W2SCAN")
	mother, child, byHand := made[1].Names[0], made[2].Names[0], made[3].Names[0]
	event := func(job int64, kind, who, detail string) {
		t.Helper()
		if _, err := db.sql.Exec(`INSERT INTO body_events (session_key, job_id, pos, kind, who, detail) VALUES (?,?,0,?,?,?)`, s.Key, job, kind, who, detail); err != nil {
			t.Fatal(err)
		}
	}
	event(mother.Job, "pregnancy_ended", mother.ID, fmt.Sprintf(`{"kind":"pregnancy_ended","who":%q,"outcome":"birth","child":%q}`, mother.ID, child.ID))
	event(0, "period_start", byHand.ID, fmt.Sprintf(`{"kind":"period_start","who":%q}`, byHand.ID))

	scope := memory.ScopeOf(s)
	plan := func() BodyScanPlan {
		t.Helper()
		p, err := db.BodyScanPlan(context.Background(), s.Key, scope)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	want := plan()
	if len(want.People) == 0 || len(want.Turns) != 5 {
		t.Fatalf("fixture: %+v", want)
	}
	for _, p := range want.People {
		if p.Who == mother.ID || p.Who == byHand.ID {
			t.Fatalf("%s has a recorded body fact and is scanned", p.Who)
		}
	}
	for _, n := range []int{1, 2, 3, 4} {
		sqlCacheBatch(n, func() {
			if got := plan(); !reflect.DeepEqual(got, want) {
				t.Errorf("%d jobs a statement:\n got %+v\nwant %+v", n, got, want)
			}
		})
	}

	few, err := db.bodyScanScope(s.Key, scope, false)
	if err != nil {
		t.Fatal(err)
	}
	many := few
	many.jobs = []int64{few.jobs[0]}
	for i := range 70000 { // jobs without rows between the chat's own
		many.jobs = append(many.jobs, int64(1)<<40+int64(i))
	}
	many.jobs = append(many.jobs, few.jobs[1:]...)
	read := func(scope bodyScanScope) ([]StoredName, map[string]bool) {
		t.Helper()
		names, err := db.bodyScanNames(scope.jobs)
		if err != nil {
			t.Fatal(err)
		}
		blocked := map[string]bool{}
		if err := db.bodyScanEvents(s.Key, scope, func(id string) string { return id }, blocked, map[string]bodyProfile{}, map[string]bool{}); err != nil {
			t.Fatal(err)
		}
		return names, blocked
	}
	wantNames, wantBlocked := read(few)
	if len(wantNames) == 0 || !wantBlocked[mother.ID] || !wantBlocked[byHand.ID] {
		t.Fatalf("fixture: %v %v", wantNames, wantBlocked)
	}
	if names, blocked := read(many); !reflect.DeepEqual(names, wantNames) || !reflect.DeepEqual(blocked, wantBlocked) {
		t.Fatalf("%d jobs:\n got %v %v\nwant %v %v", len(many.jobs), names, blocked, wantNames, wantBlocked)
	}
}

// Every text one save drops is queued by itself, with the same held texts.
func TestDroppedTextsShareTheirHeldTexts(t *testing.T) {
	db := testDB(t)
	db.SetAsyncObservationScrub(true)
	s := u2Session(t, db, "chat:W2HELD", "하나", "둘")
	s.Apply(lsnap(lifecycle.SourceOutputEvent,
		lrow(s.Key+"u0", "user", "", "하나"), lrow(s.Key+"a0", "char", "", "고친 첫 답"),
		lrow(s.Key+"u1", "user", "", "둘"), lrow(s.Key+"a1", "char", "", "고친 둘째 답")))
	drops := map[string]bool{}
	for _, texts := range s.PrunedTexts() {
		for _, text := range texts {
			drops[text] = true
		}
	}
	if len(drops) != 2 {
		t.Fatalf("fixture: dropped %v", drops)
	}
	if err := db.SaveSession(s, s.TakeEvents(), nil); err != nil {
		t.Fatal(err)
	}
	var held []string
	for text := range s.Held() {
		held = append(held, text)
	}
	slices.Sort(held)
	queued := 0
	if err := db.each(`SELECT dropped_text, held_json, attempts FROM pending_observation_scrubs`, nil, func(rows *sql.Rows) error {
		var text, list string
		var attempts int
		if err := rows.Scan(&text, &list, &attempts); err != nil {
			return err
		}
		var got []string
		if err := json.Unmarshal([]byte(list), &got); err != nil {
			return err
		}
		if !drops[text] || attempts != 0 || !slices.Equal(got, held) {
			t.Errorf("queued %q (%d attempts) with %q, want %q", text, attempts, got, held)
		}
		delete(drops, text)
		queued++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if queued != 2 {
		t.Fatalf("%d texts queued", queued)
	}
}
