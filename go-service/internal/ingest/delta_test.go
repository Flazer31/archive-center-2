package ingest

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
)

// wireRow and wireChat are a chat snapshot as the plugin records it; full
// is sent whole, deltaTo as what changed (the plugin's own encoder is tested
// in tools/plugin-sim.test.cjs).
type wireRow struct{ role, id, gen, text string }

type wireChat struct {
	id   string
	rows []wireRow
	vars map[string]string
}

func wireField(text string, withText bool) map[string]any {
	n, h := Fingerprint(text)
	f := map[string]any{"len": n, "h": h}
	if withText {
		f["text"] = text
	}
	return f
}

func (r wireRow) json(i int, withText bool) map[string]any {
	var id any
	if r.id != "" {
		id = r.id
	}
	return map[string]any{"i": i, "role": r.role, "chat_id": id, "generation_id": r.gen, "disabled": false, "data": wireField(r.text, withText)}
}

// full is the whole snapshot; the rows and variables known says the backend
// has go as fingerprints.
func (c wireChat) full(known wireChat) map[string]any {
	// a row without id is known by its place
	key := func(i int, r wireRow) string {
		if r.id != "" {
			i = -1
		}
		return fmt.Sprintf("%d %s %s", i, r.id, r.text)
	}
	has := map[string]bool{}
	for i, r := range known.rows {
		has[key(i, r)] = true
	}
	rows := []any{}
	for i, r := range c.rows {
		rows = append(rows, r.json(i, !has[key(i, r)]))
	}
	vars := map[string]any{}
	for k, v := range c.vars {
		was, ok := known.vars[k]
		vars[k] = wireField(v, !ok || was != v)
	}
	return map[string]any{"chat_id": c.id, "name": "name of " + c.id, "rows": rows, "scriptstate": vars}
}

func digestOf(c wireChat) string {
	var b strings.Builder
	for _, r := range c.rows {
		n, h := Fingerprint(r.text)
		fmt.Fprintf(&b, "%s|%s|%d|%s\n", r.role, r.id, n, h)
	}
	fmt.Fprintf(&b, "vars:%d\n", len(c.vars))
	_, h := Fingerprint(b.String())
	return h
}

func (c wireChat) deltaTo(base wireChat, seq int) map[string]any {
	order, rows := [][2]int{}, []any{}
	next := 0
	for i, r := range c.rows {
		at := -1
		for j := next; j < len(base.rows); j++ {
			if base.rows[j] == r && (r.id != "" || i == j) {
				at = j
				break
			}
		}
		last := len(order) - 1
		switch {
		case at < 0 && last >= 0 && order[last][0] == -1:
			order[last][1]++
		case at < 0:
			order = append(order, [2]int{-1, 1})
		case last >= 0 && order[last][0] >= 0 && order[last][0]+order[last][1] == at:
			order[last][1]++
		default:
			order = append(order, [2]int{at, 1})
		}
		if at < 0 {
			rows = append(rows, r.json(i, true))
		} else {
			next = at + 1
		}
	}
	vars, removed := map[string]any{}, []string{}
	for k, v := range c.vars {
		if was, ok := base.vars[k]; !ok || was != v {
			vars[k] = wireField(v, true)
		}
	}
	for k := range base.vars {
		if _, ok := c.vars[k]; !ok {
			removed = append(removed, k)
		}
	}
	return map[string]any{"error": "delta", "chat_id": c.id, "name": "name of " + c.id, "rows": rows, "scriptstate": vars,
		"delta": map[string]any{"base_seq": seq, "order": order, "count": len(c.rows), "vars_removed": removed, "digest": digestOf(c)}}
}

func wireEvent(seq int, hook string, parts map[string]any) json.RawMessage {
	e := map[string]any{"boot_id": "b", "seq": seq, "hook": hook, "listener": map[string]any{"message_index": 1}}
	for k, v := range parts {
		e[k] = v
	}
	raw, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}
	return raw
}

// receive handles an event as the pipeline does.
func receive(t *testing.T, raw json.RawMessage, cache *TextCache, bases *Bases) []Result {
	t.Helper()
	ev, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	out := ev.Results(cache, bases)
	for _, r := range out {
		if r.NeedFull {
			return out
		}
	}
	ev.Keep(bases)
	return out
}

func deltaViews() []wireChat {
	r := func(role, id, gen, text string) wireRow { return wireRow{role, id, gen, text} }
	giga := "<GigaTrans>원문</GigaTrans>display"
	base := []wireRow{r("char", "g", "", "greeting"), r("user", "u1", "", "one"), r("char", "a1", "g1", giga), r("user", "", "", "no id"), r("char", "a2", "g2", "reply 2")}
	at := func(rows ...wireRow) wireChat {
		return wireChat{id: "A", rows: rows, vars: map[string]string{"$day": "2026-12-24", "$x": "1"}}
	}
	appended := at(append(append([]wireRow{}, base...), r("user", "u3", "", "three"), r("char", "a3", "g3", "reply 3"))...)
	edited := at(append([]wireRow{}, appended.rows...)...)
	edited.rows[1].text = "one, edited"
	inserted := at(append(append(append([]wireRow{}, edited.rows[:2]...), r("user", "ux", "", "between")), edited.rows[2:]...)...)
	deleted := at(append(append([]wireRow{}, inserted.rows[:1]...), inserted.rows[4:]...)...)
	vars := deleted
	vars.vars = map[string]string{"$day": "2026-12-25", "$new": "2"}
	swapped := vars
	swapped.rows = append([]wireRow{vars.rows[1], vars.rows[0]}, vars.rows[2:]...)
	empty := wireChat{id: "A", vars: map[string]string{}}
	return []wireChat{at(base...), appended, edited, inserted, deleted, vars, swapped, empty, appended}
}

// Every delta gives the snapshot the whole one gives: rows, order, texts,
// translation originals, dates and names.
func TestDeltaGivesTheWholeSnapshot(t *testing.T) {
	views := deltaViews()
	fullCache, deltaCache, bases := NewTextCache(), NewTextCache(), NewBases()
	for i, v := range views {
		var was wireChat
		if i > 0 {
			was = views[i-1]
		}
		want := receive(t, wireEvent(i+1, "load", map[string]any{"stored_chat": v.full(was)}), fullCache, nil)
		sent := v.full(was)
		if i > 0 {
			sent = v.deltaTo(was, i)
		}
		got := receive(t, wireEvent(i+1, "load", map[string]any{"stored_chat": sent}), deltaCache, bases)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("view %d:\n got %+v\nwant %+v", i, got, want)
		}
		if len(want) != 1 || len(want[0].Snapshot.Rows) != len(v.rows) || want[0].NeedText {
			t.Fatalf("view %d: fixture %+v", i, want)
		}
	}
}

// Texts sent without length and fingerprint get them: a base kept from them
// fits the next deltas, also through a chain, and the event stays as sent.
func TestDeltaBaseOfTextsWithoutFingerprints(t *testing.T) {
	views := deltaViews()
	bare := func(chat map[string]any) map[string]any {
		for _, r := range chat["rows"].([]any) {
			data := r.(map[string]any)["data"].(map[string]any)
			delete(data, "len")
			delete(data, "h")
		}
		return chat
	}
	cache, bases := NewTextCache(), NewBases()
	receive(t, wireEvent(1, "load", map[string]any{"stored_chat": bare(views[0].full(wireChat{}))}), cache, bases)
	for i := 1; i < 5; i++ {
		got := receive(t, wireEvent(i+1, "load", map[string]any{"stored_chat": bare(views[i].deltaTo(views[i-1], i))}), cache, bases)
		if len(got) != 1 || got[0].NeedFull || got[0].NeedText || len(got[0].Snapshot.Rows) != len(views[i].rows) {
			t.Fatalf("view %d: %+v", i, got)
		}
	}
	text := "one"
	n, h := Fingerprint(text)
	bareRows, printed := []eventRow{{Role: "user", Data: textField{Text: &text}}}, []eventRow{{Role: "user", Data: textField{Len: n, H: h}}}
	if snapshotDigest(bareRows, 0) != snapshotDigest(printed, 0) || bareRows[0].Data.H != "" {
		t.Fatalf("digest of a text without its fingerprint: %+v", bareRows[0].Data)
	}
}

// The base must be exactly the event named, of the same boot and chat, and
// the expansion must match the digest; anything else asks for the whole.
func TestDeltaWithoutItsBaseNeedsTheWhole(t *testing.T) {
	views := deltaViews()
	good := views[1].deltaTo(views[0], 1)
	with := func(change func(chat, delta map[string]any)) map[string]any {
		chat, delta := map[string]any{}, map[string]any{}
		for k, v := range good {
			chat[k] = v
		}
		for k, v := range good["delta"].(map[string]any) {
			delta[k] = v
		}
		chat["delta"] = delta
		change(chat, delta)
		return chat
	}
	for name, chat := range map[string]map[string]any{
		"another base":     with(func(_, d map[string]any) { d["base_seq"] = 7 }),
		"another chat":     with(func(c, _ map[string]any) { c["chat_id"] = "B" }),
		"no chat id":       with(func(c, _ map[string]any) { c["chat_id"] = nil }),
		"another digest":   with(func(_, d map[string]any) { d["digest"] = "0" }),
		"another count":    with(func(_, d map[string]any) { d["count"] = 6 }),
		"a run too long":   with(func(_, d map[string]any) { d["order"] = [][2]int{{0, 9}} }),
		"a run before":     with(func(_, d map[string]any) { d["order"] = [][2]int{{-2, 5}, {-1, 2}} }),
		"a negative run":   with(func(_, d map[string]any) { d["order"] = [][2]int{{0, -1}, {0, 5}, {-1, 2}} }),
		"a row left over":  with(func(_, d map[string]any) { d["order"], d["count"] = [][2]int{{0, 5}, {-1, 1}}, 6 }),
		"a row not sent":   with(func(c, _ map[string]any) { c["rows"] = []any{} }),
		"a huge count":     with(func(_, d map[string]any) { d["count"] = 1 << 30 }),
		"a variable short": with(func(_, d map[string]any) { d["vars_removed"] = []string{"$x"} }),
	} {
		cache, bases := NewTextCache(), NewBases()
		receive(t, wireEvent(1, "load", map[string]any{"stored_chat": views[0].full(wireChat{})}), cache, bases)
		got := receive(t, wireEvent(2, "load", map[string]any{"stored_chat": chat}), cache, bases)
		if len(got) != 1 || !got[0].NeedFull || len(got[0].Snapshot.Rows) != 0 || got[0].Snapshot.SessionKey == "" {
			t.Fatalf("%s: %+v", name, got)
		}
		// the base is still there for the delta that fits it
		if got := receive(t, wireEvent(3, "load", map[string]any{"stored_chat": good}), cache, bases); len(got) != 1 || got[0].NeedFull {
			t.Fatalf("%s: the base was lost", name)
		}
	}
	// a restart knows no base; the whole snapshot sent then is one again
	cache, bases := NewTextCache(), NewBases()
	if got := receive(t, wireEvent(2, "load", map[string]any{"stored_chat": good}), cache, bases); !got[0].NeedFull {
		t.Fatal("a delta was used without a base")
	}
	receive(t, wireEvent(2, "load", map[string]any{"stored_chat": views[1].full(wireChat{})}), cache, bases)
	if got := receive(t, wireEvent(3, "load", map[string]any{"stored_chat": views[2].deltaTo(views[1], 2)}), cache, bases); got[0].NeedFull || len(got[0].Snapshot.Rows) != len(views[2].rows) {
		t.Fatalf("after the whole snapshot: %+v", got)
	}
}

// M-105: the two snapshots of an output event stay two, both read against
// the base from before the event; the re-read is the next base. A re-read of
// another chat has that chat's base.
func TestDeltaOutputKeepsItsTwoSnapshots(t *testing.T) {
	views := deltaViews()
	cache, bases := NewTextCache(), NewBases()
	other := wireChat{id: "B", rows: []wireRow{{"user", "ub", "", "other chat"}}, vars: map[string]string{}}
	other2 := wireChat{id: "B", rows: append(append([]wireRow{}, other.rows...), wireRow{"char", "ab", "g", "other reply"}), vars: map[string]string{}}
	receive(t, wireEvent(1, "load", map[string]any{"stored_chat": views[0].full(wireChat{})}), cache, bases)
	receive(t, wireEvent(2, "load", map[string]any{"stored_chat": other.full(wireChat{})}), cache, bases)

	got := receive(t, wireEvent(3, "output", map[string]any{"event_chat": views[1].deltaTo(views[0], 1), "reread_chat": views[2].deltaTo(views[0], 1)}), cache, bases)
	if len(got) != 2 || got[0].Snapshot.Source != lifecycle.SourceOutputEvent || got[1].Snapshot.Source != lifecycle.SourceOutputReread ||
		got[0].Snapshot.Rows[1].Data != "one" || got[1].Snapshot.Rows[1].Data != "one, edited" || got[1].Snapshot.TargetIndex != 1 {
		t.Fatalf("output: %+v", got)
	}
	// built on the re-read, not on the event's own view
	if got := receive(t, wireEvent(4, "load", map[string]any{"stored_chat": views[3].deltaTo(views[2], 3)}), cache, bases); got[0].NeedFull || got[0].Snapshot.Rows[1].Data != "one, edited" {
		t.Fatalf("after the re-read: %+v", got)
	}
	got = receive(t, wireEvent(5, "output", map[string]any{"event_chat": views[4].deltaTo(views[3], 4), "reread_chat": other2.deltaTo(other, 2)}), cache, bases)
	if len(got) != 2 || got[0].Snapshot.SessionKey != "chat:A" || got[1].Snapshot.SessionKey != "chat:B" || got[1].NeedFull || len(got[1].Snapshot.Rows) != 2 {
		t.Fatalf("cross-chat re-read: %+v", got)
	}
	// one of the two without a base: the other is still given, in its place
	got = receive(t, wireEvent(6, "output", map[string]any{"event_chat": views[5].deltaTo(views[4], 5), "reread_chat": other.deltaTo(other2, 1)}), cache, bases)
	if len(got) != 2 || got[0].NeedFull || !got[1].NeedFull || got[1].Snapshot.SessionKey != "chat:B" {
		t.Fatalf("half known: %+v", got)
	}
}

// An auxiliary request teaches its texts and is neither applied nor a base,
// whole or as a delta.
func TestDeltaAuxiliaryOnlyTeachesTexts(t *testing.T) {
	views := deltaViews()
	cache, bases := NewTextCache(), NewBases()
	receive(t, wireEvent(1, "load", map[string]any{"stored_chat": views[0].full(wireChat{})}), cache, bases)
	if got := receive(t, wireEvent(2, "beforeRequest", map[string]any{"type": "otherAx", "stored_chat": views[1].deltaTo(views[0], 1)}), cache, bases); len(got) != 0 {
		t.Fatalf("an auxiliary request gave %+v", got)
	}
	// its new rows go as fingerprints now, and the base is still event 1
	d := views[1].deltaTo(views[0], 1)
	for _, r := range d["rows"].([]any) {
		delete(r.(map[string]any)["data"].(map[string]any), "text")
	}
	got := receive(t, wireEvent(3, "load", map[string]any{"stored_chat": d}), cache, bases)
	if len(got) != 1 || got[0].NeedFull || got[0].NeedText || got[0].Snapshot.Rows[6].Data != "reply 3" {
		t.Fatalf("after an auxiliary request: %+v", got)
	}
}

// A late event does not move a base back, and only so many are kept.
func TestDeltaBasesAreBounded(t *testing.T) {
	views := deltaViews()
	cache, bases := NewTextCache(), NewBases()
	receive(t, wireEvent(5, "load", map[string]any{"stored_chat": views[1].full(wireChat{})}), cache, bases)
	receive(t, wireEvent(4, "load", map[string]any{"stored_chat": views[0].full(wireChat{})}), cache, bases)
	if bases.get("b", "A", 5) == nil {
		t.Fatal("an older event replaced the base")
	}
	for i := 0; i < 3*baseLimit; i++ {
		receive(t, wireEvent(10+i, "load", map[string]any{"stored_chat": wireChat{id: fmt.Sprintf("c%d", i), rows: []wireRow{{"user", "u", "", "text"}}}.full(wireChat{})}), cache, bases)
		if bases.get("b", "A", 5) == nil {
			t.Fatal("a base in use was let go")
		}
	}
	if len(bases.chats) != baseLimit {
		t.Fatalf("%d bases kept, want %d", len(bases.chats), baseLimit)
	}
	for _, b := range bases.chats {
		for _, r := range b.rows {
			if r.Data.Text != nil {
				t.Fatal("a base holds a text")
			}
		}
	}
}

// The raw store files a delta under its chat, so the chat's texts and its
// scrubs find it.
func TestDeltaRawEventNamesItsChat(t *testing.T) {
	views := deltaViews()
	raw := wireEvent(2, "load", map[string]any{"stored_chat": views[1].deltaTo(views[0], 1)})
	if _, _, _, chats := RawEventFields(raw); !reflect.DeepEqual(chats, []string{"A"}) || !reflect.DeepEqual(ChatsOf(raw), chats) {
		t.Fatalf("chats %v", chats)
	}
	cache := NewTextCache()
	cache.LearnEvent(raw)
	n, h := Fingerprint("reply 3")
	if got, ok := cache.resolve(TextKey{"A", "c:a3"}, textField{Len: n, H: h}); !ok || got != "reply 3" {
		t.Fatalf("a delta's text was not learnt: %q %v", got, ok)
	}
	if got, err := FromEvent(raw, nil); err != nil || len(got) != 1 || !got[0].NeedFull {
		t.Fatalf("without bases: %+v %v", got, err)
	}
}
