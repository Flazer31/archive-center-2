package ingest

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
)

func TestFromEventIssue9AuxiliaryRequestLearnsTexts(t *testing.T) {
	const display = "<!-- yumi-tr:v1:abc:start -->edited translation<!-- yumi-tr:v1:abc:end -->"
	const original = `u:{"model":"edited original"}`
	const shape = `{"hook":"beforeRequest",%s"stored_chat":{"chat_id":"c","rows":[
		{"i":0,"role":"user","chat_id":"u","data":{"text":"input"}},
		{"i":1,"role":"char","chat_id":"a","data":{%s}}],
		"scriptstate":{"$__yumi_tr.abc":{"translation_record":true,%s}}}}`
	fingerprint := func(s string) string {
		n, h := Fingerprint(s)
		return fmt.Sprintf(`"len":%d,"h":%q`, n, h)
	}
	for _, aux := range []string{"otherAx", "submodel", "translate"} {
		t.Run(aux, func(t *testing.T) {
			cache := NewTextCache()
			cache.Warm(TextKey{"c", "c:a"}, "old reply")
			raw := fmt.Sprintf(shape, fmt.Sprintf(`"type":%q,`, aux), fmt.Sprintf(`"text":%q`, display), fmt.Sprintf(`"text":%q`, original))
			if res, err := FromEvent(json.RawMessage(raw), cache); err != nil || len(res) != 0 {
				t.Fatalf("auxiliary snapshot: %+v, %v", res, err)
			}
			for _, rawType := range []string{"false", "7", `{"name":"otherAx"}`, `["otherAx"]`} {
				raw := fmt.Sprintf(shape, `"type":`+rawType+",", fingerprint(display), fingerprint(original))
				if res, err := FromEvent(json.RawMessage(raw), cache); err != nil || len(res) != 0 {
					t.Fatalf("non-string auxiliary %s: %+v %v", rawType, res, err)
				}
			}
			for _, main := range []string{
				`"type":"model",`, `"type":"",`, `"type":null,`, "",
			} {
				raw := fmt.Sprintf(shape, main, fingerprint(display), fingerprint(original))
				res, err := FromEvent(json.RawMessage(raw), cache)
				if err != nil || len(res) != 1 || res[0].NeedText {
					t.Fatalf("main type %q: %+v, %v", main, res, err)
				}
				if res[0].Snapshot.Source != lifecycle.SourceBeforeRequest || res[0].Snapshot.Rows[1].Data != "edited original" || res[0].Notes[1].Status != OriginalYumi {
					t.Fatalf("main request did not recover both cached texts: %+v", res[0])
				}
			}
		})
	}
}

func TestFromEventIssue9DroppedAuxiliaryTextOnlyRequestsResend(t *testing.T) {
	cache := NewTextCache()
	key := TextKey{"c", "v:original"}
	cache.Warm(key, "dropped original")
	cache.ForgetText(key.Chat, "dropped original", nil)
	raw := json.RawMessage(`{"hook":"beforeRequest","type":"otherAx","stored_chat":{"chat_id":"c",
		"rows":[{"i":0,"role":"user","data":{"text":"input"}}],
		"scriptstate":{"original":{"translation_record":true,"text":"dropped original"}}}}`)
	res, err := FromEvent(raw, cache)
	if err != nil || len(res) != 1 || !res[0].NeedText || res[0].Snapshot.SessionKey != "" {
		t.Fatalf("expected only a resend request: %+v, %v", res, err)
	}
	n, h := Fingerprint("dropped original")
	if _, ok := cache.match(key, textField{Len: n, H: h}); ok {
		t.Fatal("auxiliary request restored a dropped translation record")
	}
	n, h = Fingerprint("input")
	if got, ok := cache.match(TextKey{"c", "i:0"}, textField{Len: n, H: h}); !ok || got != "input" {
		t.Fatalf("auxiliary request lost accepted row text: %q, %t", got, ok)
	}
}

// testdata/plugin-events.json was recorded from the real plugin 0.0.6 and
// stays as it is, for what older plugins sent (the current one's requests:
// recordedRequests): load, beforeRequest, output, beforeRequest
// of a chat without id. After the load is acknowledged the plugin sends
// unchanged rows as fingerprints only, so events are read in order through
// one TextCache, as the pipeline does.
func fixtureEvents(t *testing.T) []json.RawMessage {
	t.Helper()
	b, err := os.ReadFile("testdata/plugin-events.json")
	if err != nil {
		t.Fatal(err)
	}
	var evs []json.RawMessage
	if err := json.Unmarshal(b, &evs); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 {
		t.Fatalf("fixture has %d events, want 4", len(evs))
	}
	return evs
}

// ingestAll reads the fixture in order and returns each event's results.
func ingestAll(t *testing.T, cache *TextCache) [][]Result {
	t.Helper()
	var out [][]Result
	for _, ev := range fixtureEvents(t) {
		res, err := FromEvent(ev, cache)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, res)
	}
	return out
}

func TestBeforeRequestStoredChatRows(t *testing.T) {
	all := ingestAll(t, NewTextCache())
	res := all[1]
	if len(res) != 1 || res[0].NeedText {
		t.Fatalf("got %d results, need text %v", len(res), len(res) > 0 && res[0].NeedText)
	}
	s := res[0].Snapshot
	if s.SessionKey != "chat:chat-A" || s.Source != lifecycle.SourceBeforeRequest || len(s.Rows) != 8 {
		t.Fatalf("snapshot header %q %q rows=%d", s.SessionKey, s.Source, len(s.Rows))
	}
	r := s.Rows
	if r[1].Role != "user" || r[1].ChatID != "u1" || r[1].Data != "첫 입력" || r[1].Time != 100 || r[2].Data != "둘째 입력 😀🇰🇷" {
		t.Fatalf("user rows (filled from the cache): %+v %+v", r[1], r[2])
	}
	if r[3].Data != "ORIGINAL REPLY" || r[3].GenerationID != "gen-1" || res[0].Notes[3].Status != OriginalYumi {
		t.Fatalf("translated row must carry the original: %+v %+v", r[3], res[0].Notes[3])
	}
	if r[3].Unreadable || !r[4].Unreadable || s.TargetIndex != -1 {
		t.Fatalf("unreadable flags %v %v target %d", r[3].Unreadable, r[4].Unreadable, s.TargetIndex)
	}
	if r[4].Data != "" || res[0].Notes[4].Status != OriginalUnavailable || res[0].Notes[4].Reason != "translation_source_missing" {
		t.Fatalf("missing record must be unavailable, not the translation: %+v %+v", r[4], res[0].Notes[4])
	}
	if !r[5].IsComment || r[5].Disabled != "true" || r[6].Disabled != "allBefore" {
		t.Fatalf("branch/disabled fields: %+v %+v", r[5], r[6])
	}
}

func TestOutputGivesEventAndRereadSeparately(t *testing.T) {
	res := ingestAll(t, NewTextCache())[2]
	if len(res) != 2 {
		t.Fatalf("got %d results", len(res))
	}
	if res[0].Snapshot.Source != lifecycle.SourceOutputEvent || res[1].Snapshot.Source != lifecycle.SourceOutputReread {
		t.Fatalf("sources %q %q", res[0].Snapshot.Source, res[1].Snapshot.Source)
	}
	if res[0].Snapshot.TargetIndex != 3 {
		t.Fatalf("listener messageIndex not carried: %d", res[0].Snapshot.TargetIndex)
	}
	// the re-read changed row 3's display; the record (sent once) still gives the original
	if res[1].Snapshot.Rows[3].Data != "ORIGINAL REPLY" || res[1].NeedText {
		t.Fatalf("re-read row 3 %+v need %v", res[1].Snapshot.Rows[3], res[1].NeedText)
	}
}

func TestMissingChatIDFallsBackToCoordinates(t *testing.T) {
	res := ingestAll(t, NewTextCache())[3]
	if len(res) != 1 || res[0].Snapshot.SessionKey != "coord:2/5" {
		t.Fatalf("got %+v", res)
	}
}

// The Go fingerprint equals the plugin's for every text the plugin sent
// (Korean, emoji with surrogate pairs and flags, markers).
func TestFingerprintMatchesPlugin(t *testing.T) {
	n := 0
	for _, raw := range fixtureEvents(t) {
		var ev event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatal(err)
		}
		for _, c := range []*eventChat{ev.StoredChat, ev.EventChat, ev.RereadChat} {
			if c == nil {
				continue
			}
			for _, r := range c.Rows {
				if r.Data.Text == nil {
					continue
				}
				if l, h := Fingerprint(*r.Data.Text); l != r.Data.Len || h != r.Data.H {
					t.Fatalf("row %q: go %d/%s plugin %d/%s", *r.Data.Text, l, h, r.Data.Len, r.Data.H)
				}
				n++
			}
		}
	}
	if n < 7 {
		t.Fatalf("only %d texts compared", n)
	}
}

type recordedBatch struct {
	PluginVersion string            `json:"plugin_version"`
	Events        []json.RawMessage `json:"events"`
}

type recordedRequest struct {
	Path string `json:"path"`
	Body struct {
		recordedBatch
		Observation        *recordedBatch `json:"observation"`
		CurrentObservation *recordedBatch `json:"current_observation"`
	} `json:"body"`
}

// testdata/plugin-requests-2.0.json and plugin-requests-2.1.json are recorded
// from the real plugins 2.0.0 and 2.1.0 by tools/make-ingest-fixture.cjs: the
// /observe requests (events) and the /memory/inject ones (observation, and
// current_observation when more waits than one batch holds), in the order the
// backend got them. A recording of an older plugin stays as it is.
func recordedRequests(t *testing.T, name string) []recordedRequest {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("%v (record it with that plugin version: node tools/make-ingest-fixture.cjs go-service/internal/ingest/testdata/%s)", err, name)
	}
	var reqs []recordedRequest
	if err := json.Unmarshal(b, &reqs); err != nil {
		t.Fatal(err)
	}
	return reqs
}

// What plugin 2.0.0 sends by either route is read as the 0.0.6 events are.
func TestRecordedPlugin20Requests(t *testing.T) {
	checkRecordedRequests(t, "plugin-requests-2.0.json", "2.0.0")
}

// What plugin 2.1.0 sends is read the same way.
func TestRecordedPlugin21Requests(t *testing.T) {
	checkRecordedRequests(t, "plugin-requests-2.1.json", "2.1.0")
}

func TestRecordedPlugin22Requests(t *testing.T) {
	checkRecordedRequests(t, "plugin-requests-2.2.json", "2.2.0")
}

func checkRecordedRequests(t *testing.T, name, pluginVersion string) {
	t.Helper()
	var observed, carried, current int
	var batches []recordedBatch
	for _, r := range recordedRequests(t, name) {
		switch r.Path {
		case "/observe":
			if len(r.Body.Events) == 0 || r.Body.Observation != nil || r.Body.CurrentObservation != nil {
				t.Fatalf("/observe carries its events at the top: %+v", r)
			}
			observed++
			batches = append(batches, r.Body.recordedBatch)
		case "/memory/inject":
			if len(r.Body.Events) != 0 {
				t.Fatal("/memory/inject has no events at the top")
			}
			if b := r.Body.Observation; b != nil {
				carried++
				batches = append(batches, *b)
			}
			if b := r.Body.CurrentObservation; b != nil {
				if len(b.Events) != 1 {
					t.Fatalf("current_observation has %d events, want this request's own", len(b.Events))
				}
				current++
				batches = append(batches, *b)
			}
		default:
			t.Fatalf("unexpected request %q", r.Path)
		}
	}
	if observed == 0 || carried == 0 || current == 0 {
		t.Fatalf("recorded forms: /observe %d, observation %d, current_observation %d", observed, carried, current)
	}

	cache := NewTextCache()
	seen := map[string]bool{} // an event may go by both routes; the backend applies it once
	hooks := map[string]int{}
	texts, withID, withoutID := 0, 0, 0
	for _, b := range batches {
		if b.PluginVersion != pluginVersion {
			t.Fatalf("batch of plugin %q", b.PluginVersion)
		}
		for _, raw := range b.Events {
			var ev event
			var version struct {
				Plugin string `json:"plugin_version"`
			}
			if err := json.Unmarshal(raw, &ev); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &version); err != nil || version.Plugin != pluginVersion {
				t.Fatalf("event of plugin %q: %v", version.Plugin, err)
			}
			id := fmt.Sprintf("%s:%d", ev.BootID, ev.Seq)
			if seen[id] {
				continue
			}
			seen[id] = true
			hooks[ev.Hook]++
			for _, c := range []*eventChat{ev.StoredChat, ev.EventChat, ev.RereadChat} {
				if c == nil {
					continue
				}
				for _, r := range c.Rows {
					if r.Data.Text == nil {
						continue
					}
					if l, h := Fingerprint(*r.Data.Text); l != r.Data.Len || h != r.Data.H {
						t.Fatalf("row %q: go %d/%s plugin %d/%s", *r.Data.Text, l, h, r.Data.Len, r.Data.H)
					}
					texts++
				}
			}
			res, err := FromEvent(raw, cache)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range res {
				if r.NeedText || r.NeedFull {
					t.Fatalf("%s %s: need text %v, need full %v", ev.Hook, id, r.NeedText, r.NeedFull)
				}
				rows := r.Snapshot.Rows
				if len(rows) != 8 || rows[1].Data != "첫 입력" || rows[2].Data != "둘째 입력 😀🇰🇷" || rows[3].Data != "ORIGINAL REPLY" ||
					rows[3].GenerationID != "gen-1" || !rows[4].Unreadable || !rows[5].IsComment || rows[6].Disabled != "allBefore" || rows[7].Data != "lone \ufffd surrogate" {
					t.Fatalf("%s %s rows: %+v", ev.Hook, id, rows)
				}
				switch r.Snapshot.SessionKey {
				case "chat:chat-A":
					withID++
				case "coord:2/5":
					withoutID++
				default:
					t.Fatalf("%s %s session %q", ev.Hook, id, r.Snapshot.SessionKey)
				}
			}
			switch ev.Hook {
			case "load", "beforeRequest":
				if len(res) != 1 {
					t.Fatalf("%s %s: %d results", ev.Hook, id, len(res))
				}
			case "output":
				if len(res) != 2 || res[0].Snapshot.Source != lifecycle.SourceOutputEvent || res[1].Snapshot.Source != lifecycle.SourceOutputReread || res[0].Snapshot.TargetIndex != 3 {
					t.Fatalf("output %s: %+v", id, res)
				}
			}
		}
	}
	if hooks["load"] != 1 || hooks["beforeRequest"] != 3 || hooks["output"] != 1 || hooks["input"] < 200 || withID < 5 || withoutID != 1 || texts < 9 {
		t.Fatalf("hooks %v, snapshots with id %d, without %d, texts %d", hooks, withID, withoutID, texts)
	}
}

// Without the earlier texts (backend restart) the fingerprint-only rows are
// unreadable, not empty, and the plugin is asked to resend.
func TestUnknownFingerprintAsksForResend(t *testing.T) {
	res, err := FromEvent(fixtureEvents(t)[1], NewTextCache())
	if err != nil || len(res) != 1 || !res[0].NeedText || !res[0].Snapshot.Rows[1].Unreadable {
		t.Fatalf("got %+v err %v", res, err)
	}
}

// A cached text whose fingerprint differs from the sent one is not used.
func TestStaleCachedTextNotUsed(t *testing.T) {
	cache := NewTextCache()
	cache.Warm(TextKey{"c", "c:u"}, "old text")
	raw := json.RawMessage(`{"hook":"beforeRequest","stored_chat":{"chat_id":"c","rows":[{"i":0,"role":"user","chat_id":"u","data":{"len":3,"h":"ab"}}]}}`)
	res, _ := FromEvent(raw, cache)
	if !res[0].NeedText || !res[0].Snapshot.Rows[0].Unreadable || res[0].Snapshot.Rows[0].Data != "" {
		t.Fatalf("stale text used: %+v", res[0])
	}
}

func TestUncapturedTextIsNotedNotEmptied(t *testing.T) {
	raw := json.RawMessage(`{"hook":"beforeRequest","coords":{},"stored_chat":{"chat_id":"c","rows":[{"i":0,"role":"user","chat_id":"u","data":{"len":3,"h":"ab"}}]}}`)
	res, err := FromEvent(raw, nil)
	if err != nil || len(res) != 1 || len(res[0].Notes) != 1 || res[0].Notes[0].Reason != "text_not_captured" || !res[0].Snapshot.Rows[0].Unreadable {
		t.Fatalf("got %+v err %v", res, err)
	}
}

func TestHooksWithoutChatGiveNoSnapshot(t *testing.T) {
	for _, raw := range []string{`{"hook":"input","content":{"text":"x"}}`, `{"hook":"beforeRequest","stored_chat":{"error":"boom"}}`, `{"hook":"output","event_chat":{"missing":true}}`} {
		res, err := FromEvent(json.RawMessage(raw), nil)
		if err != nil || len(res) != 0 {
			t.Fatalf("%s: got %+v err %v", raw, res, err)
		}
	}
}

// ---- ingest counterexamples (late original, load), kept as regressions ----
func TestIngestLateYumiOriginalKeepsCompletedGeneration(t *testing.T) {
	raw := json.RawMessage(`{"hook":"output","listener":{"character_index":0,"chat_index":0,"message_index":1},"event_chat":{"chat_id":"c","rows":[{"i":0,"role":"user","chat_id":"u","data":{"text":"input"}},{"i":1,"role":"char","chat_id":"a","generation_id":"g1","data":{"text":"<!-- yumi-tr:v1:abc:start -->translation<!-- yumi-tr:v1:abc:end -->"}}]},"reread_chat":{"chat_id":"c","rows":[{"i":0,"role":"user","chat_id":"u","data":{"text":"input"}},{"i":1,"role":"char","chat_id":"a","generation_id":"g1","data":{"text":"<!-- yumi-tr:v1:abc:start -->translation<!-- yumi-tr:v1:abc:end -->"}}],"scriptstate":{"$__yumi_tr.abc":{"translation_record":true,"text":"u:{\"model\":\"original\"}"}}}}`)
	res, err := FromEvent(raw, nil)
	if err != nil || len(res) != 2 {
		t.Fatalf("ingest %v %d", err, len(res))
	}
	s := lifecycle.NewSession(res[0].Snapshot.SessionKey)
	s.Apply(res[0].Snapshot)
	s.Apply(res[1].Snapshot)
	// the next input confirms the turn with the original the reread gave
	next := res[1].Snapshot
	next.Source = lifecycle.SourceBeforeRequest
	next.Rows = append(append([]lifecycle.Row{}, next.Rows...), lifecycle.Row{Index: 2, ChatID: "n", Role: "user", Data: "next"})
	s.Apply(next)
	tr := s.ActiveTurns()[0]
	if tr.Responses[0].Revisions[0].Data != "original" || len(tr.Responses[0].Revisions) != 1 {
		t.Fatalf("original not preserved: %+v", tr.Responses[0].Revisions)
	}
	if !tr.Confirmed || !tr.Responses[0].Revisions[0].Confirmed {
		t.Fatal("output event + later reread original + next input lost the completion through production ingest -> lifecycle")
	}
}

func TestIngestLoadSnapshotIsConsumed(t *testing.T) {
	res, err := FromEvent(json.RawMessage(`{"hook":"load","stored_chat":{"chat_id":"c","rows":[{"i":0,"role":"user","chat_id":"u","data":{"text":"q"}}]}}`), nil)
	if err != nil || len(res) != 1 || res[0].Snapshot.Source != lifecycle.SourceLoad {
		t.Fatalf("load snapshot results=%d error=%v", len(res), err)
	}
}

// A translation record sent as fingerprint only and not cached asks for a resend.
func TestUnknownTranslationRecordAsksForResend(t *testing.T) {
	raw := json.RawMessage(`{"hook":"beforeRequest","stored_chat":{"chat_id":"c","rows":[],"scriptstate":{"$__yumi_tr.ab":{"translation_record":true,"len":5,"h":"1f"}}}}`)
	res, _ := FromEvent(raw, NewTextCache())
	if len(res) != 1 || !res[0].NeedText {
		t.Fatalf("got %+v", res)
	}
}

// ---- fingerprint collision, lone surrogate ----

// "Aa"/"B@" collided under the old 32-bit fingerprint; the 64-bit
// one separates them, and a changed body is never filled with the old text.
func TestEqualLengthHashCollision(t *testing.T) {
	a, b := "Aa", "B@"
	if na, ha := Fingerprint(a); true {
		if nb, hb := Fingerprint(b); na == nb && ha == hb {
			t.Fatalf("still a collision: %s", ha)
		}
	}
	cache := NewTextCache()
	cache.resolve(TextKey{"A", "c:a"}, textField{Text: &a})
	nb, hb := Fingerprint(b)
	if got, ok := cache.resolve(TextKey{"A", "c:a"}, textField{Len: nb, H: hb}); ok {
		t.Fatalf("changed body filled with %q", got)
	}
}

// Two remembered texts with the same fingerprint are ambiguous: not filled.
func TestAmbiguousFingerprintIsNotFilled(t *testing.T) {
	cache := NewTextCache()
	cache.Warm(TextKey{"A", "c:a"}, "x")
	cache.texts[TextKey{"A", "c:a"}] = append(cache.texts[TextKey{"A", "c:a"}], cache.texts[TextKey{"A", "c:a"}][0]) // same fingerprint twice only via a direct write
	n, h := Fingerprint("x")
	if _, ok := cache.resolve(TextKey{"A", "c:a"}, textField{Len: n, H: h}); ok {
		t.Fatal("ambiguous fingerprint was filled")
	}
}

// A lone surrogate arrives as U+FFFD; the plugin fingerprints the same text
// (the fixture row u4 is checked by TestFingerprintMatchesPlugin too).
func TestLoneSurrogateRowMatchesPlugin(t *testing.T) {
	r := ingestAll(t, NewTextCache())[0][0].Snapshot.Rows[7]
	if r.Data != "lone \ufffd surrogate" || r.Unreadable {
		t.Fatalf("row %+v", r)
	}
}

// After a load, an earlier candidate text of the same row is filled from the
// row's remembered texts (the plugin omits it because it was acknowledged).
func TestReturnToEarlierCandidateIsFilled(t *testing.T) {
	cache := NewTextCache()
	a, b := "candidate A", "candidate B"
	cache.resolve(TextKey{"A", "c:a1"}, textField{Text: &a})
	cache.resolve(TextKey{"A", "c:a1"}, textField{Text: &b})
	n, h := Fingerprint(a)
	if got, ok := cache.resolve(TextKey{"A", "c:a1"}, textField{Len: n, H: h}); !ok || got != a {
		t.Fatalf("got %q %v", got, ok)
	}
}

// A chat variable whose value is a date is the snapshot's story date,
// whatever its name; other values are not; a value sent once fills its
// later fingerprint; a variable known only by fingerprint leaves the date
// unread without asking for a resend.
func TestStoryDateFromVariableValues(t *testing.T) {
	cache := NewTextCache()
	ev := func(seq int, vars string) json.RawMessage {
		return json.RawMessage(`{"boot_id":"b","seq":` + string(rune('0'+seq)) + `,"hook":"load","stored_chat":{"chat_id":"A","rows":[{"i":0,"role":"user","chat_id":"u1","data":{"text":"hi"}}],"scriptstate":` + vars + `}}`)
	}
	res, err := FromEvent(ev(1, `{"clock":{"type":"string","text":"1423/05/15 13:00"},"day":{"type":"string","text":"\"1423-05-16\""},"hp":{"type":"number","text":"30"},"note":{"type":"string","text":"5/15 장날"}}`), cache)
	if err != nil {
		t.Fatal(err)
	}
	d := res[0].Snapshot.Dates
	if len(d) != 2 || d["clock"] != "1423/05/15 13:00" || d["day"] != "1423-05-16" || res[0].NeedText {
		t.Fatalf("dates %v need %v", d, res[0].NeedText)
	}
	n, h := Fingerprint("1423/05/15 13:00")
	res, _ = FromEvent(ev(2, `{"clock":{"type":"string","len":`+itoa(n)+`,"h":"`+h+`"},"unknown":{"type":"string","len":10,"h":"0000000000000000"}}`), cache)
	if d := res[0].Snapshot.Dates; len(d) != 1 || d["clock"] != "1423/05/15 13:00" || res[0].NeedText {
		t.Fatalf("fingerprint: dates %v need %v", d, res[0].NeedText)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }
