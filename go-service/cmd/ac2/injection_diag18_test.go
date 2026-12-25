package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestInjectionTraceChangesHTTP(t *testing.T) {
	db := modelsDB(t)
	save := func(chat, id string) int64 {
		t.Helper()
		deliveryID, err := db.SaveDeliveryTrace("chat:"+chat, time.Now(), store.DeliverySummary{
			IDs: []string{id}, Input: "private-input-sentinel",
		}, "private-block-sentinel", nil)
		if err != nil {
			t.Fatal(err)
		}
		return deliveryID
	}
	a := save("A", "only-A")
	save("B", "only-B")
	latest := save("A", "latest-A")
	st := &status{db: db}
	srv := observe.NewServer(store.RawSink{DB: db})
	srv.Token = observe.FixedToken("trace-test-token")
	srv.Routes = map[string]http.HandlerFunc{}
	registerV2(srv, map[string]http.HandlerFunc{"/injection/trace": st.traceHandler()}, &hud{}, st, &maintenance{})
	server := httptest.NewServer(srv.Public())
	defer server.Close()
	get := func(query, token string, wantStatus int) json.RawMessage {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+"/v2/memories/trace?"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(observe.TokenHeader, token)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var raw json.RawMessage
		if err := json.NewDecoder(res.Body).Decode(&raw); err != nil || res.StatusCode != wantStatus {
			t.Fatalf("HTTP %d: %s (%v)", res.StatusCode, raw, err)
		}
		return raw
	}
	token := srv.Token.Value()
	get("chat_id=A&view=changes&limit=50", "", http.StatusUnauthorized)
	get("view=changes&limit=50", token, http.StatusBadRequest)
	check := func(chat string, raw json.RawMessage) store.DeliveryChanges {
		t.Helper()
		for _, forbidden := range []string{"only-B", "private-input-sentinel", "private-block-sentinel", `"summary"`, `"trace"`} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("unexpected content %q: %s", forbidden, raw)
			}
		}
		var out struct {
			Chat    string                `json:"chat"`
			Changes store.DeliveryChanges `json:"changes"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.Chat != chat {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return out.Changes
	}
	read := func(chat, limit string) store.DeliveryChanges {
		t.Helper()
		return check(chat, get("chat_id="+chat+"&view=changes"+limit, token, http.StatusOK))
	}
	full := read("A", "&limit=50")
	if full.WindowLimit != 50 || full.RawDeliveries != 2 || full.CollapsedTurns != 2 || full.Turns[0].DeliveryID != a ||
		full.Turns[1].DeliveryID != latest || len(full.Steps) != 1 || len(full.Steps[0].Entered) != 1 || full.Steps[0].Entered[0] != "latest-A" {
		t.Fatalf("chat A: %+v", full)
	}
	// The screen always reads 50; the operation itself takes a limit.
	single := callMem(t, st.traceHandler(), "GET", "/injection/trace?chat_id=A&view=changes&limit=1", "")
	if single.Code != http.StatusOK {
		t.Fatalf("limit=1: %d %s", single.Code, single.Raw)
	}
	one := check("A", json.RawMessage(single.Raw))
	if one.RawDeliveries != 1 || one.Turns[0].DeliveryID != latest || len(one.Steps) != 0 {
		t.Fatalf("limit=1: %+v", one)
	}
	empty := read("missing", "")
	if empty.WindowLimit != 50 || empty.RawDeliveries != 0 || empty.Turns == nil || empty.Steps == nil || empty.Repeats == nil || empty.Flickers == nil {
		t.Fatalf("empty chat: %+v", empty)
	}
}
