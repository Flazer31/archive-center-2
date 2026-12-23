package store

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// M-03: stale foreign references and alias hydration must not reveal a
// protected name from another chat through a label or a memory read.
func TestW2A1ForeignChatProtectedNameExcludedFromRead(t *testing.T) {
	f := aeStart(t, "chat:W2A1A", 1)
	aSrc := memory.SourceOf(f.chat, f.turns[0])
	_, a := detailSave(t, f.db, aSrc, `{"entities":[{"id":"n1","name":"LocalName"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Local fact"}]}`)
	bTurn := detailFixtureTurn(1, "foreign turn")
	bChat := "chat:W2A1B"
	b := lifecycle.Restore(bChat, []*lifecycle.Turn{bTurn}, nil)
	detailSaveSession(t, f.db, b)
	bJob, foreign := detailSave(t, f.db, memory.SourceOf(bChat, bTurn), `{"entities":[{"id":"n1","name":"ProtectedForeignName"},{"id":"n2","name":"Observer"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Foreign secret","hide_from":["n2"]}]}`)
	localID, foreignID := aeNames(a)["LocalName"], aeNames(foreign)["ProtectedForeignName"]
	bDetail := detailGet(t, f.db, bChat, bTurn.ID, foreign.Memories[0].ID)
	if localID == "" || foreignID == "" || !bDetail.Secret || bDetail.Labels[foreignID] != "ProtectedForeignName" {
		t.Fatalf("invalid protected-name fixture: %+v", bDetail)
	}
	id := a.Memories[0].ID
	// Reproduce a stale cross-chat reference and a user alias edge in stored
	// data, bypassing current write-side ownership checks.
	m := a.Memories[0].Memory
	m.About = foreignID
	m.Owner = localID
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.sql.Exec(`UPDATE memories SET detail=?, about=? WHERE id=?`, raw, foreignID, id[1:]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.sql.Exec(`INSERT INTO name_relations (session_key,job_id,name_ref,same_as,how,q) VALUES (?,?,?,?,'user_alias','')`, bChat, bJob.ID, foreignID, localID); err != nil {
		t.Fatal(err)
	}
	detail := detailGet(t, f.db, f.chat, f.turns[0].ID, id)
	_, foreignLabel := detail.Labels[foreignID]
	if detail.Labels[localID] != "LocalName" || foreignLabel || detail.Memory.About != foreignID {
		t.Fatalf("detail labels: %+v", detail.Labels)
	}
	k, err := f.db.KnownFor([]memory.Source{aSrc})
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Memories) != 1 || k.Memories[0].ID != id || !slices.ContainsFunc(k.Names, func(n memory.KnownName) bool { return n.ID == localID }) {
		t.Fatalf("missing local memory or name: %+v", k)
	}
	if slices.ContainsFunc(k.Names, func(n memory.KnownName) bool { return n.ID == foreignID || n.Name == "ProtectedForeignName" }) || slices.ContainsFunc(k.Relations, func(r memory.KnownRelation) bool { return r.Name == foreignID || r.SameAs == foreignID }) {
		t.Fatalf("foreign name or alias hydrated: %+v %+v", k.Names, k.Relations)
	}
	scope := memory.WithPast(f.s)
	listed, err := f.db.ChatMemories(f.chat, scope)
	if err != nil || len(listed) != 1 || listed[0].About != foreignID || listed[0].Owner != "LocalName" {
		t.Fatalf("memory list: %+v %v", listed, err)
	}
	injected, err := f.db.InjectedMemories(f.chat, []string{id}, scope, nil)
	if err != nil || len(injected) != 1 || injected[0].About != foreignID || injected[0].Owner != "LocalName" {
		t.Fatalf("injected memory read: %+v %v", injected, err)
	}
}

// M-04: deleting an intermediate view preserves its inherited concealment
// on its descendants, even while the original secret still exists.
func TestW2A1DeleteIntermediateViewKeepsTransitiveConcealment(t *testing.T) {
	f := aeStart(t, "chat:W2A1Intermediate", 1)
	j, it := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],"memories":[
	 {"id":"m1","kind":"fact","about":"n1","body":"Secret identity","q":"secret quote","hide_from":["n2"],"unaware":["n1"]},
	 {"id":"m2","kind":"view","owner":"n1","about":"m1","aspect":"belief","body":"Must hide it","basis":{"ref":"m1"}},
	 {"id":"m3","kind":"view","owner":"n1","about":"n1","aspect":"emotion","body":"Anxious","basis":{"ref":"m2"}}]}`)
	m1, m2, m3 := it.Memories[0].ID, it.Memories[1].ID, it.Memories[2].ID
	if slices.ContainsFunc(it.Awareness, func(a StoredAwareness) bool { return a.Target == m2 }) {
		t.Fatal("intermediate view unexpectedly has direct awareness")
	}
	if err := f.db.DeleteMemory(f.chat, m2); err != nil {
		t.Fatal(err)
	}
	after, err := f.db.ItemsOf([]int64{j.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Memories) != 2 || !slices.ContainsFunc(after.Memories, func(m StoredMemory) bool { return m.ID == m1 }) || !slices.ContainsFunc(after.Memories, func(m StoredMemory) bool { return m.ID == m3 }) {
		t.Fatalf("deleted wrong record: %+v", after.Memories)
	}
	for kind, who := range map[string]string{"hide_from": aeNames(it)["Ben"], "unaware": aeNames(it)["Ada"]} {
		if !slices.ContainsFunc(after.Awareness, func(a StoredAwareness) bool {
			return a.Target == m3 && a.Kind == kind && a.Who == who && a.Q == "" && a.Ref == "" && a.Via == "" && a.From == "" && a.Extent == "" && a.Part == ""
		}) {
			t.Fatalf("descendant lost %s or copied evidence: %+v", kind, after.Awareness)
		}
	}
}

// Wave 2A-1 store contracts. The pure checks run anywhere; the rest need
// AC2_TEST_MARIADB_DSN (testDB skips without it).

// M-01: partial awareness never resolves a knowledge boundary.
func TestW2A1PartialKnowsNeverFull(t *testing.T) {
	for _, tc := range []struct {
		k    memory.Knows
		kind string
		want bool
	}{
		{memory.Knows{Who: "N1"}, "knows", true},
		{memory.Knows{Who: "N1", Via: "직접", Extent: "전부"}, "knows", true},
		{memory.Knows{Who: "N1", Part: "이름"}, "knows", false},
		{memory.Knows{Who: "N1", Via: "전언", Extent: "부분", Part: "이름"}, "knows", false},
		{memory.Knows{Who: "N1", Via: "추측"}, "knows", false},
		{memory.Knows{Who: "N1"}, "hide_from", false},
	} {
		if got := IsFullKnowledge(memory.KnownAwareness{Kind: tc.kind, Knows: tc.k}); got != tc.want {
			t.Errorf("%s %+v: full %v, want %v", tc.kind, tc.k, got, tc.want)
		}
	}
}

// M-57: memory rows are locked in ascending numeric order.
func TestW2A1MemoryLockOrder(t *testing.T) {
	got := memoryLockOrder([]string{"M10", "M2", "x", "M1", "M02"})
	if !slices.Equal(got, []string{"x", "M1", "M2", "M02", "M10"}) {
		t.Fatalf("lock order %v", got)
	}
	if memoryLockRows != 100 {
		t.Fatalf("lock ceiling %d", memoryLockRows)
	}
}

// M-54: one way of writing a persistent id.
func TestW2A1CanonicalRecordID(t *testing.T) {
	for in, want := range map[string]string{
		"M01": "M1", "M1": "M1", "M01.02": "M1.2", "N007": "N7", "m01": "m01", "M0": "M0", "리나": "리나", "M1.x": "M1.x",
	} {
		if got := canonicalRecordID(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

// M-24: a model never writes the user's merge relation.
func TestW2A1ModelRelationHow(t *testing.T) {
	for in, want := range map[string]string{
		"user_alias": "alias", " User_Alias ": "alias", "user-alias": "alias", "same_as": "alias", "SAME AS": "alias",
		"alias": "alias", "disguise": "disguise", "true_name": "true_name", "": "",
	} {
		if got := modelRelationHow(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

// M-01: a partial knower written as one object, and a hide_from written as
// one object, are stored and read back as written; the knower is not full.
func TestW2A1PartialAwarenessRoundTrip(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j, err := db.JobFor(turnSource(s, 0))
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"금고 번호","q":"번호","knows":{"who":"서진","via":"전언","extent":"부분","part":"앞자리","from":"도윤"},"hide_from":{"who":"민재"}}]}`
	if _, err := db.SaveGeneration(j, Generation{Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	it, err := db.ItemsOf([]int64{j.ID})
	if err != nil || len(it.Memories) != 1 {
		t.Fatalf("items %+v %v", it, err)
	}
	id := it.Memories[0].ID
	if k := it.Memories[0].Knows; len(k) != 1 || k[0].Part != "앞자리" || k[0].Extent != "부분" || k[0].From != "도윤" {
		t.Fatalf("detail knows %+v", k)
	}
	var knows, hide int
	for _, a := range it.Awareness {
		switch {
		case a.Target == id && a.Kind == "knows" && a.Who == "서진" && a.Via == "전언" && a.Extent == "부분" && a.Part == "앞자리" && a.From == "도윤":
			knows++
		case a.Target == id && a.Kind == "hide_from" && a.Who == "민재":
			hide++
		}
	}
	if knows != 1 || hide != 1 {
		t.Fatalf("rows %+v", it.Awareness)
	}
	k, err := db.KnownOf([]int64{j.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range k.Awareness {
		if a.Kind == "knows" && IsFullKnowledge(a) {
			t.Fatalf("partial knower read as full knowledge: %+v", a)
		}
	}
}

// M-02: a temporary id written twice keeps both memories, and an awareness
// update of it conceals both without copying its open knows.
func TestW2A1DuplicateTempIDKeepsConcealment(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j, err := db.JobFor(turnSource(s, 0))
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"memories":[{"id":"m1","kind":"fact","body":"편지를 숨겼다"},{"id":"m1","kind":"fact","body":"반지를 숨겼다"},{"ref":"m1","hide_from":["서진"],"knows":["도윤"]}]}`
	notes, err := db.SaveGeneration(j, Generation{Output: parse(t, raw)})
	if err != nil {
		t.Fatal(err)
	}
	it, err := db.ItemsOf([]int64{j.ID})
	if err != nil || len(it.Memories) != 2 {
		t.Fatalf("both memories must be stored: %+v %v", it.Memories, err)
	}
	for _, m := range it.Memories {
		hidden := slices.ContainsFunc(it.Awareness, func(a StoredAwareness) bool {
			return a.Target == m.ID && a.Kind == "hide_from" && a.Who == "서진"
		})
		if !hidden {
			t.Fatalf("%s %q lost the concealment: %+v", m.ID, m.Body, it.Awareness)
		}
	}
	for _, a := range it.Awareness {
		if a.Who == "도윤" || a.Target == "m1" {
			t.Fatalf("open knows copied or unresolved target stored: %+v", a)
		}
	}
	if !strings.Contains(strings.Join(notes, " "), "ambiguous temporary id m1") {
		t.Fatalf("notes %v", notes)
	}
}

// M-24: a relation the model marks user_alias is stored as the model's
// alias; only the user's merge writes user_alias.
func TestW2A1ModelUserAliasStoredAsAlias(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j, err := db.JobFor(turnSource(s, 0))
	if err != nil {
		t.Fatal(err)
	}
	raw := `{"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"검은 망토","type":"person","same_as":"n1","how":" User_Alias "}]}`
	if _, err := db.SaveGeneration(j, Generation{Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	var reserved, alias int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE how='user_alias'`).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE how='alias'`).Scan(&alias); err != nil {
		t.Fatal(err)
	}
	if reserved != 0 || alias != 1 {
		t.Fatalf("user_alias %d alias %d", reserved, alias)
	}
}

// M-54: an awareness update written on M01 is saved on M1.
func TestW2A1AwarenessTargetCanonical(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j1, _ := db.JobFor(turnSource(s, 0))
	if _, err := db.SaveGeneration(j1, Generation{Output: parse(t, `{"memories":[{"id":"m1","kind":"fact","body":"비밀","q":"비밀"}]}`)}); err != nil {
		t.Fatal(err)
	}
	it, _ := db.ItemsOf([]int64{j1.ID})
	id := it.Memories[0].ID
	j2, _ := db.JobFor(turnSource(s, 1))
	if _, err := db.SaveGeneration(j2, Generation{Output: parse(t, `{"memories":[{"ref":"M0`+id[1:]+`","hide_from":["서진"]}]}`)}); err != nil {
		t.Fatal(err)
	}
	it2, _ := db.ItemsOf([]int64{j2.ID})
	if len(it2.Awareness) != 1 || it2.Awareness[0].Target != id {
		t.Fatalf("awareness %+v, want target %s", it2.Awareness, id)
	}
}

// M-68: a hold set to what it is makes no mark; a released hold leaves no
// mark behind (the memory retires with its turn as any other).
func TestW2A1HoldNoopLeavesNoMark(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j, _ := db.JobFor(turnSource(s, 0))
	if _, err := db.SaveGeneration(j, Generation{Output: parse(t, turn1Output)}); err != nil {
		t.Fatal(err)
	}
	it, _ := db.ItemsOf([]int64{j.ID})
	id := it.Memories[1].ID
	if changed, err := db.SetMemoryHold(s.Key, id, ""); err != nil || changed {
		t.Fatalf("no-op release: %v %v", changed, err)
	}
	if n := count(t, db, "memory_user_marks"); n != 0 {
		t.Fatalf("a no-op made %d mark(s)", n)
	}
	if changed, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil || !changed {
		t.Fatalf("pin: %v %v", changed, err)
	}
	if changed, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil || changed {
		t.Fatalf("pin again: %v %v", changed, err)
	}
	if n := count(t, db, "memory_user_marks"); n != 1 {
		t.Fatalf("pinned: %d mark(s)", n)
	}
	if changed, err := db.SetMemoryHold(s.Key, id, ""); err != nil || !changed {
		t.Fatalf("release: %v %v", changed, err)
	}
	if n := count(t, db, "memory_user_marks"); n != 0 {
		t.Fatalf("a released hold left %d mark(s)", n)
	}
}

// M-04: deleting a secret basis keeps its concealment on the records that
// cite it (and through them on theirs), without writing its text again.
func TestW2A1DeleteKeepsDerivedConcealment(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j, _ := db.JobFor(turnSource(s, 0))
	raw := `{"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"서진","type":"person"}],"memories":[
	 {"id":"m1","kind":"fact","about":"n1","body":"리나는 왕녀다","q":"왕녀","hide_from":["n2"]},
	 {"id":"m2","kind":"view","owner":"n1","about":"m1","aspect":"belief","body":"정체를 숨겨야 한다","basis":{"via":"추론","ref":"m1"}},
	 {"id":"m3","kind":"view","owner":"n1","about":"n1","aspect":"emotion","body":"불안하다","basis":{"via":"내면 서술","ref":"m2"}}]}`
	if _, err := db.SaveGeneration(j, Generation{Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	it, _ := db.ItemsOf([]int64{j.ID})
	m1, m2, m3 := it.Memories[0].ID, it.Memories[1].ID, it.Memories[2].ID
	var seojin string
	for _, n := range it.Names {
		if n.Name == "서진" {
			seojin = n.ID
		}
	}
	has := func(it Items, target string) bool {
		return slices.ContainsFunc(it.Awareness, func(a StoredAwareness) bool {
			return a.Target == target && a.Kind == "hide_from" && a.Who == seojin && a.Q == "" && a.Ref == ""
		})
	}
	if err := db.DeleteMemory(s.Key, m1); err != nil {
		t.Fatal(err)
	}
	after, _ := db.ItemsOf([]int64{j.ID})
	if len(after.Memories) != 2 || !has(after, m2) {
		t.Fatalf("derived view lost the deleted basis's concealment: %+v", after.Awareness)
	}
	for _, a := range after.Awareness {
		if a.Target == m1 || strings.Contains(a.Q, "왕녀") {
			t.Fatalf("deleted source written again: %+v", a)
		}
	}
	if err := db.DeleteMemory(s.Key, m2); err != nil {
		t.Fatal(err)
	}
	last, _ := db.ItemsOf([]int64{j.ID})
	if len(last.Memories) != 1 || !has(last, m3) {
		t.Fatalf("second derivation lost the concealment: %+v", last.Awareness)
	}
}

// M-28: an edit after a remake stored its answer without the record is
// refused (it is not written where nothing reads it).
func TestW2A1EditAfterRemakeRefusesRetiredRow(t *testing.T) {
	f := aeStart(t, "chat:W2A1E", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	_, old := detailSave(t, f.db, src, `{"memories":[{"id":"m1","kind":"fact","body":"옛 사실","q":"옛"}]}`)
	id := old.Memories[0].ID
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	// the remake is stored without the record: it stays on the retired job
	body := "고친 사실"
	_, it := detailSave(t, f.db, src, `{"memories":[{"id":"m1","kind":"fact","body":"새 사실","q":"새"}]}`)
	if slices.ContainsFunc(it.Memories, func(m StoredMemory) bool { return m.ID == id }) {
		t.Fatalf("an unmarked record was carried: %+v", it.Memories)
	}
	err := f.db.EditMemory(f.chat, id, &body, nil)
	if !errors.Is(err, ErrMemoryNotFound) {
		t.Fatalf("edit of a retired row: %v, want not found", err)
	}
	if _, err := f.db.SetMemoryHold(f.chat, id, HoldPin); !errors.Is(err, ErrMemoryNotFound) {
		t.Fatalf("hold of a retired row: %v", err)
	}
	var stored string
	if err := f.db.sql.QueryRow(`SELECT body FROM memories WHERE id=?`, id[1:]).Scan(&stored); err != nil || stored != "옛 사실" {
		t.Fatalf("retired row written: %q %v", stored, err)
	}
}

// M-67: a held record whose only awareness evidence (knows.ref) is a secret
// fact of the same job keeps that fact through a remake that omits both.
func TestW2A1HeldRecordKeepsItsKnowsBasis(t *testing.T) {
	f := aeStart(t, "chat:W2A1K", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	_, old := detailSave(t, f.db, src, `{"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"서진","type":"person"}],"memories":[
	 {"id":"m1","kind":"fact","about":"n1","body":"리나는 비밀 통로를 안다","q":"통로","hide_from":["n2"]},
	 {"id":"m2","kind":"fact","about":"n1","body":"리나는 탈출을 준비한다","q":"탈출","knows":[{"who":"n1","ref":"m1"}]}]}`)
	basis, held := old.Memories[0].ID, old.Memories[1].ID
	if _, err := f.db.SetMemoryHold(f.chat, held, HoldPin); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	_, it := detailSave(t, f.db, src, `{"memories":[{"id":"m1","kind":"fact","body":"다른 일","q":"다른"}]}`)
	var ids []string
	for _, m := range it.Memories {
		ids = append(ids, m.ID)
	}
	if !slices.Contains(ids, held) || !slices.Contains(ids, basis) {
		t.Fatalf("remade job memories %v, want held %s and its knows basis %s", ids, held, basis)
	}
}

// M-07: a remake of only the ring does not take the letter's manual
// removal: the ring stays concealed, the letter as the user left it.
func TestW2A1QuoteSiblingKeepsItsConcealment(t *testing.T) {
	f := aeStart(t, "chat:W2A1Q", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	names := `"entities":[{"id":"n1","name":"Ada","type":"person"},{"id":"n2","name":"Ben","type":"person"}]`
	_, old := detailSave(t, f.db, src, `{`+names+`,"memories":[
	 {"id":"m1","kind":"event","body":"Ada gave the letter","q":"gave it to her","hide_from":["n2"]},
	 {"id":"m2","kind":"event","body":"Ada gave the ring","q":"gave it to her","hide_from":["n2"]}]}`)
	letter, ben := old.Memories[0].ID, aeNames(old)["Ben"]
	if err := f.edit(letter, AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	_, it := detailSave(t, f.db, src, `{`+names+`,"memories":[{"id":"m1","kind":"event","body":"Ada gave the ring","q":"gave it to her","hide_from":["n2"]}]}`)
	if id, ok := aeNames(it)["Ben"]; ok {
		ben = id
	}
	var ring string
	for _, m := range it.Memories {
		if m.Body == "Ada gave the ring" {
			ring = m.ID
		}
	}
	if ring == "" || ring == letter {
		t.Fatalf("the ring was bound to the letter's id: %+v", it.Memories)
	}
	if !slices.ContainsFunc(it.Awareness, func(a StoredAwareness) bool { return a.Target == ring && a.Kind == "hide_from" && a.Who == ben }) {
		t.Fatalf("the ring lost its concealment: %+v", it.Awareness)
	}
}
