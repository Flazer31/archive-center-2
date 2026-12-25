package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
)

// M-103: a dropped reply put together from several translation blocks leaves
// no copy in the raw observations, though its text is nowhere as one run.

func m103Marker(id, shown string) string {
	return "<!-- yumi-tr:v1:" + id + ":start -->" + shown + "<!-- yumi-tr:v1:" + id + ":end -->"
}

func m103Record(model string) string {
	b, _ := marshalRawJSON(map[string]string{"model": model})
	return string(b)
}

func m103Packed(t *testing.T, model string) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(m103Record(model))); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return "z:" + base64.StdEncoding.EncodeToString(b.Bytes())
}

func m103Field(text string) map[string]any {
	n, h := ingest.Fingerprint(text)
	return map[string]any{"text": text, "len": n, "h": h}
}

type m103Row struct{ id, text string }

func m103Chat(chat string, rows []m103Row, records map[string]string) map[string]any {
	list := []any{}
	for i, r := range rows {
		list = append(list, map[string]any{"i": i, "role": "char", "chat_id": r.id, "data": m103Field(r.text)})
	}
	vars := map[string]any{}
	for id, text := range records {
		f := m103Field(text)
		f["translation_record"] = true
		vars[ingest.YumiRecordPrefix+id] = f
	}
	return map[string]any{"chat_id": chat, "rows": list, "scriptstate": vars}
}

// m103Store stores an event the way the plugin writes it ("<" as it is),
// under the chat ids given (nil: an event without chat).
func m103Store(t *testing.T, db *DB, hook string, chat any, event map[string]any) int64 {
	t.Helper()
	b, err := marshalRawJSON(event)
	if err != nil {
		t.Fatal(err)
	}
	id := insertRaw(t, db, hook, chat, nil)
	if _, err := db.sql.Exec(`UPDATE raw_observations SET event=? WHERE id=?`, string(b), id); err != nil {
		t.Fatal(err)
	}
	return id
}

type m103Stored struct {
	StoredChat struct {
		Error string `json:"error"`
		Rows  []struct {
			Data map[string]any `json:"data"`
		} `json:"rows"`
		ScriptState map[string]map[string]any `json:"scriptstate"`
	} `json:"stored_chat"`
	Content map[string]any `json:"content"`
}

func m103Read(t *testing.T, db *DB, id int64) m103Stored {
	t.Helper()
	var body string
	if err := db.sql.QueryRow(`SELECT event FROM raw_observations WHERE id=?`, id).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var e m103Stored
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func m103Drain(t *testing.T, db *DB, chunk int) {
	t.Helper()
	for i := 0; ; i++ {
		if i > 100 {
			t.Fatal("queue did not finish")
		}
		_, more, err := db.ProcessPendingObservationScrubs(context.Background(), chunk)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
	}
	var left int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("queue left %d %v", left, err)
	}
}

func TestM103DroppedBlocksLeaveNoCopy(t *testing.T) {
	for _, mode := range []struct {
		name  string
		async bool
	}{{"sync", false}, {"async", true}} {
		t.Run(mode.name, func(t *testing.T) {
			db := testDB(t)
			db.SetAsyncObservationScrub(mode.async)
			shared, plain, coded, packed, kept := m103Record("Rina smiled at the gate."), m103Record("Plain secret."), "u:"+m103Record("Coded secret."), m103Packed(t, "Packed secret."), m103Packed(t, "She waved goodbye.")
			records := map[string]string{"s": shared, "p": plain, "u": coded, "z": packed, "k": kept}
			vars := map[string]string{}
			for id, r := range records {
				vars[ingest.YumiRecordPrefix+id] = r
			}
			yumi := m103Marker("s", "리나가 웃었다.") + "\n" + m103Marker("p", "평문") + "\n" + m103Marker("u", "부호") + "\n" + m103Marker("z", "압축")
			giga := "번역 하나 <GigaTrans>The moon fell.</GigaTrans> 번역 둘 <GigaTrans>The sea rose.</GigaTrans>"
			held := m103Marker("s", "리나가 웃었다.") + "\n" + m103Marker("k", "작별했다.")
			original := func(display string) string {
				t.Helper()
				text, status := ingest.CanonicalOriginal(display, vars)
				if status == ingest.OriginalUnavailable {
					t.Fatalf("fixture display unreadable: %q", display)
				}
				return text
			}
			rows := []m103Row{{"a1", yumi}, {"a2", held}, {"a3", giga}}

			full := m103Store(t, db, "output", "A", map[string]any{"hook": "output", "stored_chat": m103Chat("A", rows, records)})
			// the same rows again as changes only, the records not repeated
			changes := m103Chat("A", rows, nil)
			changes["error"], changes["delta"] = "delta", map[string]any{"base": 1}
			delta := m103Store(t, db, "load", "A", map[string]any{"hook": "load", "stored_chat": changes})
			// records without their display
			late := m103Store(t, db, "load", "A", map[string]any{"hook": "load", "stored_chat": m103Chat("A", nil, records)})
			bare := m103Store(t, db, "afterRequest", nil, map[string]any{"hook": "afterRequest", "content": m103Field(giga)})
			other := m103Store(t, db, "output", "B", map[string]any{"hook": "output", "stored_chat": m103Chat("B", rows[:1], records)})

			s := lifecycle.NewSession("chat:A")
			show := func(first, third string) {
				t.Helper()
				s.Apply(lsnap(lifecycle.SourceBeforeRequest,
					lrow("u1", "user", "", "입력"), lrow("a1", "char", "g1", first),
					lrow("u2", "user", "", "다음"), lrow("a2", "char", "g2", original(held)),
					lrow("u3", "user", "", "셋째"), lrow("a3", "char", "g3", third)))
				if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
					t.Fatal(err)
				}
			}
			show(original(yumi), original(giga))
			if mode.async {
				m103Drain(t, db, 1)
			}
			if e := m103Read(t, db, full); e.StoredChat.Rows[0].Data["text"] != yumi || e.StoredChat.Rows[2].Data["text"] != giga {
				t.Fatal("a normal turn removed a display")
			}
			show("고친 첫 답", "고친 셋째 답")
			if mode.async {
				m103Drain(t, db, 1)
			}

			gone := func(what string, f map[string]any) {
				t.Helper()
				if _, has := f["text"]; has || f["h"] == nil || f["len"] == nil {
					t.Fatalf("%s: %v (want no text, its len and h kept)", what, f)
				}
			}
			there := func(what string, f map[string]any, text string) {
				t.Helper()
				if f["text"] != text {
					t.Fatalf("%s was removed: %v", what, f)
				}
			}
			for what, id := range map[string]int64{"full": full, "delta": delta} {
				e := m103Read(t, db, id)
				gone(what+" yumi display", e.StoredChat.Rows[0].Data)
				there(what+" held display", e.StoredChat.Rows[1].Data, held)
				gone(what+" giga display", e.StoredChat.Rows[2].Data)
			}
			if e := m103Read(t, db, delta); e.StoredChat.Error != "delta" {
				t.Fatal("the delta object lost its mark")
			}
			for what, id := range map[string]int64{"full": full, "late": late} {
				state := m103Read(t, db, id).StoredChat.ScriptState
				for _, name := range []string{"p", "u", "z"} {
					gone(what+" record "+name, state[ingest.YumiRecordPrefix+name])
				}
				there(what+" shared record", state[ingest.YumiRecordPrefix+"s"], shared)
				there(what+" held record", state[ingest.YumiRecordPrefix+"k"], kept)
			}
			gone("bare giga reply", m103Read(t, db, bare).Content)
			e := m103Read(t, db, other)
			there("another chat's display", e.StoredChat.Rows[0].Data, yumi)
			there("another chat's record", e.StoredChat.ScriptState[ingest.YumiRecordPrefix+"z"], packed)
		})
	}
}

// A dropped reply of one Yumi marker with a packed record, alone or with
// literal text around it, leaves neither its display nor its record.
func TestM103OneYumiMarkerLeavesNoCopy(t *testing.T) {
	for _, async := range []bool{false, true} {
		db := testDB(t)
		db.SetAsyncObservationScrub(async)
		records := map[string]string{"a": m103Packed(t, "Alone."), "b": m103Packed(t, "Within."), "k": m103Packed(t, "Kept.")}
		rows := []m103Row{{"a1", m103Marker("a", "하나")}, {"a2", "Before. " + m103Marker("b", "둘") + " After."}, {"a3", m103Marker("k", "셋")}}
		id := m103Store(t, db, "output", "A", map[string]any{"hook": "output", "stored_chat": m103Chat("A", rows, records)})
		s := lifecycle.NewSession("chat:A")
		for _, replies := range [][2]string{{"Alone.", "Before. Within. After."}, {"고친 답", "고친 둘째 답"}} {
			s.Apply(lsnap(lifecycle.SourceBeforeRequest,
				lrow("u1", "user", "", "입력"), lrow("a1", "char", "g1", replies[0]),
				lrow("u2", "user", "", "다음"), lrow("a2", "char", "g2", replies[1]),
				lrow("u3", "user", "", "셋째"), lrow("a3", "char", "g3", "Kept.")))
			if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
				t.Fatal(err)
			}
		}
		if async {
			m103Drain(t, db, 1)
		}
		e := m103Read(t, db, id).StoredChat
		for what, f := range map[string]map[string]any{
			"display a": e.Rows[0].Data, "record a": e.ScriptState[ingest.YumiRecordPrefix+"a"],
			"display b": e.Rows[1].Data, "record b": e.ScriptState[ingest.YumiRecordPrefix+"b"],
		} {
			if f["text"] != nil || f["len"] == nil || f["h"] == nil {
				t.Fatalf("async %v: %s is %v (want no text, its len and h kept)", async, what, f)
			}
		}
		if e.Rows[2].Data["text"] != rows[2].text || e.ScriptState[ingest.YumiRecordPrefix+"k"]["text"] != records["k"] {
			t.Fatalf("async %v: the held reply was removed: %v", async, e)
		}
	}
}

// What a dropped text's displays and records are is queued as its scrub ends,
// under the same ceiling: an observation stored after the drop is not touched.
func TestM103QueuedBlocksKeepTheCeiling(t *testing.T) {
	db := testDB(t)
	first, second := m103Packed(t, "First part."), m103Packed(t, "Second part.")
	records := map[string]string{"a": first, "b": second}
	rows := []m103Row{{"a1", m103Marker("a", "하나") + " " + m103Marker("b", "둘")}}
	event := map[string]any{"hook": "output", "stored_chat": m103Chat("A", rows, records)}
	before := m103Store(t, db, "output", "A", event)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := enqueueObservationScrub(tx, "A", "First part. Second part.", map[string]bool{"고친 답": true}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	after := m103Store(t, db, "output", "A", event)
	// the text's own scrub ends first, its display and records still queued
	n, more, err := db.ProcessPendingObservationScrubs(context.Background(), 1)
	if err != nil || n != 1 || !more {
		t.Fatalf("first scrub: %d %v %v", n, more, err)
	}
	var queued int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM pending_observation_scrubs WHERE max_obs_id=?`, before).Scan(&queued); err != nil || queued != 3 {
		t.Fatalf("queued %d %v (want the display and two records)", queued, err)
	}
	m103Drain(t, db, 1)
	old, fresh := m103Read(t, db, before).StoredChat, m103Read(t, db, after).StoredChat
	if old.Rows[0].Data["text"] != nil || fresh.Rows[0].Data["text"] != rows[0].text {
		t.Fatalf("displays: before %v after %v", old.Rows[0].Data, fresh.Rows[0].Data)
	}
	for id, text := range records {
		name := ingest.YumiRecordPrefix + id
		if old.ScriptState[name]["text"] != nil || fresh.ScriptState[name]["text"] != text {
			t.Fatalf("record %s: before %v after %v", id, old.ScriptState[name], fresh.ScriptState[name])
		}
	}
}

// Two texts dropped in one save that share a record: both displays and the
// shared record go, whichever is worked on first.
func TestM103TwoDroppedTextsShareARecord(t *testing.T) {
	for _, async := range []bool{false, true} {
		db := testDB(t)
		db.SetAsyncObservationScrub(async)
		records := map[string]string{"s": m103Packed(t, "Shared."), "a": m103Packed(t, "First."), "b": m103Packed(t, "Second.")}
		rows := []m103Row{{"a1", m103Marker("s", "공") + m103Marker("a", "하나")}, {"a2", m103Marker("s", "공") + m103Marker("b", "둘")}}
		id := m103Store(t, db, "output", "A", map[string]any{"hook": "output", "stored_chat": m103Chat("A", rows, records)})
		s := lifecycle.NewSession("chat:A")
		for _, replies := range [][2]string{{"Shared.First.", "Shared.Second."}, {"고친 답", "고친 둘째 답"}} {
			s.Apply(lsnap(lifecycle.SourceBeforeRequest,
				lrow("u1", "user", "", "입력"), lrow("a1", "char", "g1", replies[0]),
				lrow("u2", "user", "", "다음"), lrow("a2", "char", "g2", replies[1])))
			if err := db.SaveSession(s, s.TakeEvents(), s.TakeRenames()); err != nil {
				t.Fatal(err)
			}
		}
		if async {
			m103Drain(t, db, 1)
		}
		e := m103Read(t, db, id).StoredChat
		for i := range rows {
			if e.Rows[i].Data["text"] != nil {
				t.Fatalf("async %v: display %d stayed: %v", async, i, e.Rows[i].Data)
			}
		}
		for name, f := range e.ScriptState {
			if f["text"] != nil || f["h"] == nil {
				t.Fatalf("async %v: record %s is %v (want no text, its h kept)", async, name, f)
			}
		}
	}
}
