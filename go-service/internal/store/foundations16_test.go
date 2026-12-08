package store

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestDecision7CarryOver(t *testing.T) {
	db := testDB(t)
	const chat = "chat:D7"
	var turns []*lifecycle.Turn
	for i := 1; i <= 4; i++ {
		turns = append(turns, detailFixtureTurn(i, fmt.Sprintf("turn %d", i)))
	}
	s := lifecycle.Restore(chat, turns, nil)
	detailSaveSession(t, db, s)
	src := memory.SourceOf(chat, turns[2])
	j, items := detailSave(t, db, src, `{"memories":[
	 {"id":"m1","kind":"fact","body":"private truth","q":"truth evidence","unaware":["Ada"]},
	 {"id":"m2","kind":"fact","body":"original edit","q":"edit evidence"},
	 {"id":"m3","kind":"fact","body":"pinned","q":"pin evidence"},
	 {"id":"m4","kind":"fact","body":"muted","q":"mute evidence"},
	 {"id":"m5","kind":"fact","body":"deleted","q":"delete evidence"}]}`)
	ids := []string{}
	for _, m := range items.Memories {
		ids = append(ids, m.ID)
	}
	body := "user edit"
	if e := db.EditMemory(chat, ids[1], &body, nil); e != nil {
		t.Fatal(e)
	}
	for i, h := range map[int]string{2: HoldPin, 3: HoldMute} {
		if _, e := db.SetMemoryHold(chat, ids[i], h); e != nil {
			t.Fatal(e)
		}
	}
	if e := db.DeleteMemory(chat, ids[4]); e != nil {
		t.Fatal(e)
	}
	_, _ = detailSave(t, db, memory.SourceOf(chat, turns[3]), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":"Ada","via":"reveal"}]},{"id":"m1","kind":"view","body":"learned later","basis":{"ref":%q,"via":"reveal"}}]}`, ids[0], ids[0]))
	for n := 0; n < 2; n++ {
		if e := db.RemakeGeneration(src); e != nil {
			t.Fatal(e)
		}
		if n == 1 { // retiring an interrupted attempt must keep its ancestry
			if e := db.RemakeGeneration(src); e != nil {
				t.Fatal(e)
			}
		}
		next, e := db.JobFor(src)
		if e != nil {
			t.Fatal(e)
		}
		if next.ID == j.ID {
			t.Fatal("remake reused job")
		}
		raw := `{"memories":[{"id":"m1","kind":"fact","body":"regenerated truth","q":"truth evidence"},{"id":"m2","kind":"fact","body":"overwrite edit","q":"edit evidence"},{"id":"m3","kind":"fact","body":"pinned","q":"pin evidence"},{"id":"m4","kind":"fact","body":"muted","q":"mute evidence"},{"id":"m5","kind":"fact","body":"deleted returns","q":"delete evidence"}]}`
		if _, e = db.SaveGeneration(next, Generation{Output: parse(t, raw)}); e != nil {
			t.Fatal(e)
		}
		snap, e := db.OpenSnapshot(context.Background(), chat, 3)
		if e != nil {
			t.Fatal(e)
		}
		k, e := snap.Known()
		snap.Close()
		if e != nil {
			t.Fatal(e)
		}
		if len(k.Memories) != 4 {
			t.Fatalf("T3 memory count %d", len(k.Memories))
		}
		unaware, knows := false, false
		for _, a := range k.Awareness {
			unaware = unaware || a.Kind == "unaware"
			knows = knows || a.Kind == "knows"
		}
		if !unaware || knows {
			t.Fatal("T3 cognition changed", k.Awareness)
		}
		snap, e = db.OpenSnapshot(context.Background(), chat, 4)
		if e != nil {
			t.Fatal(e)
		}
		k, e = snap.Known()
		snap.Close()
		if e != nil {
			t.Fatal(e)
		}
		knows = false
		for _, a := range k.Awareness {
			knows = knows || (a.Kind == "knows" && a.Target == ids[0])
		}
		if !knows {
			t.Fatal("T4 reveal lost")
		}
		it, e := db.ItemsOf([]int64{next.ID})
		if e != nil {
			t.Fatal(e)
		}
		edited := false
		for _, m := range it.Memories {
			edited = edited || (m.ID == ids[1] && m.Body == body)
		}
		if !edited {
			t.Fatal("user edit lost")
		}
		truth := false
		for _, m := range it.Memories {
			truth = truth || (m.ID == ids[0] && m.Body == "regenerated truth")
		}
		if !truth {
			t.Fatal("anchored generated value did not refresh")
		}
		holds, e := db.holdsOf([]int64{next.ID})
		if e != nil || holds[ids[2]] != HoldPin || holds[ids[3]] != HoldMute {
			t.Fatal("holds lost", holds, e)
		}
	}
}

func TestThroughSnapshotReadOnly(t *testing.T) {
	db := testDB(t)
	s := lifecycle.Restore("chat:snapshot", []*lifecycle.Turn{detailFixtureTurn(1, "one"), detailFixtureTurn(2, "two")}, nil)
	detailSaveSession(t, db, s)
	for _, turn := range s.ActiveTurns() {
		detailSave(t, db, memory.SourceOf(s.Key, turn), `{"memories":[{"id":"m1","kind":"fact","body":"saved"}]}`)
	}
	before := []int{count(t, db, "gen_jobs"), count(t, db, "memories"), count(t, db, "delivery_traces"), count(t, db, "memory_revisions")}
	snap, e := db.OpenSnapshot(context.Background(), s.Key, 1)
	if e != nil {
		t.Fatal(e)
	}
	defer snap.Close()
	k, e := snap.Known()
	if e != nil || len(k.Memories) != 1 {
		t.Fatalf("cutoff read: %d %v", len(k.Memories), e)
	}
	if _, e = snap.db.sql.Exec(`UPDATE memories SET body='forbidden'`); e == nil {
		t.Fatal("snapshot allowed write")
	}
	if _, e = snap.Deliver(DeliveryRequest{Input: "saved", Chars: 2000, Secret: 4000}); e != nil {
		t.Fatal(e)
	}
	after := []int{count(t, db, "gen_jobs"), count(t, db, "memories"), count(t, db, "delivery_traces"), count(t, db, "memory_revisions")}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("read wrote data", before, after)
	}
	// A later commit must not change this already-open snapshot.
	_, items := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{}`)
	changed := "later commit"
	if e := db.EditMemory(s.Key, items.Memories[0].ID, &changed, nil); e != nil {
		t.Fatal(e)
	}
	again, e := snap.Known()
	if e != nil || !reflect.DeepEqual(k, again) {
		t.Fatal("snapshot observed later write", e)
	}
}

func TestThroughExcludesFutureConfirmation(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	detailSaveSession(t, db, s)
	detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"memories":[{"id":"m1","kind":"fact","body":"future-confirmed"}]}`)
	snap, e := db.OpenSnapshot(context.Background(), s.Key, 1)
	if e != nil {
		t.Fatal(e)
	}
	defer snap.Close()
	k, e := snap.Known()
	if e != nil || len(k.Memories) != 0 {
		t.Fatal("next-input confirmation leaked backwards", e)
	}
}

func TestDecision7RetainsAbsentEvidenceAndDelete(t *testing.T) {
	db := testDB(t)
	s := lifecycle.Restore("chat:absent", []*lifecycle.Turn{detailFixtureTurn(1, "source")}, nil)
	detailSaveSession(t, db, s)
	src := memory.SourceOf(s.Key, s.ActiveTurns()[0])
	_, items := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"event","body":"evidence","q":"evidence quote"},{"id":"m2","kind":"view","body":"belief","q":"belief quote","basis":{"ref":"m1","via":"experience"}},{"id":"m3","kind":"fact","body":"deleted","q":"deleted quote"}]}`)
	if _, e := db.SetMemoryHold(s.Key, items.Memories[1].ID, HoldPin); e != nil {
		t.Fatal(e)
	}
	if e := db.DeleteMemory(s.Key, items.Memories[2].ID); e != nil {
		t.Fatal(e)
	}
	for _, raw := range []string{`{}`, `{"memories":[{"id":"m9","kind":"fact","body":"resurrected","q":"deleted quote"}]}`} {
		if e := db.RemakeGeneration(src); e != nil {
			t.Fatal(e)
		}
		_, it := detailSave(t, db, src, raw)
		if len(it.Memories) != 2 {
			t.Fatalf("missing evidence or resurrected deletion: %d", len(it.Memories))
		}
		found := map[string]bool{}
		for _, m := range it.Memories {
			found[m.ID] = true
		}
		if !found[items.Memories[0].ID] || !found[items.Memories[1].ID] {
			t.Fatal("evidence identities changed")
		}
	}
}

func TestThroughMatchesExistingDelivery(t *testing.T) {
	db, s, _ := deliverChat(t)
	detailSaveSession(t, db, s)
	for _, query := range [][]float32{nil, {1, 0, 0}, {0, 0, 1}} {
		for _, limit := range []int{100, 2000} {
			req := DeliveryRequest{Input: "리나에게 묻는다", Payload: printsOf(turnSource(s, 3)), Model: "m", Query: query, Chars: limit, Secret: 4000}
			want, e := db.Deliver(memory.ScopeOf(s), req)
			if e != nil {
				t.Fatal(e)
			}
			snap, e := db.OpenSnapshot(context.Background(), s.Key, 5)
			if e != nil {
				t.Fatal(e)
			}
			got, e := snap.Deliver(req)
			snap.Close()
			if e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(want, got) {
				t.Fatal("snapshot changed delivery ranking, traces or budgets")
			}
		}
	}
}

func TestDecision7BindingsRespectSourcePurge(t *testing.T) {
	f := newScrubFixture(t, "chat:marked-purge")
	f.show("리나는 은반지를 상자에 숨겼다. 그리고 문을 닫았다.")
	_, items, _ := a24Save(t, f.db, turnSource(f.s, 0), scrubAnswer)
	body := "user-edited memory"
	if e := f.db.EditMemory(f.s.Key, items.Memories[0].ID, &body, nil); e != nil {
		t.Fatal(e)
	}
	var before string
	if e := f.db.sql.QueryRow(`SELECT origin_key FROM memory_user_marks WHERE memory_id=?`, items.Memories[0].ID[1:]).Scan(&before); e != nil {
		t.Fatal(e)
	}
	f.show("리나는 대답하지 않았다. 그리고 문을 닫았다.")
	var raw, after string
	if e := f.db.sql.QueryRow(`SELECT origin,origin_key FROM memory_user_marks WHERE memory_id=?`, items.Memories[0].ID[1:]).Scan(&raw, &after); e != nil {
		t.Fatal(e)
	}
	var origin memory.Memory
	if e := json.Unmarshal([]byte(raw), &origin); e != nil {
		t.Fatal(e)
	}
	if origin.Q != "" || before != after || len(after) != 64 {
		t.Fatal("purged quote retained, or binding identity lost")
	}
}

func TestDecision7CarriesIndirectCellReferences(t *testing.T) {
	db := testDB(t)
	s := lifecycle.Restore("chat:cell-refs", []*lifecycle.Turn{detailFixtureTurn(3, "evidence"), detailFixtureTurn(4, "later")}, nil)
	detailSaveSession(t, db, s)
	src := memory.SourceOf(s.Key, s.ActiveTurns()[0])
	_, items := detailSave(t, db, src, `{"memories":[{"id":"m1","kind":"event","body":"knowledge evidence","effects":[{"value":"one"}]},{"id":"m2","kind":"event","body":"link evidence","effects":[{"value":"two"}]},{"id":"m3","kind":"fact","body":"mentioned evidence"}]}`)
	ids := []string{}
	for _, m := range items.Memories {
		ids = append(ids, m.ID)
	}
	later, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[1]), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Ada","knows":[{"who":"Bob","ref":%q}]}],"links":[{"id":"l1","from":%q,"rel":"evidence","to":"n1"}],"memories":[{"ref":%q,"q":"mentioned later"}]}`, ids[0]+".1", ids[1]+".1", ids[2]))
	if e := db.RemakeGeneration(src); e != nil {
		t.Fatal(e)
	}
	_, kept := detailSave(t, db, src, `{}`)
	if len(kept.Memories) != 3 {
		t.Fatal("indirect references lost their source", len(kept.Memories))
	}
	refs, e := db.ItemsOf([]int64{later.ID})
	if e != nil {
		t.Fatal(e)
	}
	if refs.Awareness[0].Ref != ids[0]+".1" || refs.Links[0].From != ids[1]+".1" || refs.Mentions[0].Target != ids[2] {
		t.Fatal("downstream references changed")
	}
}
