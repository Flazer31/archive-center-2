package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
)

// D1-2: attaching a past that already reads the chat (B -> A -> B, or
// through a third chat) is refused with 400 past_cycle, on a dry run too,
// and nothing is attached.
func TestStab190AttachPastCycle(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	for i, chat := range []string{"X", "Y", "Z"} {
		if _, err := p.Process([]observe.Record{attEvent(i+1, "load", chat, memRow(0, "user", chat+"u", "", chat+" 시작"), memRow(1, "char", chat+"a", "", chat+" 이야기"))}); err != nil {
			t.Fatal(err)
		}
	}
	h := attachHandler(p, db, nil)
	refused := func(body string) {
		t.Helper()
		r := httptest.NewRecorder()
		h(r, httptest.NewRequest("POST", "/chats/attach", strings.NewReader(body)))
		if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "past_cycle") {
			t.Fatalf("%s: %d %s, want 400 past_cycle", body, r.Code, r.Body.String())
		}
	}
	refused(`{"chat_id":"X","chats":["X"],"dry_run":true}`)
	refused(`{"chat_id":"X","chats":["X"]}`)
	attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","chats":["Y"]}`, 200)
	refused(`{"chat_id":"Y","chats":["X"],"dry_run":true}`)
	refused(`{"chat_id":"Y","chats":["X"]}`)
	attCall(t, h, "POST", "/chats/attach", `{"chat_id":"Z","chats":["X"]}`, 200)
	refused(`{"chat_id":"Y","chats":["Z"]}`)
	if got := attCall(t, h, "GET", "/chats/attach?chat_id=Y", "", 200); len(got.Chats) != 0 {
		t.Fatalf("a refused past was attached: %+v", got)
	}
}
