package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// wave2Decider answers in process: every line holding one of the given texts
// is unrelated, the rest related. before runs once, ahead of the first answer.
type wave2Decider struct {
	name      string
	unrelated []string
	before    func()
	err       error
	once      sync.Once
}

func (d *wave2Decider) Model() string                        { return d.name }
func (d *wave2Decider) Connection() (string, string, string) { return "fixture", "local", d.name }
func (d *wave2Decider) Ask(_ context.Context, _ string, questions []provider.Question) (provider.Answers, error) {
	d.once.Do(func() {
		if d.before != nil {
			d.before()
		}
	})
	if d.err != nil {
		return provider.Answers{}, d.err
	}
	answer := provider.Answers{Yes: map[string]float64{}, Calls: 1}
	for _, q := range questions {
		answer.Yes[q.ID] = .1
		if slices.ContainsFunc(d.unrelated, func(s string) bool { return strings.Contains(q.Text, s) }) {
			answer.Yes[q.ID] = .9
		}
	}
	return answer, nil
}

func wave2Memories(count int) string {
	var ms []string
	for i := range count {
		ms = append(ms, fmt.Sprintf(`{"id":"m%d","kind":"fact","about":"n1","slot":"s%d","mode":"상태","body":"리나의 기록 %03d"}`, i+1, i+1, i))
	}
	return `{"entities":[{"id":"n1","name":"리나"},{"id":"n2","name":"도윤"}],"memories":[` + strings.Join(ms, ",") + `]}`
}

// The basic delivery, the wide list and the chosen sets of one request read
// the memory once, and what is sent is what separate reads give.
func TestWave2PreprocessReadsMemoryOnce(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "W2")
	injectionSave(t, h.db, scope[0].Source, wave2Memories(12))
	dr := r18Request()
	wide, err := h.db.Deliver(scope, dr)
	if err != nil || len(wide.IDs) != 12 {
		t.Fatalf("fixture: %v %v", wide.IDs, err)
	}
	dr.Chars = 0
	for _, id := range wide.IDs[:4] {
		dr.Chars += r18Size(wide, id)
	}
	snap := &store.DeliverySnapshot{}
	dr.Snapshot = snap
	basic, err := h.db.Deliver(scope, dr)
	if err != nil || len(basic.IDs) == 0 || len(basic.IDs) == len(wide.IDs) {
		t.Fatalf("basic fixture: %v %v", basic.IDs, err)
	}
	_, number, _ := strings.Cut(basic.WholeLine(0), "리나의 기록 ")
	if len(number) < 3 {
		t.Fatalf("line of %s: %q", basic.IDs[0], basic.WholeLine(0))
	}
	drop := "리나의 기록 " + number[:3]
	run := func(dr store.DeliveryRequest) store.Delivery {
		t.Helper()
		p := &prepDeps{mode: store.PreprocessJev, decider: &wave2Decider{name: t.Name(), unrelated: []string{drop}}}
		d, rec := preprocess(context.Background(), p, h.db, scope, dr, basic, dr.Input)
		if rec.Ran != store.PreprocessJev || rec.Fallback != "" || rec.Removed == 0 || rec.Added == 0 {
			t.Fatalf("preprocess did not choose: %+v", rec)
		}
		return d
	}
	shared := run(dr)
	if snap.Reads() != 1 {
		t.Fatalf("the request read the memory %d times", snap.Reads())
	}
	// the same choice rendered from a read of its own
	alone := dr
	alone.Snapshot, alone.Only = nil, map[string]bool{}
	for _, id := range shared.IDs {
		alone.Only[id] = true
	}
	want, err := h.db.Deliver(scope, alone)
	if err != nil || shared.Block != want.Block || !slices.Equal(shared.IDs, want.IDs) || !slices.Equal(shared.Lines, want.Lines) || shared.Chars != want.Chars {
		t.Fatalf("shared %v %d\n%s\nseparate %v %d %v\n%s", shared.IDs, shared.Chars, shared.Block, want.IDs, want.Chars, err, want.Block)
	}
	// a caller that kept no read gets the same
	own := dr
	own.Snapshot = nil
	if d := run(own); d.Block != shared.Block || !slices.Equal(d.IDs, shared.IDs) {
		t.Fatalf("without the caller's read: %v, want %v", d.IDs, shared.IDs)
	}
}

// A record muted while the decision model was answering is not in the final
// delivery: the change ends the shared read.
func TestWave2PreprocessSeesChangeWhileAsking(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "W2M")
	ids := injectionSave(t, h.db, scope[0].Source, wave2Memories(6))
	dr := r18Request()
	snap := &store.DeliverySnapshot{}
	dr.Snapshot = snap
	basic, err := h.db.Deliver(scope, dr)
	muted := ids["memories/3"]
	if err != nil || len(basic.IDs) != 6 || !slices.Contains(basic.IDs, muted) {
		t.Fatalf("fixture: %v %v", basic.IDs, err)
	}
	dec := &wave2Decider{name: t.Name(), unrelated: []string{"리나의 기록 000"}, before: func() {
		if ok, err := h.db.SetMemoryHold("chat:W2M", muted, store.HoldMute); err != nil || !ok {
			t.Errorf("mute: %v %v", ok, err)
		}
	}}
	d, rec := preprocess(context.Background(), &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
	if rec.Ran != store.PreprocessJev || slices.Contains(d.IDs, muted) || slices.Contains(d.IDs, ids["memories/0"]) || len(d.IDs) != 4 {
		t.Fatalf("after the mute: %v (muted %s) %+v", d.IDs, muted, rec)
	}
	if snap.Reads() != 2 {
		t.Fatalf("reads: %d, want the first and one after the change", snap.Reads())
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"keep_all", nil},
		{"model_error", fmt.Errorf("decision failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ok, err := h.db.SetMemoryHold("chat:W2M", muted, ""); err != nil || !ok {
				t.Fatalf("unmute: %v %v", ok, err)
			}
			snap := &store.DeliverySnapshot{}
			dr.Snapshot = snap
			basic, err := h.db.Deliver(scope, dr)
			if err != nil || !slices.Contains(basic.IDs, muted) {
				t.Fatalf("fixture: %v %v", basic.IDs, err)
			}
			dec := &wave2Decider{name: t.Name(), err: tc.err, before: func() {
				if ok, err := h.db.SetMemoryHold("chat:W2M", muted, store.HoldMute); err != nil || !ok {
					t.Errorf("mute: %v %v", ok, err)
				}
			}}
			got, rec := preprocess(context.Background(), &prepDeps{mode: store.PreprocessJev, decider: dec}, h.db, scope, dr, basic, dr.Input)
			if slices.Contains(got.IDs, muted) || len(got.IDs) != 5 || snap.Reads() != 2 {
				t.Fatalf("stale basic: %v, reads %d, %+v", got.IDs, snap.Reads(), rec)
			}
		})
	}
}

// The handler with the backend's caches on answers as without them, before
// and after the settings and the memory change.
func TestWave2InjectWithCachesMatches(t *testing.T) {
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, "W2C")
	ids := injectionSave(t, h.db, scope[0].Source, wave2Memories(8))
	srv := observe.NewServer(store.RawSink{DB: h.db})
	srv.After = h.pipe
	both := func(name string) memAnswer {
		t.Helper()
		h.db.SetKnownCache(false)
		h.db.SetVectorCache(false)
		plain := injectionRequest(t, srv, h, "W2C")
		h.db.SetKnownCache(true)
		h.db.SetVectorCache(true)
		for _, pass := range []string{"cold", "warm"} {
			got := injectionRequest(t, srv, h, "W2C")
			if got.V["block"] != plain.V["block"] || !slices.Equal(prepIDs(got), prepIDs(plain)) {
				t.Fatalf("%s, %s cache: %v, want %v", name, pass, prepIDs(got), prepIDs(plain))
			}
		}
		return plain
	}
	if first := both("first"); len(prepIDs(first)) == 0 {
		t.Fatal("fixture: nothing delivered")
	}
	// written while the caches are on and warm
	id := ids["memories/2"]
	body := "리나의 고친 기록"
	if err := h.db.EditMemory("chat:W2C", id, &body, nil); err != nil {
		t.Fatal(err)
	}
	if block, _ := injectionRequest(t, srv, h, "W2C").V["block"].(string); !strings.Contains(block, body) || strings.Contains(block, "리나의 기록 002") {
		t.Fatalf("an edited record came from the cache:\n%s", block)
	}
	both("edited")
	mode, marker, err := h.db.MemoryPlacement()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetMemorySettings(60, 4000, mode, marker); err != nil {
		t.Fatal(err)
	}
	if small := both("smaller budget"); len(prepIDs(small)) >= 8 {
		t.Fatalf("the saved budget was not read: %v", prepIDs(small))
	}
}
