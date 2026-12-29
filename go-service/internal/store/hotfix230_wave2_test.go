package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestDocumentNamesBatchMatchesPerJob(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	parent := u2Session(t, db, "chat:names-parent", "copied turn")
	branch := u2Session(t, db, "chat:names-branch", "copied turn", "local turn", "another local turn")
	past := u2Session(t, db, "chat:names-past", "attached turn")
	outside := u2Session(t, db, "chat:names-outside", "outside turn")

	saveName := func(s *lifecycle.Session, turn int, name string) (int64, string) {
		t.Helper()
		job, it := u2Save(t, db, s, turn, fmt.Sprintf(`{"entities":[{"id":"n1","type":"person","name":%q}]}`, name))
		return job.ID, it.Names[0].ID
	}
	parentJob, parentName := saveName(parent, 0, "Parent")
	_, pastName := saveName(past, 0, "Attached")
	outsideJob, outsideName := saveName(outside, 0, "Outside")

	source := turnSource(parent, 0)
	frozen, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	own := turnSource(branch, 0)
	branch.BranchOf = [2]string{parent.Key, source.Responses[0].Key}
	branch.RecordCopies(branch.BranchOf, map[int]lifecycle.Copy{own.Turn: {Own: own.Key(), Source: string(frozen)}})
	if err := db.SaveSession(branch, nil, nil); err != nil {
		t.Fatal(err)
	}
	attached, err := json.Marshal(turnSource(past, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPast(branch.Key, []lifecycle.PastTurn{{From: past.Key, Source: string(attached)}}); err != nil {
		t.Fatal(err)
	}
	branchJob, localName := saveName(branch, 1, "Branch")
	secondBranchJob, secondName := saveName(branch, 2, "Second branch name")
	refs := map[int64][]string{
		branchJob:       {parentName, pastName, outsideName, localName, "N999999999", "untyped"},
		secondBranchJob: {parentName, strings.ToLower(pastName), secondName, secondName},
		parentJob:       {parentName, localName, pastName},
		outsideJob:      {},
	}
	want := make(map[int64]map[string]string, len(refs))
	for job, ids := range refs {
		want[job], err = db.DocumentNames(job, ids)
		if err != nil {
			t.Fatal(err)
		}
	}
	if names := want[branchJob]; names[parentName] != "Parent" || names[pastName] != "Attached" || names[localName] != "Branch" || names[outsideName] != "" {
		t.Fatalf("fixture branch scope = %v", names)
	}
	before := largeBatch
	defer func() { largeBatch = before }()
	largeBatch = 2
	got, err := db.DocumentNamesBatchContext(ctx, refs)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("batch = %v, want %v, error %v", got, want, err)
	}
	if _, err := db.DocumentNamesBatchContext(ctx, map[int64][]string{-1: {parentName}}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing job returned %v", err)
	}
}

type vectorDDLCounter struct {
	sqlBackend
	creates int
}

func (db *vectorDDLCounter) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(q, "CREATE TABLE IF NOT EXISTS embedding_vectors_") {
		db.creates++
	}
	return db.sqlBackend.ExecContext(ctx, q, args...)
}

func TestSaveEmbeddingsSkipsRepeatedDDL(t *testing.T) {
	db := testDB(t)
	meter := &vectorDDLCounter{sqlBackend: db.sql}
	db.sql = meter
	save := func(key string, wantDDL int) {
		t.Helper()
		if err := db.SaveEmbeddings("space:hotfix-ddl", []string{TextHash(key)}, [][]float32{{1, 0}}); err != nil {
			t.Fatal(err)
		}
		if meter.creates != wantDDL {
			t.Fatalf("%s: CREATE count = %d, want %d", key, meter.creates, wantDDL)
		}
	}
	save("first", 1)
	save("second", 1)
	if err := db.ResetData(context.Background()); err != nil {
		t.Fatal(err)
	}
	save("after reset", 2)
	save("after reset, again", 2)

	hotfixExec(t, db, "DROP TABLE embedding_vectors_2")
	err := db.SaveEmbeddings("space:hotfix-ddl", []string{TextHash("table missing")}, [][]float32{{1, 0}})
	var missing *mysql.MySQLError
	if !errors.As(err, &missing) || missing.Number != 1146 {
		t.Fatalf("save after dropped dimension returned %v", err)
	}
	save("after table eviction", 3)
}

func TestJobsNeedingVectorsSkipsOnlyFullyLinkedCurrentRevision(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	s := u2Session(t, db, "chat:vector-backlog", "complete", "edited", "missing vector", "empty hash", "no memories", "wrong space")
	const space = "space:hotfix-backlog"
	const output = `{"memories":[{"id":"m1","kind":"fact","body":"First record."},{"id":"m2","kind":"fact","body":"Second record."}]}`
	jobs := make([]int64, 0, 6)
	var vectors []string
	var changed []string
	for i := range 6 {
		if i == 4 {
			job, _ := u2Save(t, db, s, i, `{"memories":[]}`)
			jobs = append(jobs, job.ID)
			continue
		}
		job, items := u2Save(t, db, s, i, output)
		jobs = append(jobs, job.ID)
		hashes := map[string]string{}
		revisions := map[string]int64{}
		for k, m := range items.Memories {
			hash := TextHash(m.ID)
			hashes[m.ID], revisions[m.ID] = hash, m.DocRevision
			if i != 2 || k != 1 {
				vectors = append(vectors, hash)
			}
		}
		linkSpace := space
		if i == 5 {
			linkSpace = "space:another"
		}
		if err := db.SetSpaceDocHashes(linkSpace, hashes, revisions); err != nil {
			t.Fatal(err)
		}
		changed = append(changed, items.Memories[1].ID)
	}
	hotfixExec(t, db, "UPDATE memories SET doc_revision=doc_revision+1 WHERE id=SUBSTRING(?,2)", changed[1])
	hotfixExec(t, db, "UPDATE memories SET doc_hash='' WHERE id=SUBSTRING(?,2)", changed[3])
	check := func(model string, want []int64) {
		t.Helper()
		got, err := db.JobsNeedingVectorsContext(ctx, model, jobs)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: jobs needing vectors = %v, want %v, error %v", model, got, want, err)
		}
	}
	check(space, jobs) // dimension is unknown
	data := make([][]float32, len(vectors))
	for i := range data {
		data[i] = []float32{1, 0}
	}
	if err := db.SaveEmbeddings(space, vectors, data); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings("legacy-backlog", vectors, data); err != nil {
		t.Fatal(err)
	}
	check(space, jobs[1:])
	check("legacy-backlog", jobs)
}

func TestDetachingPastInvalidatesOnlyScopedDocumentLinks(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const space = "space:attached-past"
	past := u2Session(t, db, "chat:past", "Named person")
	local := u2Session(t, db, "chat:attached", "Local memory")
	pastJob, pastItems := u2Save(t, db, past, 0, `{"entities":[{"id":"n1","type":"person","name":"Attached name"}],"memories":[{"kind":"fact","body":"Past record"}]}`)
	pastSrc, err := json.Marshal(turnSource(past, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPast(local.Key, []lifecycle.PastTurn{{From: past.Key, Source: string(pastSrc)}}); err != nil {
		t.Fatal(err)
	}
	localJob, localItems := u2Save(t, db, local, 0, `{"memories":[{"kind":"fact","body":"Local record"}]}`)
	jobs := []int64{localJob.ID, pastJob.ID}
	name := pastItems.Names[0].ID
	if names, err := db.DocumentNames(localJob.ID, []string{name}); err != nil || names[name] != "Attached name" {
		t.Fatalf("attached name lookup = %v, error %v", names, err)
	}
	links := map[string]string{}
	revisions := map[string]int64{}
	var hashes []string
	for _, items := range []Items{pastItems, localItems} {
		m := items.Memories[0]
		hash := TextHash(m.ID)
		links[m.ID], revisions[m.ID] = hash, m.DocRevision
		hashes = append(hashes, hash)
	}
	if err := db.SetSpaceDocHashes(space, links, revisions); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings(space, hashes, [][]float32{{1, 0}, {1, 0}}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.JobsNeedingVectorsContext(ctx, space, jobs); err != nil || len(got) != 0 {
		t.Fatalf("linked jobs needing vectors = %v, error %v", got, err)
	}
	if err := db.SetPast(local.Key, nil); err != nil {
		t.Fatal(err)
	}
	if names, err := db.DocumentNames(localJob.ID, []string{name}); err != nil || names[name] != "" {
		t.Fatalf("detached name lookup = %v, error %v", names, err)
	}
	if got, err := db.JobsNeedingVectorsContext(ctx, space, jobs); err != nil || !slices.Equal(got, []int64{localJob.ID}) {
		t.Fatalf("detached jobs needing vectors = %v, error %v", got, err)
	}
	if have, err := db.HaveEmbeddings(space, hashes); err != nil || len(have) != len(hashes) {
		t.Fatalf("cached vectors after detach = %v, error %v", have, err)
	}
}

func TestDisablingCopiedBranchTurnInvalidatesLinksAndRejectsStaleWrite(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	const space = "space:copied-turn"
	parent := u2Session(t, db, "chat:copy-parent", "Copied turn")
	branch := u2Session(t, db, "chat:copy-branch", "Copied turn", "Local turn")
	_, parentItems := u2Save(t, db, parent, 0, `{"entities":[{"id":"n1","type":"person","name":"Parent name"}]}`)
	name := parentItems.Names[0].ID
	source := turnSource(parent, 0)
	frozen, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	own := turnSource(branch, 0)
	branch.BranchOf = [2]string{parent.Key, source.Responses[0].Key}
	branch.RecordCopies(branch.BranchOf, map[int]lifecycle.Copy{own.Turn: {Own: own.Key(), Source: string(frozen)}})
	if err := db.SaveSession(branch, nil, nil); err != nil {
		t.Fatal(err)
	}
	job, items := u2Save(t, db, branch, 1, fmt.Sprintf(`{"memories":[{"kind":"fact","about":%q,"body":"Keeps the gate locked."}]}`, name))
	jobs := []int64{job.ID}
	m := items.Memories[0]
	known, err := db.KnownOf(jobs)
	if err != nil {
		t.Fatal(err)
	}
	names, err := db.DocumentNames(job.ID, memory.NameRefs(m.Memory))
	if err != nil || names[name] != "Parent name" {
		t.Fatalf("fixture document names = %v, error %v", names, err)
	}
	hash := TextHash(memory.DocText(known.Memories[0], names))
	hashes, revisions := map[string]string{m.ID: hash}, map[string]int64{m.ID: m.DocRevision}
	if err := db.SetSpaceDocHashes(space, hashes, revisions); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings(space, []string{hash}, [][]float32{{1, 0}}); err != nil {
		t.Fatal(err)
	}
	if needed, err := db.JobsNeedingVectorsContext(ctx, space, jobs); err != nil || len(needed) != 0 {
		t.Fatalf("indexed jobs needing vectors = %v, error %v", needed, err)
	}
	var notified []string
	db.OnScopeLinksInvalidated = func(key string) {
		notified = append(notified, key)
		got, err := db.ItemsOf(jobs)
		if err != nil || len(got.Memories) != 1 || got.Memories[0].DocRevision != m.DocRevision+1 {
			t.Errorf("callback did not see committed revision: %v, error %v", got.Memories, err)
		}
	}
	branch.Turns = append(branch.Turns, &lifecycle.Turn{ID: branch.Turns[len(branch.Turns)-1].ID + 1})
	if err := db.SaveSession(branch, nil, nil); err != nil {
		t.Fatal(err)
	}
	if linked, err := db.LinkedDocHashesContext(ctx, space, jobs); err != nil || !reflect.DeepEqual(linked, hashes) || len(notified) != 0 {
		t.Fatalf("local append changed links: %v, notifications %v, error %v", linked, notified, err)
	}
	// A reloaded session has the stored copy baseline even on its first save.
	branch, found, err := db.LoadSession(branch.Key)
	if err != nil || !found {
		t.Fatalf("load branch: found %v, error %v", found, err)
	}
	branch.Turn(own.Turn).Off = true
	if err := db.SaveSession(branch, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(notified, []string{branch.Key}) {
		t.Fatalf("scope invalidation notifications = %v", notified)
	}
	if names, err := db.DocumentNames(job.ID, []string{name}); err != nil || names[name] != "" {
		t.Fatalf("disabled copy still resolves parent name: %v, error %v", names, err)
	}
	assertUnlinked := func() {
		t.Helper()
		var rev int64
		var docHash string
		var links int
		err := db.sql.QueryRow(`SELECT m.doc_revision,m.doc_hash,(SELECT COUNT(*) FROM memory_embedding_links l WHERE l.memory_id=m.id)
			FROM memories m WHERE m.job_id=?`, job.ID).Scan(&rev, &docHash, &links)
		if err != nil || rev != m.DocRevision+1 || docHash != hash || links != 0 {
			t.Fatalf("after disabling copy: revision %d, hash %q, links %d, error %v", rev, docHash, links, err)
		}
	}
	assertUnlinked()
	if waiting, err := db.VectorsWaiting(space); err != nil || waiting != 1 {
		t.Fatalf("vectors waiting = %d, error %v", waiting, err)
	}
	if needed, err := db.JobsNeedingVectorsContext(ctx, space, jobs); err != nil || !slices.Equal(needed, jobs) {
		t.Fatalf("jobs needing vectors = %v, want %v, error %v", needed, jobs, err)
	}
	// Finish the stale indexer's write using the document it prepared above.
	if err := db.SetSpaceDocHashes(space, hashes, revisions); err != nil {
		t.Fatal(err)
	}
	assertUnlinked()
}
