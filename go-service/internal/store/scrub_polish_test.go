package store

import (
	"context"
	"encoding/json"
	"testing"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
)

// A display that goes on after the blocks of another: the shorter one is of
// a dropped reply, the longer one of a reply the chat still holds.
var (
	scrubPolishShort     = m103Marker("a", "리나가 문을 열었다.")
	scrubPolishLong      = scrubPolishShort + m103Marker("b", " 그녀는 거기서 기다렸다.")
	scrubPolishGigaShort = "<GigaTrans>The moon fell.</GigaTrans><GigaTrans>The sea rose.</GigaTrans>"
	scrubPolishGigaLong  = scrubPolishGigaShort + "<GigaTrans>The wind slept.</GigaTrans>"
)

const (
	scrubPolishBody = "Rina opened the gate."
	scrubPolishTail = " She waited there."
)

func scrubPolishGone(t *testing.T, what string, f map[string]any) {
	t.Helper()
	if _, has := f["text"]; has || f["h"] == nil || f["len"] == nil {
		t.Fatalf("%s: %v (want no text, its len and h kept)", what, f)
	}
}

func scrubPolishStays(t *testing.T, what string, f map[string]any, text string) {
	t.Helper()
	if f["text"] != text {
		t.Fatalf("%s was removed: %v", what, f)
	}
}

func scrubPolishEnqueue(t *testing.T, db *DB, text string, held map[string]bool) {
	t.Helper()
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := enqueueObservationScrub(tx, "A", text, held); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// A display's copies are the same whole text, however the event's JSON is
// escaped; a dropped body's copies are also the texts showing it.
func TestScrubPolishDisplayCopyIsExact(t *testing.T) {
	short, long := scrubPolishShort, scrubPolishLong
	event := map[string]any{
		"hook":        "output",
		"stored_chat": m103Chat("A", []m103Row{{"a1", short}, {"a2", long}}, map[string]string{"x": short, "y": long}),
	}
	nameX, nameY := ingest.YumiRecordPrefix+"x", ingest.YumiRecordPrefix+"y"
	for _, enc := range []struct {
		name    string
		marshal func(any) ([]byte, error)
	}{{"literal", marshalRawJSON}, {"escaped", json.Marshal}} {
		b, err := enc.marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		scrub := func(chat string, isCopy storedCopy) (m103Stored, bool) {
			t.Helper()
			out, did, err := scrubChatEvent(string(b), chat, isCopy)
			if err != nil {
				t.Fatal(err)
			}
			var e m103Stored
			if err := json.Unmarshal([]byte(out), &e); err != nil {
				t.Fatal(err)
			}
			return e, did
		}
		e, did := scrub("A", copyOfDisplay(short, map[string]bool{"다른 답": true}))
		if !did {
			t.Fatalf("%s: the display itself was not cleared", enc.name)
		}
		scrubPolishGone(t, enc.name+" display", e.StoredChat.Rows[0].Data)
		scrubPolishGone(t, enc.name+" variable", e.StoredChat.ScriptState[nameX])
		scrubPolishStays(t, enc.name+" longer display", e.StoredChat.Rows[1].Data, long)
		scrubPolishStays(t, enc.name+" longer variable", e.StoredChat.ScriptState[nameY], long)
		if _, did := scrub("A", copyOfDisplay(short, map[string]bool{short: true})); did {
			t.Fatalf("%s: a held display was cleared", enc.name)
		}
		if _, did := scrub("B", copyOfDisplay(short, nil)); did {
			t.Fatalf("%s: another chat's display was cleared", enc.name)
		}
		e, did = scrub("A", copyOfBody(short, nil))
		if !did {
			t.Fatalf("%s: a dropped body was not cleared", enc.name)
		}
		scrubPolishGone(t, enc.name+" body shown in a longer text", e.StoredChat.Rows[1].Data)

		for text, want := range map[string]bool{short: true, long: false} {
			bare, err := enc.marshal(map[string]any{"hook": "afterRequest", "content": m103Field(text)})
			if err != nil {
				t.Fatal(err)
			}
			if _, did, err := scrubBareEvent(string(bare), copyOfDisplay(short, nil)); err != nil || did != want {
				t.Fatalf("%s: bare %q cleared=%v err=%v, want %v", enc.name, text, did, err, want)
			}
		}
	}
}

// The dropped reply's display goes; a held display starting with the same
// blocks stays whole, with its records, in both paths.
func TestScrubPolishLongerHeldDisplayStays(t *testing.T) {
	for _, mode := range []struct {
		name  string
		async bool
	}{{"sync", false}, {"async", true}} {
		t.Run(mode.name, func(t *testing.T) {
			db := testDB(t)
			db.SetAsyncObservationScrub(mode.async)
			records := map[string]string{"a": m103Record(scrubPolishBody), "b": m103Packed(t, scrubPolishTail)}
			rows := []m103Row{{"a1", scrubPolishShort}, {"a2", scrubPolishLong}, {"a3", scrubPolishGigaShort}, {"a4", scrubPolishGigaLong}}
			full := m103Store(t, db, "output", "A", map[string]any{"hook": "output", "stored_chat": m103Chat("A", rows, records)})
			bare := make([]int64, len(rows))
			for i, r := range rows {
				bare[i] = m103Store(t, db, "afterRequest", nil, map[string]any{"hook": "afterRequest", "content": m103Field(r.text)})
			}

			vars := map[string]string{}
			for id, text := range records {
				vars[ingest.YumiRecordPrefix+id] = text
			}
			originals := make([]string, len(rows))
			for i, r := range rows {
				text, status := ingest.CanonicalOriginal(r.text, vars)
				if status == ingest.OriginalUnavailable {
					t.Fatalf("fixture display unreadable: %q", r.text)
				}
				originals[i] = text
			}
			if originals[1] != scrubPolishBody+scrubPolishTail {
				t.Fatalf("fixture original %q", originals[1])
			}

			s := lifecycle.NewSession("chat:A")
			for _, replies := range [][2]string{{originals[0], originals[2]}, {"고친 답", "고친 셋째 답"}} {
				s.Apply(lsnap(lifecycle.SourceBeforeRequest,
					lrow("u1", "user", "", "입력"), lrow("a1", "char", "g1", replies[0]),
					lrow("u2", "user", "", "다음"), lrow("a2", "char", "g2", originals[1]),
					lrow("u3", "user", "", "셋째"), lrow("a3", "char", "g3", replies[1]),
					lrow("u4", "user", "", "넷째"), lrow("a4", "char", "g4", originals[3])))
				if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
					t.Fatal(err)
				}
			}
			if mode.async {
				m103Drain(t, db, 1)
			}

			e := m103Read(t, db, full).StoredChat
			for i, r := range rows {
				content := m103Read(t, db, bare[i]).Content
				if i%2 == 0 {
					scrubPolishGone(t, "dropped display "+r.id, e.Rows[i].Data)
					scrubPolishGone(t, "dropped bare display "+r.id, content)
				} else {
					scrubPolishStays(t, "held display "+r.id, e.Rows[i].Data, r.text)
					scrubPolishStays(t, "held bare display "+r.id, content, r.text)
				}
			}
			for id, text := range records {
				scrubPolishStays(t, "record "+id+" of a held display", e.ScriptState[ingest.YumiRecordPrefix+id], text)
			}
		})
	}
}

// The displays and records of a dropped body are queued before anything of
// it is cleared: a restart right after its plain record went still clears
// its display, once, under the same ceiling.
func TestScrubPolishBlocksQueuedBeforeFirstChange(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const dropped = "Dropped reply."
	records := map[string]string{"a": m103Record(dropped), "b": m103Packed(t, "Kept reply.")}
	nameA, nameB := ingest.YumiRecordPrefix+"a", ingest.YumiRecordPrefix+"b"
	rows := []m103Row{{"a1", m103Marker("a", "버린 답.")}, {"a2", m103Marker("b", "남은 답.")}}
	event := map[string]any{"hook": "output", "stored_chat": m103Chat("A", rows, records)}
	// a bare row of another text: the body's scrub is not over at its first look
	m103Store(t, db, "afterRequest", nil, map[string]any{"hook": "afterRequest", "content": m103Field("다른 글")})
	before := m103Store(t, db, "output", "A", event)
	scrubPolishEnqueue(t, db, dropped, map[string]bool{"고친 답": true, "Kept reply.": true})
	after := m103Store(t, db, "output", "A", event)

	// what a started backend reads of the queue
	next := func() *pendingScrub {
		t.Helper()
		p, found, err := db.duePendingScrub(ctx)
		if err != nil || !found || p.text != dropped {
			t.Fatalf("next scrub: %+v found=%v err=%v", p, found, err)
		}
		return p
	}
	step := func(p *pendingScrub) {
		t.Helper()
		if done, err := db.scrubStep(ctx, p, 1); err != nil || done {
			t.Fatalf("scrub step: done=%v err=%v", done, err)
		}
	}
	queuedOnce := func(when string) {
		t.Helper()
		for what, text := range map[string]string{"display": rows[0].text, "record": records["a"]} {
			var n int
			if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs WHERE dropped_text=? AND stage=? AND max_obs_id=?`, text, scrubMarkDisplay, before).Scan(&n); err != nil || n != 1 {
				t.Fatalf("%s: the %s is queued %d times (want once): %v", when, what, n, err)
			}
		}
		var n int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs`).Scan(&n); err != nil || n != 3 {
			t.Fatalf("%s: %d scrubs queued (want the body, its display and record): %v", when, n, err)
		}
	}

	p := next()
	for i := 0; m103Read(t, db, before).StoredChat.ScriptState[nameA]["text"] != nil; i++ {
		if i > 20 {
			t.Fatal("the plain record was not cleared")
		}
		step(p)
	}
	queuedOnce("at the first change")

	// two restarts, each reading the blocks again
	for i := 0; i < 2; i++ {
		p = next()
		if p.mark != scrubMarkQueued {
			t.Fatalf("the restart forgot the blocks were queued: mark %d", p.mark)
		}
		for !p.blocksOut {
			step(p)
		}
		queuedOnce("after a restart")
	}
	m103Drain(t, db, 1)

	old, fresh := m103Read(t, db, before).StoredChat, m103Read(t, db, after).StoredChat
	scrubPolishGone(t, "dropped display", old.Rows[0].Data)
	scrubPolishGone(t, "dropped record", old.ScriptState[nameA])
	scrubPolishStays(t, "held display", old.Rows[1].Data, rows[1].text)
	scrubPolishStays(t, "held record", old.ScriptState[nameB], records["b"])
	for i, r := range rows {
		scrubPolishStays(t, "later display "+r.id, fresh.Rows[i].Data, r.text)
	}
	scrubPolishStays(t, "later record a", fresh.ScriptState[nameA], records["a"])
	scrubPolishStays(t, "later record b", fresh.ScriptState[nameB], records["b"])
}

// A backend started again every few steps still clears a queued display by
// its exact text only.
func TestScrubPolishRestartsKeepExactCopies(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	records := map[string]string{"a": m103Record(scrubPolishBody), "b": m103Packed(t, scrubPolishTail)}
	rows := []m103Row{{"a1", scrubPolishShort}, {"a2", scrubPolishLong}}
	id := m103Store(t, db, "output", "A", map[string]any{"hook": "output", "stored_chat": m103Chat("A", rows, records)})
	bareShort := m103Store(t, db, "afterRequest", nil, map[string]any{"hook": "afterRequest", "content": m103Field(scrubPolishShort)})
	bareLong := m103Store(t, db, "afterRequest", nil, map[string]any{"hook": "afterRequest", "content": m103Field(scrubPolishLong)})
	scrubPolishEnqueue(t, db, scrubPolishBody, map[string]bool{scrubPolishBody + scrubPolishTail: true})

	for i := 0; ; i++ {
		if i > 50 {
			t.Fatal("queue did not finish")
		}
		p, found, err := db.duePendingScrub(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			break
		}
		// the first two steps read the blocks again; the rest get further
		for n := 0; n < 4; n++ {
			done, err := db.scrubStep(ctx, p, DefaultScrubChunk)
			if err != nil {
				t.Fatal(err)
			}
			if done {
				break
			}
		}
	}

	e := m103Read(t, db, id).StoredChat
	scrubPolishGone(t, "dropped display", e.Rows[0].Data)
	scrubPolishGone(t, "dropped bare display", m103Read(t, db, bareShort).Content)
	scrubPolishStays(t, "held display", e.Rows[1].Data, scrubPolishLong)
	scrubPolishStays(t, "held bare display", m103Read(t, db, bareLong).Content, scrubPolishLong)
	for name, text := range records {
		scrubPolishStays(t, "record "+name+" of a held display", e.ScriptState[ingest.YumiRecordPrefix+name], text)
	}
}

// A scrub a 2.0.0 backend queued has no mark: it goes on from its stage as
// a dropped body, whose copies are also the texts showing it.
func TestScrubPolishRowsWithoutAMark(t *testing.T) {
	for _, stage := range []int{scrubStageChat, scrubStageBare} {
		db := testDB(t)
		const shown = "<T>Old reply.</T>"
		own := m103Store(t, db, "output", "A", map[string]any{"hook": "output", "stored_chat": m103Chat("A", []m103Row{{"a1", shown}}, nil)})
		bare := m103Store(t, db, "afterRequest", nil, map[string]any{"hook": "afterRequest", "content": m103Field(shown)})
		if _, err := db.sql.Exec(`INSERT INTO pending_observation_scrubs (chat_id, dropped_text, held_json, stage, next_try_at, last_error, created_at)
			VALUES ('A','Old reply.','["고친 답"]',?,UTC_TIMESTAMP(6),'',UTC_TIMESTAMP(6))`, stage); err != nil {
			t.Fatal(err)
		}
		m103Drain(t, db, 1)
		scrubPolishGone(t, "bare reply", m103Read(t, db, bare).Content)
		// a row past the chat stage does not go back to it
		if f := m103Read(t, db, own).StoredChat.Rows[0].Data; stage == scrubStageChat {
			scrubPolishGone(t, "own reply", f)
		} else {
			scrubPolishStays(t, "own reply", f, shown)
		}
	}
}
