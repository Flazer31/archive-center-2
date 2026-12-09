package store

import (
	"context"
	"testing"
)

func rawIndexCount(t *testing.T, db *DB) int {
	t.Helper()
	var n int
	if e := db.sql.QueryRow(`SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='raw_observations' AND index_name IN ('by_chat_received','by_chat2_received','by_bare_hook')`).Scan(&n); e != nil {
		t.Fatal(e)
	}
	return n
}

// An older raw_observations table without the 1.6 indexes opens without
// them (Open does not build them before the backend is ready); the
// background step builds all three and is a no-op when repeated.
func TestRawObservationIndexesBuiltAfterOpen(t *testing.T) {
	db, base := legacyRaw15(t, 200)
	opened, e := Open(base + "?parseTime=true")
	if e != nil {
		t.Fatal(e)
	}
	defer opened.Close()
	if n := rawIndexCount(t, db); n != 0 {
		t.Fatal("Open built raw observation indexes", n)
	}
	before := rawChecksum(t, db)
	for i := 0; i < 2; i++ {
		if e := opened.EnsureRawObservationIndexes(context.Background()); e != nil {
			t.Fatal(i, e)
		}
		if n := rawIndexCount(t, db); n != 3 {
			t.Fatal("indexes after build", i, n)
		}
	}
	if after := rawChecksum(t, db); after != before {
		t.Fatal("raw observations changed", before, after)
	}
	// with one missing, only that one is built again
	if _, e := db.sql.Exec(`ALTER TABLE raw_observations DROP INDEX by_bare_hook`); e != nil {
		t.Fatal(e)
	}
	if e := opened.EnsureRawObservationIndexes(context.Background()); e != nil || rawIndexCount(t, db) != 3 {
		t.Fatal("missing index not rebuilt", e)
	}
	// a cancelled context does not build
	if _, e := db.sql.Exec(`ALTER TABLE raw_observations DROP INDEX by_bare_hook`); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e := opened.EnsureRawObservationIndexes(ctx); e == nil {
		t.Fatal("cancelled build reported success")
	}
}
