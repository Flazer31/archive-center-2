package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// 2.2 B2: what the plugin observed on the first message reaches the views:
// the previous answer's usage by its delivery, an explicit 0 apart from a
// count not told, and PocketRisu's moved system messages, the guide sent
// last included. Without the fields (an older plugin) nothing is claimed.
func TestCacheObservationsReachTheViews(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "OBS")
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	ask := func(first map[string]any, roles ...string) (int64, map[string]any) {
		t.Helper()
		first["role"] = roles[0]
		messages, payload := []map[string]any{first}, []store.TextPrint{cachePrint(roles[0], "글 0")}
		for i, role := range roles[1:] {
			messages = append(messages, map[string]any{"role": role})
			payload = append(payload, cachePrint(role, fmt.Sprintf("글 %d", i+1)))
		}
		payload[len(payload)-1] = cachePrint("user", "리나의 약속과 생각")
		body, err := json.Marshal(map[string]any{"chat_id": "OBS", "input": "리나의 약속과 생각", "payload": payload, "placement_messages": messages})
		if err != nil {
			t.Fatal(err)
		}
		a := callMem(t, inject, "POST", "/memory/inject", string(body))
		if a.Code != 200 || a.V["block"] == "" {
			t.Fatalf("inject: %d %s", a.Code, a.Raw)
		}
		id := int64(a.V["delivery_id"].(float64))
		return id, h.st.requests.cacheView("OBS", id)
	}
	usage := func(id int64, cached any) map[string]any {
		return map[string]any{"cache_monitor": true, "cache_usage": map[string]any{"delivery_id": id, "cached_input_tokens": cached, "input_tokens": 100}}
	}
	talk := []string{"system", "user", "assistant", "user"}

	first, v := ask(map[string]any{}, talk...)
	if v["usage_status"] != "off" || v["system_hoist_risk"] != false {
		t.Fatalf("an older plugin: %+v", v)
	}
	second, v := ask(usage(first, 0), talk...)
	got, _ := v["usage"].(*memory.MeasuredCacheUsage)
	if v["usage_status"] != "attributed" || got == nil || got.DeliveryID != first || got.CachedInputTokens == nil || *got.CachedInputTokens != 0 || *got.InputTokens != 100 {
		t.Fatalf("the previous answer's explicit 0: %+v usage %+v", v, got)
	}
	_, v = ask(usage(second, nil), talk...)
	if v["usage_status"] != "unreported" {
		t.Fatalf("a count not told: %+v", v)
	}
	_, v = ask(usage(first, 40), talk...)
	if v["usage_status"] != "unattributed" {
		t.Fatalf("an older delivery's usage: %+v", v)
	}
	_, v = ask(map[string]any{"cache_monitor": true}, talk...)
	if v["usage_status"] != "unreported" {
		t.Fatalf("monitor on, nothing read: %+v", v)
	}

	hoist := func(host, name string, roles ...string) any {
		t.Helper()
		_, v := ask(map[string]any{"host": host, "provider": name}, roles...)
		return v["system_hoist_risk"]
	}
	for _, name := range []string{"claude", "gemini"} {
		if hoist("PocketRisu", name, talk...) != true {
			t.Fatalf("%s: memory after the talk is moved", name)
		}
		if hoist("", name, talk...) != false {
			t.Fatalf("%s: a host not known is not PocketRisu", name)
		}
		if hoist("PocketRisu", name, "system", "user") != false {
			t.Fatalf("%s: memory right after the leading system stays", name)
		}
	}
	if hoist("PocketRisu", "openai", talk...) != false {
		t.Fatal("OpenAI keeps system messages in place")
	}
	f := newNarrFake(t)
	f.guide = `{"beats":[{"part":"opening","text":"리나가 시계를 본다","refs":["D"]}]}`
	narrSet(t, h, f, store.GuideStrong, store.InputOff, store.DefaultGuideChars)
	for _, name := range []string{"claude", "gemini"} {
		if hoist("PocketRisu", name, "system", "user") != true {
			t.Fatalf("%s: the guide sent last is moved", name)
		}
	}
}
