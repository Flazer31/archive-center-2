package store

import (
	"encoding/json"
	"fmt"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
)

// A chat observed without any turn is not a stored chat, but what was applied
// to it is read back: an older view that comes after a restart is skipped,
// also once an earlier story is attached to the chat.
func TestPolishAnEmptyChatsProgressIsReadBack(t *testing.T) {
	db := testDB(t)
	view := func(p *pipeline.Pipeline, seq int, rows string) {
		t.Helper()
		if _, err := p.Process([]observe.Record{{Event: json.RawMessage(fmt.Sprintf(`{"boot_id":"b","seq":%d,"hook":"load","stored_chat":{"chat_id":"A","rows":[%s]}}`, seq, rows))}}); err != nil {
			t.Fatal(err)
		}
	}
	input := `{"i":0,"role":"user","chat_id":"u1","data":{"text":"input"}}`
	loaded := func(found bool, seq int64, turns int) *lifecycle.Session {
		t.Helper()
		s, ok, err := db.LoadSession("chat:A")
		if err != nil || ok != found || s == nil || s.Progress["b"] != seq*4 || len(s.Turns) != turns {
			t.Fatalf("found %v, %v: %+v", ok, err, s)
		}
		return s
	}
	if s, ok, err := db.LoadSession("chat:A"); s != nil || ok || err != nil {
		t.Fatalf("a chat never observed: %+v %v %v", s, ok, err)
	}

	view(pipeline.New(db), 5, "")
	loaded(false, 5, 0)
	p := pipeline.New(db)
	view(p, 4, input)
	loaded(false, 5, 0)
	_ = p.Locked(func(l pipeline.Locked) error {
		if s, found, err := l.Session("chat:A"); s != nil || found || err != nil {
			t.Errorf("an empty chat is a stored one for a chat operation: %v %v", found, err)
		}
		return nil
	})

	if err := db.SetPast("chat:A", []lifecycle.PastTurn{{From: "chat:P", Source: `{}`}}); err != nil {
		t.Fatal(err)
	}
	loaded(true, 5, 0)
	view(pipeline.New(db), 4, input)
	loaded(true, 5, 0)
	view(pipeline.New(db), 6, input)
	if s := loaded(true, 6, 1); len(s.Past) != 1 {
		t.Fatalf("the attached past: %+v", s.Past)
	}
}
