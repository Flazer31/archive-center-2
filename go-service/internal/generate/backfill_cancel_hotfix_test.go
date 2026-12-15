package generate

import (
	"context"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
)

// cancellingModel cancels the chat's backfill during its first call.
type cancellingModel struct {
	fakeModel
	once   sync.Once
	cancel func()
}

func (c *cancellingModel) Chat(ctx context.Context, prompt string) (provider.Result, error) {
	c.once.Do(c.cancel)
	return c.fakeModel.Chat(ctx, prompt)
}

// A backfill cancelled while its run goes on stops before the next turn:
// the turn being made finishes, no later granted turn is called.
func TestBackfillCancelStopsRunningChat(t *testing.T) {
	db := testDB(t)
	s := history(t, db)
	m := &cancellingModel{}
	m.cancel = func() {
		if _, err := db.UngrantAll(s.Key); err != nil {
			t.Error(err)
		}
	}
	w := NewWorker(db, m, "fake", time.Minute)
	if asked, err := w.Backfill(s.Key, memory.Own(s), 3, false); err != nil || len(asked) != 3 {
		t.Fatalf("asked %v %v", asked, err)
	}
	run(w, s)
	got := bodies(t, db, s)
	if m.calls() != 1 || len(got[1]) != 1 || len(got[2]) != 0 || len(got[3]) != 0 {
		t.Fatalf("after cancel: made %v, calls %d", got, m.calls())
	}
	if g, _ := db.Grants(s.Key); len(g) != 0 {
		t.Fatalf("grants left %v", g)
	}
}
