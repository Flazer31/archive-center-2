package ingest

import (
	"encoding/json"
	"fmt"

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
}

// Result carries a snapshot or a resend request without a snapshot.
type Result struct {
	Snapshot lifecycle.Snapshot
	Notes    []RowNote
	// NeedText asks for full texts after a cache miss or a rejected auxiliary text.
	NeedText bool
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
	var ev event
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil, "", 0, fmt.Errorf("decode event: %w", err)
	}
	var out []Result
	add := func(c *eventChat, src lifecycle.Source, co eventCoords) {
		if c == nil || c.Missing || c.Error != "" {
			return
		}
		out = append(out, buildSnapshot(c, src, co, cache))
	}
	switch ev.Hook {
	case "beforeRequest":
		if !MainRequestType(ev.Type) {
			// The plugin can send these acknowledged texts as fingerprints
			// in the next main request. A dropped body still needs full text.
			if cache.learnEvent(ev) {
				return []Result{{NeedText: true}}, ev.BootID, int64(ev.Seq), nil
			}
			return nil, ev.BootID, int64(ev.Seq), nil
		}
		add(ev.StoredChat, lifecycle.SourceBeforeRequest, ev.Coords)
	case "load":
		add(ev.StoredChat, lifecycle.SourceLoad, ev.Coords)
	case "output":
		add(ev.EventChat, lifecycle.SourceOutputEvent, ev.Listener)
		add(ev.RereadChat, lifecycle.SourceOutputReread, ev.Listener)
	}
	return out, ev.BootID, int64(ev.Seq), nil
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
		if c == nil || c.Missing || c.Error != "" {
			continue
		}
		id := chatKeyOf(c)
		if len(out) == 0 || out[0] != id {
			out = append(out, id)
		}
	}
	return out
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
		if ch == nil || ch.Missing || ch.Error != "" {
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
		data, known := cache.resolve(textKey(chatKey, r), r.Data)
		switch {
		case !known:
			row.Unreadable = true
			// An unresolved fingerprint explicitly describes a body we have not read.
			if r.Role == "char" {
				row.Data = r.Data.H
			}
			res.NeedText = res.NeedText || r.Data.H != ""
			res.Notes = append(res.Notes, RowNote{Index: r.I, Status: OriginalUnavailable, Reason: "text_not_captured"})
		case r.Role == "char":
			text, st := CanonicalOriginal(data, vars)
			row.Data = text
			note := RowNote{Index: r.I, Status: st}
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
