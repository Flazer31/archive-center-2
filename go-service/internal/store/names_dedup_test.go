package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestHangulNFCNormalize(t *testing.T) {
	nfd := "서라희" // 서라희 as conjoining jamo
	if got := normalizeNameKey(nfd); got != "서라희" {
		t.Fatalf("NFD name: %q", got)
	}
	if got := normalizeNameKey("한"); got != "한" { // L V T
		t.Fatalf("LVT: %q", got)
	}
	if got := normalizeNameKey("한"); got != "한" { // precomposed LV + T
		t.Fatalf("LV+T: %q", got)
	}
	if got := normalizeNameKey("  서라희 \t 선생  "); got != "서라희 선생" {
		t.Fatalf("spaces: %q", got)
	}
	if normalizeNameKey("Academy") == normalizeNameKey("academy") {
		t.Fatal("name key must stay case-sensitive")
	}
	if normalizeNameKey(" \t ") != "" || normalizeTypeKey(" Person ") != "person" {
		t.Fatal("blank/type key")
	}
}

func TestNamesDedupMatchEntityRules(t *testing.T) {
	names := []memory.KnownName{{ID: "N27", Name: "서라희", Type: "person", Q: "A"}}
	nfd := "서라희"
	for _, c := range []struct {
		e    memory.Entity
		want int64
	}{
		{memory.Entity{Name: "서라희", Type: "person", Q: "B"}, 27},              // unique reuse, quote differs
		{memory.Entity{Name: nfd + " ", Type: " Person", Q: "B"}, 27},         // shared key
		{memory.Entity{Name: "서라희", Type: "person", Q: "B", SameAs: "n9"}, 0}, // identity declarations stay strict
		{memory.Entity{Name: "서라희", Type: "person", Q: "B", How: "alias"}, 0}, // idem
		{memory.Entity{Name: "서라희", Type: "person", SameAs: "n9"}, 27},        // compatible evidence still reuses
		{memory.Entity{Name: " ", Type: "person"}, 0},                         // blank key
	} {
		if got := matchingEntity(c.e, names, revisionClaims{}); got != c.want {
			t.Errorf("%+v: %d want %d", c.e, got, c.want)
		}
	}
	// untyped names are not relaxed
	untyped := []memory.KnownName{{ID: "N5", Name: "Bob", Q: "A"}}
	if matchingEntity(memory.Entity{Name: "Bob", Q: "B"}, untyped, revisionClaims{}) != 0 || matchingEntity(memory.Entity{Name: "Bob"}, untyped, revisionClaims{}) != 5 {
		t.Fatal("untyped rule")
	}
	// letter case is identity: Academy is not academy
	if matchingEntity(memory.Entity{Name: "academy", Type: "place"}, []memory.KnownName{{ID: "N3", Name: "Academy", Type: "place"}}, revisionClaims{}) != 0 {
		t.Fatal("case folded into identity")
	}
	// a user alias and its keeper are one canonical candidate
	aliased := []memory.KnownName{{ID: "N1", Name: "Bob", Type: "person", Q: "A"}, {ID: "N1", Name: "Bob", Type: "person", Q: "B"}}
	if matchingEntity(memory.Entity{Name: "Bob", Type: "person", Q: "C"}, aliased, revisionClaims{}) != 1 || matchEntity(memory.Entity{Name: "Bob", Type: "person", Q: "A"}, aliased, revisionClaims{}, true) != 1 {
		t.Fatal("alias chain counted twice")
	}
	// two distinct candidates: only a unique exact quote decides
	twins := []memory.KnownName{{ID: "N1", Name: "Bob", Type: "person", Q: "A"}, {ID: "N2", Name: "Bob", Type: "person", Q: "B"}}
	if matchingEntity(memory.Entity{Name: "Bob", Type: "person", Q: "C"}, twins, revisionClaims{}) != 0 || matchingEntity(memory.Entity{Name: "Bob", Type: "person", Q: "B"}, twins, revisionClaims{}) != 2 {
		t.Fatal("twins")
	}
}

func dedupIssued(t *testing.T, db *DB, job int64, pos int) string {
	t.Helper()
	var id string
	if err := db.sql.QueryRow(`SELECT item_id FROM gen_items WHERE job_id=? AND arr='entities' AND pos=?`, job, pos).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestNamesDedupUserAliasCanonical(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:dedup-alias")
	j1, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"A"}]}`)
	bob := dedupIssued(t, db, j1.ID, 0)
	// the rename keeps "Bob" as a user alias (a second row) of the same name
	if _, err := db.EditName(s.Key, bob, "Robert"); err != nil {
		t.Fatal(err)
	}
	j2, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[1]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"new evidence"}]}`)
	if got := dedupIssued(t, db, j2.ID, 0); got != bob || count(t, db, "names") != 2 {
		t.Fatal("alias surface was not resolved to its keeper", got, bob, count(t, db, "names"))
	}
}

// Entity reuse is strictly causal: a retried earlier turn (T2) never reuses a
// name a later turn (T3) made, nor follows a user_alias merged there. Earlier
// turns' names are still reused; any resulting duplicate is for bulk dedup.
func TestNamesDedupRetryStrictlyCausal(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:dedup-retry")
	j1, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Carl","type":"person"}]}`)
	carl := dedupIssued(t, db, j1.ID, 0)
	// turn 2 failed; turn 3 was made first and the user merged Rob into Bob
	j3, later := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[2]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"turn three"},{"id":"n2","name":"Rob","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"later fact"}]}`)
	bob, rob := dedupIssued(t, db, j3.ID, 0), dedupIssued(t, db, j3.ID, 1)
	if _, err := db.MergeNames(s.Key, bob, rob); err != nil {
		t.Fatal(err)
	}
	laterMemory := later.Memories[0].ID
	before := count(t, db, "names")
	j2, retried := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[1]), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Bob","type":"person","q":"turn two"},{"id":"n2","name":"Rob","type":"person"},{"id":"n3","name":"Carl","type":"person"}],"memories":[{"id":"m99","kind":"fact","about":%q,"body":"retried"}]}`, strings.ToLower(laterMemory)))
	gotBob, gotRob, gotCarl := dedupIssued(t, db, j2.ID, 0), dedupIssued(t, db, j2.ID, 1), dedupIssued(t, db, j2.ID, 2)
	if gotBob == bob || gotBob == rob || gotRob == bob || gotRob == rob {
		t.Fatal("retried turn reused a later turn's name or its user_alias", gotBob, gotRob, bob, rob)
	}
	if gotCarl != carl {
		t.Fatal("an earlier turn's name was not reused", gotCarl, carl)
	}
	if count(t, db, "names") != before+2 { // Bob and Rob are new for turn 2
		t.Fatal("names", count(t, db, "names"), before)
	}
	// persistent stays causal: a later memory ID is not resolved for turn 2
	if about := retried.Memories[0].About; about == laterMemory {
		t.Fatal("later-turn memory id leaked into an earlier generation", about)
	}
	// the later job keeps owning its names, and no relation moved to turn 2
	for _, id := range []string{bob, rob} {
		var owner int64
		if err := db.sql.QueryRow(`SELECT job_id FROM names WHERE id=?`, strings.TrimPrefix(id, "N")).Scan(&owner); err != nil || owner != j3.ID {
			t.Fatal("ownership", id, owner, err)
		}
	}
	var hydrated int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE job_id=?`, j2.ID).Scan(&hydrated); err != nil || hydrated != 0 {
		t.Fatal("a later user_alias hydrated into turn 2", hydrated, err)
	}
	// turning turn 3 off leaves turn 2's own names intact in the chat list
	turns := s.ActiveTurns()
	turns[2].Off = true
	detailSaveSession(t, db, s)
	listed, err := db.ChatNames(s.Key, memory.Own(s))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, n := range listed {
		seen[n.ID] = true
	}
	if !seen[gotBob] || !seen[gotRob] || !seen[carl] || seen[bob] {
		t.Fatalf("chat names after turning turn 3 off: %+v", listed)
	}
}

func dedupFixture(t *testing.T, db *DB, chat string) (map[string]string, []memory.ScopedTurn) {
	t.Helper()
	s := fix16Session(t, db, chat)
	raw := `{"entities":[
		{"id":"n1","name":"Bob  Lee","type":"person"},
		{"id":"n2","name":"Bob Lee","type":"Person"},
		{"id":"n3","name":"Academy","type":"place"},
		{"id":"n4","name":"academy","type":"place"},
		{"id":"n5","name":"Hidden","type":"person","unaware":["Kim"]},
		{"id":"n6","name":"Hidden","type":"person"},
		{"id":"n7","name":"Twin","type":"person"},
		{"id":"n8","name":"Twin","type":"person","same_as":"n7","how":"disguise","relation":"r1"},
		{"id":"n9","name":"Lone","type":""},
		{"id":"n10","name":"Lone","type":""}],
		"memories":[
		{"id":"m1","kind":"fact","about":"n2","body":"one"},
		{"id":"m2","kind":"fact","about":"n2","body":"two"},
		{"id":"m3","kind":"fact","about":"n1","body":"three"},
		{"id":"m4","kind":"fact","about":"n3","body":"four"}]}`
	j, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), raw)
	keys := map[string]string{}
	for i := 0; i < 10; i++ {
		keys[fmt.Sprintf("n%d", i+1)] = dedupIssued(t, db, j.ID, i)
	}
	return keys, memory.Own(s)
}

func TestNamesDedupPreviewAndApply(t *testing.T) {
	db := testDB(t)
	chat := "chat:dedup-bulk"
	ids, scope := dedupFixture(t, db, chat)
	names, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.previewDedupNames(chat, names, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.ExactGroups) != 1 || p.ExactGroups[0].Keep.ID != ids["n2"] || len(p.ExactGroups[0].Merges) != 1 || p.ExactGroups[0].Merges[0].ID != ids["n1"] {
		t.Fatalf("exact groups: %+v", p.ExactGroups)
	}
	reasons := map[string]string{}
	for _, g := range p.SkippedGroups {
		reasons[g.Keep.ID] = g.SkipReason
		if g.SkipReason == "protected_name_change" && (g.Keep.Name != "" || g.Merges[0].Name != "") {
			t.Fatalf("protected surface shown: %+v", g)
		}
	}
	if len(p.SkippedGroups) != 2 || reasons[ids["n5"]] != "protected_name_change" || reasons[ids["n7"]] != "explicit_relation_conflict" {
		t.Fatalf("skipped: %+v", p.SkippedGroups)
	}
	if b, _ := json.Marshal(p); strings.Contains(string(b), "Hidden") {
		t.Fatalf("protected name serialized: %s", b)
	}
	if len(p.CaseCandidates) != 1 || p.CaseCandidates[0].Type != "place" || len(p.CaseCandidates[0].Items) != 2 || p.CaseCandidates[0].Items[0].ID != ids["n3"] {
		t.Fatalf("case candidates: %+v", p.CaseCandidates)
	}
	sum := p.Summary
	if sum.GroupCount != 1 || sum.MergeCount != 1 || sum.SkippedGroupCount != 2 || sum.CaseCandidateCount != 1 || sum.Memories.Count == nil || *sum.Memories.Count != 1 || sum.FlatDocuments.Count == nil || *sum.FlatDocuments.Count != 1 || sum.OtherSessions.Count == nil || *sum.OtherSessions.Count != 0 || len(p.PlanToken) != 64 {
		t.Fatalf("summary: %+v token %q", sum, p.PlanToken)
	}
	// the token is deterministic
	if again, _ := db.previewDedupNames(chat, names, true); again.PlanToken != p.PlanToken {
		t.Fatal("token not deterministic")
	}
	if _, err = db.ApplyDedupNames(chat, names, "stale"); !errors.Is(err, ErrDedupPlanChanged) {
		t.Fatal("stale token accepted", err)
	}
	if count(t, db, "name_merges") != 0 {
		t.Fatal("a rejected plan wrote")
	}
	res, err := db.ApplyDedupNames(chat, names, p.PlanToken)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.MergedGroups != 1 || res.MergedCount != 1 || len(res.MergeIDs) != 1 || res.ReindexedSessions != 1 || res.Sessions[0] != chat {
		t.Fatalf("apply: %+v", res)
	}
	about := func() string {
		var v string
		if err := db.sql.QueryRow(`SELECT JSON_UNQUOTE(JSON_EXTRACT(detail,'$.about')) FROM memories WHERE body='three'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if about() != ids["n2"] {
		t.Fatal("reference not merged", about())
	}
	after, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	// the old plan no longer applies; the new one has nothing to merge
	if _, err = db.ApplyDedupNames(chat, after, p.PlanToken); !errors.Is(err, ErrDedupPlanChanged) {
		t.Fatal("old token reused", err)
	}
	empty, err := db.previewDedupNames(chat, after, true)
	if err != nil || len(empty.ExactGroups) != 0 || len(empty.SkippedGroups) != 2 {
		t.Fatal(empty, err)
	}
	if _, err = db.ApplyDedupNames(chat, after, empty.PlanToken); !errors.Is(err, ErrNothingToMerge) {
		t.Fatal("empty plan", err)
	}
	// each merge stays individually undoable
	if _, err = db.UnmergeNames(chat, res.MergeIDs[0]); err != nil {
		t.Fatal(err)
	}
	if about() != ids["n1"] {
		t.Fatal("unmerge did not restore", about())
	}
}

// Names read before the apply but changed meanwhile change the plan.
func TestNamesDedupApplyRechecksLiveRows(t *testing.T) {
	db := testDB(t)
	chat := "chat:dedup-live"
	ids, scope := dedupFixture(t, db, chat)
	names, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.previewDedupNames(chat, names, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.sql.Exec(`UPDATE names SET name='Robert' WHERE id=?`, strings.TrimPrefix(ids["n1"], "N")); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ApplyDedupNames(chat, names, p.PlanToken); !errors.Is(err, ErrDedupPlanChanged) {
		t.Fatal("changed row merged", err)
	}
	if count(t, db, "name_merges") != 0 {
		t.Fatal("partial apply")
	}
}

// A failed protection read inside the apply is a store error, not a changed plan.
func TestNamesDedupApplyStoreErrorIsNotPlanChange(t *testing.T) {
	db := testDB(t)
	chat := "chat:dedup-store-error"
	_, scope := dedupFixture(t, db, chat)
	names, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.previewDedupNames(chat, names, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.sql.Exec(`RENAME TABLE awareness TO awareness_gone`); err != nil {
		t.Fatal(err)
	}
	_, err = db.ApplyDedupNames(chat, names, p.PlanToken)
	if err == nil || errors.Is(err, ErrDedupPlanChanged) || errors.Is(err, ErrNothingToMerge) {
		t.Fatal("store failure reported as", err)
	}
	if _, err = db.sql.Exec(`RENAME TABLE awareness_gone TO awareness`); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "name_merges") != 0 {
		t.Fatal("a failed apply wrote")
	}
}

// B5: a branch whose copies are recorded reads its parent's turns as
// inherited. The branch's own job for turn 2 reads inherited turn 1 but never
// the inherited parent turn 3 (its own place is after turn 2): neither its
// names nor its memory IDs.
func TestNamesDedupBranchInheritedFutureTurn(t *testing.T) {
	db := testDB(t)
	parent := fix16Session(t, db, "chat:dedup-b5-parent")
	pj1, _ := detailSave(t, db, memory.SourceOf(parent.Key, parent.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Alice","type":"person"}]}`)
	alice := dedupIssued(t, db, pj1.ID, 0)
	// the parent's turn 2 failed; its turn 3 was made
	pj3, later := detailSave(t, db, memory.SourceOf(parent.Key, parent.ActiveTurns()[2]), `{"entities":[{"id":"n1","name":"Bob","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"parent later fact"}]}`)
	bob := dedupIssued(t, db, pj3.ID, 0)
	laterMemory := later.Memories[0].ID
	var copies []*lifecycle.Turn
	for _, pt := range parent.ActiveTurns()[:3] {
		var c lifecycle.Turn
		b, _ := json.Marshal(pt)
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		copies = append(copies, &c)
	}
	child := lifecycle.Restore("chat:dedup-b5-child", copies, nil)
	last := copies[2]
	child.BranchOf = [2]string{parent.Key, last.Responses[len(last.Responses)-1].Key}
	recorded := map[int]lifecycle.Copy{}
	for i, c := range copies {
		frozen, _ := json.Marshal(memory.SourceOf(parent.Key, parent.ActiveTurns()[i]))
		recorded[c.ID] = lifecycle.Copy{Own: memory.WholeSourceOf(child.Key, c).Key(), Source: string(frozen)}
	}
	child.RecordCopies(child.BranchOf, recorded)
	detailSaveSession(t, db, child)
	scope := memory.ScopeOf(child)
	if len(scope) != 3 || !scope[2].Inherited || scope[2].Source.Session != parent.Key || scope[1].OwnSource().Session != child.Key {
		t.Fatalf("fixture scope: %+v", scope)
	}
	// the parent never made turn 2: the branch makes it as its own
	cj2, it := detailSave(t, db, scope[1].OwnSource(), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Alice","type":"person"},{"id":"n2","name":"Bob","type":"person"}],"memories":[{"id":"m1","kind":"fact","about":%q,"body":"branch turn two"}]}`, strings.ToLower(laterMemory)))
	if got := dedupIssued(t, db, cj2.ID, 0); got != alice {
		t.Fatal("inherited earlier turn not reused", got, alice)
	}
	if got := dedupIssued(t, db, cj2.ID, 1); got == bob {
		t.Fatal("inherited later parent turn reused for branch turn 2", got)
	}
	if about := it.Memories[0].About; about == laterMemory {
		t.Fatal("inherited later memory id visible to branch turn 2", about)
	}
}

// B4: a protected group and every case suggestion touching a protected name
// serialize no name surface.
func TestNamesDedupProtectedPrivacy(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:dedup-private")
	j, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[
		{"id":"n1","name":"Secret","type":"person","unaware":["Kim"]},
		{"id":"n2","name":"secret","type":"person"},
		{"id":"n3","name":"Hidden","type":"person","unaware":["Kim"]},
		{"id":"n4","name":"Hidden","type":"person"},
		{"id":"n5","name":"hidden","type":"person"},
		{"id":"n6","name":"Open","type":"place"},
		{"id":"n7","name":"open","type":"place"}]}`)
	p, err := db.PreviewDedupNames(s.Key, memory.Own(s), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.SkippedGroups) != 1 || p.SkippedGroups[0].SkipReason != "protected_name_change" || p.SkippedGroups[0].Keep.ID != dedupIssued(t, db, j.ID, 2) {
		t.Fatalf("skipped: %+v", p.SkippedGroups)
	}
	if len(p.CaseCandidates) != 1 || p.CaseCandidates[0].Items[0].Name != "Open" || p.Summary.CaseCandidateCount != 1 {
		t.Fatalf("case candidates: %+v", p.CaseCandidates)
	}
	b, _ := json.Marshal(p)
	for _, surface := range []string{"Secret", "secret", "Hidden", "hidden"} {
		if strings.Contains(string(b), surface) {
			t.Fatalf("protected surface %q serialized: %s", surface, b)
		}
	}
	// protection cannot be read: no group surface and no case suggestion
	names, err := db.ChatNames(s.Key, memory.Own(s))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.sql.Exec(`RENAME TABLE awareness TO awareness_gone`); err != nil {
		t.Fatal(err)
	}
	p, err = db.previewDedupNames(s.Key, names, false)
	db.sql.Exec(`RENAME TABLE awareness_gone TO awareness`)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.SkippedGroups) != 1 || p.SkippedGroups[0].SkipReason != "protection_check_unavailable" || p.SkippedGroups[0].Keep.Name != "" || p.SkippedGroups[0].Merges[0].Name != "" || len(p.CaseCandidates) != 0 {
		t.Fatalf("unavailable: %+v", p)
	}
}

// Fable #5: an explicit relation on an alias already merged into a member is
// that member's relation.
func TestNamesDedupAliasRelationConflict(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:dedup-alias-conflict")
	j, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Twin","type":"person"},{"id":"n2","name":"Twin","type":"person"},{"id":"n3","name":"Zed","type":"person"}]}`)
	t1, t2, zed := dedupIssued(t, db, j.ID, 0), dedupIssued(t, db, j.ID, 1), dedupIssued(t, db, j.ID, 2)
	if _, err := db.MergeNames(s.Key, t2, zed); err != nil {
		t.Fatal(err)
	}
	scope := memory.Own(s)
	p, err := db.PreviewDedupNames(s.Key, scope, false)
	if err != nil || len(p.ExactGroups) != 1 {
		t.Fatalf("before the relation: %+v %v", p, err)
	}
	// the alias Zed is a disguise of the other member
	if _, err = db.sql.Exec(`INSERT INTO name_relations (session_key,job_id,name_ref,same_as,how,q) VALUES (?,?,?,?,'disguise','')`, s.Key, j.ID, zed, t1); err != nil {
		t.Fatal(err)
	}
	p, err = db.PreviewDedupNames(s.Key, scope, false)
	if err != nil || len(p.ExactGroups) != 0 || len(p.SkippedGroups) != 1 || p.SkippedGroups[0].SkipReason != "explicit_relation_conflict" {
		t.Fatalf("alias relation not caught: %+v %v", p, err)
	}
}

// dedupMultiFixture: four Bobs; the first (two memories) keeps, the other
// three are merged in one apply. A fifth memory names two merged Bobs.
func dedupMultiFixture(t *testing.T, db *DB, chat string) ([]string, []memory.ScopedTurn) {
	t.Helper()
	s := fix16Session(t, db, chat)
	j, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[
		{"id":"n1","name":"Bob","type":"person"},{"id":"n2","name":"Bob","type":"person"},
		{"id":"n3","name":"Bob","type":"person"},{"id":"n4","name":"Bob","type":"person"}],
		"memories":[
		{"id":"m1","kind":"fact","about":"n1","body":"k1"},{"id":"m2","kind":"fact","about":"n1","body":"k2"},
		{"id":"m3","kind":"fact","about":"n2","body":"b2"},{"id":"m4","kind":"fact","about":"n3","body":"b3"},
		{"id":"m5","kind":"fact","about":"n4","body":"b4","to":["n2"]}]}`)
	ids := []string{}
	for i := 0; i < 4; i++ {
		ids = append(ids, dedupIssued(t, db, j.ID, i))
	}
	return ids, memory.Own(s)
}

func dedupRefs(t *testing.T, db *DB, body string) (about, to string) {
	t.Helper()
	if err := db.sql.QueryRow(`SELECT JSON_UNQUOTE(JSON_EXTRACT(detail,'$.about')),COALESCE(JSON_UNQUOTE(JSON_EXTRACT(detail,'$.to[0]')),'') FROM memories WHERE body=?`, body).Scan(&about, &to); err != nil {
		t.Fatal(err)
	}
	return about, to
}

// One apply merges three names with one replay pass; each merge has its own
// name_merges row and journal, and they undo alone in any order.
func TestNamesDedupMultiMergeUnmergeAnyOrder(t *testing.T) {
	db := testDB(t)
	chat := "chat:dedup-multi"
	ids, scope := dedupMultiFixture(t, db, chat)
	p, err := db.PreviewDedupNames(chat, scope, true)
	if err != nil || len(p.ExactGroups) != 1 || p.ExactGroups[0].Keep.ID != ids[0] || len(p.ExactGroups[0].Merges) != 3 {
		t.Fatalf("plan: %+v %v", p, err)
	}
	names, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.ApplyDedupNames(chat, names, p.PlanToken)
	if err != nil || res.MergedCount != 3 || len(res.MergeIDs) != 3 {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if count(t, db, "name_merges") != 3 {
		t.Fatal("name_merges rows", count(t, db, "name_merges"))
	}
	// each rewritten slot is journaled under the merge of its own origin
	for i, op := range res.MergeIDs {
		var wrong int
		if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_ref_changes WHERE merge_id=? AND origin_ref<>?`, op, ids[i+1]).Scan(&wrong); err != nil || wrong != 0 {
			t.Fatal("journal attribution", op, wrong, err)
		}
	}
	for _, body := range []string{"b2", "b3", "b4"} {
		if about, _ := dedupRefs(t, db, body); about != ids[0] {
			t.Fatal("not merged", body, about)
		}
	}
	if _, to := dedupRefs(t, db, "b4"); to != ids[0] {
		t.Fatal("list slot not merged", to)
	}
	// undo the middle merge first: only Bob 3 comes back
	if _, err = db.UnmergeNames(chat, res.MergeIDs[1]); err != nil {
		t.Fatal(err)
	}
	if a2, _ := dedupRefs(t, db, "b2"); a2 != ids[0] {
		t.Fatal("other merge undone", a2)
	}
	if a3, _ := dedupRefs(t, db, "b3"); a3 != ids[2] {
		t.Fatal("middle merge not undone", a3)
	}
	// then the last, then the first
	if _, err = db.UnmergeNames(chat, res.MergeIDs[2]); err != nil {
		t.Fatal(err)
	}
	if a4, to := dedupRefs(t, db, "b4"); a4 != ids[3] || to != ids[0] {
		t.Fatal("last merge undo", a4, to)
	}
	if _, err = db.UnmergeNames(chat, res.MergeIDs[0]); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{"b2": ids[1], "b3": ids[2], "b4": ids[3]} {
		if about, _ := dedupRefs(t, db, body); about != want {
			t.Fatal("not restored", body, about, want)
		}
	}
	if _, to := dedupRefs(t, db, "b4"); to != ids[1] {
		t.Fatal("list slot not restored", to)
	}
	var aliases int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE how='user_alias'`).Scan(&aliases); err != nil || aliases != 0 {
		t.Fatal("user_alias edges left", aliases, err)
	}
}

// A merge failing in the middle of the batch commits nothing.
func TestNamesDedupMidBatchFailureRollsBack(t *testing.T) {
	db := testDB(t)
	chat := "chat:dedup-rollback"
	ids, scope := dedupMultiFixture(t, db, chat)
	p, err := db.PreviewDedupNames(chat, scope, false)
	if err != nil {
		t.Fatal(err)
	}
	names, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.sql.Exec(`CREATE TRIGGER dedup_fail BEFORE INSERT ON name_merges FOR EACH ROW BEGIN IF NEW.merge_ref='` + ids[2] + `' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='synthetic'; END IF; END`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ApplyDedupNames(chat, names, p.PlanToken); err == nil {
		t.Fatal("failing merge reported success")
	}
	for _, table := range []string{"name_merges", "name_ref_changes"} {
		if n := count(t, db, table); n != 0 {
			t.Fatal("partial commit", table, n)
		}
	}
	var aliases int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM name_relations WHERE how='user_alias'`).Scan(&aliases); err != nil || aliases != 0 {
		t.Fatal("user_alias edges committed", aliases, err)
	}
	if about, _ := dedupRefs(t, db, "b2"); about != ids[1] {
		t.Fatal("reference rewritten", about)
	}
	if _, err = db.sql.Exec(`DROP TRIGGER dedup_fail`); err != nil {
		t.Fatal(err)
	}
	// the same plan still applies once the failure is gone
	if res, err := db.ApplyDedupNames(chat, names, p.PlanToken); err != nil || res.MergedCount != 3 {
		t.Fatal(res, err)
	}
}

// A child branch that refers to a merged parent name is reindexed too.
func TestNamesDedupApplyReindexesChildBranch(t *testing.T) {
	db := testDB(t)
	chat := "chat:dedup-parent"
	ids, scope := dedupFixture(t, db, chat)
	parent, found, err := db.LoadSession(chat)
	if err != nil || !found {
		t.Fatal("parent", found, err)
	}
	var copied lifecycle.Turn
	b, _ := json.Marshal(parent.ActiveTurns()[0])
	if err := json.Unmarshal(b, &copied); err != nil {
		t.Fatal(err)
	}
	own := detailFixtureTurn(5, "child own")
	child := lifecycle.Restore("chat:dedup-child", []*lifecycle.Turn{&copied, own}, nil)
	child.BranchOf = [2]string{parent.Key, copied.Responses[len(copied.Responses)-1].Key}
	frozen, _ := json.Marshal(memory.SourceOf(parent.Key, parent.ActiveTurns()[0]))
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{copied.ID: {Own: memory.WholeSourceOf(child.Key, &copied).Key(), Source: string(frozen)}})
	detailSaveSession(t, db, child)
	_, it := detailSave(t, db, memory.SourceOf(child.Key, own), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":%q,"body":"child refers to the merged name"}]}`, strings.ToLower(ids["n1"])))
	if about := it.Memories[0].About; about != ids["n1"] {
		t.Fatal("child did not resolve the inherited name", about, ids["n1"])
	}
	names, err := db.ChatNames(chat, scope)
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.PreviewDedupNames(chat, scope, true)
	if err != nil {
		t.Fatal(err)
	}
	if other := p.Summary.OtherSessions; other.Count == nil || *other.Count != 1 {
		t.Fatalf("preview other sessions: %+v", other)
	}
	res, err := db.ApplyDedupNames(chat, names, p.PlanToken)
	if err != nil {
		t.Fatal(err)
	}
	if res.ReindexedSessions != 2 || strings.Join(res.Sessions, ",") != "chat:dedup-child,chat:dedup-parent" {
		t.Fatalf("affected sessions: %+v", res)
	}
	var about string
	if err := db.sql.QueryRow(`SELECT JSON_UNQUOTE(JSON_EXTRACT(detail,'$.about')) FROM memories WHERE session_key=?`, child.Key).Scan(&about); err != nil || about != ids["n2"] {
		t.Fatal("child reference not merged", about, err)
	}
}

// Astra F1: a user_alias edge is followed only into the generating job's
// strictly earlier scope. T1 makes Bob (N1), T3 makes Robert (N3), the user
// merges N1 -> N3, then a retried T2 declares Bob: T2 still issues N1, and the
// merge is materialized afterwards with origin N1 so unmerge restores it.
func TestNamesDedupRetryKeepsEarlierAliasOrigin(t *testing.T) {
	db := testDB(t)
	s := fix16Session(t, db, "chat:dedup-f1")
	j1, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[0]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"Bob spoke"}]}`)
	n1 := dedupIssued(t, db, j1.ID, 0)
	j3, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[2]), `{"entities":[{"id":"n1","name":"Robert","type":"person","q":"Robert entered"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Robert entered"}]}`)
	n3 := dedupIssued(t, db, j3.ID, 0)
	if _, err := db.MergeNames(s.Key, n3, n1); err != nil {
		t.Fatal(err)
	}
	var mergeID int64
	if err := db.sql.QueryRow(`SELECT id FROM name_merges WHERE keep_ref=? AND merge_ref=?`, n3, n1).Scan(&mergeID); err != nil {
		t.Fatal(err)
	}
	before := count(t, db, "names")
	j2, _ := detailSave(t, db, memory.SourceOf(s.Key, s.ActiveTurns()[1]), `{"entities":[{"id":"n1","name":"Bob","type":"person","q":"Bob arrived"}],"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Bob arrived"}]}`)

	// 1. causal issuance: T2 issues the earlier N1; its slot is materialized
	// to the keeper N3 with origin N1 journaled
	if got := dedupIssued(t, db, j2.ID, 0); got != n1 {
		t.Fatal("retried turn issued a later keeper instead of its earlier name", got, n1, n3)
	}
	if count(t, db, "names") != before {
		t.Fatal("new name row for a reused name", count(t, db, "names"), before)
	}
	if about, _ := dedupRefs(t, db, "Bob arrived"); about != n3 {
		t.Fatal("T2 memory not materialized to the keeper", about, n3)
	}
	var origin, after string
	if err := db.sql.QueryRow(`SELECT c.origin_ref,c.after_ref FROM name_ref_changes c JOIN memories m ON m.id=c.row_id WHERE c.row_table='memories' AND c.path='about' AND m.body='Bob arrived' ORDER BY c.id DESC LIMIT 1`).Scan(&origin, &after); err != nil || origin != n1 || after != n3 {
		t.Fatal("origin journal", origin, after, err)
	}
	listedBy := func(chat string, scope []memory.ScopedTurn) map[string]ListedName {
		t.Helper()
		listed, err := db.ChatNames(chat, scope)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]ListedName{}
		for _, n := range listed {
			out[n.ID] = n
		}
		return out
	}

	// 3. a branch of T1..T2 (excluding T3) resolves T2's name and memory and
	// pulls none of T3's memories
	var copies []*lifecycle.Turn
	for _, pt := range s.ActiveTurns()[:2] {
		var c lifecycle.Turn
		b, _ := json.Marshal(pt)
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		copies = append(copies, &c)
	}
	child := lifecycle.Restore("chat:dedup-f1-child", copies, nil)
	last := copies[1]
	child.BranchOf = [2]string{s.Key, last.Responses[len(last.Responses)-1].Key}
	recorded := map[int]lifecycle.Copy{}
	for i, c := range copies {
		frozen, _ := json.Marshal(memory.SourceOf(s.Key, s.ActiveTurns()[i]))
		recorded[c.ID] = lifecycle.Copy{Own: memory.WholeSourceOf(child.Key, c).Key(), Source: string(frozen)}
	}
	child.RecordCopies(child.BranchOf, recorded)
	detailSaveSession(t, db, child)
	branch := listedBy(child.Key, memory.ScopeOf(child))
	if k, ok := branch[n3]; !ok || k.Memories != 1 || len(k.AliasIDs) != 1 || k.AliasIDs[0] != n1 {
		t.Fatalf("branch T1..T2: %+v", branch)
	}

	// 2. turning T3 off keeps T2's memory and its hydrated keeper (no orphan)
	turns := s.ActiveTurns()
	turns[2].Off = true
	detailSaveSession(t, db, s)
	off := listedBy(s.Key, memory.Own(s))
	if k, ok := off[n3]; !ok || k.Memories != 1 || len(k.AliasIDs) != 1 || k.AliasIDs[0] != n1 {
		t.Fatalf("T3 off: %+v", off)
	}
	if about, _ := dedupRefs(t, db, "Bob arrived"); about != n3 {
		t.Fatal("T3 off rewrote T2 memory", about)
	}
	turns[2].Off = false
	detailSaveSession(t, db, s)

	// 4. unmerging N1 -> N3 restores T2's memory to N1 and both names list
	if _, err := db.UnmergeNames(s.Key, mergeID); err != nil {
		t.Fatal(err)
	}
	if about, _ := dedupRefs(t, db, "Bob arrived"); about != n1 {
		t.Fatal("unmerge left T2 memory on the keeper", about, n1)
	}
	if about, _ := dedupRefs(t, db, "Robert entered"); about != n3 {
		t.Fatal("T3 memory moved", about)
	}
	all := listedBy(s.Key, memory.Own(s))
	if b, r := all[n1], all[n3]; b.Name != "Bob" || b.Memories != 1 || r.Name != "Robert" || r.Memories != 1 || len(r.AliasIDs) != 0 {
		t.Fatalf("after unmerge: %+v", all)
	}
}
