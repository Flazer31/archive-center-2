package main

import (
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/pipeline"
)

// A chat to attach that is not stored (never seen, seen only by a read that
// kept it empty in memory, or deleted) is refused as not found, and the past
// attached before stays as it was; only a detach takes it away.
func TestM101AttachMissingSourceKeepsThePast(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	u2GenerateHTTP(t, db, u2LoadHTTP(t, pipe, "Y", 1))
	h := attachHandler(pipe, db, nil)
	attached := attOne("Y", 1, 2, false)
	if got := attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","chats":["Y"]}`, 200); !reflect.DeepEqual(got, attached) {
		t.Fatalf("attach %+v", got)
	}
	// read once, so the pipeline holds an empty chat of this name
	if err := pipe.WithSession("chat:blank", func(*lifecycle.Session) {}); err != nil {
		t.Fatal(err)
	}
	u2LoadHTTP(t, pipe, "Z", 2)
	u2Post(t, chatOpsHandler(pipe, db, nil, nil), "/chats/delete", `{"chat_id":"Z"}`)

	for _, body := range []string{
		`{"chat_id":"X","chats":["never"]}`,
		`{"chat_id":"X","chats":["blank"]}`,
		`{"chat_id":"X","chats":["Z"]}`,
		`{"chat_id":"X","chats":["blank"],"dry_run":true}`,
		`{"chat_id":"X","chats":["blank"],"confirm_trailing":true}`,
		`{"chat_id":"X","chats":["Y","blank"]}`,
	} {
		a := callMem(t, h, "POST", "/chats/attach", body)
		if a.Code != 404 || !strings.Contains(a.Raw, "chat_not_found") {
			t.Fatalf("%s: %d %s", body, a.Code, a.Raw)
		}
		if n := attPastRows(t, db, "chat:X"); n != 1 {
			t.Fatalf("%s left %d stored turns of the past, want 1", body, n)
		}
		if got := attCall(t, h, "GET", "/chats/attach?chat_id=X", "", 200); !reflect.DeepEqual(got, attached) {
			t.Fatalf("%s changed the attached past: %+v", body, got)
		}
	}

	// a chat with only an attached past is stored: it can be read as a past
	if got := attCall(t, h, "POST", "/chats/attach", `{"chat_id":"W","chats":["X"]}`, 200); got.Turns != 1 {
		t.Fatalf("a chat with only a past: %+v", got)
	}
	if got := attCall(t, h, "POST", "/chats/attach", `{"chat_id":"X","detach":true}`, 200); len(got.Chats) != 0 || attPastRows(t, db, "chat:X") != 0 {
		t.Fatalf("detach %+v", got)
	}
}
