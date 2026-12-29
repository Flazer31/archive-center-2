package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestIndexedReaderProtectionEquivalence(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	past := u2Session(t, db, "chat:indexed-past", "prior source", "irrelevant")
	_, old := u2Save(t, db, past, 0, `{
		"entities":[{"id":"n1","name":"Ari","type":"person"},{"id":"n2","name":"Bo","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"The private meeting.","hide_from":["n2"]},
		  {"id":"m2","kind":"fact","body":"amber ledger","about":"n1+n2","at":"m1","hide_from":["visitor"]},
		  {"id":"m3","kind":"fact","body":"a detail of the meeting","at":"m1"}]
	}`)
	_, unrelated := u2Save(t, db, past, 1, `{"memories":[{"id":"m1","kind":"fact","body":"Unrelated lamp."}]}`)
	branch := u2Session(t, db, "chat:indexed-reader", "prior source", "retelling", "new claim")
	src := turnSource(past, 0)
	raw, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := json.Marshal(turnSource(past, 1))
	if err := db.SetPast(branch.Key, []lifecycle.PastTurn{{From: past.Key, Source: string(other)}}); err != nil {
		t.Fatal(err)
	}
	branch, _, err = db.LoadSession(branch.Key)
	if err != nil {
		t.Fatal(err)
	}
	branch.BranchOf = [2]string{past.Key, src.Responses[0].Key}
	branch.RecordCopies(branch.BranchOf, map[int]lifecycle.Copy{turnSource(branch, 0).Turn: {Own: turnSource(branch, 0).Key(), Source: string(raw)}})
	if err := db.SaveSession(branch, nil, nil); err != nil {
		t.Fatal(err)
	}
	_, newer := u2Save(t, db, branch, 1, fmt.Sprintf(`{
		"entities":[{"id":"n1","name":"Ari Alternate","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","about":%q,"body":"replacement of amber ledger","was":%q}]
	}`, old.Names[0].ID+"+"+old.Names[1].ID, old.Memories[1].ID))
	_, tail := u2Save(t, db, branch, 2, fmt.Sprintf(`{
		"entities":[{"id":"n1","name":"Local made-name","type":"person"}],
		"memories":[{"id":"m1","kind":"view","body":"view of the replacement","about":%q,"basis":{"ref":%q}},
			{"id":"m2","kind":"fact","body":"revised amber ledger","about":%q,"was":%q}],
		"links":[{"id":"l1","from":"m1","rel":"causes","to":%q}]
	}`, old.Memories[1].ID+"+"+newer.Memories[0].ID, newer.Memories[0].ID, old.Names[0].ID+"+"+old.Names[1].ID, newer.Memories[0].ID, old.Memories[0].ID))
	scope := memory.ScopeOf(branch)
	gotInherited := false
	for _, turn := range scope {
		gotInherited = gotInherited || turn.Inherited && !turn.Past
	}
	if !gotInherited {
		t.Fatal("fixture did not create a recorded branch")
	}
	check := func() {
		t.Helper()
		full, _, err := db.knownScope(scope, true)
		if err != nil {
			t.Fatal(err)
		}
		reader := db.LTMReader(branch.Key, "public")
		seeds := []string{tail.Memories[0].ID}
		partial, err := reader.HydrateEvidenceClosure(ctx, scope, seeds)
		if err != nil {
			t.Fatal(err)
		}
		if len(partial.Known.Memories) != len(full.Memories)-1 ||
			slices.ContainsFunc(partial.Known.Memories, func(m memory.KnownMemory) bool { return m.ID == unrelated.Memories[0].ID }) {
			t.Fatalf("unrelated attached memory hydrated, or dependency missing: %+v", partial.Known.Memories)
		}
		wantBook, gotBook := NewAwarenessBook(full), NewAwarenessBook(partial.Known)
		var inherited, secretLane, unresolved bool
		for _, m := range partial.Known.Memories {
			for _, where := range []AwarenessPlacement{{}, {Pinned: true}, {OmitBasis: true}, {Completes: old.Memories[0].ID}} {
				want := wantBook.RecordProtection(m.ID, where)
				inherited = inherited || want.Inherited
				secretLane = secretLane || want.SecretLane
				unresolved = unresolved || len(want.Unresolved) != 0
				if got := gotBook.RecordProtection(m.ID, where); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s %#v protection = %+v, want %+v", m.ID, where, got, want)
				}
			}
		}
		if !inherited || !secretLane || !unresolved {
			t.Fatalf("fixture protection coverage inherited=%t secret=%t unresolved=%t", inherited, secretLane, unresolved)
		}
		ids, err := reader.FindCandidateMemoryIDs(ctx, scope, CandidateMemoryQuery{Words: memory.Words("replacement amber"), Refs: []string{newer.Memories[0].ID}})
		if err != nil || !slices.Contains(ids, seeds[0]) || slices.Contains(ids, unrelated.Memories[0].ID) {
			t.Fatalf("indexed candidates %v (%v)", ids, err)
		}
	}
	check()
	// Merge/unmerge a branch-owned alias and run the same protection check.
	if _, err := db.MergeNames(branch.Key, tail.Names[0].ID, newer.Names[0].ID); err != nil {
		t.Fatal(err)
	}
	check()
	merges, err := db.NameMerges(branch.Key)
	if err != nil || len(merges) != 1 {
		t.Fatalf("merges %v (%v)", merges, err)
	}
	if _, err := db.UnmergeNames(branch.Key, merges[0].ID); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestIndexedReaderDoesNotDecodeUnrelatedDetail(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	s := u2Session(t, db, "chat:indexed-large", "seed", "large other turn")
	_, seed := u2Save(t, db, s, 0, `{"memories":[{"id":"m1","kind":"fact","body":"unique needle"}]}`)
	job, _ := u2Save(t, db, s, 1, `{}`)
	// The disconnected job is larger than the per-chat Known cap. Its
	// deliberately malformed modern detail also makes any decoding observable.
	if _, err := db.sql.Exec(`INSERT INTO memories(session_key,job_id,kind,body,q,detail,read_words)
		VALUES (?,?,'fact','','',?,'[]')`, s.Key, job.ID, strings.Repeat("!", 5<<20)); err != nil {
		t.Fatal(err)
	}
	r := db.LTMReader(s.Key, "")
	scope := memory.ScopeOf(s)
	ids, err := r.FindCandidateMemoryIDs(ctx, scope, CandidateMemoryQuery{Words: []string{"needle"}})
	if err != nil || !slices.Equal(ids, []string{seed.Memories[0].ID}) {
		t.Fatalf("candidate IDs %v (%v)", ids, err)
	}
	closure, err := r.HydrateEvidenceClosure(ctx, scope, ids)
	if err != nil || len(closure.Known.Memories) != 1 {
		t.Fatalf("closure %d (%v)", len(closure.Known.Memories), err)
	}
	if _, _, err := db.knownScope(scope, true); err == nil {
		t.Fatal("full history unexpectedly decoded malformed fixture")
	}
}

type countingLTMQuery struct {
	querier
	calls int
}

func (q *countingLTMQuery) Query(query string, args ...any) (*sql.Rows, error) {
	q.calls++
	return q.querier.Query(query, args...)
}

func TestIndexedReaderBatchedGraphAndDeepClosure(t *testing.T) {
	db := testDB(t)
	const turns = 5001
	p := indexedScope{turn: map[int64]int{}}
	for i := 1; i <= turns; i++ {
		p.jobs = append(p.jobs, int64(i))
		p.turn[int64(i)] = i
	}
	if _, err := db.sql.Exec(`INSERT INTO memories(id,session_key,job_id,kind,body,q,detail,read_words)
		SELECT seq,'chat:scale',seq,'fact','','','{}','[]' FROM seq_1_to_5001`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO search_refs(session_key,job_id,item,field,ref)
		SELECT 'chat:scale',seq,CONCAT('M',seq),'was',CONCAT('M',seq-1) FROM seq_2_to_5001`); err != nil {
		t.Fatal(err)
	}
	dbq := &countingLTMQuery{querier: db.sql}
	g, err := evidenceIndexOn(dbq, p)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(g.closure([]int64{turns})); got != turns || dbq.calls != 10 {
		t.Fatalf("graph reads = %d, closure = %d", dbq.calls, got)
	}
}
