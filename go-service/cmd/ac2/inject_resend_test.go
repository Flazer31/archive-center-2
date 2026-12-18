package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// 1.4 I081: RisuAI calls the request hook again for each provider retry
// (request.ts: the replacer runs inside the retry loop), and the request then
// still holds this plugin's messages and the input as improved. Production
// /memory/inject answers such a resend, at the same turn and input and with
// exactly the kept answer's messages, with that answer again (no second
// publisher call, the same block and guide, placed in the request as it is
// now); a resend never gets another input improvement; every other request
// is answered anew as before.
func TestResentRequestGetsTheSameAnswer(t *testing.T) {
	h := hudFixture(t, "", 0)
	srv := narrSeed(t, h, "R")
	narrSeed(t, h, "R2")
	f := newNarrFake(t)
	f.guide = `{"connections":[{"text":"리나의 약속이 아직 남았다","refs":["L1"]}]}`
	f.input = `{"input":"리나에게 약속을 묻는다"}`
	narrSet(t, h, f, store.GuideWeak, store.InputClarify, store.DefaultGuideChars)
	inject := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return nil }, h.st)
	roles := func(rs ...string) []memory.PayloadMessage {
		out := []memory.PayloadMessage{}
		for _, r := range rs {
			out = append(out, memory.PayloadMessage{Role: r})
		}
		return out
	}
	plain := roles("system", "user", "assistant", "user")
	ask := func(chat string, back []string, placement []memory.PayloadMessage) memAnswer {
		t.Helper()
		prints := []store.TextPrint{}
		for _, text := range []string{"입력 2", "응답 2", "리나의 약속과 생각"} {
			n, hash := ingest.Fingerprint(text)
			prints = append(prints, store.TextPrint{Len: n, H: hash})
		}
		body, _ := json.Marshal(map[string]any{"chat_id": chat, "input": "리나의 약속과 생각", "payload": prints, "handed_back": back, "placement_messages": placement})
		a := callMem(t, inject, "POST", "/memory/inject", string(body))
		if a.Code != 200 {
			t.Fatalf("inject: %d %s", a.Code, a.Raw)
		}
		return a
	}
	// the fingerprints the plugin reads back from the messages it put in
	// (text mode: the block and the guide parts, and the improved input it
	// finds in the request)
	sent := func(a memAnswer) []string {
		var out []string
		after, before := guideOf(a)
		for _, m := range []struct{ text, title string }{{a.V["block"].(string), store.BlockTitle}, {after, store.GuideTitle}, {before, store.GuideTitle}} {
			if h := titlePrint(m.text, m.title); h != "" {
				out = append(out, h)
			}
		}
		if rw, _ := a.V["input_rewrite"].(map[string]any); rw != nil {
			_, to := ingest.Fingerprint(rw["to"].(string))
			_, from := ingest.Fingerprint(rw["from"].(string))
			out = append(out, rewritePrint+to+":"+from)
		}
		return out
	}
	index := func(a memAnswer) float64 { return a.V["placement"].(map[string]any)["index"].(float64) }

	first := ask("R", nil, plain)
	if n := len(f.take()); n != 2 {
		t.Fatalf("first request: %d publisher calls, want 2 (guide, input)", n)
	}
	back := sent(first)
	if len(back) != 3 || first.V["input_rewrite"] == nil {
		t.Fatalf("fixture: want a block, a guide and an improved input, got %v: %s", back, first.Raw)
	}

	again := ask("R", back, plain)
	if n := len(f.take()); n != 0 {
		t.Fatalf("resend: %d publisher calls, want 0", n)
	}
	if again.V["block"] != first.V["block"] || fmt.Sprint(again.V["guide"]) != fmt.Sprint(first.V["guide"]) {
		t.Fatalf("resend answer differs:\n%s\n%s", first.Raw, again.Raw)
	}
	if index(again) != index(first) || again.V["delivery_id"] != first.V["delivery_id"] || again.V["window"] != first.V["window"] {
		t.Fatalf("identical resend changed the delivery, window or placement: %s", again.Raw)
	}
	if again.V["input_rewrite"] != nil {
		t.Fatalf("a resend must not improve the input again: %v", again.V["input_rewrite"])
	}
	// A request trigger adding a placement-only prefix makes a new delivery.
	prefixed := ask("R", back, append(roles("system"), plain...))
	if n := len(f.take()); n != 1 || prefixed.V["delivery_id"] == first.V["delivery_id"] ||
		index(prefixed) != index(first)+1 || prefixed.V["input_rewrite"] != nil || prefixed.V["window"] != first.V["window"] {
		t.Fatalf("placement-only prefix: %d calls, %s", n, prefixed.Raw)
	}

	// negative: a request without the plugin's messages (a reroll, a new
	// request) is made anew, input improvement included
	if a := ask("R", nil, plain); len(f.take()) != 2 || a.V["input_rewrite"] == nil {
		t.Fatal("a request without the plugin's messages must be answered anew, input improved")
	}
	// negative: another request B came in between with another guide; A's
	// resend (A's guide, not B's) is answered anew, never with B's answer,
	// and without a second input improvement over A's
	f.guide = `{"connections":[{"text":"리나가 약국 일을 걱정한다","refs":["L2"]}]}`
	bAnswer := ask("R", nil, plain)
	f.take()
	if guideAfter(bAnswer) == guideAfter(first) {
		t.Fatal("fixture: B's guide equals A's")
	}
	c := ask("R", back, plain)
	if n := len(f.take()); n != 1 || c.V["input_rewrite"] != nil {
		t.Fatalf("a resend carrying another answer's messages: %d calls (want the guide only), rewrite %v", n, c.V["input_rewrite"])
	}
	// that answer made anew is resent in turn (its messages, A's improved
	// input still in the request): reused, no call
	if ask("R", append(sent(c), back[len(back)-1]), plain); len(f.take()) != 0 {
		t.Fatal("the answer made anew for a request holding an improved input must be reused on its resend")
	}
	// negative: B with the same block and guide but another improvement;
	// A's resend (A's improvement in the request) is answered anew, its
	// improvement not overwritten
	f.guide = `{"connections":[{"text":"리나의 약속이 아직 남았다","refs":["L1"]}]}`
	f.input = `{"input":"리나에게 생각을 묻는다"}`
	b2 := ask("R", nil, plain)
	f.take()
	if guideAfter(b2) != guideAfter(first) || b2.V["block"] != first.V["block"] {
		t.Fatal("fixture: B2 must share A's block and guide")
	}
	if c := ask("R", back, plain); len(f.take()) != 1 || c.V["input_rewrite"] != nil {
		t.Fatalf("a resend with another improvement than the kept one: rewrite %v", c.V["input_rewrite"])
	}
	// the request holds only the improved input (no memory or guide message
	// came back): no improvement over it
	if c := ask("R", back[2:], plain); len(f.take()) != 1 || c.V["input_rewrite"] != nil {
		t.Fatalf("a request holding only the improved input: rewrite %v", c.V["input_rewrite"])
	}
	// an improvement of another text than this turn's input (a user-role
	// preset equal to an earlier improved input): the input is improved
	_, other := ingest.Fingerprint("다른 입력")
	if c := ask("R", []string{rewritePrint + "0000000000000000:" + other}, plain); len(f.take()) != 2 || c.V["input_rewrite"] == nil {
		t.Fatalf("an improvement of another text must not stop this input's: %v", c.V["input_rewrite"])
	}
	// the plugin's messages came back but the input not improved (a trigger
	// put the user's text back): the input is improved as usual
	fresh := ask("R", nil, plain)
	f.take()
	if c := ask("R", sent(fresh)[:2], plain); len(f.take()) != 2 || c.V["input_rewrite"] == nil {
		t.Fatalf("a request without the improved input must get one: %v", c.V["input_rewrite"])
	}
	// negative: the input edited since (the same host row): made anew
	cur := ask("R", nil, plain)
	f.take()
	rows := []string{memRow(6, "user", "R-current", "", "리나의 약속과 생각을 다시 묻는다")}
	if _, err := h.pipe.Process([]observe.Record{memEvent(9, "beforeRequest", "R", append(seedRows("R"), rows...)...)}); err != nil {
		t.Fatal(err)
	}
	// (the old improvement is of another text: the new input is improved)
	if c := ask("R", sent(cur), plain); len(f.take()) != 2 || c.V["input_rewrite"] == nil {
		t.Fatal("a resend after the input changed must be answered anew, the new input improved")
	}
	// negative: a resend in a chat with no answer kept is made anew
	if ask("R2", back, plain); len(f.take()) != 1 {
		t.Fatal("a resend with nothing kept for its chat must be answered anew")
	}
}

func TestInjectResendWindowAndPlacement(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, chatKey = "ReplayWindow", "chat:ReplayWindow"
	srv := narrSeed(t, h, chat)
	var scope []memory.ScopedTurn
	if err := h.pipe.WithSession(chatKey, func(s *lifecycle.Session) {
		// The seed observes the history in one request. Confirm turns 2 and 3
		// as completed history before saving their memories.
		for _, turn := range s.ActiveTurns()[1:3] {
			turn.Confirmed = true
			for _, reply := range turn.Responses {
				reply.Revisions[len(reply.Revisions)-1].Confirmed = true
			}
		}
		if err := h.db.SaveSession(s, nil, nil); err != nil {
			t.Fatal(err)
		}
		scope = memory.ScopeOf(s)
	}); err != nil {
		t.Fatal(err)
	}
	const older = "The second turn introduced an amber compass."
	const latest = "The third turn recovered a silver lantern."
	// Pin the probes so their presence depends on the window, independent of ranking.
	for i, body := range []string{older, latest} {
		ids := injectionSave(t, h.db, scope[i+1].Source, `{"memories":[{"id":"m1","kind":"event","body":"`+body+`"}]}`)
		if _, err := h.db.SetMemoryHold(chatKey, ids["memories/0"], store.HoldPin); err != nil {
			t.Fatal(err)
		}
	}
	fake := newNarrFake(t)
	fake.guide = `{"connections":[{"text":"리나의 약속을 떠올린다","refs":["L1"]}]}`
	narrSet(t, h, fake, store.GuideWeak, store.InputOff, store.DefaultGuideChars)
	var embeds atomic.Int32
	embedding := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embeds.Add(1)
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0,0]}]}`)
	}))
	defer embedding.Close()
	embed, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "openai", URL: embedding.URL, Model: "text-embedding-3-small", Key: "local only"})
	if err != nil {
		t.Fatal(err)
	}
	handler := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return embed }, h.st)
	ask := func(payload []store.TextPrint, messages []memory.PayloadMessage, back []string) injectAnswer {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"chat_id": chat, "payload": payload, "placement_messages": messages, "handed_back": back})
		if err != nil {
			t.Fatal(err)
		}
		r := callMem(t, handler, "POST", "/memory/inject", string(raw))
		var a injectAnswer
		if r.Code != 200 || json.Unmarshal([]byte(r.Raw), &a) != nil || a.DeliveryID == 0 {
			t.Fatalf("inject: %d %s", r.Code, r.Raw)
		}
		return a
	}
	a1 := cachePrint("assistant", scope[1].Source.Responses[0].Data)
	a2 := cachePrint("assistant", scope[2].Source.Responses[0].Data)
	user := cachePrint("user", "리나의 약속과 생각")
	payload := []store.TextPrint{a1, a2, user}
	messages := []memory.PayloadMessage{{Role: "assistant"}, {Role: "assistant"}, {Role: "user"}}
	for _, tc := range []struct {
		name                  string
		payload               []store.TextPrint
		messages              []memory.PayloadMessage
		window, cacheIndex    int
		wantOlder, wantLatest bool
	}{
		{"changed history", []store.TextPrint{a1, cachePrint("assistant", "other reply"), user}, messages, 0, -1, true, true},
		{"truncated history", []store.TextPrint{a1, user}, []memory.PayloadMessage{messages[0], messages[2]}, 0, -1, true, true},
		{"reordered history", []store.TextPrint{a2, a1, user}, messages, 1, -1, true, false},
		{"new cache marker", payload, []memory.PayloadMessage{messages[0], messages[1], {Role: "user", CachePoint: true}}, 2, 2, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := ask(payload, messages, nil)
			if first.Window != 2 || first.WindowFrom != "payload" || strings.Contains(first.Block, older) || strings.Contains(first.Block, latest) ||
				embeds.Load() == 0 || len(fake.take()) == 0 {
				t.Fatalf("bad baseline: window=%d %s, block=%q", first.Window, first.WindowFrom, first.Block)
			}
			embedCount := embeds.Load()
			back := first.prints()[0]
			replay := ask(payload, messages, back)
			if replay.DeliveryID != first.DeliveryID || replay.Window != first.Window || replay.Block != first.Block ||
				embeds.Load() != embedCount || len(fake.take()) != 0 {
				t.Fatalf("identical replay: %+v", replay)
			}
			changed := ask(tc.payload, tc.messages, back)
			if changed.DeliveryID == first.DeliveryID || changed.Window != tc.window || changed.CacheGuard.LastCacheIndex != tc.cacheIndex ||
				strings.Contains(changed.Block, older) != tc.wantOlder || strings.Contains(changed.Block, latest) != tc.wantLatest ||
				embeds.Load() <= embedCount {
				t.Fatalf("changed replay: %+v", changed)
			}
			if tc.cacheIndex >= 0 && changed.Placement.Index <= tc.cacheIndex {
				t.Fatalf("stale insertion index: %+v", changed.Placement)
			}
			fake.take()
		})
	}
	first := ask(payload, messages, nil)
	if r := callMem(t, settingsHandler(h.db), "POST", "/settings/memory", `{"placement":"end"}`); r.Code != 200 {
		t.Fatalf("set placement: %d %s", r.Code, r.Raw)
	}
	changed := ask(payload, messages, first.prints()[0])
	if changed.DeliveryID == first.DeliveryID || changed.Window != first.Window || changed.Block != first.Block ||
		changed.Placement.Resolved != "end" || changed.Placement.Index != len(messages) {
		t.Fatalf("changed placement setting: %+v", changed)
	}
}

func TestInjectResendBodySettingsRevision(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat, chatKey = "BodyReplay", "chat:BodyReplay"
	who := t12Chat(t, h.pipe, h.db, chat, `{"kind":"period_start","who":"n1"}`)
	if err := h.db.SetBodyTracking(body.Toggles{Cycle: true}); err != nil {
		t.Fatal(err)
	}
	handler := injectHandler(nil, h.pipe, h.db, func() *provider.Embedder { return nil }, nil)
	ask := func(back []string) injectAnswer {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"chat_id": chat, "handed_back": back,
			"payload": []store.TextPrint{cachePrint("user", "다음")}})
		r := callMem(t, handler, "POST", "/memory/inject", string(raw))
		var a injectAnswer
		if r.Code != 200 || json.Unmarshal([]byte(r.Raw), &a) != nil || a.DeliveryID == 0 || len(a.prints()[0]) == 0 {
			t.Fatalf("inject: %d %s", r.Code, r.Raw)
		}
		return a
	}
	mark := func(key string, scope []memory.ScopedTurn) string {
		t.Helper()
		m, err := h.db.BodySettingsRevisionMark(context.Background(), key, scope)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	before := mark(chatKey, nil)
	first := ask(nil)
	if first.BodyChars == 0 || mark(chatKey, nil) == before {
		t.Fatalf("first delivery did not initialize body settings and render body lines: %+v", first)
	}
	assertReplay := func(a injectAnswer) {
		t.Helper()
		if retry := ask(a.prints()[0]); retry.DeliveryID != a.DeliveryID || retry.Block != a.Block || retry.BodyChars != a.BodyChars {
			t.Fatalf("unchanged body delivery did not replay: before=%+v after=%+v", a, retry)
		}
	}
	assertReplay(first)
	last := first
	for _, tc := range []struct {
		name string
		edit func(*body.Person)
	}{
		{"tracking", func(p *body.Person) { p.Traits.Tracking = "on" }},
		{"intensity", func(p *body.Person) { p.Intensity.Cramps = (p.Intensity.Cramps + 1) % 4 }},
		{"reference", func(p *body.Person) { p.Ref = body.Day{Axis: "day", N: p.Ref.N + 1} }},
		{"trait", func(p *body.Person) { p.Traits.Fragility = "marked" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := h.db.BodyPerson(chatKey, who)
			if err != nil || p.Intensity == nil {
				t.Fatalf("body settings were not persisted: %+v %v", p, err)
			}
			before := mark(chatKey, nil)
			tc.edit(&p)
			if err := h.db.SetBodyPerson(chatKey, p); err != nil {
				t.Fatal(err)
			}
			if mark(chatKey, nil) == before {
				t.Fatalf("fixture did not change the existing row for %s", tc.name)
			}
			next := ask(last.prints()[0])
			if next.DeliveryID == last.DeliveryID {
				t.Fatalf("in-place %s edit reused the old delivery", tc.name)
			}
			last = next
			assertReplay(last)
		})
	}
	const other = "chat:BodyReplayOther"
	if err := h.db.SetBodyPerson(other, body.Person{Who: who, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "on"}}); err != nil {
		t.Fatal(err)
	}
	assertReplay(last)
	// Scope readers include all owners on an attached session, by row content.
	scope := []memory.ScopedTurn{{Source: memory.Source{Session: other}, Inherited: true, Past: true}}
	scoped := mark(chatKey, scope)
	if err := h.db.SetBodyPerson(other, body.Person{Who: who, Spec: body.DefaultSpec(), Traits: body.Traits{Tracking: "off"}}); err != nil {
		t.Fatal(err)
	}
	if mark(chatKey, scope) == scoped {
		t.Fatal("attached session setting did not change the scoped marker")
	}
	assertReplay(last)

	var factID int64
	for _, kind := range []string{"manual insert", "manual delete", "story date"} {
		t.Run(kind, func(t *testing.T) {
			switch kind {
			case "manual insert":
				var err error
				factID, err = h.db.RecordBodyFact(chatKey, who, "period_start", "Day 1")
				if err != nil {
					t.Fatal(err)
				}
			case "manual delete":
				if _, err := h.db.DeleteBodyFact(chatKey, factID); err != nil {
					t.Fatal(err)
				}
			case "story date":
				source := func() memory.Source {
					t.Helper()
					var src memory.Source
					if err := h.pipe.WithSession(chatKey, func(s *lifecycle.Session) {
						src = memory.ScopeOf(s)[0].Source
					}); err != nil {
						t.Fatal(err)
					}
					return src
				}
				before := source()
				rows := []string{memRow(0, "user", "u1", "", "다음"), memRow(1, "char", "a1", "g1", "리나가 쉬었다")}
				ev := attEvent(2, "output", chat, rows...)
				ev.Event = json.RawMessage(strings.Replace(string(ev.Event), `"rows":`, `"scriptstate":{"clock":{"text":"2027/04/01"}},"rows":`, 1))
				if _, err := h.pipe.Process([]observe.Record{ev}); err != nil {
					t.Fatal(err)
				}
				after := source()
				if before.Key() != after.Key() || before.Dates["clock"] == after.Dates["clock"] {
					t.Fatalf("fixture should change only story dates: before=%+v after=%+v", before, after)
				}
			}
			next := ask(last.prints()[0])
			if next.DeliveryID == last.DeliveryID {
				t.Fatalf("%s reused the old delivery", kind)
			}
			last = next
			assertReplay(last)
		})
	}
}

func TestInjectResendReplaysTTLBypass(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "TTLReplay"
	srv := narrSeed(t, h, chat)
	fake := newNarrFake(t)
	fake.guide = `{"connections":[{"text":"리나의 약속을 되짚는다","refs":["L1"]}]}`
	narrSet(t, h, fake, store.GuideWeak, store.InputClarify, store.DefaultGuideChars)
	guard, window := 210, 300
	if err := h.db.SaveMemorySettings(store.DefaultMemoryChars, store.DefaultSecretChars, "auto", "", nil, &guard, &window); err != nil {
		t.Fatal(err)
	}
	var embeds atomic.Int32
	embedding := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		embeds.Add(1)
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[1,0,0]}]}`)
	}))
	defer embedding.Close()
	embed, err := provider.NewEmbedder(provider.EmbedConfig{Provider: "openai", URL: embedding.URL, Model: "text-embedding-3-small", Key: "local only"})
	if err != nil {
		t.Fatal(err)
	}
	handler := injectHandler(srv, h.pipe, h.db, func() *provider.Embedder { return embed }, h.st)
	payload := []store.TextPrint{cachePrint("user", "리나의 약속과 생각")}
	messages := []memory.PayloadMessage{{Role: "user", CachePoint: true}}
	ask := func(back []string) injectAnswer {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"chat_id": chat, "payload": payload, "placement_messages": messages, "handed_back": back})
		if err != nil {
			t.Fatal(err)
		}
		r := callMem(t, handler, "POST", "/memory/inject", string(raw))
		var a injectAnswer
		if r.Code != 200 || json.Unmarshal([]byte(r.Raw), &a) != nil || a.DeliveryID == 0 || len(a.prints()[0]) == 0 {
			t.Fatalf("inject: %d %s", r.Code, r.Raw)
		}
		return a
	}
	h.st.requests.begin(chat, payload, nil, time.Now().Add(-250*time.Second))
	first := ask(nil)
	if !first.CacheGuard.TTLGuardBypass || embeds.Load() == 0 || len(fake.take()) != 0 {
		t.Fatalf("fixture did not exercise TTL bypass: %+v", first.CacheGuard)
	}
	embeds.Store(0)
	retry := ask(first.prints()[0])
	if retry.DeliveryID != first.DeliveryID || retry.Block != first.Block || !retry.CacheGuard.TTLGuardBypass ||
		retry.CacheGuard.ElapsedSeconds == nil || *retry.CacheGuard.ElapsedSeconds >= float64(guard) ||
		embeds.Load() != 0 || len(fake.take()) != 0 {
		t.Fatalf("TTL retry did not replay without provider calls: guard=%+v, delivery=%d, embed calls=%d", retry.CacheGuard, retry.DeliveryID, embeds.Load())
	}
}

// In a PDF mode the plugin puts the memory in as the PDF part and the part
// kept as text (or, without its PDF hook, as the block): either set of
// fingerprints, with the guide's, is the answer's.
func TestResendPrintsFollowTheTransport(t *testing.T) {
	titled := func(title, body string) string {
		b := body + "\n"
		_, h := ingest.Fingerprint(b)
		return title + h + "]\n" + b
	}
	block, pdf, kept := titled(store.BlockTitle, "a\nb"), titled(store.BlockTitle, "a"), titled(store.BlockTitle, "b")
	guide := titled(store.GuideTitle, "g")
	a := injectAnswer{Delivery: store.Delivery{Block: block}, Transport: &memoryTransport{Mode: "google_pdf", PDFText: pdf, RetainedText: kept}, Guide: &narrGuide{AfterMemory: guide}}
	got := a.prints()
	want := [][]string{sortedCopy([]string{titlePrint(block, store.BlockTitle), titlePrint(guide, store.GuideTitle)}),
		sortedCopy([]string{titlePrint(pdf, store.BlockTitle), titlePrint(kept, store.BlockTitle), titlePrint(guide, store.GuideTitle)})}
	if len(got) != 2 || !slices.Equal(got[0], want[0]) || !slices.Equal(got[1], want[1]) {
		t.Fatalf("prints %v, want %v", got, want)
	}
	// text mode: the block only
	a.Transport = &memoryTransport{Mode: "text"}
	if got := a.prints(); len(got) != 1 || !slices.Equal(got[0], want[0]) {
		t.Fatalf("text-mode prints %v", got)
	}
}

func guideAfter(a memAnswer) string {
	after, _ := guideOf(a)
	return after
}

// seedRows are injectionSeed's first three turns of chat.
func seedRows(chat string) []string {
	rows := []string{}
	for i := 0; i < 3; i++ {
		rows = append(rows, memRow(2*i, "user", fmt.Sprintf("%s-u%d", chat, i), "", fmt.Sprintf("입력 %d", i)), memRow(2*i+1, "char", fmt.Sprintf("%s-a%d", chat, i), "g", fmt.Sprintf("응답 %d", i)))
	}
	return rows
}
