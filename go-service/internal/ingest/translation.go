// Package ingest turns plugin observation events into lifecycle snapshots.
package ingest

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// OriginalStatus says where a response row's stored text came from.
type OriginalStatus string

const (
	OriginalPlain       OriginalStatus = "plain"       // no translation markers
	OriginalYumi        OriginalStatus = "yumi_model"  // Yumi record .model text
	OriginalGigaTrans   OriginalStatus = "gigatrans"   // <GigaTrans> block text
	OriginalUnavailable OriginalStatus = "unavailable" // markers present, source not readable (yet)
)

// Yumi v1 markers and GigaTrans blocks, following AC1
// buildYumiV1ArchiveReadContext / extractGigaTransCanonicalAssistantText.
var (
	yumiMarker  = regexp.MustCompile(`(?is)<!--\s*yumi-tr:v1:([A-Za-z0-9_-]+):start\s*-->(.*?)<!--\s*yumi-tr:v1:([A-Za-z0-9_-]+):end\s*-->`)
	yumiAny     = regexp.MustCompile(`(?i)<!--\s*yumi-tr:v1:`)
	gigaPresent = regexp.MustCompile(`(?i)<\s*GigaTrans\b`)
	gigaBlock   = regexp.MustCompile(`(?is)<\s*GigaTrans\b[^>]*>(.*?)<\s*/\s*GigaTrans\s*>`)
)

// YumiRecordPrefix starts the chat variable name of a Yumi record.
const YumiRecordPrefix = "$__yumi_tr."

// decodeYumiRecord reads a "$__yumi_tr.<id>" value: plain JSON, "u:" JSON or
// "z:" base64 gzip JSON, and returns its .model text.
func decodeYumiRecord(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	text := raw
	switch {
	case strings.HasPrefix(raw, "u:"):
		text = raw[2:]
	case strings.HasPrefix(raw, "z:"):
		bin, err := base64.StdEncoding.DecodeString(raw[2:])
		if err != nil {
			return "", false
		}
		zr, err := gzip.NewReader(bytes.NewReader(bin))
		if err != nil {
			return "", false
		}
		out, err := io.ReadAll(zr)
		if err != nil {
			return "", false
		}
		text = string(out)
	}
	var rec struct {
		Model *string `json:"model"`
	}
	if json.Unmarshal([]byte(text), &rec) != nil || rec.Model == nil {
		return "", false
	}
	return *rec.Model, true
}

// CanonicalOriginal returns the text to store for an assistant row. A missing
// source is never replaced by the translated display: the status says unavailable.
func CanonicalOriginal(display string, vars map[string]string) (string, OriginalStatus) {
	text, status, _ := canonicalBlocks(display, vars)
	return text, status
}

// canonicalBlocks is CanonicalOriginal with how many translation blocks the
// text was put together from (Yumi markers or GigaTrans blocks, whichever are
// more): the text of several is nowhere in the display or in a record as one
// run.
func canonicalBlocks(display string, vars map[string]string) (string, OriginalStatus, int) {
	count := 0
	status := OriginalPlain
	unavailable := false
	out := display
	if yumiAny.MatchString(display) {
		status = OriginalYumi
		out = yumiMarker.ReplaceAllStringFunc(display, func(block string) string {
			count++
			m := yumiMarker.FindStringSubmatch(block)
			if len(m) < 4 || !strings.EqualFold(m[1], m[3]) {
				unavailable = true
				return ""
			}
			model, ok := decodeYumiRecord(vars[YumiRecordPrefix+m[1]])
			if !ok || strings.TrimSpace(model) == "" {
				unavailable = true
				return ""
			}
			return model
		})
		if yumiAny.MatchString(out) {
			unavailable = true
		}
	}
	if gigaPresent.MatchString(out) {
		blocks := []string{}
		for _, m := range gigaBlock.FindAllStringSubmatch(out, -1) {
			if b := strings.TrimSpace(m[1]); b != "" {
				blocks = append(blocks, b)
			}
		}
		if len(blocks) == 0 {
			unavailable = true
		} else {
			out = strings.TrimSpace(strings.Join(blocks, "\n\n"))
			status = OriginalGigaTrans
			count = max(count, len(blocks))
		}
	}
	if unavailable {
		return "", OriginalUnavailable, count
	}
	return out, status, count
}

// BlockScan finds the copies of a dropped original that was put together
// from several translation blocks, or restored from the record of one Yumi
// marker (alone or with literal text around it). Its text can be nowhere as
// one run (lifecycle.ShowsDropped does not see it), so the displays and records of
// the chat are read again: a display whose original, restored with the
// records stored for its markers, is the dropped text goes, and with it the
// records it was restored from. A record left out of an event is taken from
// the chat's other events. What cannot be restored is left as it is.
type BlockScan struct {
	text    string
	held    map[string]bool
	shown   map[string][]string          // display -> the records its markers name
	records map[string]map[string]string // record name -> stored text -> its .model text
}

// NewBlockScan starts a scan for a dropped text; held is what the chat
// holds. nil when no display can have the text as its original (a stored
// display or record itself is being dropped).
func NewBlockScan(text string, held map[string]bool) *BlockScan {
	if strings.TrimSpace(text) == "" || yumiAny.MatchString(text) || gigaPresent.MatchString(text) {
		return nil
	}
	if _, ok := decodeYumiRecord(text); ok {
		return nil
	}
	return &BlockScan{text: text, held: held, shown: map[string][]string{}, records: map[string]map[string]string{}}
}

// Event reads the displays and records one stored event has of a chat. Every
// chat object is read alike, also one marked as holding only the changes.
func (s *BlockScan) Event(raw json.RawMessage, chat string) {
	type stored struct {
		ChatID *string `json:"chat_id"`
		Rows   []struct {
			Data struct {
				Text *string `json:"text"`
			} `json:"data"`
		} `json:"rows"`
		ScriptState map[string]struct {
			Text *string `json:"text"`
		} `json:"scriptstate"`
	}
	var ev struct {
		Stored *stored `json:"stored_chat"`
		Event  *stored `json:"event_chat"`
		Reread *stored `json:"reread_chat"`
	}
	// a field of another type is skipped, the rest is read
	_ = json.Unmarshal(raw, &ev)
	for _, c := range []*stored{ev.Stored, ev.Event, ev.Reread} {
		if c == nil {
			continue
		}
		own := ""
		if c.ChatID != nil {
			own = *c.ChatID
		}
		if own != chat {
			continue
		}
		for _, r := range c.Rows {
			if r.Data.Text != nil {
				s.display(*r.Data.Text)
			}
		}
		for name, v := range c.ScriptState {
			if v.Text != nil {
				s.record(name, *v.Text)
			}
		}
	}
}

func (s *BlockScan) display(text string) {
	if _, ok := s.shown[text]; ok || !strings.Contains(text, "<") {
		return
	}
	if !yumiAny.MatchString(text) {
		// GigaTrans blocks carry their originals: decided at once
		if original, _, blocks := canonicalBlocks(text, nil); blocks > 1 && original == s.text {
			s.shown[text] = nil
		}
		return
	}
	var names []string
	for _, m := range yumiMarker.FindAllStringSubmatch(text, -1) {
		if name := YumiRecordPrefix + m[1]; !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	s.shown[text] = names
}

func (s *BlockScan) record(name, text string) {
	if !strings.HasPrefix(name, YumiRecordPrefix) {
		return
	}
	if _, ok := s.records[name][text]; ok {
		return
	}
	model, ok := decodeYumiRecord(text)
	if !ok || strings.TrimSpace(model) == "" {
		return
	}
	if s.records[name] == nil {
		s.records[name] = map[string]string{}
	}
	s.records[name][text] = model
}

// recordUse is a record read with one of its originals (the texts stored for
// a record can differ in their translation alone).
type recordUse struct{ name, model string }

type blockReading struct {
	text string
	uses []recordUse
}

// maxBlockReadings bounds the readings of one display whose records were
// each stored with several originals; a display over it is left as it is.
const maxBlockReadings = 256

// readings are the originals a display has with the records stored for its
// markers; none when a record is not known.
func (s *BlockScan) readings(display string, names []string) []blockReading {
	all := [][]recordUse{nil}
	texts := map[recordUse]string{}
	for _, name := range names {
		models := map[string]bool{}
		for text, model := range s.records[name] {
			models[model] = true
			texts[recordUse{name, model}] = text
		}
		if len(all)*len(models) > maxBlockReadings {
			return nil
		}
		var next [][]recordUse
		for _, uses := range all {
			for model := range models {
				next = append(next, append(slices.Clone(uses), recordUse{name, model}))
			}
		}
		all = next
	}
	var out []blockReading
	for _, uses := range all {
		vars := map[string]string{}
		for _, u := range uses {
			vars[u.name] = texts[u]
		}
		if text, status := CanonicalOriginal(display, vars); status != OriginalUnavailable {
			out = append(out, blockReading{text, uses})
		}
	}
	return out
}

// Result gives, by their exact stored text, the displays of the dropped text
// and the records only they use (gone), and the records a display of a text
// the chat holds uses (kept: never removed, whatever they contain).
//
// A record of a dropped display stays when a display that stays uses it, when
// the chat holds its original anywhere, or when a record of another name,
// not shown to be the dropped text's, is stored with the same text.
func (s *BlockScan) Result() (gone, kept []string) {
	dropped, holding, staying := map[recordUse]bool{}, map[recordUse]bool{}, map[recordUse]bool{}
	for display, names := range s.shown {
		readings := s.readings(display, names)
		isDropped, isHeld, isOther := false, s.held[display], false
		for _, r := range readings {
			var in map[recordUse]bool
			switch {
			case s.held[r.text]:
				isHeld, in = true, holding
			case r.text == s.text:
				isDropped, in = true, dropped
			default:
				isOther = true
				continue
			}
			for _, u := range r.uses {
				in[u] = true
			}
		}
		switch {
		case isHeld:
		case isDropped:
			gone = append(gone, display)
		case isOther || len(readings) == 0:
			// another text's display (dropped on its own turn, or not applied
			// yet), or one whose text is not known
			for _, name := range names {
				for _, model := range s.records[name] {
					staying[recordUse{name, model}] = true
				}
			}
		}
	}
	free := map[recordUse]bool{}
	for u := range dropped {
		free[u] = !holding[u] && !staying[u] && !s.holds(u.model)
	}
	goes := map[string]bool{} // stored record text -> every record with it is free
	for name, texts := range s.records {
		for text, model := range texts {
			u := recordUse{name, model}
			was, seen := goes[text]
			goes[text] = free[u] && (was || !seen)
			if holding[u] && !slices.Contains(kept, text) {
				kept = append(kept, text)
			}
		}
	}
	for text, ok := range goes {
		if ok {
			gone = append(gone, text)
		}
	}
	slices.Sort(gone)
	slices.Sort(kept)
	return gone, kept
}

// holds says the chat holds a record's original, alone or within a text.
func (s *BlockScan) holds(model string) bool {
	if text, status := CanonicalOriginal(model, nil); status == OriginalGigaTrans {
		model = text
	}
	model = strings.TrimSpace(model)
	for h := range s.held {
		if strings.Contains(h, model) {
			return true
		}
	}
	return false
}

// datePattern is a date a chat variable may hold: year, month and day
// (yyyy/mm/dd, yyyy-mm-dd or yyyy.mm.dd), with an optional time. A
// variable is read by its value, never by its name.
var datePattern = regexp.MustCompile(`^\d{1,4}[-/.]\d{1,2}[-/.]\d{1,2}(?:[ T]\d{1,2}:\d{2}(?::\d{2})?)?$`)

// storyDate reports a variable value that is a date (a JSON string value
// is read as its text).
func storyDate(v string) (string, bool) {
	v = strings.TrimSpace(v)
	var s string
	if json.Unmarshal([]byte(v), &s) == nil {
		v = strings.TrimSpace(s)
	}
	if datePattern.MatchString(v) {
		return v, true
	}
	if d := memory.StoryDateWithWeekday(v); strings.Contains(d, " (") {
		return d, true
	}
	return memory.ReadDate(v)
}
