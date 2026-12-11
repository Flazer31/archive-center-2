package store

import (
	"encoding/json"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestResurrection17Restart(t *testing.T) {
	db := testDB(t)
	s := lifecycle.Restore("chat:resurrection17", []*lifecycle.Turn{detailFixtureTurn(1, "source"), detailFixtureTurn(2, "later")}, nil)
	detailSaveSession(t, db, s)
	src := memory.SourceOf(s.Key, s.ActiveTurns()[0])
	const raw = `{"memories":[{"id":"m1","kind":"fact","body":"ORIGINAL17","q":"edit evidence"},{"id":"m2","kind":"fact","body":"DELETED17","q":"delete evidence"},{"id":"m3","kind":"fact","body":"RETIRED17"}]}`
	old, items := detailSave(t, db, src, raw)
	editedID, deletedID := items.Memories[0].ID, items.Memories[1].ID
	body := "EDITED17"
	if err := db.EditMemory(s.Key, editedID, &body, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteMemory(s.Key, deletedID); err != nil {
		t.Fatal(err)
	}
	check := func(stage string, active int64, retired bool) {
		t.Helper()
		jobs, err := db.CurrentJobs([]memory.Source{src})
		if err != nil || len(jobs) != 1 || jobs[0] != active {
			t.Fatalf("%s current jobs: %v %v", stage, jobs, err)
		}
		k, err := db.KnownOf(jobs)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range k.Memories {
			if m.ID == deletedID || m.Body == "DELETED17" || m.Body == "ORIGINAL17" || (retired && (m.Job == old.ID || m.Body == "RETIRED17")) {
				t.Fatalf("%s known leak: %+v", stage, m)
			}
			found = found || (m.ID == editedID && m.Body == body)
		}
		if !found {
			t.Fatalf("%s edited memory missing", stage)
		}
		tj, err := db.TurnJobs(s.Key)
		if err != nil || len(tj) != 1 || tj[src.Turn].State != "done" {
			t.Fatalf("%s turn jobs: %v %v", stage, tj, err)
		}
		b, _ := json.Marshal(tj)
		if strings.Contains(string(b), "DELETED17") || strings.Contains(string(b), deletedID) {
			t.Fatalf("%s deleted turn-job data: %s", stage, b)
		}
		out, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: "EDITED17 ORIGINAL17 DELETED17 RETIRED17", Payload: printsOf(turnSource(s, 1)), Chars: 10000, Secret: 10000})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(out.Block, body) != 1 || strings.Contains(out.Block, "ORIGINAL17") || strings.Contains(out.Block, "DELETED17") || (retired && strings.Contains(out.Block, "RETIRED17")) {
			t.Fatalf("%s delivery leak or missing edit: %s", stage, out.Block)
		}
		for _, id := range out.IDs {
			if id == deletedID {
				t.Fatalf("%s deleted delivery ID", stage)
			}
		}
		if retired {
			for _, tr := range out.Trace {
				if tr.ID == items.Memories[2].ID {
					t.Fatalf("%s retired candidate leak", stage)
				}
			}
		}
		t.Logf("%s: original/deleted leaks=0; edited body delivered; current job=%d", stage, active)
	}
	check("after edit/delete", old.ID, false)
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	// The model re-emits both old values using changed local IDs, but the
	// same evidence. The unbound third record stays on the retired job.
	next, _ := detailSave(t, db, src, `{"memories":[{"id":"m8","kind":"fact","body":"ORIGINAL17","q":"edit evidence"},{"id":"m9","kind":"fact","body":"DELETED17","q":"delete evidence"}]}`)
	if next.ID == old.ID {
		t.Fatal("remake reused retired job")
	}
	check("after remake", next.ID, true)
	var retiredKey string
	if err := db.sql.QueryRow(`SELECT source_key FROM gen_jobs WHERE job_id=?`, old.ID).Scan(&retiredKey); err != nil || !strings.HasPrefix(retiredKey, "remade:") {
		t.Fatalf("retirement: %q %v", retiredKey, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	db, err = Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var exists bool
	s, exists, err = db.LoadSession(s.Key)
	if err != nil || !exists {
		t.Fatalf("reload session: %v %v", exists, err)
	}
	check("after close/reopen and session reload", next.ID, true)
}
