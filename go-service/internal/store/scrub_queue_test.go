package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/observe"
)

func TestScrubBackoffDoublesUpToFiveMinutes(t *testing.T) {
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := scrubBackoff(i + 1); got != w {
			t.Fatalf("attempt %d: %v, want %v", i+1, got, w)
		}
	}
	if scrubBackoff(0) != 5*time.Second || scrubBackoff(1000) != 5*time.Minute {
		t.Fatal("backoff outside the attempts counted")
	}
}

func TestMergeIDsKeepsOrderOnceEachAndLimit(t *testing.T) {
	got := mergeIDs([]int64{1, 4, 6, 9}, []int64{2, 4, 7}, 5)
	if !slices.Equal(got, []int64{1, 2, 4, 6, 7}) {
		t.Fatalf("merged %v", got)
	}
	if got := mergeIDs(nil, []int64{3}, 5); !slices.Equal(got, []int64{3}) {
		t.Fatalf("one side only: %v", got)
	}
}

func TestRawObservationIndexesAndQueueTable(t *testing.T) {
	db := testDB(t)
	for _, name := range []string{"by_chat_received", "by_chat2_received", "by_bare_hook"} {
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='raw_observations' AND index_name=?`, name).Scan(&n); err != nil || n == 0 {
			t.Fatalf("index %s: %d %v", name, n, err)
		}
	}
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
}

// The backend's SaveSession queues the scrub of the raw observations and
// the queue, worked in chunks of one observation, leaves them as the
// synchronous scrub does (TestReplacedBodyLeavesBareHooks).
func TestQueuedScrubMatchesSynchronousScrub(t *testing.T) {
	db := testDB(t)
	db.SetAsyncObservationScrub(true)
	ctx := context.Background()
	sink := RawSink{DB: db}
	seq := 0
	write := func(ev string) int {
		t.Helper()
		seq++
		if _, err := sink.Write([]observe.Record{{Event: json.RawMessage(fmt.Sprintf(ev, seq)), ReceivedAt: time.Now().UTC().Format(time.RFC3339Nano), ReceiveSeq: uint64(seq)}}); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	bare := func(hook, text string) int {
		t.Helper()
		return write(fmt.Sprintf(`{"boot_id":"b","seq":%%d,"hook":"%s","content":{"len":%d,"h":"x","text":%q}}`, hook, len([]rune(text)), text))
	}
	event := func(n int) string {
		t.Helper()
		var ev string
		if err := db.sql.QueryRow(`SELECT event FROM raw_observations WHERE seq=?`, n).Scan(&ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	content := func(n int) map[string]any {
		t.Helper()
		var e struct {
			Content map[string]any `json:"content"`
		}
		json.Unmarshal([]byte(event(n)), &e)
		return e.Content
	}
	first, shared := "첫 답은 이렇게 끝났다", "알겠습니다"
	in := bare("input", "입력")
	after := bare("afterRequest", first)
	afterShared := bare("afterRequest", shared)
	other := bare("afterRequest", "다른 채팅의 답")
	write(fmt.Sprintf(`{"boot_id":"b","seq":%%d,"hook":"output","stored_chat":{"chat_id":"B","rows":[{"i":0,"role":"char","chat_id":"b1","data":{"text":%q,"len":5,"h":"hb"}}]}}`, shared))
	// chat A's own observations: several, so the chunks of one go one by one
	var own []int
	for i := 0; i < 3; i++ {
		own = append(own, write(fmt.Sprintf(`{"boot_id":"b","seq":%%d,"hook":"output","stored_chat":{"chat_id":"A","rows":[{"i":1,"role":"char","chat_id":"a1","data":{"text":%q,"len":9,"h":"ha"}}]}}`, first)))
	}
	s := lifecycle.NewSession("chat:A")
	save := func() {
		t.Helper()
		if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
			t.Fatal(err)
		}
	}
	s.Apply(lsnap(lifecycle.SourceOutputEvent, lrow("u1", "user", "", "입력"), lrow("a1", "char", "g1", first), lrow("u2", "user", "", "다음"), lrow("a2", "char", "g2", shared)))
	save()
	s.Apply(lsnap(lifecycle.SourceBeforeRequest, lrow("u1", "user", "", "입력"), lrow("a1", "char", "g1", "고친 답"), lrow("u2", "user", "", "다음"), lrow("a2", "char", "g2", "고친 둘째 답")))
	save()
	// queued, not yet done: the save did not touch the observations
	var queued int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs WHERE chat_id='A'`).Scan(&queued); err != nil || queued == 0 {
		t.Fatalf("nothing queued: %d %v", queued, err)
	}
	if content(after)["text"] != first {
		t.Fatal("the save scrubbed the observations itself")
	}
	for i := 0; ; i++ {
		if i > 100 {
			t.Fatal("queue did not finish")
		}
		_, more, err := db.ProcessPendingObservationScrubs(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queue left %d %v", queued, err)
	}
	if c := content(after); c["text"] != nil || c["h"] == nil || c["len"] == nil {
		t.Fatalf("afterRequest row after the queued scrub: %v (want no text, len and h kept)", c)
	}
	if content(afterShared)["text"] != shared {
		t.Fatal("a text another chat's observation holds was removed from a bare row")
	}
	if content(in)["text"] != "입력" || content(other)["text"] != "다른 채팅의 답" {
		t.Fatal("a held or unrelated text was removed")
	}
	for _, n := range own {
		var e struct {
			Stored struct {
				Rows []struct {
					Data map[string]any `json:"data"`
				} `json:"rows"`
			} `json:"stored_chat"`
		}
		if err := json.Unmarshal([]byte(event(n)), &e); err != nil || len(e.Stored.Rows) != 1 {
			t.Fatalf("own observation %d unreadable: %v", n, err)
		}
		if d := e.Stored.Rows[0].Data; d["text"] != nil || d["h"] == nil {
			t.Fatalf("own observation %d kept the dropped text: %v", n, d)
		}
	}
}

// A scrub that fails is put off (5 s first), its error kept, and does not
// keep the others waiting.
func TestQueuedScrubFailureBacksOff(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.sql.Exec(`INSERT INTO pending_observation_scrubs (chat_id, dropped_text, held_json, next_try_at, last_error, created_at)
		VALUES ('A','x','not json',UTC_TIMESTAMP(6),'',UTC_TIMESTAMP(6))`); err != nil {
		t.Fatal(err)
	}
	_, more, err := db.ProcessPendingObservationScrubs(ctx, 10)
	if err == nil || more {
		t.Fatalf("err %v more %v", err, more)
	}
	var attempts int
	var wait float64
	var last string
	if err := db.sql.QueryRow(`SELECT attempts, TIMESTAMPDIFF(MICROSECOND, UTC_TIMESTAMP(6), next_try_at)/1e6, last_error FROM pending_observation_scrubs`).Scan(&attempts, &wait, &last); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || wait < 3 || wait > 5.5 || last == "" {
		t.Fatalf("attempts %d wait %.1fs error %q", attempts, wait, last)
	}
	if n, more, err := db.ProcessPendingObservationScrubs(ctx, 10); n != 0 || more || err != nil {
		t.Fatalf("a put-off scrub ran again early: %d %v %v", n, more, err)
	}
}

func insertRaw(t *testing.T, db *DB, hook string, chat, chat2 any) int64 {
	t.Helper()
	res, err := db.sql.Exec(`INSERT INTO raw_observations (received_at, receive_seq, hook, chat_id, chat_id2, event) VALUES (UTC_TIMESTAMP(6), 0, ?, ?, ?, '{}')`, hook, chat, chat2)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func rawCount(t *testing.T, db *DB, where string, args ...any) int {
	t.Helper()
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM raw_observations WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPruneRawObservationsKeepsNewestInSmallSteps(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for i := 0; i < 210; i++ {
		insertRaw(t, db, "gap", nil, nil)
	}
	for i := 0; i < 60; i++ {
		insertRaw(t, db, "output", "A", nil)
	}
	for i := 0; i < 3; i++ {
		insertRaw(t, db, "output", "B", "A") // chat B re-reading A: newest of both
	}
	if n, err := db.PruneRawObservations(ctx, 50, 200, 5); err != nil || n != 5 {
		t.Fatalf("first step deleted %d %v (want 5)", n, err)
	}
	// A: 63 observations (60 + the 3 of B naming it), newest 50 kept: 13 go
	if n, err := db.PruneRawObservations(ctx, 50, 200, 1000); err != nil || n != 5+13 {
		t.Fatalf("second step deleted %d %v (want 18)", n, err)
	}
	if n, err := db.PruneRawObservations(ctx, 50, 200, 1000); err != nil || n != 0 {
		t.Fatalf("nothing left to delete, deleted %d %v", n, err)
	}
	if got := rawCount(t, db, `chat_id IS NULL AND chat_id2 IS NULL`); got != 200 {
		t.Fatalf("bare left %d", got)
	}
	if got := rawCount(t, db, `chat_id=? OR chat_id2=?`, "A", "A"); got != 50 {
		t.Fatalf("chat A left %d", got)
	}
	if got := rawCount(t, db, `chat_id='B'`); got != 3 {
		t.Fatalf("chat B left %d", got)
	}
}

// A row naming two chats stays while it is among the other chat's newest.
func TestPruneRawObservationsKeepsRowNewestForSecondChat(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	r1 := insertRaw(t, db, "output", "A", nil)
	r2 := insertRaw(t, db, "output", "A", "B")
	insertRaw(t, db, "output", "A", nil)
	insertRaw(t, db, "output", "A", nil)
	insertRaw(t, db, "output", "B", nil)
	if n, err := db.PruneRawObservations(ctx, 2, 200, 100); err != nil || n != 1 {
		t.Fatalf("deleted %d %v (want r1 only)", n, err)
	}
	if rawCount(t, db, `id=?`, r1) != 0 || rawCount(t, db, `id=?`, r2) != 1 {
		t.Fatal("wrong row pruned")
	}
}

// Reset empties the queue.
func TestQueuedScrubsGoWithReset(t *testing.T) {
	db := testDB(t)
	for _, c := range []string{"A", "B"} {
		if _, err := db.sql.Exec(`INSERT INTO pending_observation_scrubs (chat_id, dropped_text, held_json, next_try_at, last_error, created_at)
			VALUES (?,'x','[]',UTC_TIMESTAMP(6),'',UTC_TIMESTAMP(6))`, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.ResetData(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("reset left %d %v", n, err)
	}
}
