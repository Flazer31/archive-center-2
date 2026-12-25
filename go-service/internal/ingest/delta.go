package ingest

import (
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"

	"archivecenter2/goservice/internal/lifecycle"
)

// eventDelta replaces a chat snapshot by what differs from the chat's last
// snapshot of an earlier event of the same plugin boot (event seq BaseSeq).
// Order gives the rows in order as runs: [start, n] is n rows of the base
// from start (each takes its new index), [-1, n] is the next n rows sent.
// The scriptstate sent holds the variables added or changed; VarsRemoved
// names those gone. Count and Digest are of the whole snapshot: an expansion
// that does not match them is not used. The chat's error is set to "delta",
// so a backend that does not know the field takes the event for one without a
// chat instead of a chat with few rows.
type eventDelta struct {
	BaseSeq     int64    `json:"base_seq"`
	Order       [][2]int `json:"order"`
	Count       int      `json:"count"`
	VarsRemoved []string `json:"vars_removed"`
	Digest      string   `json:"digest"`
}

// usable says the event carries this chat's rows, whole or as a delta.
func (c *eventChat) usable() bool {
	return c != nil && !c.Missing && (c.Error == "" || c.Delta != nil)
}

// fieldPrint is a text's length and fingerprint as sent, or counted from the
// text when it came without them.
func fieldPrint(text *string, n int, h string) (int, string) {
	if h == "" && text != nil {
		return Fingerprint(*text)
	}
	return n, h
}

// snapshotDigest is the plugin's digest of a whole snapshot: every row's
// role, id and text fingerprint in order, and how many variables there are.
func snapshotDigest(rows []eventRow, vars int) string {
	var b strings.Builder
	for _, r := range rows {
		n, h := fieldPrint(r.Data.Text, r.Data.Len, r.Data.H)
		b.WriteString(r.Role)
		b.WriteByte('|')
		if r.ChatID != nil {
			b.WriteString(*r.ChatID)
		}
		b.WriteByte('|')
		b.WriteString(strconv.Itoa(n))
		b.WriteByte('|')
		b.WriteString(h)
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "vars:%d\n", vars)
	_, h := Fingerprint(b.String())
	return h
}

// baseLimit bounds how many chats' last snapshots are kept (the plugin
// builds deltas for the two chats last seen). A base holds no texts.
const baseLimit = 16

// Bases are the last whole snapshot of each chat, by plugin boot: what the
// next delta of that chat is relative to. They are the plugin's messages as
// received, not the chat's state (a base says nothing of what was applied).
type Bases struct {
	mu    sync.Mutex
	limit int
	tick  uint64
	chats map[baseKey]*base
}

type baseKey struct{ boot, chat string }

type base struct {
	seq  int64
	rows []eventRow
	vars map[string]eventVar
	used uint64
}

func NewBases() *Bases { return &Bases{limit: baseLimit, chats: map[baseKey]*base{}} }

// get returns the chat's base of exactly this event, or nil. A base is never
// changed once kept, so it is read without the lock.
func (b *Bases) get(boot, chat string, seq int64) *base {
	if b == nil || boot == "" || chat == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.chats[baseKey{boot, chat}]
	if kept == nil || kept.seq != seq {
		return nil
	}
	b.tick++
	kept.used = b.tick
	return kept
}

// put keeps a whole snapshot as its chat's base. An older event (a resent or
// late one) does not replace a newer base.
func (b *Bases) put(boot string, seq int64, c *eventChat) {
	chat := chatKeyOf(c)
	if b == nil || boot == "" || chat == "" {
		return
	}
	kept := &base{seq: seq, rows: make([]eventRow, len(c.Rows)), vars: make(map[string]eventVar, len(c.ScriptState))}
	for i, r := range c.Rows {
		r.Data.Len, r.Data.H = fieldPrint(r.Data.Text, r.Data.Len, r.Data.H)
		r.Data.Text = nil
		kept.rows[i] = r
	}
	for k, v := range c.ScriptState {
		v.Len, v.H = fieldPrint(v.Text, v.Len, v.H)
		v.Text = nil
		kept.vars[k] = v
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := baseKey{boot, chat}
	if old := b.chats[key]; old != nil && old.seq > seq {
		return
	}
	b.tick++
	kept.used = b.tick
	b.chats[key] = kept
	for len(b.chats) > b.limit {
		var oldest baseKey
		least := b.tick + 1
		for k, v := range b.chats {
			if v.used < least {
				oldest, least = k, v.used
			}
		}
		delete(b.chats, oldest)
	}
}

// expand returns the whole snapshot a delta stands for, or false when the
// base does not fit it.
func (c *eventChat) expand(from *base) (*eventChat, bool) {
	d := c.Delta
	if from == nil || d.Count < 0 || d.Count > len(from.rows)+len(c.Rows) {
		return nil, false
	}
	rows := make([]eventRow, 0, d.Count)
	sent := c.Rows
	for _, run := range d.Order {
		start, n := run[0], run[1]
		if n < 0 || n > d.Count-len(rows) {
			return nil, false
		}
		if start == -1 {
			if n > len(sent) {
				return nil, false
			}
			rows, sent = append(rows, sent[:n]...), sent[n:]
			continue
		}
		if start < 0 || start > len(from.rows)-n {
			return nil, false
		}
		for _, r := range from.rows[start : start+n] {
			r.I = len(rows)
			rows = append(rows, r)
		}
	}
	if len(rows) != d.Count || len(sent) != 0 {
		return nil, false
	}
	vars := maps.Clone(from.vars)
	if vars == nil {
		vars = map[string]eventVar{}
	}
	for _, k := range d.VarsRemoved {
		delete(vars, k)
	}
	maps.Copy(vars, c.ScriptState)
	if snapshotDigest(rows, len(vars)) != d.Digest {
		return nil, false
	}
	full := *c
	full.Error, full.Delta, full.Rows, full.ScriptState = "", nil, rows, vars
	return &full, true
}

// Event is one decoded plugin event.
type Event struct {
	ev    event
	parts []eventPart
}

// eventPart is one chat snapshot of an event, with how it is applied.
type eventPart struct {
	chat *eventChat
	src  lifecycle.Source
	co   eventCoords
}

// Decode reads one stored observation event.
func Decode(raw json.RawMessage) (*Event, error) {
	e := &Event{}
	if err := json.Unmarshal(raw, &e.ev); err != nil {
		return nil, fmt.Errorf("decode event: %w", err)
	}
	add := func(c *eventChat, src lifecycle.Source, co eventCoords) {
		if c.usable() {
			e.parts = append(e.parts, eventPart{c, src, co})
		}
	}
	switch e.ev.Hook {
	case "beforeRequest":
		add(e.ev.StoredChat, lifecycle.SourceBeforeRequest, e.ev.Coords)
	case "load":
		add(e.ev.StoredChat, lifecycle.SourceLoad, e.ev.Coords)
	case "output":
		add(e.ev.EventChat, lifecycle.SourceOutputEvent, e.ev.Listener)
		add(e.ev.RereadChat, lifecycle.SourceOutputReread, e.ev.Listener)
	}
	return e, nil
}

// Boot is the plugin load the event comes from ("" when not sent), Seq its
// number within it.
func (e *Event) Boot() string { return e.ev.BootID }
func (e *Event) Seq() int64   { return int64(e.ev.Seq) }

// auxiliary is a request of the host's other models: its texts are learnt,
// its chat is not applied.
func (e *Event) auxiliary() bool {
	return e.ev.Hook == "beforeRequest" && !MainRequestType(e.ev.Type)
}

// SessionKeys are the chats the event is about, each once.
func (e *Event) SessionKeys() []string {
	var out []string
	for _, p := range e.parts {
		if key := sessionKey(p.chat, p.co); len(out) == 0 || out[0] != key {
			out = append(out, key)
		}
	}
	return out
}

// expand puts the whole snapshots in place of the event's deltas whose base
// is known; the others stay deltas.
func (e *Event) expand(bases *Bases) {
	for i := range e.parts {
		p := &e.parts[i]
		if p.chat.Delta == nil {
			continue
		}
		if full, ok := p.chat.expand(bases.get(e.ev.BootID, chatKeyOf(p.chat), p.chat.Delta.BaseSeq)); ok {
			p.chat = full
		}
	}
}

// Results turns the event into its snapshots, in order. Both snapshots of an
// output event are read against the bases from before the event. A delta
// whose base is not known gives a result asking for the whole snapshot
// (NeedFull) in its place.
func (e *Event) Results(cache *TextCache, bases *Bases) []Result {
	if e.auxiliary() {
		// The plugin can send these acknowledged texts as fingerprints
		// in the next main request. A dropped body still needs full text.
		if cache.learnEvent(e.ev) {
			return []Result{{NeedText: true}}
		}
		return nil
	}
	e.expand(bases)
	var out []Result
	for _, p := range e.parts {
		if p.chat.Delta != nil {
			out = append(out, Result{Snapshot: lifecycle.Snapshot{SessionKey: sessionKey(p.chat, p.co), Source: p.src, TargetIndex: -1}, NeedFull: true})
			continue
		}
		out = append(out, buildSnapshot(p.chat, p.src, p.co, cache))
	}
	return out
}

// Keep makes the event's snapshots the bases of their chats' next deltas,
// the later one for a chat both show. Call it after Results, once the whole
// event is handled: only then does the plugin build on it.
func (e *Event) Keep(bases *Bases) {
	if e.auxiliary() {
		return
	}
	for _, p := range e.parts {
		if p.chat.Delta == nil {
			bases.put(e.ev.BootID, e.Seq(), p.chat)
		}
	}
}
