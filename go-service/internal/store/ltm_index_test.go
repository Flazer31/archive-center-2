package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

const ltmSceneFixture = `{
 "scenes":[{"id":"s1","change":"open","q":"Market opens"},{"id":"s2","change":"open","q":"Private cellar"},{"ref":"s1","change":"open","q":"Market returns"}],
 "memories":[{"id":"m1","kind":"event","scene":"s1","q":"Market opens","body":"The market opens."},
             {"id":"m2","kind":"fact","scene":"s2","q":"Private cellar","body":"A private cache.","hide_from":["visitor"]},
             {"id":"m3","kind":"event","scene":"s1","q":"Market returns","body":"Back at the market."}]
}`

func TestLTMIndexPublicNonInterference(t *testing.T) {
	p := indexedScope{jobs: []int64{1, 2}, turn: map[int64]int{1: 1, 2: 2}}
	marks := map[int64][]indexedSceneMark{1: {
		{id: 1, job: 1, ref: "S1", change: "open", quote: "market"},
		{id: 2, job: 1, ref: "S2", change: "open", quote: "cellar"},
		{id: 3, job: 1, ref: "S1", change: "open", quote: "return"},
	}}
	k := memory.Known{
		Memories: []memory.KnownMemory{
			{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "event", Scene: "S1", Q: "market"}},
			{ID: "M2", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "fact", Scene: "S2", Q: "cellar"}},
			{ID: "M3", Job: 2, Turn: 2, Memory: memory.Memory{Kind: "fact", Scene: "S1"}},
			{ID: "M4", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "event", Scene: "S1", Q: "return"}},
		},
		Awareness: []memory.KnownAwareness{{Target: "M2", Kind: "hide_from", Turn: 1, Knows: memory.Knows{Who: "visitor"}}},
	}
	before := projectScenes(p, marks, k)
	if len(before) != 3 || before[0].EndTurn != 1 || before[1].EndTurn != 2 || before[2].Visibility != "secret" {
		t.Fatalf("same-turn resume and private switch = %+v", before)
	}
	k.Memories[1].Scene, k.Memories[1].Q, k.Memories[1].Body = "S54", "a different private quote", "a new secret"
	marks[1][1].ref, marks[1][1].quote = k.Memories[1].Scene, k.Memories[1].Q
	after := projectScenes(p, marks, k)
	if !reflect.DeepEqual(before[:2], after[:2]) || reflect.DeepEqual(before[2], after[2]) {
		t.Fatalf("private change altered public projection: before %+v after %+v", before, after)
	}
	// A secret mark between duplicate public marks cannot make them count twice.
	marks[1][2].quote = "market"
	withSecret := projectScenes(p, marks, k)
	marks[1] = []indexedSceneMark{marks[1][0], marks[1][2]}
	withoutSecret := projectScenes(p, marks, k)
	if len(withSecret) != 2 || len(withoutSecret) != 1 || !reflect.DeepEqual(withSecret[0], withoutSecret[0]) {
		t.Fatalf("secret interleaving split a public segment: %+v vs %+v", withSecret, withoutSecret)
	}
}

func TestLTMIndexProtectedActorDoesNotCreatePublicSegment(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:scene-protected-actor", "public market", "a balance update")
	u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Mina"},{"id":"n2","name":"Ari"},{"id":"n3","name":"Bea"},
		{"id":"n4","name":"Cali"},{"id":"n5","name":"Dani"},{"id":"n6","name":"Eli"},{"id":"n7","name":"Fay"},{"id":"n8","name":"Gia"},
		{"id":"n9","name":"Raven","type":"person","hide_from":["visitor"]}],
		"scenes":[{"id":"s1","change":"open","q":"[2028-03-08]"}],
		"memories":[{"id":"m1","kind":"event","scene":"s1","q":"[2028-03-08]","body":"The market opens."}]}`)
	read := func(lane string) []SceneSegment {
		t.Helper()
		segs, err := db.LTMReader(s.Key, lane).LoadSceneSegments(t.Context(), memory.ScopeOf(s))
		if err != nil {
			t.Fatal(err)
		}
		return segs
	}
	before := read("public")
	job, items := u2Save(t, db, s, 1, `{"scenes":[{"id":"s1","change":"open","q":"[2028-03-09]"}],
		"memories":[{"id":"m1","kind":"event","scene":"s1","q":"[2028-03-09]","body":"The balance changed.",
		"roles":{"actor":["N9"]},"effects":[{"about":"N1","slot":"balance","value":"90"}]}]}`)
	if len(before) != 1 || !slices.Equal(read("public"), before) {
		t.Fatalf("protected actor changed the public segment: before %+v, after %+v", before, read("public"))
	}
	private := read("secret")
	if len(private) != 1 || private[0].TitleMemoryID != items.Memories[0].ID || private[0].StartJob != job.ID || private[0].DateFrom != "2028-03-09" {
		t.Fatalf("fixture did not project the protected date and title: %+v", private)
	}
	var leaked int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM scene_index WHERE session_key=? AND visibility='public'
		AND (start_job=? OR end_job=? OR title_memory_id=? OR date_from='2028-03-09' OR date_to='2028-03-09')`,
		s.Key, job.ID, job.ID, items.Memories[0].ID).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("protected boundary, title or date in public scene_index: %d (%v)", leaked, err)
	}
}

func TestProtectedSceneIndexRevisionChangesWithRelationQuote(t *testing.T) {
	db := testDB(t)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const session = "chat:scene-relation-quote"
	if _, err := tx.Exec(`INSERT INTO name_relations(session_key,job_id,name_ref,same_as,how,q) VALUES (?,1,'N1','N2','alias','Original quote')`, session); err != nil {
		t.Fatal(err)
	}
	revision := func() string {
		t.Helper()
		rev, err := ltmCanonicalRevision(t.Context(), tx, session, indexedScope{})
		if err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := revision()
	if _, err := tx.Exec(`UPDATE name_relations SET q='Quote mentions Raven' WHERE session_key=?`, session); err != nil {
		t.Fatal(err)
	}
	if after := revision(); after == before {
		t.Fatalf("changing only the relation quote reused canonical revision %s", before)
	}
}

func TestSaveSceneMarksWithoutRevisionParent(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:scene-no-parent", "market")
	job, _ := u2Save(t, db, s, 0, `{"scenes":[{"id":"s1","change":"open","q":"old wording"}]}`)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := saveSceneMarks(tx, job, []memory.Scene{{Ref: "S1", Change: "open", Q: "new wording"}}, &resolver{}); err != nil {
		t.Fatal(err)
	}
	var marks, current int
	if err := tx.QueryRow(`SELECT COUNT(*), SUM(job_id=? AND q='new wording') FROM scene_marks WHERE session_key=?`, job.ID, s.Key).Scan(&marks, &current); err != nil || marks != 1 || current != 1 {
		t.Fatalf("scene marks %d, current replacement %d (%v)", marks, current, err)
	}
}

func TestLTMIndexRollbackDriftAndLifecycle(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	source := u2Session(t, db, "chat:ltm-source", "one")
	dest := u2Session(t, db, "chat:ltm-destination", "one")
	job, _ := u2Save(t, db, source, 0, ltmSceneFixture)
	scope := memory.ScopeOf(source)
	reader := db.LTMReader(source.Key, "public")
	read := func() []SceneSegment {
		t.Helper()
		got, err := reader.LoadSceneSegments(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	rev, err := db.BodySettingsRevisionMark(ctx, source.Key, scope)
	if err != nil {
		t.Fatal(err)
	}
	before := read()
	if len(before) != 2 || before[0].StartJob != job.ID || before[0].TopicKey != before[1].TopicKey || before[0].TitleMemoryID == "" {
		t.Fatalf("public scene rows: %+v", before)
	}
	ids, err := reader.FindCandidateMemoryIDs(ctx, scope, CandidateMemoryQuery{TopicKeys: []string{before[0].TopicKey}})
	if err != nil || !slices.Equal(ids, []string{before[0].TitleMemoryID, before[1].TitleMemoryID}) {
		t.Fatalf("scene topic candidates %v (%v)", ids, err)
	}
	if got, err := db.BodySettingsRevisionMark(ctx, source.Key, scope); err != nil || got != rev {
		t.Fatalf("body revision %q, want %q (%v)", got, rev, err)
	}
	publicRows := func() []string {
		t.Helper()
		var values []string
		err := db.each(`SELECT JSON_ARRAY(session_key,visibility,segment_id,start_job,end_job,start_turn,end_turn,date_from,date_to,topic_key,title_memory_id,source_rev,updated_at)
			FROM scene_index WHERE session_key=? AND visibility='public' ORDER BY segment_id`, []any{source.Key}, func(row *sql.Rows) error {
			var value string
			if err := row.Scan(&value); err != nil {
				return err
			}
			values = append(values, value)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	public := publicRows()
	if _, err := db.sql.Exec(`UPDATE memories SET body='Different secret',detail=JSON_SET(detail,'$.body','Different secret') WHERE job_id=? AND q='Private cellar'`, job.ID); err != nil {
		t.Fatal(err)
	}
	read()
	if got := publicRows(); !slices.Equal(got, public) {
		t.Fatalf("secret edit changed public bytes: %v -> %v", public, got)
	}
	if _, err := db.ChatOperation("copy", source.Key, dest.Key, false); err != nil {
		t.Fatal(err)
	}
	copied, err := db.LTMReader(dest.Key, "").LoadSceneSegments(ctx, memory.ScopeOf(dest))
	if err != nil || len(copied) != len(before) || copied[0].TitleMemoryID == before[0].TitleMemoryID || copied[0].StartJob == job.ID {
		t.Fatalf("copied projection: %+v %v", copied, err)
	}
	// Simulate 2.2 changing a canonical row without calling any 2.3 hook.
	if _, err := db.sql.Exec(`UPDATE scene_marks SET q='new unsupported private quote' WHERE job_id=? AND id=(SELECT MIN(id) FROM scene_marks WHERE job_id=?)`, job.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	after := read()
	if len(after) != 1 {
		t.Fatalf("drift not rebuilt: %+v", after)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := RebuildSceneIndex(ctx, tx, source.Key); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := read(); !slices.Equal(got, after) {
		t.Fatalf("lazy and full rebuild differ: %+v != %+v", got, after)
	}
	if err := db.RemakeGeneration(turnSource(source, 0)); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("retired job left ghost segments: %+v", got)
	}
	u2Save(t, db, source, 0, ltmSceneFixture)
	current := read()
	if len(current) != 2 || current[0].StartJob == job.ID {
		t.Fatalf("remake projection: %+v", current)
	}
	if err := db.DeleteMemory(source.Key, current[0].TitleMemoryID); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 || got[0].TitleMemoryID == current[0].TitleMemoryID {
		t.Fatalf("deleted title remained evidence: %+v", got)
	}
	// A 2.2 reset removes canonical owners without touching the new tables.
	if _, err := db.sql.Exec(`DELETE FROM gen_jobs WHERE session_key=?`, source.Key); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("rollback reset left stale projection: %+v", got)
	}
	if _, err := db.ChatOperation("delete", dest.Key, "", false); err != nil {
		t.Fatal(err)
	}
	for _, name := range ltmTables {
		var n int
		if err := db.sql.QueryRow("SELECT COUNT(*) FROM "+name+" WHERE session_key=?", dest.Key).Scan(&n); err != nil || n != 0 {
			t.Fatalf("delete left %s rows: %d (%v)", name, n, err)
		}
	}
	if err := db.ResetData(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range ltmTables {
		if n := count(t, db, name); n != 0 {
			t.Fatalf("reset left %s rows: %d", name, n)
		}
	}
}

func TestLTMIndexBranchWatermarkAndLateAnswer(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	parent := u2Session(t, db, "chat:ltm-parent", "copied", "later parent only")
	branch := u2Session(t, db, "chat:ltm-branch", "copied")
	_, _ = u2Save(t, db, parent, 0, ltmSceneFixture)
	src := turnSource(parent, 0)
	raw, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	branch.BranchOf = [2]string{parent.Key, src.Responses[0].Key}
	branch.RecordCopies(branch.BranchOf, map[int]lifecycle.Copy{turnSource(branch, 0).Turn: {
		Own: turnSource(branch, 0).Key(), Source: string(raw),
	}})
	if err := db.SaveSession(branch, nil, nil); err != nil {
		t.Fatal(err)
	}
	r := db.LTMReader(branch.Key, "")
	scope := memory.ScopeOf(branch)
	before, err := r.LoadSceneSegments(ctx, scope)
	if err != nil || len(before) != 2 {
		t.Fatalf("branch scene projection %+v (%v)", before, err)
	}
	u2Save(t, db, parent, 1, ltmSceneFixture)
	if after, err := r.LoadSceneSegments(ctx, scope); err != nil || !slices.Equal(before, after) {
		t.Fatalf("post-branch job changed the branch: %+v (%v)", after, err)
	}
	f := scrubFixture{t: t, db: db, s: lifecycle.NewSession("chat:ltm-late")}
	f.show("Market opens. Private cellar. Market returns.")
	job, err := db.JobFor(turnSource(f.s, 0))
	if err != nil {
		t.Fatal(err)
	}
	f.show("A replacement reply.")
	if _, err := db.SaveGeneration(job, Generation{Response: ltmSceneFixture, Output: parse(t, ltmSceneFixture)}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.LTMReader(f.s.Key, "").LoadSceneSegments(ctx, memory.ScopeOf(f.s)); err != nil || len(got) != 0 {
		t.Fatalf("late answer created a ghost scene: %+v (%v)", got, err)
	}
}

func TestLTMIndexExistingV20Migration(t *testing.T) {
	db := testDB(t)
	for _, name := range ltmTables {
		if _, err := db.sql.Exec("DROP TABLE " + name); err != nil {
			t.Fatal(err)
		}
	}
	if err := MigrateToV20(context.Background(), dbDSNForTest(t), OpenOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range ltmTables {
		if n := count(t, db, name); n != 0 {
			t.Fatalf("unexpected rows in %s: %d", name, n)
		}
	}
	var version int
	if err := db.sql.QueryRow(`SELECT schema_version FROM ac2_schema_meta`).Scan(&version); err != nil || version != 20 {
		t.Fatalf("schema version %d (%v)", version, err)
	}
}
