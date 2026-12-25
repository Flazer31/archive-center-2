package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/observe"
)

// sharedStore is a memStore several chats can use at the same time. onSave
// runs before a save without the store's lock, so one chat's save can wait.
type sharedStore struct {
	mu     sync.Mutex
	mem    *memStore
	onSave func(key string)
}

func newSharedStore() *sharedStore {
	return &sharedStore{mem: &memStore{saved: map[string][]*lifecycle.Turn{}}}
}

func (s *sharedStore) LoadSession(key string) (*lifecycle.Session, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mem.LoadSession(key)
}

func (s *sharedStore) RawTextsOf(chat string, fn func(json.RawMessage)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mem.RawTextsOf(chat, fn)
}

func (s *sharedStore) SaveSession(ss *lifecycle.Session, events []lifecycle.Event, renames []lifecycle.Rename) error {
	if s.onSave != nil {
		s.onSave(ss.Key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mem.SaveSession(ss, events, renames)
}

// within fails the test when fn does not end in time.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: still waiting", what)
	}
}

func inputOf(chat string, seq int, text string) observe.Record {
	return ev(seq, `"hook":"beforeRequest","stored_chat":`+chatJSON(chat, row(0, "user", "u1", "", text)))
}

func process(t *testing.T, p *Pipeline, recs ...observe.Record) {
	t.Helper()
	if _, err := p.Process(recs); err != nil {
		t.Error(err)
	}
}

// One chat's slow save does not hold up another chat's observation or read;
// the same chat's next observation waits for it. The chat in use is not
// evicted, whatever the limit.
func TestM124OtherChatsGoOnWhileOneIsSaved(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	p.limit = 1
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	st.onSave = func(key string) {
		if key == "chat:A" {
			once.Do(func() { close(entered); <-release })
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); process(t, p, inputOf("A", 1, "first")) }()
	within(t, "chat A's save", func() { <-entered })
	inUse := p.sessions["chat:A"]
	go func() { defer wg.Done(); process(t, p, inputOf("A", 2, "second")) }()

	within(t, "other chats", func() {
		for i, chat := range []string{"B", "C", "D"} {
			process(t, p, inputOf(chat, 3+i, "text of "+chat))
			if err := p.WithSession("chat:"+chat, func(s *lifecycle.Session) {
				if len(s.Turns) != 1 {
					t.Errorf("chat %s: %d turns", chat, len(s.Turns))
				}
			}); err != nil {
				t.Error(err)
			}
		}
	})
	p.mu.Lock()
	held, sessions, locks := p.sessions["chat:A"], len(p.sessions), len(p.locks)
	p.mu.Unlock()
	if inUse == nil || held != inUse || sessions != 2 || locks != 1 {
		t.Errorf("chat A in use: same session %v, %d sessions, %d locks", held == inUse, sessions, locks)
	}
	close(release)
	within(t, "chat A", wg.Wait)
	if got := st.mem.saved["chat:A"][0].Members[0].Data; got != "second" {
		t.Fatalf("chat A ended with %q", got)
	}
	if len(p.sessions) != 1 || len(p.locks) != 0 || len(p.used) != 1 {
		t.Fatalf("nothing in use: %d sessions, %d used, %d locks", len(p.sessions), len(p.used), len(p.locks))
	}
}

// Many observations of a few chats at once, with fewer sessions kept than
// chats: each chat is saved by one at a time and ends with its newest view.
func TestM124AChatIsAppliedOneAtATime(t *testing.T) {
	const chats, senders, each = 6, 3, 15
	st := newSharedStore()
	p := New(st)
	p.limit = 2
	var mu sync.Mutex
	saving := map[string]int{}
	st.onSave = func(key string) {
		mu.Lock()
		saving[key]++
		if saving[key] > 1 {
			t.Errorf("%s saved twice at once", key)
		}
		mu.Unlock()
		time.Sleep(50 * time.Microsecond)
		mu.Lock()
		saving[key]--
		mu.Unlock()
	}
	var wg sync.WaitGroup
	for c := 0; c < chats; c++ {
		for s := 0; s < senders; s++ {
			wg.Add(1)
			go func(chat string, s int) {
				defer wg.Done()
				for i := 0; i < each; i++ {
					seq := 1 + i*senders + s
					process(t, p, inputOf(chat, seq, fmt.Sprintf("%s %d", chat, seq)))
				}
			}(fmt.Sprintf("c%d", c), s)
		}
	}
	within(t, "all chats", wg.Wait)
	for c := 0; c < chats; c++ {
		chat := fmt.Sprintf("c%d", c)
		turns := st.mem.saved["chat:"+chat]
		if len(turns) != 1 || turns[0].Members[0].Data != fmt.Sprintf("%s %d", chat, senders*each) {
			t.Errorf("%s ended with %d turns, %+v", chat, len(turns), turns[0].Members[0])
		}
	}
	if len(p.sessions) > p.limit || len(p.locks) != 0 {
		t.Fatalf("%d sessions, %d locks", len(p.sessions), len(p.locks))
	}
}

// Two chats named the other way round by two output events, and two chats
// that name each other as parent, do not wait for each other.
func TestM124ReciprocalChatsDoNotDeadlock(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	branch := func(id, of string, n int) string {
		return chatJSON(id, row(0, "user", id+"u", "", "input"), row(1, "char", id+"a", "g", fmt.Sprintf("reply %d", n)),
			`{"i":2,"role":"char","chat_id":"`+id+`m","is_comment":true,"disabled":true,"data":{"text":"{{specialcomment::branchedfrom::`+of+`::name::`+of+`a::}}"}}`)
	}
	var wg sync.WaitGroup
	for _, pair := range [][2]string{{"A", "B"}, {"B", "A"}} {
		wg.Add(1)
		go func(own, other string) {
			defer wg.Done()
			for i := 1; i <= 40; i++ {
				rec := observe.Record{Event: json.RawMessage(fmt.Sprintf(`{"boot_id":%q,"seq":%d,"hook":"output","listener":{"message_index":1},"event_chat":%s,"reread_chat":%s}`,
					"boot "+own, i, branch(own, other, i), branch(other, own, i)))}
				process(t, p, rec)
			}
		}(pair[0], pair[1])
	}
	within(t, "reciprocal chats", wg.Wait)
	for _, chat := range []string{"chat:A", "chat:B"} {
		if s := p.sessions[chat]; s == nil || s.BranchOf[0] == "" || len(s.Turns) != 1 {
			t.Fatalf("%s: %+v", chat, s)
		}
	}
}

// By default 64 chats are kept; one let go is loaded again and its
// fingerprints are read from what is stored.
func TestM124ChatsBeyondTheLimitAreLoadedAgain(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	var told []string
	p.Label = func(key, _, name string) { told = append(told, key+" "+name) }
	if p.limit != 64 {
		t.Fatalf("limit %d", p.limit)
	}
	for i := 0; i < 70; i++ {
		process(t, p, inputOf(fmt.Sprintf("c%d", i), 1, fmt.Sprintf("text %d", i)))
	}
	if len(p.sessions) != 64 || p.sessions["chat:c5"] != nil || p.sessions["chat:c6"] == nil || len(p.locks) != 0 {
		t.Fatalf("%d sessions kept", len(p.sessions))
	}
	n, h := ingest.Fingerprint("text 0")
	old := fmt.Sprintf(`{"i":0,"role":"user","chat_id":"u1","data":{"len":%d,"h":%q}}`, n, h)
	resend, err := p.Process([]observe.Record{ev(2, `"hook":"beforeRequest","stored_chat":{"chat_id":"c0","name":"again","rows":[`+old+`,`+row(1, "char", "a1", "g", "reply")+`]}`)})
	if err != nil || resend {
		t.Fatalf("a chat loaded again: resend %v, %v", resend, err)
	}
	turns := st.mem.saved["chat:c0"]
	if len(turns) != 1 || turns[0].Members[0].Data != "text 0" || len(turns[0].Responses) != 1 {
		t.Fatalf("a chat loaded again: %+v", turns)
	}
	if len(p.sessions) != 64 || len(told) != 1 || told[0] != "chat:c0 again" {
		t.Fatalf("%d sessions, told %v", len(p.sessions), told)
	}
}

// M-101: a read of a chat never stored does not make it a stored one for a
// chat operation.
func TestM101AReadChatIsNotAStoredOne(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	for _, key := range []string{"chat:none", "chat:"} {
		if err := p.WithSession(key, func(s *lifecycle.Session) {
			if len(s.Turns) != 0 {
				t.Errorf("%s has turns", key)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := p.Locked(func(l Locked) error {
			if s, found, err := l.Session(key); s != nil || found || err != nil {
				t.Errorf("%s: found %v, %v", key, found, err)
			}
			_, err := l.ConfirmTrailing(key, 1)
			return err
		}); !errors.Is(err, ErrTrailingChanged) {
			t.Fatalf("%s: %v", key, err)
		}
	}
	if len(st.mem.saved) != 0 {
		t.Fatalf("a read stored %v", st.mem.saved)
	}
	// once observed it is found
	process(t, p, inputOf("none", 1, "text"))
	_ = p.Locked(func(l Locked) error {
		if _, found, err := l.Session("chat:none"); !found || err != nil {
			t.Errorf("observed chat: found %v, %v", found, err)
		}
		return nil
	})
}

// M-102: only an observation that was applied and saved names its chat.
func TestM102ALateObservationDoesNotRenameTheChat(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	var told []string
	p.Label = func(_, char, name string) { told = append(told, char+"/"+name) }
	named := func(seq int, name string) observe.Record {
		return ev(seq, `"hook":"load","stored_chat":{"chat_id":"A","char_name":"C","name":"`+name+`","rows":[`+row(0, "user", "u1", "", "text")+`]}`)
	}
	process(t, p, named(5, "current"))
	process(t, p, named(4, "older"), named(5, "resent"))
	if len(told) != 1 || told[0] != "C/current" {
		t.Fatalf("told %v", told)
	}
	st.mem.failNext = true
	if _, err := p.Process([]observe.Record{named(6, "next")}); err == nil {
		t.Fatal("a failed save was not returned")
	}
	if len(told) != 1 {
		t.Fatalf("a failed save named the chat: %v", told)
	}
	process(t, p, named(6, "next"))
	if len(told) != 2 || told[1] != "C/next" {
		t.Fatalf("told %v", told)
	}
}

// deltaJSON is a chat as what changed since event base; rows is the whole
// view (role, id, text), of which the first copied rows are the base's.
func deltaJSON(chat string, base, copied int, rows ...[3]string) string {
	var whole strings.Builder
	sent := []string{}
	for i, r := range rows {
		n, h := ingest.Fingerprint(r[2])
		fmt.Fprintf(&whole, "%s|%s|%d|%s\n", r[0], r[1], n, h)
		if i >= copied {
			sent = append(sent, row(i, r[0], r[1], "g", r[2]))
		}
	}
	whole.WriteString("vars:0\n")
	_, digest := ingest.Fingerprint(whole.String())
	return fmt.Sprintf(`{"error":"delta","chat_id":%q,"delta":{"base_seq":%d,"order":[[0,%d],[-1,%d]],"count":%d,"vars_removed":[],"digest":%q},"rows":[%s],"scriptstate":{}}`,
		chat, base, copied, len(sent), len(rows), digest, strings.Join(sent, ","))
}

// A delta is applied on its base; after a restart it asks for the whole
// batch, which is no failure, stops there and is then applied once.
func TestDeltaBatchRecoversAfterARestart(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	u1, a1, u2, a2 := [3]string{"user", "u1", "one"}, [3]string{"char", "a1", "reply one"}, [3]string{"user", "u2", "two"}, [3]string{"char", "a2", "reply two"}
	whole := func(rows ...[3]string) string {
		out := []string{}
		for i, r := range rows {
			out = append(out, row(i, r[0], r[1], "g", r[2]))
		}
		return chatJSON("A", out...)
	}
	process(t, p, ev(1, `"hook":"beforeRequest","stored_chat":`+whole(u1, a1)))
	second := ev(2, `"hook":"beforeRequest","stored_chat":`+deltaJSON("A", 1, 2, u1, a1, u2))
	process(t, p, second)
	turns := st.mem.saved["chat:A"]
	if len(turns) != 2 || turns[0].Responses[0].Revisions[0].Data != "reply one" || turns[1].Members[0].Data != "two" {
		t.Fatalf("a delta gave %+v", turns)
	}

	p = New(st)
	third := ev(3, `"hook":"load","stored_chat":`+deltaJSON("A", 2, 3, u1, a1, u2, a2))
	other := inputOf("B", 4, "other chat")
	saves := st.mem.saves
	// one applied before is skipped without its base
	if _, err := p.Process([]observe.Record{second, third, other}); !errors.Is(err, observe.ErrNeedFull) {
		t.Fatalf("no base: %v", err)
	}
	if d := p.Diagnostics(); st.mem.saves != saves || st.mem.saved["chat:B"] != nil || d["process_failures"].(uint64) != 0 {
		t.Fatalf("the batch went on: %d saves, %v", st.mem.saves-saves, d)
	}
	process(t, p, ev(2, `"hook":"beforeRequest","stored_chat":`+whole(u1, a1, u2)), ev(3, `"hook":"load","stored_chat":`+whole(u1, a1, u2, a2)), other)
	turns = st.mem.saved["chat:A"]
	if st.mem.saves != saves+2 || len(turns) != 2 || turns[1].Responses[0].Revisions[0].Data != "reply two" || st.mem.saved["chat:B"] == nil {
		t.Fatalf("the whole batch: %d saves, %+v", st.mem.saves-saves, turns)
	}
	// the whole one is the next base
	u3 := [3]string{"user", "u3", "three"}
	process(t, p, ev(5, `"hook":"beforeRequest","stored_chat":`+deltaJSON("A", 3, 4, u1, a1, u2, a2, u3)))
	if turns = st.mem.saved["chat:A"]; len(turns) != 3 {
		t.Fatalf("after the whole batch: %+v", turns)
	}
}

// M-105: both snapshots of an output event are applied, each once, when they
// come as deltas; a re-read of another chat is applied to that chat.
func TestDeltaOutputAppliesBothSnapshots(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	u1, a1, short := [3]string{"user", "u1", "one"}, [3]string{"char", "a1", "the whole reply"}, [3]string{"char", "a1", "the who"}
	process(t, p, inputOf("A", 1, "one"), inputOf("B", 2, "other"))
	saves := st.mem.saves
	output := ev(3, `"hook":"output","listener":{"message_index":1},"event_chat":`+deltaJSON("A", 1, 1, u1, short)+`,"reread_chat":`+deltaJSON("A", 1, 1, u1, a1))
	process(t, p, output, output)
	turns := st.mem.saved["chat:A"]
	if st.mem.saves != saves+2 || len(turns) != 1 || len(turns[0].Responses) != 1 {
		t.Fatalf("%d saves, %+v", st.mem.saves-saves, turns)
	}
	revs := turns[0].Responses[0].Revisions
	if revs[len(revs)-1].Data != "the whole reply" {
		t.Fatalf("the re-read was not the last: %+v", revs)
	}
	process(t, p, ev(4, `"hook":"output","listener":{"message_index":1},"event_chat":`+deltaJSON("A", 3, 2, u1, a1)+`,"reread_chat":`+
		deltaJSON("B", 2, 1, [3]string{"user", "u1", "other"}, [3]string{"char", "b1", "reply in B"})))
	if b := st.mem.saved["chat:B"]; len(b) != 1 || len(b[0].Responses) != 1 || len(st.mem.saved["chat:A"][0].Responses) != 1 {
		t.Fatalf("cross-chat re-read: %+v", b)
	}
}
