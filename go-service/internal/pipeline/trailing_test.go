package pipeline

import (
	"errors"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/observe"
)

// 1.10 confirm_trailing: the pending trailing turn is read without a write,
// confirmed only as read (never a made-up input), saved as an observation
// is, and a changed turn is refused.

func trailingChat(t *testing.T, p *Pipeline, chat, reply string, seq int) {
	t.Helper()
	if _, err := p.Process([]observe.Record{ev(seq, `"hook":"beforeRequest","stored_chat":`+chatJSON(chat,
		row(0, "user", chat+"u1", "", "입력"), row(1, "char", chat+"a1", "g1", reply)))}); err != nil {
		t.Fatal(err)
	}
}

func TestTrailingReadWithoutWrites(t *testing.T) {
	st := &memStore{saved: map[string][]*lifecycle.Turn{}}
	p := New(st)
	trailingChat(t, p, "A", "답", 1)
	saves := st.saves
	var got PendingTrailing
	var ok bool
	if err := p.Locked(func(l Locked) error {
		s, found, err := l.Session("chat:A")
		if err != nil || !found {
			t.Fatalf("session: %v %v", found, err)
		}
		got, ok = TrailingOf(s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !ok || got.ChatID != "A" || got.TurnID != 1 || got.DisplayTurn != 1 || !got.HasReply {
		t.Fatalf("pending: %+v %v", got, ok)
	}
	if st.saves != saves || st.saved["chat:A"][0].Confirmed {
		t.Fatalf("a read wrote: saves %d -> %d", saves, st.saves)
	}
	// a chat never stored is not found and not kept
	p.Locked(func(l Locked) error {
		if s, found, err := l.Session("chat:none"); s != nil || found || err != nil {
			t.Fatalf("missing chat: %v %v %v", s, found, err)
		}
		return nil
	})
	// an input without a reply is not pending
	if _, err := p.Process([]observe.Record{ev(2, `"hook":"beforeRequest","stored_chat":`+chatJSON("B", row(0, "user", "bu1", "", "입력")))}); err != nil {
		t.Fatal(err)
	}
	p.Locked(func(l Locked) error {
		s, _, _ := l.Session("chat:B")
		if pt, ok := TrailingOf(s); ok {
			t.Fatalf("no reply, nothing pending: %+v", pt)
		}
		return nil
	})
}

func TestConfirmTrailingSavesAndTells(t *testing.T) {
	st := &memStore{saved: map[string][]*lifecycle.Turn{}}
	p := New(st)
	var told []string
	p.Changed = func(s *lifecycle.Session) { told = append(told, s.Key) }
	trailingChat(t, p, "A", "답", 1)
	told = nil
	turns := 0
	err := p.Locked(func(l Locked) error {
		s, err := l.ConfirmTrailing("chat:A", 1)
		if err != nil {
			return err
		}
		turns = len(s.Turns)
		if pt, ok := TrailingOf(s); ok {
			t.Fatalf("still pending: %+v", pt)
		}
		return nil
	})
	if err != nil || turns != 1 {
		t.Fatalf("confirm: %v (%d turns)", err, turns)
	}
	saved := st.saved["chat:A"]
	if len(saved) != 1 || !saved[0].Confirmed || !saved[0].Responses[0].Revisions[0].Confirmed {
		t.Fatalf("not saved confirmed: %+v", saved)
	}
	if len(told) != 1 || told[0] != "chat:A" {
		t.Fatalf("changed told: %v", told)
	}
	// confirmed already: nothing more to confirm
	if err := p.Locked(func(l Locked) error { _, err := l.ConfirmTrailing("chat:A", 1); return err }); !errors.Is(err, ErrTrailingChanged) {
		t.Fatalf("second confirm: %v", err)
	}
}

// A turn other than the one read (a new input made a newer turn) is refused
// and nothing is written.
func TestConfirmTrailingRefusesChangedTurn(t *testing.T) {
	st := &memStore{saved: map[string][]*lifecycle.Turn{}}
	p := New(st)
	trailingChat(t, p, "A", "답", 1)
	saves := st.saves
	if err := p.Locked(func(l Locked) error { _, err := l.ConfirmTrailing("chat:A", 7); return err }); !errors.Is(err, ErrTrailingChanged) {
		t.Fatalf("wrong turn: %v", err)
	}
	if st.saves != saves || st.saved["chat:A"][0].Confirmed {
		t.Fatalf("a refused confirm wrote")
	}
}

// A failed save keeps the stored state and drops the session held, so the
// next read is the stored one (unconfirmed).
func TestConfirmTrailingSaveFailureEvicts(t *testing.T) {
	st := &memStore{saved: map[string][]*lifecycle.Turn{}}
	p := New(st)
	trailingChat(t, p, "A", "답", 1)
	st.failNext = true
	if err := p.Locked(func(l Locked) error { _, err := l.ConfirmTrailing("chat:A", 1); return err }); err == nil {
		t.Fatal("save failure not returned")
	}
	if _, held := p.sessions["chat:A"]; held {
		t.Fatal("the unsaved session is still held")
	}
	p.Locked(func(l Locked) error {
		s, _, _ := l.Session("chat:A")
		if _, ok := TrailingOf(s); !ok {
			t.Fatal("the stored state is not the unconfirmed one")
		}
		return nil
	})
}

// Two operations over the same chats in reversed order finish: the lock is
// taken once per operation, never per chat.
func TestLockedReversedOrderNoDeadlock(t *testing.T) {
	st := &memStore{saved: map[string][]*lifecycle.Turn{}}
	p := New(st)
	trailingChat(t, p, "A", "답A", 1)
	trailingChat(t, p, "B", "답B", 2)
	var wg sync.WaitGroup
	done := make(chan struct{})
	for _, order := range [][2]string{{"chat:A", "chat:B"}, {"chat:B", "chat:A"}} {
		wg.Add(1)
		go func(order [2]string) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				p.Locked(func(l Locked) error {
					for _, k := range order {
						if _, _, err := l.Session(k); err != nil {
							t.Error(err)
						}
					}
					return nil
				})
			}
		}(order)
	}
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("reversed operations deadlocked")
	}
}
