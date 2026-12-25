package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
)

func TestM76BootIDFitsAnyChatID(t *testing.T) {
	seen := map[string]string{}
	for _, chat := range []string{"X", "x", strings.Repeat("a", 52), strings.Repeat("a", 53), strings.Repeat("a", 180), strings.Repeat("긴 채팅", 40)} {
		id := hypaBootID(chat)
		if n := utf8.RuneCountInString(id); n > 64 || !strings.HasPrefix(id, "hypa-import:") {
			t.Errorf("%q: boot id %q has %d characters", chat, id, n)
		}
		if id != hypaBootID(chat) {
			t.Errorf("%q: the boot id changes", chat)
		}
		if other, ok := seen[id]; ok {
			t.Errorf("%q and %q share a boot id", chat, other)
		}
		seen[id] = chat
	}
}

// A chat id of 53 characters or more made a boot id over the 64 its column
// holds: the preview passed and the import failed. Both now tell one id, and
// the import stores under it, a second time too.
func TestM76LongChatIDImports(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	srv := observe.NewServer(store.RawSink{DB: db})
	srv.After = pipe
	h := hypaHandler(pipe, generate.NewWorker(db, nil, "", 0), db, srv)
	for i, chat := range []string{strings.Repeat("a", 53), strings.Repeat("가", 60), "short"} {
		question, reply := memRow(0, "user", fmt.Sprintf("u%d", i), "", "질문"), memRow(1, "char", fmt.Sprintf("a%d", i), "", "대답")
		if _, err := pipe.Process([]observe.Record{attEvent(i+1, "load", chat, question, reply)}); err != nil {
			t.Fatal(err)
		}
		post := func(text string, dry bool) map[string]any {
			t.Helper()
			a := callMem(t, h, "POST", "/memory/hypa", fmt.Sprintf(`{"chat_id":%q,"summaries":[{"text":%q}],"dry_run":%t}`, chat, text, dry))
			if a.Code != 200 {
				t.Fatalf("%q dry=%t: %d %s", chat, dry, a.Code, a.Raw)
			}
			return a.V
		}
		preview := post("첫 요약", true)
		if _, ok, err := db.LoadSession("chat:" + hypaChat(chat)); ok || err != nil {
			t.Fatalf("%q: the preview stored a chat (%v)", chat, err)
		}
		for _, text := range []string{"첫 요약", "바뀐 요약"} {
			done := post(text, false)
			if done["boot_id"] != preview["boot_id"] || done["boot_id"] != hypaBootID(chat) || done["hypa_chat"] != "hypa:"+chat {
				t.Fatalf("%q: import %v, preview %v", chat, done, preview)
			}
		}
		stored, ok, err := db.LoadSession("chat:" + hypaChat(chat))
		if err != nil || !ok {
			t.Fatalf("%q: not stored: %v", chat, err)
		}
		if len(stored.Progress) != 1 || stored.Progress[hypaBootID(chat)] == 0 {
			t.Fatalf("%q: stored under %v", chat, stored.Progress)
		}
	}
}
