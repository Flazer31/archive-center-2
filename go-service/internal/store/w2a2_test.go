package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
)

func TestW2A2EmptyQuoteAndAliasCycle(t *testing.T) {
	names := []memory.KnownName{{ID: "N1", Name: "Bob", Type: "person"}, {ID: "N2", Name: "Bob", Type: "person", Q: "other"}}
	e := memory.Entity{Name: "Bob", Type: "person"}
	if got := matchingEntity(e, names, revisionClaims{}); got != 0 {
		t.Fatalf("blank quote picked twin %d", got)
	}
	if got := matchingEntity(e, names[:1], revisionClaims{}); got != 1 {
		t.Fatalf("unique name reuse = %d", got)
	}
	aliases := map[string]string{"N1": "N2", "N2": "N1", "N3": "N2", "N4": "N5"}
	for id, want := range map[string]string{"N1": "N1", "N2": "N1", "N3": "N1", "N4": "N5"} {
		if got := canonicalAlias(aliases, id); got != want {
			t.Fatalf("%s -> %s, want %s", id, got, want)
		}
	}
}

func TestW2A2ReferenceSlotParity(t *testing.T) {
	r := &resolver{ids: map[string]string{"N1": "N9", "N2": "N8", "M1": "M7"}}
	m := memory.Memory{About: "N1+ N2,N1", Unlike: memory.Refs{"M1"}, Effects: []memory.Effect{{About: "N1,N2"}}, Basis: &memory.Basis{Ref: "retired:M01"}}
	got := r.memory(m)
	if got.About != "N9+ N8,N9" || got.Unlike[0] != "M7" || got.Effects[0].About != "N9,N8" || got.Basis.Ref != "retired:M7" {
		t.Fatalf("mapped slots %+v", got)
	}
	if m.About != "N1+ N2,N1" || m.Effects[0].About != "N1,N2" || m.Unlike[0] != "M1" {
		t.Fatal("mapping changed its input")
	}
	for _, e := range memory.MemoryRefs(got) {
		if e.Value == "N1" || e.Value == "N2" || e.Value == "M1" || e.Value == "retired:M01" {
			t.Fatalf("index retained source coordinate: %+v", e)
		}
	}
	detail := `{"kind":"profile","who":"N1","partners":["N2"],"knows":[{"who":"N2","from":"N1","ref":"retired:M01"}],"q":"literal N1"}`
	mapped := remapBodyEvent(detail, r)
	for _, ref := range bodyEventRefs(mapped) {
		if ref == "N1" || ref == "N2" || ref == "retired:M01" {
			t.Fatalf("event retained %s: %s", ref, mapped)
		}
	}
	if !strings.Contains(mapped, "literal N1") {
		t.Fatal("prose was rewritten")
	}
}

func TestW2A2SelectiveCopyPreservesTransitiveBoundary(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:w2a2-secret-source", "excluded X", "matched second", "matched third")
	d := u2Session(t, db, "chat:w2a2-secret-dest", "different", "matched second", "matched third")
	_, first := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Alice","type":"person","q":"excluded X"}],"memories":[{"id":"m1","kind":"fact","body":"secret basis","about":"n1","hide_from":["n1"],"q":"excluded X"}]}`)
	_, second := u2Save(t, db, s, 1, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":%q,"body":"derived second","basis":{"ref":%q}}]}`, first.Names[0].ID, first.Memories[0].ID))
	u2Save(t, db, s, 2, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":%q,"body":"derived third","basis":{"ref":%q}}]}`, first.Names[0].ID, second.Memories[0].ID))
	result, err := db.ChatOperation("copy", s.Key, d.Key, false)
	if err != nil || result.CopiedTurns != 2 || result.CopiedMemories != 2 {
		t.Fatalf("copy %+v %v", result, err)
	}
	known, err := db.CurrentKnown(d)
	if err != nil {
		t.Fatal(err)
	}
	book := NewAwarenessBook(known)
	if len(known.Memories) != 2 {
		t.Fatalf("copied %d memories", len(known.Memories))
	}
	for _, m := range known.Memories {
		if !book.secret[m.ID] {
			t.Fatalf("derived copy lost unresolved boundary: %s %+v", m.ID, known.Awareness)
		}
	}
	for _, name := range known.Names {
		if name.Q != "" {
			t.Fatalf("excluded name quote copied: %q", name.Q)
		}
	}
}

func TestW2A2RetiredCoordinatesAndRepeatBodyCopy(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:w2a2-retired-source", "matched")
	d := u2Session(t, db, "chat:w2a2-retired-dest", "matched")
	j, it := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Bob","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1+n2","slot":"status","body":"current","hide_from":["n1"]}]}`)
	old := it.Memories[0].ID
	who := it.Names[0].ID
	if _, err := db.sql.Exec(`INSERT INTO awareness(session_key,job_id,target,kind,who,part,q) VALUES (?,?,?,?,?,?,'')`, s.Key, j.ID, "retired:"+old, retiredBasisKind, who, basisSubjectKey(it.Memories[0].Memory)); err != nil {
		t.Fatal(err)
	}
	detail := fmt.Sprintf(`{"kind":"profile","who":%q,"partners":[%q]}`, who, it.Names[1].ID)
	if _, err := db.sql.Exec(`INSERT INTO body_events(session_key,job_id,pos,kind,who,detail) VALUES (?,0,0,'profile',?,?)`, s.Key, who, detail); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ChatOperation("copy", s.Key, d.Key, false); err != nil {
		t.Fatal(err)
	}
	if repeated, err := db.ChatOperation("copy", s.Key, d.Key, false); err != nil || repeated.CopiedTurns != 0 {
		t.Fatalf("repeat %+v %v", repeated, err)
	}
	jobs, err := db.CurrentJobs([]memory.Source{turnSource(d, 0)})
	if err != nil {
		t.Fatal(err)
	}
	items, err := db.ItemsOf(jobs)
	if err != nil || len(items.Memories) != 1 {
		t.Fatalf("copied %+v %v", items, err)
	}
	var target, hash string
	if err := db.sql.QueryRow(`SELECT target,part FROM awareness WHERE session_key=? AND kind=?`, d.Key, retiredBasisKind).Scan(&target, &hash); err != nil || target != "retired:"+items.Memories[0].ID || hash != basisSubjectKey(items.Memories[0].Memory) {
		t.Fatalf("retired marker %s %s %v", target, hash, err)
	}
	var count int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM body_events WHERE session_key=? AND job_id=0`, d.Key).Scan(&count); err != nil || count != 1 {
		t.Fatalf("manual event count %d %v", count, err)
	}
	if err := db.sql.QueryRow(`SELECT detail FROM body_events WHERE session_key=? AND job_id=0`, d.Key).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	for _, ref := range bodyEventRefs(detail) {
		if ref == who || ref == it.Names[1].ID {
			t.Fatalf("unremapped manual ID %s", ref)
		}
	}
}

func TestW2A2MaterializedChildMarksSettingsAndBranchActivity(t *testing.T) {
	db := testDB(t)
	p := u2Session(t, db, "chat:w2a2-parent", "shared")
	child := u2Session(t, db, "chat:w2a2-child", "shared", "child turn")
	_, first := u2Save(t, db, p, 0, `{"entities":[{"id":"n1","name":"Parent person","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"parent fact"}]}`)
	old := first.Names[0].ID
	child.BranchOf = [2]string{p.Key, p.ActiveTurns()[0].Responses[0].Key}
	frozen, _ := json.Marshal(turnSource(p, 0))
	turn := memory.WholeSourceOf(child.Key, child.ActiveTurns()[0])
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{turn.Turn: {Own: turn.Key(), Source: string(frozen)}})
	if err := db.SaveSession(child, nil, nil); err != nil {
		t.Fatal(err)
	}
	_, own := u2Save(t, db, child, 1, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":%q,"body":"child fact"}]}`, old))
	if _, err := db.EditMemoryPatch(child.Key, own.Memories[0].ID, nil, nil, MemoryPatch{"body": json.RawMessage(`"edited child fact"`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO body_settings(session_key,who,spec) VALUES (?,?,'{}')`, child.Key, old); err != nil {
		t.Fatal(err)
	}
	stamp := time.Date(2026, 12, 21, 1, 2, 3, 0, time.UTC)
	if _, err := db.sql.Exec(`INSERT INTO raw_observations(received_at,receive_seq,chat_id,chat_id2,event) VALUES (?,1,'another','w2a2-child','{}')`, stamp); err != nil {
		t.Fatal(err)
	}
	listing, err := db.ChatList()
	if err != nil {
		t.Fatal(err)
	}
	var info ChatInfo
	for _, c := range listing {
		if c.Key == child.Key {
			info = c
		}
	}
	cmp, err := db.CompareChats(context.Background(), child.Key, p.Key, [2]ComparePage{})
	if err != nil {
		t.Fatal(err)
	}
	point, err := db.BranchPoint(p.Key, child.BranchOf[1])
	if err != nil || point != p.ActiveTurns()[0].ID || info.ParentTurn != point || cmp[0].BranchOf["turn_id"] != point || cmp[0].LastAt == nil || !cmp[0].LastAt.Equal(stamp) || !info.LastAt.Equal(stamp) {
		t.Fatalf("activity/branch point list=%+v compare=%+v point=%d err=%v", info, cmp[0], point, err)
	}
	if _, err := db.ChatOperation("delete", p.Key, "", false); err != nil {
		t.Fatal(err)
	}
	var settingsWho, origin string
	if err := db.sql.QueryRow(`SELECT who FROM body_settings WHERE session_key=?`, child.Key).Scan(&settingsWho); err != nil || settingsWho == old {
		t.Fatalf("child body settings %s %v", settingsWho, err)
	}
	if err := db.sql.QueryRow(`SELECT origin FROM memory_user_marks WHERE session_key=?`, child.Key).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	var m memory.Memory
	if err := json.Unmarshal([]byte(origin), &m); err != nil || m.About != settingsWho {
		t.Fatalf("child mark %s and setting %s: %v", origin, settingsWho, err)
	}
}

func TestW2A2ScopedAliasHydrationAndModelPrivilege(t *testing.T) {
	db := testDB(t)
	a := u2Session(t, db, "chat:w2a2-alias-a", "own")
	b := u2Session(t, db, "chat:w2a2-alias-b", "outside")
	ja, own := u2Save(t, db, a, 0, `{"entities":[{"id":"n1","name":"Visible","type":"person"},{"id":"n2","name":"Model alias","type":"person","same_as":"n1","how":"user_alias"}],"memories":[{"id":"m1","kind":"fact","about":"n2","body":"own fact"}]}`)
	_, foreign := u2Save(t, db, b, 0, `{"entities":[{"id":"n1","name":"PROTECTED-OUTSIDE","type":"person","hide_from":["observer"]}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"outside fact"}]}`)
	var privilege int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE job_id=? AND how='user_alias'`, ja.ID).Scan(&privilege); err != nil || privilege != 0 {
		t.Fatalf("model user_alias privilege %d %v", privilege, err)
	}
	if _, err := db.sql.Exec(`INSERT INTO name_relations(session_key,job_id,name_ref,same_as,how,q) VALUES (?,?,?,?,'user_alias','')`, a.Key, ja.ID, own.Names[0].ID, foreign.Names[0].ID); err != nil {
		t.Fatal(err)
	}
	listed, err := db.ChatNames(a.Key, memory.ScopeOf(a))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(listed); err != nil || strings.Contains(string(b), "PROTECTED-OUTSIDE") {
		t.Fatalf("scope leaked %s %v", b, err)
	}
}

func TestW2A2DedupPlanChangedOnAboutEdit(t *testing.T) {
	db := testDB(t)
	chat := "chat:w2a2-dedup"
	ids, scope := dedupFixture(t, db, chat)
	names, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.PreviewDedupNames(chat, scope, true)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.sql.QueryRow(`SELECT id FROM memories WHERE session_key=? AND body='three'`, chat).Scan(&id); err != nil {
		t.Fatal(err)
	}
	patch := MemoryPatch{"about": json.RawMessage(fmt.Sprintf("%q", ids["n2"]))}
	if _, err := db.EditMemoryPatch(chat, fmt.Sprintf("M%d", id), nil, nil, patch); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyDedupNames(chat, names, p.PlanToken); !errors.Is(err, ErrDedupPlanChanged) {
		t.Fatalf("stale plan returned %v", err)
	}
	if n := count(t, db, "name_merges"); n != 0 {
		t.Fatalf("partial merges: %d", n)
	}
}

func TestW2A2JournalCompactionUnmerge(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:w2a2-journal")
	j, it := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"One","type":"person"},{"id":"n2","name":"Two","type":"person"},{"id":"n3","name":"Three","type":"person"},{"id":"n4","name":"Four","type":"person"}],"memories":[{"id":"m1","kind":"fact","body":"promise","to":["n1","n3"]}]}`)
	var ids []string
	for i := 0; i < 4; i++ {
		ids = append(ids, dedupIssued(t, db, j.ID, i))
	}
	for _, pair := range [][2]string{{ids[1], ids[0]}, {ids[3], ids[2]}} {
		if _, err := db.MergeNames(s.Key, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	patch := MemoryPatch{"to": json.RawMessage(fmt.Sprintf("[%q]", ids[3]))}
	if _, err := db.EditMemoryPatch(s.Key, it.Memories[0].ID, nil, nil, patch); err != nil {
		t.Fatal(err)
	}
	ops, err := db.NameMerges(s.Key)
	if err != nil || len(ops) != 2 {
		t.Fatalf("merge records %v %v", ops, err)
	}
	for i := len(ops) - 1; i >= 0; i-- {
		if _, err := db.UnmergeNames(s.Key, ops[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.ItemsOf([]int64{j.ID})
	if err != nil || len(got.Memories) != 1 || len(got.Memories[0].To) != 1 || got.Memories[0].To[0] != ids[2] {
		t.Fatalf("compacted list after reverse unmerge: %+v %v", got.Memories, err)
	}
}

func TestW2A2LateCompletionPayloadScrub(t *testing.T) {
	for _, state := range []string{"failed", "received", "unreadable", "done"} {
		t.Run(state, func(t *testing.T) {
			f := newScrubFixture(t, "chat:w2a2-late-"+state)
			f.show("DROPPED-X-ONLY retained-Y")
			j, err := f.db.JobFor(turnSource(f.s, 0))
			if err != nil {
				t.Fatal(err)
			}
			f.show("retained-Y")
			sink := RawSink{DB: f.db}
			if _, err := sink.Write([]observe.Record{{Event: json.RawMessage(`{"boot_id":"late","seq":1,"hook":"afterRequest","content":{"text":"DROPPED-X-ONLY retained-Y","len":25,"h":"x"}}`), ReceivedAt: time.Now().UTC().Format(time.RFC3339Nano), ReceiveSeq: 1}}); err != nil {
				t.Fatal(err)
			}
			const raw = `{"memories":[{"id":"m1","kind":"fact","body":"fact","q":"retained-Y"}],"body_events":[{"kind":"profile","who":"Person","q":"DROPPED-X-ONLY","knows":[{"who":"Person","q":"retained-Y"}]}]}`
			switch state {
			case "failed":
				err = f.db.FailJob(j, "fake", "DROPPED-X-ONLY", "DROPPED-X-ONLY", "DROPPED-X-ONLY", time.Now())
			case "received":
				err = f.db.KeepResponse(j, "fake", "DROPPED-X-ONLY", "", raw)
			case "unreadable":
				err = f.db.KeepUnreadable(j, "fake", "DROPPED-X-ONLY", "", raw, []string{"DROPPED-X-ONLY"}, time.Now())
			case "done":
				_, err = f.db.SaveGeneration(j, Generation{Request: "DROPPED-X-ONLY", Response: raw, Output: parse(t, raw)})
			}
			if err != nil {
				t.Fatal(err)
			}
			var payload string
			if err := f.db.sql.QueryRow(`SELECT CONCAT_WS(' ',request,response,unread_answers,read_items,notes) FROM gen_job_payloads WHERE job_id=?`, j.ID).Scan(&payload); err != nil || strings.Contains(payload, "DROPPED-X-ONLY") {
				t.Fatalf("late payload leaked: %q %v", payload, err)
			}
			var observation string
			if err := f.db.sql.QueryRow(`SELECT event FROM raw_observations WHERE boot_id='late'`).Scan(&observation); err != nil || strings.Contains(observation, "DROPPED-X-ONLY") {
				t.Fatalf("late unowned observation leaked: %q %v", observation, err)
			}
			if state == "done" {
				var detail string
				if err := f.db.sql.QueryRow(`SELECT detail FROM body_events WHERE job_id=?`, j.ID).Scan(&detail); err != nil || strings.Contains(detail, "DROPPED-X-ONLY") || !strings.Contains(detail, "retained-Y") {
					t.Fatalf("body event retained stale quote or lost kept quote: %q %v", detail, err)
				}
			}
		})
	}
}

func TestW2A2ChatDeleteKeepsPendingBareScrub(t *testing.T) {
	db := testDB(t)
	sink := RawSink{DB: db}
	const text = "DROPPED-X-ONLY"
	if _, err := sink.Write([]observe.Record{{Event: json.RawMessage(`{"boot_id":"b","seq":1,"hook":"afterRequest","content":{"text":"DROPPED-X-ONLY","len":14,"h":"x"}}`), ReceivedAt: time.Now().UTC().Format(time.RFC3339Nano), ReceiveSeq: 1}}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := enqueueObservationScrub(tx, "w2a2-delete", text, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ChatOperation("delete", "chat:w2a2-delete", "", false); err != nil {
		t.Fatal(err)
	}
	if processed, _, err := db.ProcessPendingObservationScrubs(context.Background(), 1); err != nil || processed != 1 {
		t.Fatalf("queue lost: %d %v", processed, err)
	}
	var raw string
	if err := db.sql.QueryRow(`SELECT event FROM raw_observations WHERE seq=1`).Scan(&raw); err != nil || strings.Contains(raw, text) {
		t.Fatalf("bare observation retained: %s %v", raw, err)
	}
}
