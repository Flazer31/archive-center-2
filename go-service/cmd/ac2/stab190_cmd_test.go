package main

import (
	"encoding/json"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

func TestStab190SameRequestUsesCurrentDeliverySettings(t *testing.T) {
	const chat = "settings-replay"
	h := hudFixture(t, "", 0)
	scope, _ := injectionSeed(t, h, chat)
	injectionSave(t, h.db, scope[0].Source, `{
		"elapsed_days":0,
		"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"도윤","type":"person"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","slot":"약속","mode":"상태","body":"리나는 해 지기 전에 돌아오겠다고 약속했다"},
			{"id":"m2","kind":"fact","about":"n1","slot":"비밀","mode":"상태","body":"리나는 왕녀다","hide_from":["n2"]}
		],
		"body_events":[{"kind":"period_start","who":"n1"}]
	}`)
	srv := observe.NewServer(store.RawSink{DB: h.db})
	srv.After = h.pipe
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)

	var prints []store.TextPrint
	for _, line := range []string{"입력 2", "응답 2", "리나의 약속과 생각"} {
		n, hash := ingest.Fingerprint(line)
		prints = append(prints, store.TextPrint{Len: n, H: hash})
	}
	ask := func(t *testing.T, back []string) injectAnswer {
		t.Helper()
		req, err := json.Marshal(map[string]any{"chat_id": chat, "payload": prints, "handed_back": back})
		if err != nil {
			t.Fatal(err)
		}
		a := callMem(t, inject, "POST", "/memory/inject", string(req))
		if a.Code != 200 {
			t.Fatalf("inject: %d %s", a.Code, a.Raw)
		}
		var answer injectAnswer
		if err := json.Unmarshal([]byte(a.Raw), &answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}

	for _, tc := range []struct {
		name   string
		change func() error
		usage  func(injectAnswer) int
	}{
		{"body tracking off", func() error { return h.db.SetBodyTracking(body.Toggles{}) }, func(a injectAnswer) int { return a.BodyChars }},
		{"general budget lowered", func() error { return h.db.SetMemoryBudgets(0, store.DefaultSecretChars) }, func(a injectAnswer) int { return a.Chars }},
		{"secret budget lowered", func() error { return h.db.SetMemoryBudgets(store.DefaultMemoryChars, 0) }, func(a injectAnswer) int { return a.SecretChars }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := h.db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
				t.Fatal(err)
			}
			if err := h.db.SetMemoryBudgets(store.DefaultMemoryChars, store.DefaultSecretChars); err != nil {
				t.Fatal(err)
			}
			first := ask(t, nil)
			back := first.prints()[0]
			if first.DeliveryID == 0 || len(back) == 0 || tc.usage(first) == 0 {
				t.Fatalf("fixture did not deliver the relevant content: %+v", first.Delivery)
			}
			if again := ask(t, back); again.DeliveryID != first.DeliveryID {
				t.Fatalf("retry with unchanged settings used delivery %d, want %d", again.DeliveryID, first.DeliveryID)
			}
			if err := tc.change(); err != nil {
				t.Fatal(err)
			}
			fresh := ask(t, back)
			if fresh.DeliveryID == 0 || fresh.DeliveryID == first.DeliveryID || tc.usage(fresh) != 0 {
				t.Fatalf("retry after setting change used delivery %d (previous %d) with %d chars", fresh.DeliveryID, first.DeliveryID, tc.usage(fresh))
			}
		})
	}
}
