package generate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/store"
)

// C22: a stored chat attached as a chat's past is read by the chat's
// generation (its memory is in the earlier memory the model sees) and is
// never made by the chat, also a past turn that chat has not made. Both the
// notice path and the reload path (retry, resume) read it.
func TestAttachedPastIsReadNotMade(t *testing.T) {
	for _, reload := range []bool{false, true} {
		name := "notice"
		if reload {
			name = "reload"
		}
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			m := &fakeModel{}
			w := NewWorker(db, m, "fake", time.Minute)
			at := func(key string, src lifecycle.Source, rows ...lifecycle.Row) lifecycle.Snapshot {
				sn := snap(src, rows...)
				sn.SessionKey = key
				return sn
			}
			// the stored chat: its first turn made, its second not confirmed
			// (never made there)
			old := lifecycle.NewSession("chat:A")
			old.Apply(at("chat:A", lifecycle.SourceOutputEvent, row("u1", "user", "", "하나"), row("a1", "char", "g1", "옛 첫째")))
			old.Apply(at("chat:A", lifecycle.SourceBeforeRequest, row("u1", "user", "", "하나"), row("a1", "char", "g1", "옛 첫째"), row("u2", "user", "", "둘")))
			old.Apply(at("chat:A", lifecycle.SourceOutputEvent, row("u1", "user", "", "하나"), row("a1", "char", "g1", "옛 첫째"), row("u2", "user", "", "둘"), row("a2", "char", "g2", "옛 둘째")))
			run(w, old)
			if m.calls() != 1 {
				t.Fatalf("old chat made %d turns", m.calls())
			}
			// the new chat attaches it, then goes on with its own turn
			c := lifecycle.NewSession("chat:C")
			c.Past = memory.PastOf(old)
			if len(c.Past) != 2 {
				t.Fatalf("past %d turns", len(c.Past))
			}
			c.Apply(at("chat:C", lifecycle.SourceOutputEvent, row("v1", "user", "", "새"), row("b1", "char", "g9", "옛 첫째 기록을 떠올린 새 이야기")))
			goOn(c, row("v1", "user", "", "새"), row("b1", "char", "g9", "옛 첫째 기록을 떠올린 새 이야기"))
			save(w, c)
			if err := db.SetPast(c.Key, c.Past); err != nil {
				t.Fatal(err)
			}
			n := notice{turns: memory.WithPast(c)}
			if reload {
				n = notice{reload: true}
			}
			chatNow(w, c.Key, n)
			if m.calls() != 2 {
				t.Fatalf("new chat made %d turns, want only its own", m.calls()-1)
			}
			p := m.prompts[1]
			known := p[strings.LastIndex(p, "\nKNOWN:"):]
			known = known[:strings.Index(known, "\nTHIS TURN (")]
			if !strings.Contains(p, "새 이야기") || !strings.Contains(known, "옛 첫째 기록") {
				t.Fatalf("the past was not read:\n%s", known)
			}
			// what generation reads is the chat's scope: the past before its own
			got := memory.ScopeOf(c)
			if len(got) != 4 || !got[0].Past || !got[1].Past || got[2].Past || got[2].Source.Session != "chat:C" || got[0].Source.Session != "chat:A" {
				t.Fatalf("scope %+v", got)
			}
			if asked, err := w.Backfill(c.Key, memory.WithPast(c), 0, false); err != nil || len(asked) != 0 {
				t.Fatalf("backfill asked %v %v", asked, err)
			}
			if done, err := db.DoneKeys("chat:A"); err != nil || len(done) != 1 {
				t.Fatalf("the old chat's unmade turn was made by the new chat: %v %v", done, err)
			}
		})
	}
}

func attachedStorySession(t *testing.T, db *store.DB, key string, turns int) *lifecycle.Session {
	t.Helper()
	s := lifecycle.NewSession(key)
	var rows []lifecycle.Row
	for i := 1; i <= turns; i++ {
		rows = append(rows, row(fmt.Sprint("u", i), "user", "", fmt.Sprint("input ", i)), row(fmt.Sprint("a", i), "char", "", fmt.Sprint("reply ", i)))
		snapshot := snap(lifecycle.SourceOutputEvent, slices.Clone(rows)...)
		snapshot.SessionKey = key
		s.Apply(snapshot)
	}
	if err := db.SaveSession(s, s.TakeEvents(), nil); err != nil {
		t.Fatal(err)
	}
	return s
}

func saveAttachedStoryMemory(t *testing.T, db *store.DB, src memory.Source, output string) string {
	t.Helper()
	j, err := db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	o, notes := memory.Parse(output)
	if _, err := db.SaveGeneration(j, store.Generation{Output: o, Response: output, Notes: notes}); err != nil {
		t.Fatal(err)
	}
	ids, err := db.ItemIDs(j.ID)
	if err != nil || ids["memories/0"] == "" {
		t.Fatalf("fixture did not store its location: %v (%v)", ids, err)
	}
	return ids["memories/0"]
}

func TestAttachedPastFoldKnownUsesStoryOrder(t *testing.T) {
	db := testDB(t)
	parent, child := attachedStorySession(t, db, "chat:A", 3), attachedStorySession(t, db, "chat:C", 2)
	past := memory.SourceOf(parent.Key, parent.ActiveTurns()[2])
	earlier := memory.SourceOf(child.Key, child.ActiveTurns()[0])
	current := memory.SourceOf(child.Key, child.ActiveTurns()[1])
	parentID := saveAttachedStoryMemory(t, db, past, `{"memories":[{"id":"m1","kind":"fact","about":"Ara","slot":"now/location","mode":"상태","body":"at the harbor"}]}`)
	encoded, err := json.Marshal(past)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPast(child.Key, []lifecycle.PastTurn{{From: parent.Key, Source: string(encoded)}}); err != nil {
		t.Fatal(err)
	}
	childID := saveAttachedStoryMemory(t, db, earlier, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"Ara","slot":"now/location","mode":"상태","body":"at the market","was":%q}]}`, parentID))
	held := &Answer{Response: `{"memories":[{"id":"m1","kind":"fact","about":"Ara","slot":"now/location","mode":"상태","body":"at the station"}]}`}
	r, err := turn(context.Background(), db, nil, "fake", []memory.Source{past, earlier}, 1, current, held, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Output.Memories) != 1 || !slices.Equal(r.Output.Memories[0].Was, memory.Refs{childID}) {
		t.Fatalf("Fold should replace only %s, since %s was already replaced: %+v", childID, parentID, r.Output.Memories)
	}
}

type backfillStoryStore struct {
	*store.DB
	known memory.Known
}

func (s *backfillStoryStore) KnownForStory(sources []memory.Source, past int) (memory.Known, error) {
	k, err := s.DB.KnownForStory(sources, past)
	s.known = k
	return k, err
}

func TestBackfillPreviewAttachedPastUsesStoryOrder(t *testing.T) {
	db := testDB(t)
	parent, child := attachedStorySession(t, db, "chat:past", 100), attachedStorySession(t, db, "chat:child", 3)
	past := memory.SourceOf(parent.Key, parent.ActiveTurns()[99])
	replacement := memory.SourceOf(child.Key, child.ActiveTurns()[1])
	if past.Turn != 100 || replacement.Turn != 2 {
		t.Fatalf("fixture turn IDs: past %d, replacement %d", past.Turn, replacement.Turn)
	}
	priorID := saveAttachedStoryMemory(t, db, past, `{"memories":[{"id":"m1","kind":"fact","body":"old charter"}]}`)
	encoded, err := json.Marshal(past)
	if err != nil {
		t.Fatal(err)
	}
	child.Past = []lifecycle.PastTurn{{From: parent.Key, Source: string(encoded)}}
	if err := db.SetPast(child.Key, child.Past); err != nil {
		t.Fatal(err)
	}
	nextID := saveAttachedStoryMemory(t, db, replacement, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":"new charter","was":%q}]}`, priorID))
	s := &backfillStoryStore{DB: db}
	w := NewWorker(s, nil, "fake", time.Minute)
	plan, err := w.BackfillPreview(child.Key, memory.WithPast(child), 0, false)
	if err != nil || plan.AttachedPastTurns != 1 || plan.AlreadyMade != 1 || !slices.Equal(plan.Turns, []int{1, 3}) || plan.EstimatedInputChars == 0 {
		t.Fatalf("unexpected backfill preview: %+v (%v)", plan, err)
	}
	m := s.known.Memories
	if len(m) != 2 || m[0].ID != priorID || m[0].Turn != 1 || m[1].ID != nextID || m[1].Turn != 3 || !memory.Superseded(s.known)[priorID] {
		t.Fatalf("preview did not read the replacement in story order: %+v", m)
	}
}
