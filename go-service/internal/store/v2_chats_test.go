package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// For a nonempty chat list, SELECTs = 7 + legacyKind(0 or 1) +
// 5*ceil(audienceJobIDs/500). Public chats add no per-chat or per-turn queries.
func v2ChatSelects(t *testing.T, db *DB) int {
	t.Helper()
	var label string
	var n int
	if err := db.sql.QueryRow("SHOW SESSION STATUS LIKE 'Com_select'").Scan(&label, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestR3ChatSecretScopeMariaDB(t *testing.T) {
	db := testDB(t)
	db.sql.SetMaxOpenConns(1)
	db.sql.SetMaxIdleConns(1)
	parent := u2Session(t, db, "chat:secret", "secret", "later")
	u2Save(t, db, parent, 0, u2Output)
	u2Save(t, db, parent, 1, `{"memories":[{"kind":"fact","body":"public"}]}`)
	child := c26Branch(t, db, parent, "chat:inherited")
	public := u2Session(t, db, "chat:public", "public")
	job, _ := u2Save(t, db, public, 0, `{"memories":[{"kind":"fact","body":"public"}]}`)
	// Counts use the kind column. Invalid detail proves this unrelated job
	// never enters the audience decoding path while another chat has secrets.
	v20Exec(t, db, `UPDATE memories SET detail='invalid json' WHERE job_id=`+fmt.Sprint(job.ID))
	sel := func() int { return v2ChatSelects(t, db) }
	before := sel()
	list, err := db.ChatList()
	firstReads := sel() - before
	if err != nil || firstReads != 12 || len(list) != 3 {
		t.Fatalf("list=%+v SELECTs=%d want=12 err=%v", list, firstReads, err)
	}
	for _, c := range list {
		want := []int{2}
		secrets := 0
		if c.Key != public.Key {
			session := parent
			want = []int{4, 2}
			if c.Key == child.Key {
				session = child
				want = []int{4}
			}
			k, err := db.CurrentKnown(session)
			if err != nil {
				t.Fatal(err)
			}
			book := NewAwarenessBook(k)
			for _, m := range k.Memories {
				if book.RecordProtection(m.ID, AwarenessPlacement{}).Protected() {
					secrets++
				}
			}
			if secrets == 0 {
				t.Fatal("fixture has no inherited secret")
			}
		}
		if c.SecretCount != secrets || !reflect.DeepEqual(c.Sparkline, want) {
			t.Fatalf("%s count=%d want=%d sparkline=%v want=%v", c.Key, c.SecretCount, secrets, c.Sparkline, want)
		}
	}
	u2Session(t, db, "chat:public-empty", "another zero")
	before = sel()
	if _, err := db.ChatList(); err != nil {
		t.Fatal(err)
	}
	if second := sel() - before; second != firstReads {
		t.Fatalf("queries grew with chat count: %d to %d", firstReads, second)
	}
}

func TestV2ChatCountsMariaDB(t *testing.T) {
	db := testDB(t)
	db.sql.SetMaxOpenConns(1)
	db.sql.SetMaxIdleConns(1)
	full := u2Session(t, db, "chat:v2-full", "first", "second", "third")
	u2Save(t, db, full, 0, u2Output)
	u2Save(t, db, full, 1, u2Output)
	u2Session(t, db, "chat:v2-empty", "no memories")
	sel := func() int { return v2ChatSelects(t, db) }
	before := sel()
	list, err := db.ChatList()
	if err != nil {
		t.Fatal(err)
	}
	firstReads := sel() - before
	if firstReads != 12 {
		t.Fatalf("ChatList executed %d SELECT statements, want 12", firstReads)
	}
	if len(list) != 2 {
		t.Fatalf("missing zero-memory chat: %+v", list)
	}
	for _, c := range list {
		want, err := db.chatMemoryCounts(c.Key)
		if err != nil || !reflect.DeepEqual(c.Memories, want) {
			t.Fatalf("%s: aggregate=%v legacy=%v err=%v", c.Key, c.Memories, want, err)
		}
		if c.Key == full.Key && (c.Memories["event"] != 2 || c.Memories["fact"] != 2 || c.Memories["view"] != 2) {
			t.Fatalf("join multiplied rows: %v", c.Memories)
		}
		if c.Key == full.Key {
			k, err := db.CurrentKnown(full)
			if err != nil {
				t.Fatal(err)
			}
			book := NewAwarenessBook(k)
			secrets := 0
			for _, m := range k.Memories {
				if book.RecordProtection(m.ID, AwarenessPlacement{}).Protected() {
					secrets++
				}
			}
			if secrets == 0 || c.SecretCount != secrets || !reflect.DeepEqual(c.Sparkline, []int{4, 4, 1}) {
				t.Fatalf("secret count=%d want=%d activity=%v", c.SecretCount, secrets, c.Sparkline)
			}
		} else if c.SecretCount != 0 || !reflect.DeepEqual(c.Sparkline, []int{1}) {
			t.Fatalf("empty chat: %+v", c)
		}
	}
	u2Session(t, db, "chat:v2-empty-two", "another zero")
	before = sel()
	_, err = db.ChatList()
	if err != nil {
		t.Fatal(err)
	}
	if second := sel() - before; second != firstReads {
		t.Fatalf("queries grew with chat count: %d to %d", firstReads, second)
	}
	t.Logf("chat list SELECT count=%d", firstReads)
}

func TestV2ChatListLargeRevisionsPerformanceMariaDB(t *testing.T) {
	db := testDB(t)
	db.sql.SetMaxOpenConns(1)
	db.sql.SetMaxIdleConns(1)
	large := strings.Repeat("A quoted \"line\" with \\slashes and <>&.\n", 32000)
	parent := u2Session(t, db, "chat:large-parent", large, large+" later")
	u2Save(t, db, parent, 0, u2Output)
	u2Save(t, db, parent, 1, `{"memories":[{"kind":"fact","body":"public"}]}`)
	child := c26Branch(t, db, parent, "chat:large-child")
	public := u2Session(t, db, "chat:large-public", large+" public")
	u2Save(t, db, public, 0, `{"memories":[{"kind":"view","body":"public view"}]}`)

	var revisionBytes int64
	if err := db.sql.QueryRow(`SELECT SUM(OCTET_LENGTH(data)) FROM revisions`).Scan(&revisionBytes); err != nil || revisionBytes < 4*1024*1024 {
		t.Fatalf("revision fixture bytes=%d err=%v", revisionBytes, err)
	}
	known, err := db.CurrentKnown(parent)
	if err != nil {
		t.Fatal(err)
	}
	book := NewAwarenessBook(known)
	secretCount := 0
	for _, m := range known.Memories {
		if book.RecordProtection(m.ID, AwarenessPlacement{}).Protected() {
			secretCount++
		}
	}
	if secretCount == 0 {
		t.Fatal("fixture has no protected memories")
	}
	wants := map[string]ChatInfo{
		parent.Key: {Memories: map[string]int{"event": 1, "fact": 2, "view": 1}, SecretCount: secretCount, Sparkline: []int{4, 2}},
		child.Key:  {Memories: map[string]int{"event": 1, "fact": 1, "view": 1}, SecretCount: secretCount, Sparkline: []int{4}, ParentKey: parent.Key, ParentTurn: parent.ActiveTurns()[0].ID},
		public.Key: {Memories: map[string]int{"view": 1}, Sparkline: []int{2}},
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	list, err := db.ChatList()
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	t.Logf("ChatList for %d revision bytes took %.3f ms; HeapAlloc delta=%d bytes, TotalAlloc delta=%d bytes",
		revisionBytes, float64(elapsed)/float64(time.Millisecond), int64(after.HeapAlloc)-int64(before.HeapAlloc), after.TotalAlloc-before.TotalAlloc)
	if err != nil || len(list) != len(wants) || elapsed >= 1500*time.Millisecond {
		t.Fatalf("ChatList took %s, got %d chats, err=%v", elapsed, len(list), err)
	}
	for _, c := range list {
		want, ok := wants[c.Key]
		if !ok || !reflect.DeepEqual(c.Memories, want.Memories) || c.SecretCount != want.SecretCount ||
			!reflect.DeepEqual(c.Sparkline, want.Sparkline) || c.ParentKey != want.ParentKey || c.ParentTurn != want.ParentTurn {
			t.Fatalf("%s: got %+v, want %+v", c.Key, c, want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.ChatListContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ChatListContext error=%v", err)
	}
}

func TestV2ChatListBranchHeavyStreamingMariaDB(t *testing.T) {
	db := testDB(t)
	db.sql.SetMaxOpenConns(1)
	db.sql.SetMaxIdleConns(1)
	const parentKey = "chat:heavy"
	const editedKey = "chat:heavy\x01 "
	// A prefix followed by a control character sorts differently in Go and
	// MariaDB's space-padded utf8mb4_bin collation. Use distinct chat keys.
	const inheritedKey = "chat:heavy-child"
	const fact = `{"memories":[{"kind":"fact","body":"public fact"}]}`
	const secret = `{"entities":[{"id":"n1","name":"Observer","type":"person"}],"memories":[{"kind":"fact","body":"private fact","unaware":["n1"]}]}`
	const view = `{"memories":[{"kind":"view","body":"branch view"}]}`
	const event = `{"memories":[{"kind":"event","body":"branch event"}]}`
	large := strings.Repeat("revision text with \"quotes\" and <>&.\n", 6800)
	var turns []*lifecycle.Turn
	for i := 1; i <= 10; i++ {
		turns = append(turns, &lifecycle.Turn{
			ID: i, Confirmed: true,
			Members: []*lifecycle.Member{{Key: fmt.Sprintf("u%d", i), Data: fmt.Sprintf("input %d", i), State: lifecycle.Active}},
			Responses: []*lifecycle.ResponseRow{
				{Key: fmt.Sprintf("a%d", i), State: lifecycle.Active, Revisions: []lifecycle.Revision{{Seq: 2*i - 1, Data: large}}},
				{Key: fmt.Sprintf("b%d", i), State: lifecycle.Active, Revisions: []lifecycle.Revision{{Seq: 2 * i, Data: "continuation"}}},
			},
		})
	}
	parent := lifecycle.Restore(parentKey, turns, nil)
	if err := db.SaveSession(parent, nil, nil); err != nil {
		t.Fatal(err)
	}
	u2Save(t, db, parent, 0, secret)
	for i := 1; i < 9; i++ {
		u2Save(t, db, parent, i, fact)
	}
	branch := func(key string, edited bool) {
		t.Helper()
		var copied []*lifecycle.Turn
		b, err := json.Marshal(turns)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &copied); err != nil {
			t.Fatal(err)
		}
		s := lifecycle.Restore(key, copied, nil)
		s.BranchOf = [2]string{parent.Key, "b10"}
		copies := map[int]lifecycle.Copy{}
		for i, turn := range copied {
			src, err := json.Marshal(memory.SourceOf(parent.Key, turns[i]))
			if err != nil {
				t.Fatal(err)
			}
			copies[turn.ID] = lifecycle.Copy{Own: memory.WholeSourceOf(key, turn).Key(), Source: string(src)}
		}
		s.RecordCopies(s.BranchOf, copies)
		if edited {
			copied[0].Responses[0].Revisions[0].Data += " edited"
			copied[1].Responses[0].Off = true
			copied[2].Members[0].Off = true
		}
		if err := db.SaveSession(s, nil, nil); err != nil {
			t.Fatal(err)
		}
		if edited {
			u2Save(t, db, s, 0, view)
			u2Save(t, db, s, 1, event)
			u2Save(t, db, s, 2, view)
		} else {
			// The last recorded parent copy has no completed job yet.
			u2Save(t, db, s, 9, view)
		}
	}
	branch(inheritedKey, false)
	branch(editedKey, true)

	var copyBytes, copyCount int64
	if err := db.sql.QueryRow(`SELECT COUNT(*),SUM(OCTET_LENGTH(source)) FROM branch_copies`).Scan(&copyCount, &copyBytes); err != nil || copyCount != 20 || copyBytes < 5_000_000 {
		t.Fatalf("branch copy fixture: %d copies, %d bytes, err=%v", copyCount, copyBytes, err)
	}
	wants := map[string]ChatInfo{
		parentKey:    {Memories: map[string]int{"fact": 9}, SecretCount: 1, Sparkline: []int{2, 2, 2, 2, 2, 2, 2, 2, 2, 1}},
		inheritedKey: {Memories: map[string]int{"fact": 9, "view": 1}, SecretCount: 1, Sparkline: []int{2, 2, 2, 2, 2, 2, 2, 2, 2, 2}, ParentKey: parentKey, ParentTurn: 10},
		editedKey:    {Memories: map[string]int{"fact": 6, "view": 2, "event": 1}, Sparkline: []int{2, 2, 2, 2, 2, 2, 2, 2, 2, 1}, ParentKey: parentKey, ParentTurn: 10},
	}
	check := func(wantReads int) {
		t.Helper()
		runtime.GC()
		var before, after, collected runtime.MemStats
		runtime.ReadMemStats(&before)
		readsBefore := v2ChatSelects(t, db)
		stop := make(chan struct{})
		peak := make(chan uint64, 1)
		go func() {
			maxHeap := before.HeapAlloc
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					var sample runtime.MemStats
					runtime.ReadMemStats(&sample)
					maxHeap = max(maxHeap, sample.HeapAlloc)
				case <-stop:
					peak <- maxHeap
					return
				}
			}
		}()
		start := time.Now()
		list, err := db.ChatList()
		elapsed := time.Since(start)
		close(stop)
		maxHeap := <-peak
		runtime.ReadMemStats(&after)
		reads := v2ChatSelects(t, db) - readsBefore
		runtime.GC()
		runtime.ReadMemStats(&collected)
		t.Logf("ChatList: %d branch copy bytes, %s, SELECTs=%d, sampled peak HeapAlloc delta=%d bytes, HeapAlloc delta=%d bytes, after GC=%d bytes, TotalAlloc delta=%d bytes",
			copyBytes, elapsed, reads, max(maxHeap, after.HeapAlloc)-before.HeapAlloc, int64(after.HeapAlloc)-int64(before.HeapAlloc), int64(collected.HeapAlloc)-int64(before.HeapAlloc), after.TotalAlloc-before.TotalAlloc)
		if err != nil || len(list) != len(wants) || reads != wantReads || elapsed >= 1500*time.Millisecond {
			t.Fatalf("ChatList got %d chats, SELECTs=%d want=%d, elapsed=%s, err=%v", len(list), reads, wantReads, elapsed, err)
		}
		for _, c := range list {
			want, ok := wants[c.Key]
			if !ok || !reflect.DeepEqual(c.Memories, want.Memories) || c.SecretCount != want.SecretCount ||
				!reflect.DeepEqual(c.Sparkline, want.Sparkline) || c.ParentKey != want.ParentKey || c.ParentTurn != want.ParentTurn {
				t.Fatalf("%q: got %+v, want %+v", c.Key, c, want)
			}
		}
	}
	check(12)
	v20Exec(t, db, `DELETE FROM awareness`)
	for key, want := range wants {
		want.SecretCount = 0
		wants[key] = want
	}
	check(7)
}

func TestV2ChatListCoveringIndexesMariaDB(t *testing.T) {
	db := testDB(t)
	indexes := []struct{ table, name, columns string }{
		{"gen_jobs", "gen_jobs_state_source", "state,source_key,job_id"},
		{"memories", "memories_job_kind", "job_id,kind"},
		{"awareness", "awareness_kind_job", "kind,job_id"},
		{"turn_members", "by_turn", "session_key,turn_id,ord"},
		{"response_rows", "by_turn", "session_key,turn_id,ord"},
	}
	check := func() {
		t.Helper()
		for _, index := range indexes {
			var columns string
			err := db.sql.QueryRow(`SELECT COALESCE(GROUP_CONCAT(column_name ORDER BY seq_in_index),'')
				FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name=? AND index_name=?`, index.table, index.name).Scan(&columns)
			if err != nil || columns != index.columns {
				t.Fatalf("%s columns=%q want=%q err=%v", index.name, columns, index.columns, err)
			}
		}
	}
	check()
	s := u2Session(t, db, "chat:indexes", "indexed turn")
	u2Save(t, db, s, 0, u2Output)
	drop := func() {
		for _, index := range indexes {
			v20Exec(t, db, "DROP INDEX "+index.name+" ON "+index.table)
		}
	}
	migrateAndCheck := func() {
		t.Helper()
		if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err != nil {
			t.Fatal(err)
		}
		check()
		list, err := db.ChatList()
		if err != nil || len(list) != 1 || list[0].Memories["fact"] != 1 || list[0].SecretCount == 0 {
			t.Fatalf("ChatList after restoring indexes: list=%+v err=%v", list, err)
		}
	}
	drop()
	migrateAndCheck()
	migrateAndCheck() // Already-v20 repair is idempotent.
	legacyV20Fixture(t, db)
	drop()
	migrateAndCheck() // Legacy conversion guarantees the same five indexes.
}

func TestV2ChatListLegacyKindAndEmptyInheritedJobMariaDB(t *testing.T) {
	db := testDB(t)
	db.sql.SetMaxOpenConns(1)
	db.sql.SetMaxIdleConns(1)
	parent := u2Session(t, db, "chat:empty-parent", "empty completed turn")
	u2Save(t, db, parent, 0, `{"memories":[]}`)
	child := c26Branch(t, db, parent, "chat:empty-inherited")
	u2Save(t, db, child, 0, u2Output)
	legacy := u2Session(t, db, "chat:legacy-kind", "legacy details")
	job, _ := u2Save(t, db, legacy, 0, `{"memories":[{"kind":"fact","body":"legacy fact"}]}`)
	v20Exec(t, db, fmt.Sprintf(`UPDATE memories SET kind='',detail='{"body":"legacy fact","slot":"status"}' WHERE job_id=%d`, job.ID))
	before := v2ChatSelects(t, db)
	list, err := db.ChatList()
	if reads := v2ChatSelects(t, db) - before; err != nil || len(list) != 3 || reads != 8 {
		t.Fatalf("list=%+v SELECTs=%d want=8 err=%v", list, reads, err)
	}
	for _, chat := range list {
		counts := map[string]int{}
		sparkline := []int{1}
		if chat.Key == legacy.Key {
			counts["fact"] = 1
			sparkline = []int{2}
		}
		if !reflect.DeepEqual(chat.Memories, counts) || chat.SecretCount != 0 || !reflect.DeepEqual(chat.Sparkline, sparkline) {
			t.Fatalf("%s: got %+v, want counts=%v sparkline=%v", chat.Key, chat, counts, sparkline)
		}
	}
}

func TestV2ChatListMultiChunkCrossJobAndLegacySecretsMariaDB(t *testing.T) {
	t.Run("cross-job and legacy", func(t *testing.T) {
		db := testDB(t)
		db.sql.SetMaxOpenConns(1)
		db.sql.SetMaxIdleConns(1)
		secret := u2Session(t, db, "chat:secret", "first", "later")
		_, first := u2Save(t, db, secret, 0, `{"entities":[{"id":"n1","name":"Observer","type":"person"}],"memories":[{"kind":"fact","body":"private fact"}]}`)
		if len(first.Awareness) != 0 || len(first.Memories) != 1 || len(first.Names) != 1 {
			t.Fatalf("unexpected first job: %+v", first)
		}
		second, _ := u2Save(t, db, secret, 1, `{"memories":[{"kind":"event","body":"later event"}]}`)
		if _, err := db.sql.Exec(`INSERT INTO awareness (session_key,job_id,target,kind,who,part,q) VALUES (?,?,?,'unaware',?,'','')`,
			secret.Key, second.ID, first.Memories[0].ID, first.Names[0].ID); err != nil {
			t.Fatal(err)
		}
		public := u2Session(t, db, "chat:public", "public")
		job, _ := u2Save(t, db, public, 0, `{"memories":[{"kind":"view","body":"public view"}]}`)
		v20Exec(t, db, fmt.Sprintf(`UPDATE memories SET detail='invalid json' WHERE job_id=%d`, job.ID))

		check := func(wants map[string]ChatInfo, wantReads int) {
			t.Helper()
			before := v2ChatSelects(t, db)
			list, err := db.ChatList()
			reads := v2ChatSelects(t, db) - before
			if err != nil || len(list) != len(wants) || reads != wantReads {
				t.Fatalf("list=%+v SELECTs=%d want=%d err=%v", list, reads, wantReads, err)
			}
			for _, c := range list {
				want, ok := wants[c.Key]
				if !ok || !reflect.DeepEqual(c.Memories, want.Memories) || c.SecretCount != want.SecretCount || !reflect.DeepEqual(c.Sparkline, want.Sparkline) {
					t.Fatalf("%s got %+v want %+v", c.Key, c, want)
				}
			}
			t.Logf("SELECTs=%d", reads)
		}
		wants := map[string]ChatInfo{
			secret.Key: {Memories: map[string]int{"fact": 1, "event": 1}, SecretCount: 1, Sparkline: []int{2, 2}},
			public.Key: {Memories: map[string]int{"view": 1}, Sparkline: []int{2}},
		}
		check(wants, 12)
		legacy := u2Session(t, db, "chat:legacy", "legacy")
		legacyJob, _ := u2Save(t, db, legacy, 0, `{"memories":[{"kind":"fact","body":"legacy fact"}]}`)
		v20Exec(t, db, fmt.Sprintf(`UPDATE memories SET kind='',detail='{"body":"legacy fact","slot":"status"}' WHERE job_id=%d`, legacyJob.ID))
		wants[legacy.Key] = ChatInfo{Memories: map[string]int{"fact": 1}, Sparkline: []int{2}}
		check(wants, 13)
	})

	t.Run("500 and 501 audience jobs", func(t *testing.T) {
		db := testDB(t)
		db.sql.SetMaxOpenConns(1)
		db.sql.SetMaxIdleConns(1)
		s := lifecycle.NewSession("chat:chunked")
		var rows []lifecycle.Row
		for i := 0; i < 501; i++ {
			rows = append(rows, lrow(fmt.Sprintf("u%d", i), "user", "", fmt.Sprintf("input %d", i)),
				lrow(fmt.Sprintf("a%d", i), "char", "", fmt.Sprintf("response %d", i)))
		}
		s.Apply(lsnap(lifecycle.SourceLoad, rows...))
		if len(s.ActiveTurns()) != 501 {
			t.Fatalf("fixture has %d turns, want 501", len(s.ActiveTurns()))
		}
		if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
			t.Fatal(err)
		}
		const publicOutput = `{"memories":[{"kind":"fact","body":"public fact"}]}`
		const secretOutput = `{"entities":[{"id":"n1","name":"Observer","type":"person"}],"memories":[{"kind":"fact","body":"private fact","unaware":["n1"]}]}`
		u2Save(t, db, s, 0, secretOutput)
		for i := 1; i < 500; i++ {
			u2Save(t, db, s, i, publicOutput)
		}
		check := func(jobs, secrets, wantReads int) {
			t.Helper()
			before := v2ChatSelects(t, db)
			list, err := db.ChatList()
			reads := v2ChatSelects(t, db) - before
			if err != nil || len(list) != 1 || reads != wantReads || !reflect.DeepEqual(list[0].Memories, map[string]int{"fact": jobs}) || list[0].SecretCount != secrets {
				t.Fatalf("%d jobs: list=%+v SELECTs=%d want=%d secrets want=%d err=%v", jobs, list, reads, wantReads, secrets, err)
			}
			t.Logf("%d audience jobs: SELECTs=%d secrets=%d", jobs, reads, secrets)
		}
		check(500, 1, 12)
		u2Save(t, db, s, 500, secretOutput)
		check(501, 2, 17)
	})
}

func TestV2ChatListTurnsWithoutResponsesMariaDB(t *testing.T) {
	db := testDB(t)
	db.sql.SetMaxOpenConns(1)
	db.sql.SetMaxIdleConns(1)
	// Empty eligible sessions before, between and after chats with responses.
	for _, key := range []string{"chat:a", "chat:c", "chat:e"} {
		u2Session(t, db, key, "inactive")
		v20Exec(t, db, fmt.Sprintf(`UPDATE logical_turns SET inactive=1 WHERE session_key='%s'`, key))
	}
	s := u2Session(t, db, "chat:b", "first", "second", "third", "fourth", "fifth")
	for _, i := range []int{0, 2, 4} {
		v20Exec(t, db, fmt.Sprintf(`DELETE FROM response_rows WHERE session_key='%s' AND turn_id=%d`, s.Key, s.ActiveTurns()[i].ID))
	}
	u2Session(t, db, "chat:d", "another active turn")
	before := v2ChatSelects(t, db)
	list, err := db.ChatList()
	if reads := v2ChatSelects(t, db) - before; err != nil || len(list) != 5 || reads != 7 {
		t.Fatalf("list=%+v SELECTs=%d want=7 err=%v", list, reads, err)
	}
	for _, c := range list {
		want := []int{}
		switch c.Key {
		case "chat:b":
			want = []int{1, 1, 1, 1, 1}
		case "chat:d":
			want = []int{1}
		}
		if !reflect.DeepEqual(c.Sparkline, want) || len(c.Memories) != 0 || c.SecretCount != 0 {
			t.Fatalf("%s: got %+v want sparkline %v", c.Key, c, want)
		}
	}
}
