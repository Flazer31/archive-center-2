package ingest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/lifecycle"
)

// Plugin event shapes (plugin/archive-center-2.js, observation.v1).
type textField struct {
	Text *string `json:"text"`
	Len  int     `json:"len"`
	H    string  `json:"h"`
}

type eventRow struct {
	I            int             `json:"i"`
	Role         string          `json:"role"`
	ChatID       *string         `json:"chat_id"`
	Time         *int64          `json:"time"`
	Disabled     json.RawMessage `json:"disabled"` // false | true | "allBefore" | null
	IsComment    *bool           `json:"is_comment"`
	GenerationID *string         `json:"generation_id"`
	Data         textField       `json:"data"`
}

type eventVar struct {
	TranslationRecord bool    `json:"translation_record"`
	Text              *string `json:"text"`
	Len               int     `json:"len"`
	H                 string  `json:"h"`
}

type eventChat struct {
	Missing     bool                `json:"missing"`
	Error       string              `json:"error"`
	ChatID      *string             `json:"chat_id"`
	Name        *string             `json:"name"`      // the chat's name in the host
	CharName    *string             `json:"char_name"` // its character's name, when the plugin read it
	Rows        []eventRow          `json:"rows"`
	ScriptState map[string]eventVar `json:"scriptstate"`
	Delta       *eventDelta         `json:"delta"` // rows and scriptstate hold only what changed
}

type eventCoords struct {
	CharacterIndex *int `json:"character_index"`
	ChatIndex      *int `json:"chat_index"`
	MessageIndex   *int `json:"message_index"`
}

type event struct {
	BootID     string          `json:"boot_id"`
	Seq        int             `json:"seq"`
	Hook       string          `json:"hook"`
	Type       json.RawMessage `json:"type"`
	Coords     eventCoords     `json:"coords"`
	Listener   eventCoords     `json:"listener"`
	StoredChat *eventChat      `json:"stored_chat"`
	EventChat  *eventChat      `json:"event_chat"`
	RereadChat *eventChat      `json:"reread_chat"`
}

// RowNote records how a row's text was obtained. A row whose text could not
// be read is still present in the host chat; it is not a deletion.
type RowNote struct {
	Index  int
	Status OriginalStatus // plain / yumi_model / gigatrans / unavailable
	Reason string         // "translation_source_missing" | "text_not_captured"
	Print  string         // a reply's fingerprint as the host shows it ("" for other rows)
}

// Result carries a snapshot or a resend request without a snapshot.
type Result struct {
	Snapshot lifecycle.Snapshot
	Notes    []RowNote
	// NeedText asks for full texts after a cache miss or a rejected auxiliary text.
	NeedText bool
	// NeedFull: the snapshot came as a delta whose base is not known here;
	// only its chat (SessionKey) is.
	NeedFull bool
	// ChatName and CharName name the chat for the chat list ("" = not sent)
	ChatName, CharName string
}

// MainRequestType mirrors the host's strict null/empty/model comparison.
func MainRequestType(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	var requestType string
	return json.Unmarshal(raw, &requestType) == nil && (requestType == "" || requestType == "model")
}

// FromEvent turns one stored observation event into lifecycle snapshots.
// Main beforeRequest and load give the stored chat; output gives the listener's event
// chat and the later re-read as two separate snapshots. Other hooks carry
// no chat and give none.
//
// cache fills texts the plugin sent as fingerprints; nil means no cache.
func FromEvent(raw json.RawMessage, cache *TextCache) ([]Result, error) {
	out, _, _, err := FromEventWithProgress(raw, cache)
	return out, err
}

// FromEventWithProgress includes the boot and sequence from the same decode.
func FromEventWithProgress(raw json.RawMessage, cache *TextCache) ([]Result, string, int64, error) {
	ev, err := Decode(raw)
	if err != nil {
		return nil, "", 0, err
	}
	return ev.Results(cache, nil), ev.Boot(), ev.Seq(), nil
}

// sessionKey uses the host chat.id; without it, the coordinates (unverified:
// coordinates can point at a different chat after the user switches).
func sessionKey(c *eventChat, co eventCoords) string {
	if c.ChatID != nil && *c.ChatID != "" {
		return "chat:" + *c.ChatID
	}
	ch, ct := -1, -1
	if co.CharacterIndex != nil {
		ch = *co.CharacterIndex
	}
	if co.ChatIndex != nil {
		ct = *co.ChatIndex
	}
	return fmt.Sprintf("coord:%d/%d", ch, ct)
}

func disabledValue(raw json.RawMessage) string {
	switch string(raw) {
	case "true":
		return "true"
	case "false", "null", "":
		return ""
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		if b {
			return "true"
		}
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// textKey is the plugin's text key of a row.
func textKey(chatKey string, r eventRow) TextKey {
	if r.ChatID != nil && *r.ChatID != "" {
		return TextKey{chatKey, "c:" + *r.ChatID}
	}
	return TextKey{chatKey, fmt.Sprintf("i:%d", r.I)}
}

func chatKeyOf(c *eventChat) string {
	if c.ChatID != nil {
		return *c.ChatID
	}
	return ""
}

// ChatsOf returns the distinct plugin chat ids of an event's chat snapshots
// ("" for a chat without id), in event order. An output event's own chat and
// its re-read can be different chats.
func ChatsOf(raw json.RawMessage) []string {
	var ev event
	if json.Unmarshal(raw, &ev) != nil {
		return nil
	}
	return chatsOf(ev)
}

// RawEventFields extracts the nullable database header and chat IDs in one
// decode. If a chat fails decoding, the sink still records the raw event with
// the header it can read.
func RawEventFields(raw json.RawMessage) (boot *string, seq *int64, hook string, chats []string) {
	var decoded struct {
		event
		BootID *string `json:"boot_id"`
		Seq    *int    `json:"seq"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		var head struct {
			BootID *string `json:"boot_id"`
			Seq    *int64  `json:"seq"`
			Hook   string  `json:"hook"`
		}
		_ = json.Unmarshal(raw, &head)
		return head.BootID, head.Seq, head.Hook, nil
	}
	if decoded.Seq != nil {
		value := int64(*decoded.Seq)
		seq = &value
	}
	return decoded.BootID, seq, decoded.Hook, chatsOf(decoded.event)
}

func chatsOf(ev event) []string {
	var out []string
	for _, c := range []*eventChat{ev.StoredChat, ev.EventChat, ev.RereadChat} {
		if !c.usable() {
			continue
		}
		id := chatKeyOf(c)
		if len(out) == 0 || out[0] != id {
			out = append(out, id)
		}
	}
	return out
}

// SessionKeysOf are the chats an event is about, each once, as
// Event.SessionKeys gives them, read without its rows (observe.Server asks
// before a batch is stored). An event that will not decode has none.
func SessionKeysOf(raw json.RawMessage) []string {
	type chat struct {
		Missing bool      `json:"missing"`
		Error   string    `json:"error"`
		ChatID  *string   `json:"chat_id"`
		Delta   *struct{} `json:"delta"`
	}
	var ev struct {
		Coords     eventCoords `json:"coords"`
		Listener   eventCoords `json:"listener"`
		StoredChat *chat       `json:"stored_chat"`
		EventChat  *chat       `json:"event_chat"`
		RereadChat *chat       `json:"reread_chat"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return nil
	}
	var out []string
	add := func(c *chat, co eventCoords) {
		if c == nil || c.Missing || (c.Error != "" && c.Delta == nil) {
			return
		}
		if key := sessionKey(&eventChat{ChatID: c.ChatID}, co); !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	add(ev.StoredChat, ev.Coords)
	add(ev.EventChat, ev.Listener)
	add(ev.RereadChat, ev.Listener)
	return out
}

// Shown is what the replies of one chat showed in the last observation
// applied to it: each reply row's fingerprint, by its text key. A translated
// reply is shown by its translation, which the chat's stored turns do not
// have. A reply sent again with the same fingerprint is the same reply, also
// when its text is no longer known here: the chat was let go of (or the
// backend restarted) and the observation that carried the text is deleted.
// Later observations still hold the fingerprint, so it is read from them.
type Shown struct {
	session string
	rows    map[string]string
	// while the stored observations are read
	bases *Bases
	last  map[string]int64 // plugin boot -> its newest event applied
}

func NewShown(session string) *Shown {
	return &Shown{session: session, rows: map[string]string{}, bases: NewBases(), last: map[string]int64{}}
}

// Event reads one stored observation; they are read in receive order, up to
// Done. applied says whether the event's part-th snapshot was applied to the
// chat: one still to come, or passed over, says nothing of the chat's turns.
func (s *Shown) Event(raw json.RawMessage, applied func(boot string, seq int64, part int) bool) {
	e, err := Decode(raw)
	if err != nil || e.auxiliary() {
		return
	}
	boot, seq := e.Boot(), e.Seq()
	e.expand(s.bases)
	for i, p := range e.parts {
		if sessionKey(p.chat, p.co) != s.session {
			continue
		}
		if boot == "" {
			clear(s.rows) // applied or not is not known
			continue
		}
		// one that came after a later one was passed over
		if seq < s.last[boot] || !applied(boot, seq, i) {
			continue
		}
		s.last[boot] = seq
		if p.chat.Delta != nil {
			clear(s.rows) // its base is deleted: only the rows it brings are known
		}
		chatKey := chatKeyOf(p.chat)
		for _, r := range p.chat.Rows {
			if r.Role == "char" {
				_, h := fieldPrint(r.Data.Text, r.Data.Len, r.Data.H)
				s.set(textKey(chatKey, r).Row, h)
			}
		}
	}
	e.Keep(s.bases)
}

// Done ends the reading of stored observations.
func (s *Shown) Done() { s.bases, s.last = nil, nil }

func (s *Shown) set(row, h string) {
	if h == "" {
		delete(s.rows, row)
	} else {
		s.rows[row] = h
	}
}

// Keep notes a snapshot that was applied now.
func (s *Shown) Keep(res Result) {
	for i, r := range res.Snapshot.Rows {
		if r.Role == "char" {
			s.set(shownKey(r), res.Notes[i].Print)
		}
	}
}

// Settle tells, of the replies whose text is not known here, those that
// changed from those that are only unread. One whose fingerprint is not the
// one shown last changed: its row keeps the fingerprint, and the stored body
// goes (lifecycle). One with the same fingerprint did not change, and of one
// never seen before (no stored observation shows it) a change is not known:
// they are present and unread, and the stored body stays until the text comes
// (NeedText asks for it either way). A new generation id is a change of a
// reply never seen before. gen gives a row's known generation id, false for
// a row the chat does not have. It cannot tell for a row without chatId: the
// chat has that under a key of its text, and only lifecycle.Session finds the
// reply it stands for (by place). Such a row is marked ChangeUnknown, and the
// session compares the generations itself. Its place moves when an earlier
// row is deleted, so a fingerprint shown at another place is no change either.
func (s *Shown) Settle(res Result, gen func(row string) (string, bool)) {
	placed := map[string]bool{} // the fingerprints shown by rows without chatId
	for key, h := range s.rows {
		if strings.HasPrefix(key, "i:") {
			placed[h] = true
		}
	}
	for i := range res.Snapshot.Rows {
		r := &res.Snapshot.Rows[i]
		if !unknownReply(*r) {
			continue
		}
		key := shownKey(*r)
		if last, ok := s.rows[key]; ok {
			if last == r.Data {
				r.Data = ""
			} else if r.ChatID == "" && placed[r.Data] {
				r.ChangeUnknown = true
			}
			continue
		}
		if r.ChatID == "" {
			r.ChangeUnknown = true
			continue
		}
		if was, ok := gen(key); ok && (was == "" || r.GenerationID == "" || was == r.GenerationID) {
			r.Data = ""
		}
	}
}

// UnknownReplies says a reply of the snapshot came as a fingerprint whose
// text is not known here.
func (r Result) UnknownReplies() bool {
	return slices.ContainsFunc(r.Snapshot.Rows, unknownReply)
}

func unknownReply(r lifecycle.Row) bool { return r.Role == "char" && r.Unreadable && r.Data != "" }

// shownKey is textKey of a row already read.
func shownKey(r lifecycle.Row) string {
	if r.ChatID != "" {
		return "c:" + r.ChatID
	}
	return fmt.Sprintf("i:%d", r.Index)
}

// LearnEvent adds every text a stored event carries to the cache, so texts
// the plugin sent before a restart fill its later fingerprints exactly
// (display texts, translation records, rows without chatId).
func (c *TextCache) LearnEvent(raw json.RawMessage) {
	var ev event
	if json.Unmarshal(raw, &ev) == nil {
		c.learnEvent(ev)
	}
}

// learnEvent reports whether any supplied text was previously dropped.
func (c *TextCache) learnEvent(ev event) (rejected bool) {
	if c == nil {
		return false
	}
	for _, ch := range []*eventChat{ev.StoredChat, ev.EventChat, ev.RereadChat} {
		if !ch.usable() {
			continue
		}
		key := chatKeyOf(ch)
		for k, v := range ch.ScriptState {
			if v.Text != nil && !c.add(TextKey{key, "v:" + k}, *v.Text) {
				rejected = true
			}
		}
		for _, r := range ch.Rows {
			if r.Data.Text != nil && !c.add(textKey(key, r), *r.Data.Text) {
				rejected = true
			}
		}
	}
	return rejected
}

func buildSnapshot(c *eventChat, src lifecycle.Source, co eventCoords, cache *TextCache) Result {
	res := Result{Snapshot: lifecycle.Snapshot{SessionKey: sessionKey(c, co), Source: src, TargetIndex: -1}}
	if c.Name != nil {
		res.ChatName = *c.Name
	}
	if c.CharName != nil {
		res.CharName = *c.CharName
	}
	chatKey := chatKeyOf(c)
	vars := map[string]string{}
	for k, v := range c.ScriptState {
		t, ok := cache.resolve(TextKey{chatKey, "v:" + k}, textField{Text: v.Text, Len: v.Len, H: v.H})
		switch {
		case ok:
			vars[k] = t
			if d, isDate := storyDate(t); isDate {
				if res.Snapshot.Dates == nil {
					res.Snapshot.Dates = map[string]string{}
				}
				res.Snapshot.Dates[k] = d
			}
		case v.TranslationRecord:
			// a translation original is needed to store the reply; another
			// variable unknown here only leaves its date unread
			res.NeedText = true
		}
	}
	if co.MessageIndex != nil {
		res.Snapshot.TargetIndex = *co.MessageIndex
	}
	for _, r := range c.Rows {
		row := lifecycle.Row{Index: r.I, Role: r.Role, Disabled: disabledValue(r.Disabled)}
		if r.ChatID != nil {
			row.ChatID = *r.ChatID
		}
		if r.Time != nil {
			row.Time = *r.Time
		}
		if r.IsComment != nil {
			row.IsComment = *r.IsComment
		}
		if r.GenerationID != nil {
			row.GenerationID = *r.GenerationID
		}
		shown := ""
		if r.Role == "char" {
			_, shown = fieldPrint(r.Data.Text, r.Data.Len, r.Data.H)
		}
		data, known := cache.resolve(textKey(chatKey, r), r.Data)
		switch {
		case !known:
			row.Unreadable = true
			// An unresolved fingerprint explicitly describes a body we have not
			// read, unless it is the one the row had before (Shown.Settle).
			if r.Role == "char" {
				row.Data = r.Data.H
			}
			res.NeedText = res.NeedText || r.Data.H != ""
			res.Notes = append(res.Notes, RowNote{Index: r.I, Status: OriginalUnavailable, Reason: "text_not_captured", Print: shown})
		case r.Role == "char":
			text, st := CanonicalOriginal(data, vars)
			row.Data = text
			note := RowNote{Index: r.I, Status: st, Print: shown}
			if st == OriginalUnavailable {
				row.Unreadable = true
				note.Reason = "translation_source_missing"
			}
			res.Notes = append(res.Notes, note)
		default:
			row.Data = data
			res.Notes = append(res.Notes, RowNote{Index: r.I, Status: OriginalPlain})
		}
		res.Snapshot.Rows = append(res.Snapshot.Rows, row)
	}
	return res
}
