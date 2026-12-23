package store

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// A chat keeps its latest deliveries only; another chat's are untouched.
func TestDeliveryTracesKeepTheLatest(t *testing.T) {
	db := testDB(t)
	at := time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)
	for i := 0; i < deliveryTracesKept+2; i++ {
		sum := DeliverySummary{Input: "입력", Candidates: i}
		if _, err := db.SaveDeliveryTrace("chat:A", at.Add(time.Duration(i)*time.Second), sum, "", []TraceRow{{ID: "M1", Result: "over_ceiling"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SaveDeliveryTrace("chat:B", at, DeliverySummary{Input: "다른 채팅"}, "", nil); err != nil {
		t.Fatal(err)
	}
	got, err := db.DeliveryTraces("chat:A", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != deliveryTracesKept || got[0].Summary.Candidates != deliveryTracesKept+1 || got[len(got)-1].Summary.Candidates != 2 {
		t.Fatalf("kept %d, newest %d, oldest %d", len(got), got[0].Summary.Candidates, got[len(got)-1].Summary.Candidates)
	}
	if got[0].Trace[0].Result != "over_ceiling" {
		t.Fatalf("trace rows: %+v", got[0].Trace)
	}
	if b, err := db.DeliveryTraces("chat:B", 10); err != nil || len(b) != 1 || b[0].Trace == nil {
		t.Fatalf("other chat: %+v %v", b, err)
	}
	var orphans int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM delivery_trace_details x LEFT JOIN delivery_traces d ON d.id=x.trace_id WHERE d.id IS NULL`).Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("retention orphans: %d %v", orphans, err)
	}
}

func TestDeliveryTraceSplitMigrationAndScrub(t *testing.T) {
	db := testDB(t)
	const gone = "retired private passage"
	summary := DeliverySummary{Input: gone, IDs: []string{"M1"}, Memories: []InjectedMemory{{ListedMemory: ListedMemory{Q: "private passage"}}}}
	trace := []TraceRow{{ID: "M1", Result: "taken", Why: gone}, {ID: "M2", Result: "over_ceiling"}}
	id, err := db.SaveDeliveryTrace("chat:A", time.Now(), summary, gone+" quote: private passage", trace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveDeliveryTrace("chat:B", time.Now(), summary, gone, trace); err != nil {
		t.Fatal(err)
	}
	before, err := db.DeliveryTraces("chat:A", 1)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := db.DeliveryTraceChanges("chat:A", 1)
	if err != nil {
		t.Fatal(err)
	}
	legacyV20Fixture(t, db)
	migrated, err := Open(dbDSNForTest(t))
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	after, err := migrated.DeliveryTraces("chat:A", 1)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("migration: %+v %v", after, err)
	}
	page, err := migrated.DeliveryTraceRows("chat:A", id, 1, 1)
	if err != nil || page.RowTotal != len(trace) || !reflect.DeepEqual(page.Trace, trace[1:]) {
		t.Fatalf("page %+v %v", page, err)
	}
	if got, err := migrated.DeliveryTraceChanges("chat:A", 1); err != nil || !reflect.DeepEqual(got, changes) {
		t.Fatalf("changes %+v %v", got, err)
	}
	tx, err := migrated.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := scrubDeliveryTexts(tx, "chat:A", gone, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var sum, block, detail string
	if err := migrated.sql.QueryRow(`SELECT d.summary,x.block,x.trace FROM delivery_traces d JOIN delivery_trace_details x ON x.trace_id=d.id WHERE d.id=?`, id).Scan(&sum, &block, &detail); err != nil || strings.Contains(sum+block+detail, gone) || strings.Contains(sum+block+detail, "private passage") {
		t.Fatalf("scrub %v", err)
	}
	if b, err := migrated.DeliveryTraces("chat:B", 1); err != nil || len(b) != 1 || b[0].Block != gone || b[0].Summary.Input != gone || b[0].Trace[0].Why != gone {
		t.Fatalf("other chat changed: %+v %v", b, err)
	}
	tx, err = migrated.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := deleteChatRows(tx, "chat:A"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if count(t, migrated, "delivery_trace_details") != 1 || count(t, migrated, "delivery_traces") != 1 {
		t.Fatal("delete did not cascade to owned detail only")
	}
}
