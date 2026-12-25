package ingest

import (
	"encoding/json"
	"slices"
	"testing"
)

// The chats read without the rows are the ones the event is applied to.
func TestPolishSessionKeysWithoutTheRows(t *testing.T) {
	for _, c := range []struct {
		event string
		want  []string
	}{
		{`{"hook":"beforeRequest","stored_chat":{"chat_id":"A","rows":[{"i":0,"role":"user","data":{"text":"x"}}]}}`, []string{"chat:A"}},
		{`{"hook":"load","coords":{"character_index":1,"chat_index":2},"stored_chat":{"rows":[]}}`, []string{"coord:1/2"}},
		{`{"hook":"output","listener":{"character_index":3,"chat_index":4},"event_chat":{"chat_id":"A","rows":[]},"reread_chat":{"chat_id":"B","rows":[]}}`, []string{"chat:A", "chat:B"}},
		{`{"hook":"output","listener":{"character_index":3},"event_chat":{"chat_id":"A","rows":[]},"reread_chat":{"chat_id":"A","rows":[]}}`, []string{"chat:A"}},
		{`{"hook":"output","listener":{"character_index":3},"event_chat":{"rows":[]},"reread_chat":{"missing":true}}`, []string{"coord:3/-1"}},
		{`{"hook":"load","stored_chat":{"chat_id":"A","error":"delta","delta":{"base_seq":1,"order":[],"count":0,"vars_removed":[],"digest":""},"rows":[]}}`, []string{"chat:A"}},
		{`{"hook":"load","stored_chat":{"chat_id":"A","error":"no permission"}}`, nil},
		{`{"hook":"input"}`, nil},
		{`{"hook":`, nil},
	} {
		if got := SessionKeysOf(json.RawMessage(c.event)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.event, got, c.want)
		}
		if e, err := Decode(json.RawMessage(c.event)); err == nil && !slices.Equal(e.SessionKeys(), c.want) {
			t.Errorf("%s: applied to %v, want %v", c.event, e.SessionKeys(), c.want)
		}
	}
}
