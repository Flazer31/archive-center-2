package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func TestDeliveryDateReplayRevision(t *testing.T) {
	// Empty session names allow ScopeRevisionMark to exercise its source
	// hashing without a database. The latest input and payload stay fixed.
	previous := memory.Source{Turn: 1, Members: []memory.SourceMember{{Data: "[2028-03-18 Saturday]"}},
		Responses: []memory.SourceResponse{{Seq: 1, Data: "Date: 2028-03-18 (Sat)"}}}
	pending := memory.Source{Turn: 2, Members: []memory.SourceMember{{Data: "Where are we?"}},
		Dates: map[string]string{"date": "2028-03-18"}}
	scope := []memory.ScopedTurn{{Source: previous}, {Source: pending}}
	var db store.DB
	revision := func() string {
		t.Helper()
		r, err := db.ScopeRevisionMark(t.Context(), scope)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	beforeScope, beforeDates := revision(), storyDatesRevision(scope)
	scope[1].Source.Dates = map[string]string{"date": "2028-03-18"}
	if revision() != beforeScope || storyDatesRevision(scope) != beforeDates {
		t.Fatal("equivalent scope changed the replay key")
	}
	for _, value := range []string{"2028-03-19", "2028-03-18 Saturday"} {
		scope[1].Source.Dates = map[string]string{"date": value}
		if revision() != beforeScope || storyDatesRevision(scope) == beforeDates {
			t.Fatalf("unanswered date variable %q did not independently invalidate replay", value)
		}
	}
	scope[1].Source = pending
	scope[0].Source.Members = []memory.SourceMember{{Data: "[2028-03-18 Friday]"}}
	if revision() == beforeScope || storyDatesRevision(scope) != beforeDates {
		t.Fatal("weekday-only user header edit did not invalidate the scope revision")
	}
	scope[0].Source = previous
	scope[0].Source.Responses = []memory.SourceResponse{{Seq: 1, Data: "Date: 2028-03-18 (Fri)"}}
	if revision() == beforeScope || storyDatesRevision(scope) != beforeDates {
		t.Fatal("weekday-only response header edit did not invalidate the scope revision")
	}
}

func TestDeliveryDateReplayFromIngest(t *testing.T) {
	h := hudFixture(t, "", 0)
	handler := injectHandler(nil, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	const input = "동쪽 문이 열렸나요?"
	const header = "현재 날짜: 2028/03/18"
	for i, tc := range []struct{ name, raw, stored string }{
		{"Korean", "2028년 3월 18일 (토)", "2028/03/18 (토)"},
		{"English", "2028-03-18 Saturday", "2028/03/18 (Sat)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := "Weekday" + tc.name
			rows := []string{
				memRow(0, "user", chat+"-u1", "", "성문에 도착했다."),
				memRow(1, "char", chat+"-a1", "g1", "동쪽 문이 잠겼다."),
				memRow(2, "user", chat+"-u2", "", "성문 근처에서 기다린다."),
				memRow(3, "char", chat+"-a2", "g2", "Date: 2028-03-18 (토)\n근처에서 쉬었다."),
				memRow(4, "user", chat+"-u3", "", input),
			}
			apply := func(seq int, raw, want string) []memory.ScopedTurn {
				t.Helper()
				event := attEvent(seq, "beforeRequest", chat, rows...)
				event.Event = json.RawMessage(strings.Replace(string(event.Event), `"rows":`,
					fmt.Sprintf(`"scriptstate":{"clock":{"type":"string","text":%q}},"rows":`, raw), 1))
				if _, err := h.pipe.Process([]observe.Record{event}); err != nil {
					t.Fatal(err)
				}
				var scope []memory.ScopedTurn
				if err := h.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) {
					scope = memory.ScopeOf(s)
				}); err != nil {
					t.Fatal(err)
				}
				if len(scope) != 3 || scope[2].Source.Dates["clock"] != want {
					t.Fatalf("observed scope = %+v, want pending clock %q", scope, want)
				}
				return scope
			}
			ask := func(back []string, date string) injectAnswer {
				t.Helper()
				raw, err := json.Marshal(map[string]any{"chat_id": chat, "handed_back": back,
					"payload": []store.TextPrint{cachePrint("user", input)}})
				if err != nil {
					t.Fatal(err)
				}
				r := callMem(t, handler, "POST", "/memory/inject", string(raw))
				var a injectAnswer
				if r.Code != 200 || json.Unmarshal([]byte(r.Raw), &a) != nil || a.DeliveryID == 0 ||
					len(a.IDs) != 1 || !strings.Contains(a.Block, "\n"+date+"\n") || len(a.prints()[0]) == 0 {
					t.Fatalf("expected one memory with %q, got %d %s", date, r.Code, r.Raw)
				}
				return a
			}
			before := apply(2*i+1, tc.raw, tc.stored)
			injectionSave(t, h.db, before[0].Source, `{"memories":[{"id":"m1","kind":"event","body":"동쪽 문이 잠겼다."}]}`)
			scopeMark := func(scope []memory.ScopedTurn) string {
				t.Helper()
				mark, err := h.db.ScopeRevisionMark(t.Context(), scope)
				if err != nil {
					t.Fatal(err)
				}
				return mark
			}
			beforeMark, beforeDates := scopeMark(before), storyDatesRevision(before)
			first := ask(nil, header+" (토)")
			if retry := ask(first.prints()[0], header+" (토)"); retry.DeliveryID != first.DeliveryID {
				t.Fatalf("unchanged date did not replay: %d vs %d", retry.DeliveryID, first.DeliveryID)
			}
			after := apply(2*i+2, "2028년 3월 18일 (금)", "2028/03/18 (금)")
			if beforeMark != scopeMark(after) || beforeDates == storyDatesRevision(after) {
				t.Fatal("the weekday edit must change the date revision independently of the scope revision")
			}
			edited := ask(first.prints()[0], header)
			if edited.DeliveryID == first.DeliveryID {
				t.Fatal("weekday edit reused the handed-back delivery")
			}
		})
	}
}
