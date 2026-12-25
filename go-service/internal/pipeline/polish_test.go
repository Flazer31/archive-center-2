package pipeline

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/observe"
)

// printRow is a row whose text the plugin does not send again.
func printRow(i int, role, chatID, gen, text string) string {
	n, h := ingest.Fingerprint(text)
	return fmt.Sprintf(`{"i":%d,"role":%q,"chat_id":%q,"generation_id":%q,"data":{"len":%d,"h":%q}}`, i, role, chatID, gen, n, h)
}

// observed stores the events as the server does, then applies them.
func observed(t *testing.T, st *sharedStore, p *Pipeline, recs ...observe.Record) (resend bool) {
	t.Helper()
	st.mu.Lock()
	for _, rec := range recs {
		st.mem.raw = append(st.mem.raw, rec.Event)
	}
	st.mu.Unlock()
	resend, err := p.Process(recs)
	if err != nil {
		t.Fatal(err)
	}
	return resend
}

// replyText is the stored text of the first turn's reply in chat A.
func replyText(st *sharedStore) string {
	revs := st.mem.saved["chat:A"][0].Responses[0].Revisions
	return revs[len(revs)-1].Data
}

const (
	translated      = "번역 <GigaTrans>The original reply.</GigaTrans>"
	translatedOther = "다른 번역 <GigaTrans>Another reply.</GigaTrans>"
)

// A translated reply comes back as the fingerprint of its translation. When
// the observation that carried the text is deleted and the chat was let go of
// (or the backend restarted), the same reply keeps its text and confirmation.
func TestPolishTranslatedReplyOutlivesItsRawText(t *testing.T) {
	for _, how := range []string{"let go of", "restarted", "restarted without any observation kept"} {
		t.Run(how, func(t *testing.T) {
			st := newSharedStore()
			p := New(st)
			p.limit = 1
			observed(t, st, p, ev(1, `"hook":"output","listener":{"message_index":1},"event_chat":`+
				chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "a1", "g1", translated))))
			observed(t, st, p, ev(2, `"hook":"beforeRequest","stored_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "a1", "g1", translated), row(2, "user", "u2", "", "second"))))
			if turn := st.mem.saved["chat:A"][0]; replyText(st) != "The original reply." || !turn.Confirmed {
				t.Fatalf("fixture: %q, confirmed %v", replyText(st), turn.Confirmed)
			}
			before := fmt.Sprint(st.mem.saved["chat:A"][0].Responses[0].Revisions)

			st.mem.raw = st.mem.raw[1:]
			switch how {
			case "let go of":
				observed(t, st, p, inputOf("B", 3, "other"))
				if p.sessions["chat:A"] != nil {
					t.Fatal("fixture: chat A is still in memory")
				}
			case "restarted":
				p = New(st)
			default:
				st.mem.raw = nil
				p = New(st)
			}

			again := chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "a1", "g1", translated), printRow(2, "user", "u2", "", "second"))
			for seq := 4; seq <= 5; seq++ {
				if !observed(t, st, p, ev(seq, `"hook":"load","stored_chat":`+again)) {
					t.Error("the unknown text was not asked for")
				}
				turn := st.mem.saved["chat:A"][0]
				if after := fmt.Sprint(turn.Responses[0].Revisions); after != before || !turn.Confirmed {
					t.Fatalf("the same reply: %s -> %s, confirmed %v", before, after, turn.Confirmed)
				}
			}
			// the text sent again is the one stored
			if observed(t, st, p, ev(6, `"hook":"load","stored_chat":`+
				chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "a1", "g1", translated), row(2, "user", "u2", "", "second")))) {
				t.Error("asked again for texts just sent")
			}
			turn := st.mem.saved["chat:A"][0]
			if after := fmt.Sprint(turn.Responses[0].Revisions); after != before || !turn.Confirmed {
				t.Fatalf("the text sent again: %s -> %s, confirmed %v", before, after, turn.Confirmed)
			}
			// a change after that is one, also without its text
			if !observed(t, st, p, ev(7, `"hook":"load","stored_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "a1", "g1", translatedOther), printRow(2, "user", "u2", "", "second")))) {
				t.Error("the changed text was not asked for")
			}
			if got := replyText(st); got != "" {
				t.Fatalf("a changed reply kept %q", got)
			}
		})
	}
}

// A reply that did change after a restart is replaced: at once when the chat's
// observations (here a delta) show another one before it or its generation is
// new, else when its text comes. The text is asked for each time.
func TestPolishChangedReplyIsReplacedAfterARestart(t *testing.T) {
	for _, c := range []struct {
		name, gen string
		keepRaw   bool
		between   string // the stored text until the new one comes
	}{
		{"shown before", "g1", true, ""},
		{"new generation", "g2", false, ""},
		{"nothing known", "g1", false, "The original reply."},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := newSharedStore()
			p := New(st)
			observed(t, st, p,
				ev(1, `"hook":"output","listener":{"message_index":1},"event_chat":`+chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "a1", "g1", translated))),
				ev(2, `"hook":"load","stored_chat":`+chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "a1", "g1", translated))),
				ev(3, `"hook":"beforeRequest","stored_chat":`+deltaJSON("A", 2, 2, [3]string{"user", "u1", "first"}, [3]string{"char", "a1", translated}, [3]string{"user", "u2", "second"})))
			if turns := st.mem.saved["chat:A"]; len(turns) != 2 || replyText(st) != "The original reply." {
				t.Fatalf("fixture: %d turns, %q", len(turns), replyText(st))
			}
			st.mem.raw = st.mem.raw[1:]
			if !c.keepRaw {
				st.mem.raw = nil
			}
			p = New(st)
			if !observed(t, st, p, ev(4, `"hook":"load","stored_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "a1", c.gen, translatedOther), printRow(2, "user", "u2", "", "second")))) {
				t.Error("the changed text was not asked for")
			}
			if got := replyText(st); got != c.between {
				t.Fatalf("until the text comes: %q, want %q", got, c.between)
			}
			observed(t, st, p, ev(5, `"hook":"load","stored_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), row(1, "char", "a1", c.gen, translatedOther), printRow(2, "user", "u2", "", "second"))))
			if got := replyText(st); got != "Another reply." {
				t.Fatalf("the new text: %q", got)
			}
		})
	}
}

// activeReply is the text of the one active reply of chat A's n-th stored turn.
func activeReply(t *testing.T, st *sharedStore, n int) string {
	t.Helper()
	text, active := "", 0
	for _, r := range st.mem.saved["chat:A"][n].Responses {
		if r.State == lifecycle.Active {
			active++
			text = r.Revisions[len(r.Revisions)-1].Data
		}
	}
	if active != 1 {
		t.Fatalf("turn %d has %d active replies", n, active)
	}
	return text
}

// The same as TestPolishTranslatedReplyOutlivesItsRawText for replies without
// id: the stored one has a key of its text, and only its place in the turn
// tells which one a fingerprint is of.
func TestCloseoutTranslatedReplyWithoutIDOutlivesItsRawText(t *testing.T) {
	for _, how := range []string{"let go of", "restarted", "restarted without any observation kept"} {
		t.Run(how, func(t *testing.T) {
			st := newSharedStore()
			p := New(st)
			p.limit = 1
			observed(t, st, p, ev(1, `"hook":"output","listener":{"message_index":1},"event_chat":`+
				chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "", "g1", translated))))
			observed(t, st, p, ev(2, `"hook":"output","listener":{"message_index":3},"event_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "", "g1", translated),
					row(2, "user", "u2", "", "second"), row(3, "char", "", "g2", translatedOther))))
			revisions := func() string {
				turns := st.mem.saved["chat:A"]
				if len(turns) != 2 || len(turns[0].Responses) != 1 || len(turns[1].Responses) != 1 {
					t.Fatalf("%d turns, or another reply", len(turns))
				}
				return fmt.Sprint(turns[0].Confirmed, turns[0].Responses[0].Revisions, turns[1].Responses[0].Revisions)
			}
			if !st.mem.saved["chat:A"][0].Confirmed || activeReply(t, st, 0) != "The original reply." || activeReply(t, st, 1) != "Another reply." {
				t.Fatalf("fixture: %s", revisions())
			}
			before := revisions()

			st.mem.raw = st.mem.raw[1:]
			switch how {
			case "let go of":
				observed(t, st, p, inputOf("B", 3, "other"))
				if p.sessions["chat:A"] != nil {
					t.Fatal("fixture: chat A is still in memory")
				}
			case "restarted":
				p = New(st)
			default:
				st.mem.raw = nil
				p = New(st)
			}
			for seq := 4; seq <= 5; seq++ {
				if !observed(t, st, p, ev(seq, `"hook":"load","stored_chat":`+
					chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "", "g1", translated),
						printRow(2, "user", "u2", "", "second"), printRow(3, "char", "", "g2", translatedOther)))) {
					t.Error("the unknown text was not asked for")
				}
				if after := revisions(); after != before {
					t.Fatalf("the same replies: %s -> %s", before, after)
				}
			}
			// the texts sent again are the ones stored
			observed(t, st, p, ev(6, `"hook":"load","stored_chat":`+
				chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "", "g1", translated),
					row(2, "user", "u2", "", "second"), row(3, "char", "", "g2", translatedOther))))
			if after := revisions(); after != before {
				t.Fatalf("the texts sent again: %s -> %s", before, after)
			}
			// a change after that is one, also without its text
			if !observed(t, st, p, ev(7, `"hook":"load","stored_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "", "g1", "번역 <GigaTrans>A third reply.</GigaTrans>"),
					printRow(2, "user", "u2", "", "second"), printRow(3, "char", "", "g2", translatedOther)))) {
				t.Error("the changed text was not asked for")
			}
			if got := activeReply(t, st, 0); got != "" {
				t.Fatalf("a changed reply kept %q", got)
			}
			if got := activeReply(t, st, 1); got != "Another reply." {
				t.Fatalf("the reply that did not change has %q", got)
			}
		})
	}
}

// A reply without id whose place moved (an earlier turn is gone) did not
// change, though another reply was shown at that place before.
func TestCloseoutMovedReplyWithoutIDKeepsItsText(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	observed(t, st, p, ev(1, `"hook":"output","listener":{"message_index":3},"event_chat":`+
		chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "", "g1", translated),
			row(2, "user", "u2", "", "second"), row(3, "char", "", "g2", translatedOther))))
	observed(t, st, p, ev(2, `"hook":"load","stored_chat":`+
		chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "", "g1", translated),
			printRow(2, "user", "u2", "", "second"), printRow(3, "char", "", "g2", translatedOther))))
	st.mem.raw = st.mem.raw[1:]
	p = New(st)
	observed(t, st, p, ev(3, `"hook":"load","stored_chat":`+
		chatJSON("A", printRow(0, "user", "u2", "", "second"), printRow(1, "char", "", "g2", translatedOther))))
	if got := activeReply(t, st, 1); got != "Another reply." {
		t.Fatalf("the moved reply has %q", got)
	}
}

// The same as TestPolishChangedReplyIsReplacedAfterARestart for a reply
// without id.
func TestCloseoutChangedReplyWithoutIDIsReplacedAfterARestart(t *testing.T) {
	for _, c := range []struct {
		name, gen string
		keepRaw   bool
		between   string // the stored text until the new one comes
	}{
		{"shown before", "g1", true, ""},
		{"new generation", "g2", false, ""},
		{"nothing known", "g1", false, "The original reply."},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := newSharedStore()
			p := New(st)
			observed(t, st, p,
				ev(1, `"hook":"output","listener":{"message_index":1},"event_chat":`+chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "", "g1", translated))),
				ev(2, `"hook":"load","stored_chat":`+chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "", "g1", translated))))
			if got := activeReply(t, st, 0); got != "The original reply." {
				t.Fatalf("fixture: %q", got)
			}
			st.mem.raw = st.mem.raw[1:]
			if !c.keepRaw {
				st.mem.raw = nil
			}
			p = New(st)
			if !observed(t, st, p, ev(3, `"hook":"load","stored_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), printRow(1, "char", "", c.gen, translatedOther)))) {
				t.Error("the changed text was not asked for")
			}
			if got := activeReply(t, st, 0); got != c.between {
				t.Fatalf("until the text comes: %q, want %q", got, c.between)
			}
			observed(t, st, p, ev(4, `"hook":"load","stored_chat":`+
				chatJSON("A", printRow(0, "user", "u1", "", "first"), row(1, "char", "", c.gen, translatedOther))))
			if got := activeReply(t, st, 0); got != "Another reply." {
				t.Fatalf("the new text: %q", got)
			}
		})
	}
}

// slowSink keeps the events as the raw log does; the write of an event that
// holds slow waits for release.
type slowSink struct {
	st               *sharedStore
	slow             string
	entered, release chan struct{}
}

func (k *slowSink) Write(records []observe.Record) ([]observe.Record, error) {
	for _, rec := range records {
		if k.slow != "" && strings.Contains(string(rec.Event), k.slow) {
			close(k.entered)
			<-k.release
		}
	}
	k.st.mu.Lock()
	defer k.st.mu.Unlock()
	for _, rec := range records {
		k.st.mem.raw = append(k.st.mem.raw, rec.Event)
	}
	return records, nil
}

func (k *slowSink) Ready() error { return nil }

// A batch whose raw write is slow is not overtaken by the chat's next one,
// which would leave it to be skipped as an older view. Another chat goes on.
func TestPolishASlowRawWriteIsNotOvertaken(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	sink := &slowSink{st: st, slow: `"seq":10,`, entered: make(chan struct{}), release: make(chan struct{})}
	srv := observe.NewServer(sink)
	srv.After = p
	send := func(rec observe.Record) error {
		_, _, _, err := srv.Apply(observe.Batch{Contract: observe.ContractVersion, Events: []json.RawMessage{rec.Event}})
		return err
	}
	done := make(chan error, 2)
	go func() {
		done <- send(ev(10, `"hook":"output","listener":{"message_index":1},"event_chat":`+
			chatJSON("A", row(0, "user", "u1", "", "first"), row(1, "char", "a1", "g1", "reply"))))
	}()
	within(t, "the slow write", func() { <-sink.entered })
	// the reply is deleted right after
	go func() { done <- send(inputOf("A", 11, "first")) }()
	within(t, "another chat", func() {
		if err := send(inputOf("B", 12, "other")); err != nil {
			t.Error(err)
		}
	})
	if len(st.mem.saved["chat:B"]) != 1 {
		t.Error("the other chat was not applied")
	}
	left := 2
	select {
	case err := <-done:
		left--
		t.Errorf("the chat's next batch did not wait: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(sink.release)
	within(t, "chat A", func() {
		for ; left > 0; left-- {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
	if n := p.Diagnostics()["resent_skipped"].(uint64); n != 0 {
		t.Errorf("%d observations skipped", n)
	}
	turns := st.mem.saved["chat:A"]
	if len(turns) != 1 || len(turns[0].Responses) != 1 || turns[0].Responses[0].State != lifecycle.Deleted {
		t.Fatalf("the deleted reply was never seen: %+v", turns)
	}
}

// Batches that share chats in every order, branches of each other among them,
// and resets all end.
func TestPolishBatchesOfSharedChatsAllEnd(t *testing.T) {
	st := newSharedStore()
	p := New(st)
	p.limit = 1
	srv := observe.NewServer(&slowSink{st: st})
	srv.After = p
	branch := func(id, of string, n int) string {
		return chatJSON(id, row(0, "user", id+"u", "", "input"), row(1, "char", id+"a", "g", fmt.Sprintf("reply %d", n)),
			`{"i":2,"role":"char","chat_id":"`+id+`m","is_comment":true,"disabled":true,"data":{"text":"{{specialcomment::branchedfrom::`+of+`::name::`+of+`a::}}"}}`)
	}
	pairs := [][2]string{{"A", "B"}, {"B", "C"}, {"C", "A"}, {"B", "A"}}
	done := make(chan error, len(pairs)+1)
	for _, pair := range pairs {
		go func(one, two string) {
			var failed error
			for i := 0; i < 25; i++ {
				event := func(seq int, body string) json.RawMessage {
					return json.RawMessage(fmt.Sprintf(`{"boot_id":%q,"seq":%d,%s}`, one+two, seq, body))
				}
				_, _, _, err := srv.Apply(observe.Batch{Contract: observe.ContractVersion, Events: []json.RawMessage{
					event(2*i+1, `"hook":"output","listener":{"message_index":1},"event_chat":`+branch(one, two, i)+`,"reread_chat":`+branch(two, one, i)),
					event(2*i+2, `"hook":"load","stored_chat":`+branch(one, two, i)),
				}})
				if err != nil {
					failed = err
				}
			}
			done <- failed
		}(pair[0], pair[1])
	}
	go func() {
		var failed error
		for i := 0; i < 10; i++ {
			if err := srv.Reset(func() error { return p.Reset(func() error { return nil }) }); err != nil {
				failed = err
			}
		}
		done <- failed
	}()
	within(t, "the batches", func() {
		for i := 0; i < cap(done); i++ {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
	if len(p.locks) != 0 {
		t.Fatalf("%d locks left", len(p.locks))
	}
}

// emptyStore gives a chat without turns back as store.DB does: not stored,
// with what was applied to it.
type emptyStore struct{ *sharedStore }

func (e emptyStore) LoadSession(key string) (*lifecycle.Session, bool, error) {
	s, found, err := e.sharedStore.LoadSession(key)
	if found && len(s.Turns) == 0 {
		found = false
	}
	return s, found, err
}

// A chat observed without any turn keeps what was applied to it over a
// reload: an older view that comes late is skipped. It is still no stored
// chat for a chat operation.
func TestPolishAnEmptyChatKeepsItsProgress(t *testing.T) {
	st := newSharedStore()
	p := New(emptyStore{st})
	p.limit = 1
	process(t, p, ev(5, `"hook":"load","stored_chat":`+chatJSON("A")))
	for _, how := range []string{"let go of", "restarted"} {
		if how == "restarted" {
			p = New(emptyStore{st})
		} else {
			process(t, p, inputOf("B", 6, "other"))
			if p.sessions["chat:A"] != nil {
				t.Fatal("fixture: chat A is still in memory")
			}
		}
		process(t, p, inputOf("A", 4, "an older view"))
		if n := p.Diagnostics()["resent_skipped"].(uint64); n != 1 || len(st.mem.saved["chat:A"]) != 0 {
			t.Fatalf("%s: %d skipped, %d turns", how, n, len(st.mem.saved["chat:A"]))
		}
		_ = p.Locked(func(l Locked) error {
			if s, found, err := l.Session("chat:A"); s != nil || found || err != nil {
				t.Errorf("%s: an empty chat is a stored one: %v %v", how, found, err)
			}
			return nil
		})
	}
	process(t, p, inputOf("A", 7, "a newer view"))
	if turns := st.mem.saved["chat:A"]; len(turns) != 1 || turns[0].Members[0].Data != "a newer view" {
		t.Fatalf("the next view: %+v", turns)
	}
}

// countingStore counts the loads of each chat.
type countingStore struct {
	*sharedStore
	loads map[string]int
}

func (c *countingStore) LoadSession(key string) (*lifecycle.Session, bool, error) {
	c.loads[key]++
	return c.sharedStore.LoadSession(key)
}

// A branch whose parent does not have the branch point does not load the
// parent at every observation, only once more after the parent changed, and
// records its copies as soon as the parent has it.
func TestPolishAnUnmatchedBranchLoadsItsParentOnce(t *testing.T) {
	st := &countingStore{sharedStore: newSharedStore(), loads: map[string]int{}}
	p := New(st)
	marker := `{"i":2,"role":"char","chat_id":"mk","is_comment":true,"disabled":true,"data":{"text":"{{specialcomment::branchedfrom::A::name::aa::}}"}}`
	seq := 0
	observeB := func(reply string) {
		t.Helper()
		seq++
		process(t, p, ev(seq, `"hook":"load","stored_chat":`+
			chatJSON("B", row(0, "user", "xb", "", "input"), reply, marker, row(3, "user", "zb", "", "the branch's own"))))
	}
	observeA := func(rows ...string) {
		t.Helper()
		seq++
		process(t, p, ev(seq, `"hook":"load","stored_chat":`+chatJSON("A", rows...)))
	}
	loads := func(what string, want int) {
		t.Helper()
		if st.loads["chat:A"] != want {
			t.Fatalf("%s: parent loaded %d times, want %d", what, st.loads["chat:A"], want)
		}
	}
	read := row(1, "char", "yb", "g1", "reply")

	observeB(printRow(1, "char", "yb", "g1", "reply"))
	loads("a copy not read yet", 0)
	for i := 0; i < 3; i++ {
		observeB(read)
	}
	loads("a parent never observed", 1)
	observeA(row(0, "user", "ua", "", "input"))
	loads("the parent's own observation", 2)
	for i := 0; i < 3; i++ {
		observeB(read)
	}
	loads("a parent without the branch point", 3)
	_ = p.Locked(func(l Locked) error { l.Forget("chat:A"); return nil })
	for i := 0; i < 3; i++ {
		observeB(read)
	}
	loads("a parent changed by a chat operation", 4)
	if b := p.sessions["chat:B"]; b.CopiesOf != ([2]string{}) {
		t.Fatalf("copies recorded without the branch point: %+v", b.Copies)
	}
	observeA(row(0, "user", "ua", "", "input"), row(1, "char", "aa", "g1", "reply"))
	loads("the parent's own observation after it was let go of", 5)
	for i := 0; i < 3; i++ {
		observeB(read)
	}
	loads("a parent with the branch point", 6)
	b := p.sessions["chat:B"]
	if b.BranchOf != ([2]string{"chat:A", "c:aa"}) || b.CopiesOf != b.BranchOf || len(b.Copies) != 1 {
		t.Fatalf("branch of %v, copies of %v: %+v", b.BranchOf, b.CopiesOf, b.Copies)
	}
	if len(p.unmatched) != 0 {
		t.Fatalf("still unmatched: %v", p.unmatched)
	}
}
