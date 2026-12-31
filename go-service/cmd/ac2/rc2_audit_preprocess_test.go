package main

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sync/atomic"
	"testing"

	"archivecenter2/goservice/internal/store"
)

var sceneSQL = regexp.MustCompile(`(?i)\b(scene_index|ltm_projection_meta|scene_marks)\b`)

type sceneQueryMeter struct {
	driver.Connector
	count atomic.Int64
}

// Preserve the MariaDB driver's optional interfaces through database/sql.
type sceneMeterDriverConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.NamedValueChecker
	driver.Pinger
	driver.QueryerContext
	driver.SessionResetter
	driver.Validator
}

type sceneMeterConn struct {
	sceneMeterDriverConn
	meter *sceneQueryMeter
}

func (m *sceneQueryMeter) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := m.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return sceneMeterConn{conn.(sceneMeterDriverConn), m}, nil
}

func (m *sceneQueryMeter) observe(query string, err error) {
	if err != driver.ErrSkip && sceneSQL.MatchString(query) {
		m.count.Add(1)
	}
}

func (c sceneMeterConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.sceneMeterDriverConn.QueryContext(ctx, query, args)
	c.meter.observe(query, err)
	return rows, err
}

func (c sceneMeterConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.sceneMeterDriverConn.ExecContext(ctx, query, args)
	c.meter.observe(query, err)
	return result, err
}

func (c sceneMeterConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.sceneMeterDriverConn.PrepareContext(ctx, query)
	c.meter.observe(query, err)
	return stmt, err
}

func TestWave0RC3SceneDiagWithinBudgetZeroIndexSQLAndWarmColdParity(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc3-scene"
	scope, _ := injectionSeed(t, h, chat)
	injectionSave(t, h.db, scope[0].Source, `{
		"scenes":[{"id":"s1","change":"open","q":"응답 0"}],
		"memories":[{"id":"m1","kind":"event","scene":"s1","q":"응답 0","body":"Public scene starts"},
		            {"id":"m2","kind":"event","body":"Memory without a scene ID"}]}`)
	meter := &sceneQueryMeter{}
	db, err := store.OpenWithOptions(os.Getenv("AC2_TEST_MARIADB_DSN")+"ac2_test_models?parseTime=true", store.OpenOptions{
		WrapConnector: func(conn driver.Connector) driver.Connector {
			meter.Connector = conn
			return meter
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dr := r18Request()
	dr.Chars, dr.Secret = 0, 0
	dr.Snapshot = &store.DeliverySnapshot{}
	basic, err := db.Deliver(scope, dr)
	if err != nil || len(basic.IDs) != 0 {
		t.Fatalf("zero-budget basic delivery: %v (%v)", basic.IDs, err)
	}
	p := &prepDeps{mode: store.PreprocessJev, decider: &wave2Decider{name: t.Name(), err: errors.New("offline test")}}
	run := func(cap int) (store.SceneGapDiag, int64) {
		t.Helper()
		setPrepRestCaps(t, cap, 1000)
		before := meter.count.Load()
		_, rec := preprocess(t.Context(), p, db, scope, dr, basic, dr.Input)
		if len(rec.Trace.WideIDs) != 2 {
			t.Fatalf("wide fixture: %+v", rec.Trace)
		}
		return *rec.Trace.SceneGap, meter.count.Load() - before
	}
	assertWithin := func(warmth string) {
		t.Helper()
		gap, queries := run(2)
		if queries != 0 || gap.PrioritizationReason != "within_read_budget" || gap.UnobservedReason != "within_read_budget" {
			t.Fatalf("%s within-budget trace: %+v, scene SQL: %d", warmth, gap, queries)
		}
		t.Logf("%s within-budget scene SQL: %d", warmth, queries)
	}
	assertWithin("cold")
	cold, coldQueries := run(1)
	warm, warmQueries := run(1)
	if coldQueries == 0 || warmQueries == 0 || !reflect.DeepEqual(warm, cold) ||
		warm.UnobservedReason != "missing_memory_scene_id" || warm.PrioritizationReason != "prioritized" ||
		warm.MemoriesMissingScene != 1 || len(warm.PrioritizedScenes) != 1 {
		t.Fatalf("overflow mismatch: cold (%d queries) %+v, warm (%d queries) %+v", coldQueries, cold, warmQueries, warm)
	}
	t.Logf("cold and warm overflow: %s", warm.UnobservedReason)
	assertWithin("warm")
}

func TestWave0RC2PreprocessSceneReadsOnlyOnOverflow(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc2-scene"
	scope, _ := injectionSeed(t, h, chat)
	injectionSave(t, h.db, scope[0].Source, `{
		"scenes":[{"id":"s1","change":"open","q":"응답 0"}],
		"memories":[
			{"id":"m1","kind":"event","scene":"s1","q":"응답 0","body":"Secret scene starts","hide_from":["Visitor"]},
			{"id":"m2","kind":"event","body":"Public outside scene"}]}`)
	conn := rc2AuditSQL(t)
	if _, err := conn.Exec("DELETE FROM ltm_projection_meta WHERE session_key=?", "chat:"+chat); err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		var n int
		if err := conn.QueryRow("SELECT COUNT(*) FROM ltm_projection_meta WHERE session_key=?", "chat:"+chat).Scan(&n); err != nil || n != want {
			t.Fatalf("scene index entries: got %d (%v), want %d", n, err, want)
		}
	}
	dr := r18Request()
	dr.Chars, dr.Secret = 0, 0
	dr.Snapshot = &store.DeliverySnapshot{}
	basic, err := h.db.Deliver(scope, dr)
	if err != nil {
		t.Fatal(err)
	}
	p := &prepDeps{mode: store.PreprocessJev, decider: &wave2Decider{name: t.Name(), err: errors.New("offline test")}}
	setPrepRestCaps(t, 2, 1000)
	_, rec := preprocess(t.Context(), p, h.db, scope, dr, basic, dr.Input)
	if len(rec.Trace.WideIDs) != 2 || rec.Trace.SceneGap.PrioritizationReason != "within_read_budget" ||
		rec.Trace.SceneGap.UnobservedReason != "within_read_budget" || rec.Trace.SceneGap.SecretOnlyScenes != 0 {
		t.Fatalf("in-budget fixture and observation: %+v %+v", rec.Trace, rec.Trace.SceneGap)
	}
	count(0)
	setPrepRestCaps(t, 1, 1000)
	_, rec = preprocess(t.Context(), p, h.db, scope, dr, basic, dr.Input)
	gap := rec.Trace.SceneGap
	if gap.SegmentsCount != 1 || gap.SecretOnlyScenes != 1 || gap.MarksCount != 1 ||
		gap.UnobservedReason != "missing_memory_scene_id" || gap.PrioritizationReason != "no_public_segments" ||
		len(gap.PrioritizedScenes) != 0 || dr.Snapshot.Reads() != 1 {
		t.Fatalf("overflow should report canonical coverage without another delivery read: %+v, delivery reads %d", gap, dr.Snapshot.Reads())
	}
	count(1)
}

func TestWave0RC2ScenePrioritizationCapsOnlyDiagnosticIDs(t *testing.T) {
	var wide store.Delivery
	var order, want []int
	for i := range 80 {
		id := fmt.Sprintf("M%d", i)
		wide.IDs = append(wide.IDs, id)
		wide.Trace = append(wide.Trace, store.TraceRow{ID: id, Turn: 1 + i%2})
		order = append(order, i)
	}
	for _, parity := range []int{1, 0} {
		for i := parity; i < len(order); i += 2 {
			want = append(want, i)
		}
	}
	rec := &store.SceneGapDiag{}
	got := prioritizePrepScenes(wide, order, []store.SceneSegment{{StartTurn: 2, EndTurn: 2}}, rec)
	if !slices.Equal(got, want) || len(rec.PrioritizedIDs) != 32 {
		t.Fatalf("diagnostic cap changed sort order: %v %+v", got, rec)
	}
	for i, id := range rec.PrioritizedIDs {
		if id != wide.IDs[want[i]] {
			t.Fatalf("sample %d = %s, want %s", i, id, wide.IDs[want[i]])
		}
	}
}
