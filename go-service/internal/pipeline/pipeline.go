// Package pipeline runs stored observations through ingest and lifecycle and
// saves the result. The raw observation is already stored when it runs. A
// failure stops the batch and is returned, so the plugin keeps and resends
// it; the host output is never affected.
package pipeline

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
)

// Store is the part of store.DB the pipeline uses.
type Store interface {
	// LoadSession reads a stored chat. A chat observed without any turn is
	// not found, but its session can come with what was applied to it.
	LoadSession(key string) (*lifecycle.Session, bool, error)
	SaveSession(s *lifecycle.Session, events []lifecycle.Event, renames []lifecycle.Rename) error
	// RawTextsOf passes the stored raw events of a plugin chat (every text
	// the plugin sent, so every text it may later send as a fingerprint).
	RawTextsOf(chat string, fn func(json.RawMessage)) error
}

type Pipeline struct {
	store Store

	// Changed, when set, is told of a chat whose turns changed (it runs with
	// the chat's lock held and must not block: the generation worker only
	// records the turns). The three callbacks here can run for different
	// chats at the same time.
	Changed func(s *lifecycle.Session)
	// Observed is diagnostic only, after SaveSession succeeded. It must not
	// block or modify the session or its already-persisted events.
	Observed func(s *lifecycle.Session, events []lifecycle.Event, started time.Time, elapsedMS int64)

	// Label, when set, is told a chat's host names (chat list) when they
	// differ from the last ones told; a failure is only logged by it.
	Label func(key, charName, chatName string)

	// see locks.go
	gate sync.RWMutex
	mu   sync.Mutex

	// guarded by mu; a session itself belongs to who holds its chat's lock
	// (or gate alone)
	locks     map[string]*chatLock
	sessions  map[string]*lifecycle.Session
	used      map[string]uint64 // session -> when it was last asked for (tick)
	tick      uint64
	limit     int
	labels    map[string][2]string
	shown     map[string]*ingest.Shown // read when a reply's text is unknown (settleReplies); its content is the chat's as the session is
	unmatched map[string][2]string     // branch -> the parent its copies were not found in, until that parent changes
	applied   uint64
	resent    uint64
	failures  uint64
	lastError string

	// both lock themselves; replaced only by Reset
	texts *ingest.TextCache
	bases *ingest.Bases
}

func New(store Store) *Pipeline {
	p := &Pipeline{store: store, limit: defaultSessions,
		locks: map[string]*chatLock{}, sessions: map[string]*lifecycle.Session{}, used: map[string]uint64{},
		shown: map[string]*ingest.Shown{}, unmatched: map[string][2]string{},
		texts: ingest.NewTextCache(), bases: ingest.NewBases()}
	// runs inside Process (the chat's lock held): after a restart, the chat's
	// stored raw events give back every text the plugin may now send as a
	// fingerprint (display texts, translation records, rows without chatId)
	p.texts.Load = func(chat string) bool {
		if chat != "" {
			if _, err := p.session("chat:" + chat); err != nil { // stored revisions
				return false
			}
		}
		return p.store.RawTextsOf(chat, p.texts.LearnEvent) == nil
	}
	return p
}

// session returns the chat's session, loading it (and warming the text
// cache with its stored texts) when it is not in memory. The caller holds
// the chat's lock, or gate alone.
func (p *Pipeline) session(key string) (*lifecycle.Session, error) {
	if s := p.cached(key); s != nil {
		return s, nil
	}
	loaded, found, err := p.store.LoadSession(key)
	if err != nil {
		return nil, err
	}
	switch {
	case found:
		p.warm(loaded)
	case loaded == nil || loaded.Key != key:
		loaded = lifecycle.NewSession(key)
	default:
		// a chat observed without any turn: not a stored one, but what was
		// applied to it is known (Progress), so an older view is passed over
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessions[key] = loaded
	p.touch(key)
	return loaded, nil
}

// cached is the chat's session when it is in memory, else nil.
func (p *Pipeline) cached(key string) *lifecycle.Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.sessions[key]
	if s != nil {
		p.touch(key)
	}
	return s
}

// touch notes that a session is used now. Call it with mu held.
func (p *Pipeline) touch(key string) {
	p.tick++
	p.used[key] = p.tick
}

// Chats are the chats these events are about, each once (observe.ChatLister:
// batches of one chat are stored and applied in the order they came).
func (p *Pipeline) Chats(events []json.RawMessage) []string {
	var out []string
	for _, raw := range events {
		for _, key := range ingest.SessionKeysOf(raw) {
			if !slices.Contains(out, key) {
				out = append(out, key)
			}
		}
	}
	return out
}

// Process applies every chat snapshot in the records, in order. It reports
// whether the plugin should resend texts after a cache miss or a rejected
// auxiliary text. On the first failure it stops and returns the
// error; records before it stay applied and are recognised when resent.
// observe.ErrNeedFull stops it the same way: a delta's base is not known
// here, and the plugin sends the batch again with whole snapshots.
func (p *Pipeline) Process(records []observe.Record) (resendText bool, err error) {
	p.gate.RLock()
	defer p.gate.RUnlock()
	for _, rec := range records {
		resend, err := p.processEvent(rec)
		resendText = resendText || resend
		if err != nil {
			return resendText, err
		}
	}
	return resendText, nil
}

// processEvent applies one event with the locks of the chats it names held
// from its first snapshot to its last.
func (p *Pipeline) processEvent(rec observe.Record) (resendText bool, err error) {
	ev, err := ingest.Decode(rec.Event)
	if err != nil {
		// an undecodable event will not decode on a resend either
		p.fail(err)
		return false, nil
	}
	defer p.lockChats(ev.SessionKeys()...)()
	boot, seq := ev.Boot(), ev.Seq()
	for part, res := range ev.Results(p.texts, p.bases) {
		resendText = resendText || res.NeedText
		key, mark := res.Snapshot.SessionKey, progressMark(seq, part)
		if key == "" {
			continue
		}
		// A restored event from another host boot can fill history until
		// this chat has a live snapshot from the active boot. After that it
		// remains a raw observation and cannot roll the chat back.
		if rec.ActiveBootID != "" && boot != "" && boot != rec.ActiveBootID {
			s, err := p.session(key)
			if err != nil {
				return resendText, err
			}
			if _, applied := s.Progress[rec.ActiveBootID]; applied {
				p.countResent()
				continue
			}
		}
		if res.NeedFull {
			s, err := p.session(key)
			if err != nil {
				p.fail(err)
				return resendText, err
			}
			if last, ok := s.Progress[boot]; ok && mark <= last {
				p.countResent() // applied before; its rows are not needed
				continue
			}
			return resendText, observe.ErrNeedFull
		}
		applied, err := p.apply(res, boot, mark)
		if err != nil {
			p.fail(err)
			return resendText, err
		}
		// an observation from before what the chat shows now does not name it
		if applied {
			p.label(res)
		}
	}
	ev.Keep(p.bases)
	return resendText, nil
}

// label passes on a chat's names once they change; a name not sent keeps
// the one known.
func (p *Pipeline) label(res ingest.Result) {
	if p.Label == nil || (res.ChatName == "" && res.CharName == "") {
		return
	}
	key := res.Snapshot.SessionKey
	now, changed := p.relabel(key, res.CharName, res.ChatName)
	if changed {
		p.Label(key, now[0], now[1])
	}
}

func (p *Pipeline) relabel(key, charName, chatName string) (now [2]string, changed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.labels == nil {
		p.labels = map[string][2]string{}
	}
	was := p.labels[key]
	now = was
	if charName != "" {
		now[0] = charName
	}
	if chatName != "" {
		now[1] = chatName
	}
	p.labels[key] = now
	return now, now != was
}

// progressMark orders the snapshots of the plugin's events: seq, then the
// snapshot's place in its event (output: event chat, then re-read).
func progressMark(seq int64, part int) int64 { return seq*4 + int64(part) }

// apply applies one snapshot to its chat. A snapshot already applied to the
// same chat from the same plugin boot, or older than one applied (a resent
// or late observation), would repeat history or move the chat back to an
// older view and is skipped. The plugin sends its outbox in order and removes
// an event only after success, and observe.Server lets a chat's batches in
// one after another from the raw write on, so a snapshot is never applied
// before an earlier one of the same boot that was not. It reports whether the
// snapshot was applied and saved.
func (p *Pipeline) apply(res ingest.Result, boot string, mark int64) (applied bool, err error) {
	started := time.Now()
	snap := res.Snapshot
	s, err := p.session(snap.SessionKey)
	if err != nil {
		return false, err
	}
	if boot != "" {
		if last, ok := s.Progress[boot]; ok && mark <= last {
			p.countResent()
			return false, nil
		}
	}
	p.settleReplies(s, res) // reads Progress as it was before this snapshot
	if boot != "" {
		s.Progress[boot] = mark
	}
	s.Apply(snap)
	// a branch first seen with its parent records which parent turns its
	// copies are, once (also when a late marker names another parent)
	if s.BranchOf[0] != "" && s.CopiesOf != s.BranchOf {
		if err := p.recordCopies(s); err != nil {
			p.forgetSession(snap.SessionKey)
			return false, err
		}
	}
	events, renames := s.TakeEvents(), s.TakeRenames()
	dropped := s.PrunedTexts()
	if err := p.store.SaveSession(s, events, renames); err != nil {
		// the stored state is the last good one; reload it next time
		p.forgetSession(snap.SessionKey)
		return false, err
	}
	// the bodies a reroll or an edit dropped leave the text cache too (a
	// chat without id shares its cache key with other such chats: left)
	if chat, ok := strings.CutPrefix(s.Key, "chat:"); ok && (len(dropped) > 0 || p.texts.HasDropped(chat)) {
		held := s.Held()
		for _, texts := range dropped {
			for _, t := range texts {
				if !held[t] {
					p.texts.ForgetText(chat, t, held)
				}
			}
		}
		p.texts.Held(chat, held)
	}
	p.mu.Lock()
	p.applied++
	shown := p.shown[s.Key]
	if len(events) > 0 || len(renames) > 0 {
		p.parentChanged(s.Key)
	}
	p.mu.Unlock()
	if shown != nil {
		shown.Keep(res)
	}
	if p.Observed != nil {
		p.Observed(s, events, started, time.Since(started).Milliseconds())
	}
	if len(events) > 0 && p.Changed != nil {
		p.Changed(s)
	}
	return true, nil
}

// settleReplies tells the replies that changed from those whose text is only
// not known here (ingest.Shown). A translated reply comes back as the
// fingerprint of its translation: once the chat was let go of or the backend
// restarted, and the observation that carried the text is deleted, nothing
// here has it, and the reply would lose its stored body, its confirmation and
// its memory though it is the same. What each reply showed last is read back
// from the chat's stored observations the first time that happens, and kept
// up with while the chat is in memory.
func (p *Pipeline) settleReplies(s *lifecycle.Session, res ingest.Result) {
	if !res.UnknownReplies() {
		return
	}
	p.mu.Lock()
	shown := p.shown[s.Key]
	p.mu.Unlock()
	if shown == nil {
		shown = ingest.NewShown(s.Key)
		chat, ok := strings.CutPrefix(s.Key, "chat:")
		if !ok {
			chat = "" // a chat without id
		}
		err := p.store.RawTextsOf(chat, func(raw json.RawMessage) {
			shown.Event(raw, func(boot string, seq int64, part int) bool {
				last, ok := s.Progress[boot]
				return ok && progressMark(seq, part) <= last
			})
		})
		if err != nil {
			// not read: no change is known from it (read again next time)
			shown = ingest.NewShown(s.Key)
		}
		shown.Done()
		if err == nil {
			p.mu.Lock()
			p.shown[s.Key] = shown
			p.mu.Unlock()
		}
	}
	shown.Settle(res, s.GenerationOf)
}

// recordCopies matches the branch with its parent (memory.RecordCopies). The
// parent is loaded for it, so a parent that does not hold the branch point is
// not read again until it changes, and neither is one whose copy here is not
// read yet.
func (p *Pipeline) recordCopies(s *lifecycle.Session) error {
	if s.BeforeMarker == nil || !copiesRead(s) {
		return nil
	}
	// noted before the parent is read: a change of the parent saved from here
	// on takes the note away again, one saved before is in what is read
	p.mu.Lock()
	tried := p.unmatched[s.Key] == s.BranchOf
	p.unmatched[s.Key] = s.BranchOf
	p.mu.Unlock()
	if tried {
		return nil
	}
	ok, err := memory.RecordCopies(s, func(key string) (*lifecycle.Session, bool, error) {
		if key == s.Key {
			return nil, false, nil
		}
		// the parent as stored, its lock not taken: two chats that name
		// each other as parent, observed at once, would wait for each
		// other. A session in memory is what is stored but while its own
		// observation is being applied.
		ps, found, err := p.store.LoadSession(key)
		if err != nil || !found {
			return nil, false, err
		}
		return ps, len(ps.Turns) > 0, nil
	})
	if ok || err != nil {
		p.mu.Lock()
		delete(p.unmatched, s.Key)
		p.mu.Unlock()
	}
	return err
}

// copiesRead says every turn the branch can have copied (before its marker)
// has its replies' texts; without them it is not matched yet.
func copiesRead(s *lifecycle.Session) bool {
	for _, t := range s.ActiveTurns() {
		if !s.BeforeMarker[t.ID] {
			continue
		}
		if src := memory.WholeSourceOf(s.Key, t); len(src.Responses) > 0 && !src.Readable() {
			return false
		}
	}
	return true
}

// parentChanged lets the branches of a chat that was saved or changed be
// matched with it again. Call it with mu held.
func (p *Pipeline) parentChanged(key string) {
	for branch, of := range p.unmatched {
		if of[0] == key {
			delete(p.unmatched, branch)
		}
	}
}

// warm gives the text cache the stored texts of a loaded chat, so rows the
// plugin sends as fingerprints after a backend restart are filled.
func (p *Pipeline) warm(s *lifecycle.Session) {
	chat := strings.TrimPrefix(s.Key, "chat:")
	if !strings.HasPrefix(s.Key, "chat:") {
		chat = ""
	}
	for _, t := range s.Turns {
		for _, m := range t.Members {
			if strings.HasPrefix(m.Key, "c:") {
				p.texts.Warm(ingest.TextKey{Chat: chat, Row: m.Key}, m.Data)
			}
		}
		for _, r := range t.Responses {
			if strings.HasPrefix(r.Key, "c:") {
				for _, rev := range r.Revisions {
					if rev.Data != "" { // an emptied replaced reply has no text
						p.texts.Warm(ingest.TextKey{Chat: chat, Row: r.Key}, rev.Data)
					}
				}
			}
		}
	}
}

func (p *Pipeline) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures++
	p.lastError = err.Error()
}

func (p *Pipeline) countResent() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resent++
}

// WithSession runs fn on a chat's session (loaded if not in memory) with
// the chat's lock held, so no observation of the chat is applied meanwhile;
// other chats go on. fn must only read the session, and must not call the
// pipeline for a session again.
func (p *Pipeline) WithSession(key string, fn func(s *lifecycle.Session)) error {
	p.gate.RLock()
	defer p.gate.RUnlock()
	defer p.lockChats(key)()
	s, err := p.session(key)
	if err != nil {
		return err
	}
	fn(s)
	return nil
}

// PendingTrailing is a chat's final active turn that is not confirmed yet
// and has a reply with text (1.10): attached, copied or moved as it is now,
// the chat's latest turn would have no memory (a turn is made once the next
// input confirms it).
type PendingTrailing struct {
	ChatID      string `json:"chat_id"`
	TurnID      int    `json:"turn_id"`
	DisplayTurn int    `json:"display_turn"` // its place among the active turns, 1-based
	HasReply    bool   `json:"has_reply"`
}

// ErrTrailingChanged: the trailing turn to confirm is not the one read (a
// reroll, an edit or a new input came), or is confirmed or gone.
var ErrTrailingChanged = errors.New("trailing_changed")

// TrailingOf reads a chat's pending trailing turn; it changes nothing.
func TrailingOf(s *lifecycle.Session) (PendingTrailing, bool) {
	pt, confirmed, ok := FinalOf(s)
	if !ok || confirmed {
		return PendingTrailing{}, false
	}
	return pt, true
}

// FinalOf reads a chat's final active turn with a readable reply, confirmed
// or not (confirmed reports which); it changes nothing. A confirm_trailing
// copy or move retried after a failed one finds its final turn confirmed
// already, its memory maybe still not made.
func FinalOf(s *lifecycle.Session) (pt PendingTrailing, confirmed, ok bool) {
	if s == nil {
		return PendingTrailing{}, false, false
	}
	turns := s.ActiveTurns()
	if len(turns) == 0 {
		return PendingTrailing{}, false, false
	}
	last := turns[len(turns)-1]
	if last.Off || !memory.SourceOf(s.Key, last).Readable() {
		return PendingTrailing{}, false, false
	}
	return PendingTrailing{ChatID: strings.TrimPrefix(s.Key, "chat:"), TurnID: last.ID, DisplayTurn: len(turns), HasReply: true}, last.Confirmed, true
}

// Locked is every chat's observation lock held at once (Pipeline.Locked), for
// a chat operation that reads or changes several chats: never WithSession inside
// it (the lock is not reentrant). Lock order: the generation worker's
// chat operation, then this lock, then a store transaction; never wait for
// a generation while holding it.
type Locked struct{ p *Pipeline }

// Locked runs fn while no observation is applied and no session is read.
func (p *Pipeline) Locked(fn func(l Locked) error) error {
	p.gate.Lock()
	defer p.gate.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.evict()
	}()
	return fn(Locked{p})
}

// Session is a stored chat's session: the one the pipeline holds, else the
// stored one, loaded and not kept (reading other chats does not grow what
// is held); found is false for a chat never stored. A session held without
// turns or an attached past may only be the answer to a read of an unknown
// chat (WithSession): the store tells.
func (l Locked) Session(key string) (*lifecycle.Session, bool, error) {
	if s := l.p.cached(key); s != nil && (len(s.Turns) > 0 || len(s.Past) > 0) {
		return s, true, nil
	}
	loaded, found, err := l.p.store.LoadSession(key)
	if err != nil || !found {
		return nil, false, err
	}
	return loaded, true, nil
}

// Chat is the chat's session as WithSession gives it (loaded and kept, a
// new one for a chat never stored).
func (l Locked) Chat(key string) (*lifecycle.Session, error) { return l.p.session(key) }

// Forget is ForgetLocked.
func (l Locked) Forget(key string) { l.p.ForgetLocked(key) }

// ConfirmTrailing confirms a chat's pending trailing turn, the turn id read
// (lifecycle.Session.ConfirmLast), and saves the chat as an observation
// does; on a save failure the stored state stays and the chat is reloaded
// next time. ErrTrailingChanged when the turn is no longer that pending
// turn. The caller tells the generation worker (Changed is told too).
func (l Locked) ConfirmTrailing(key string, turnID int) (*lifecycle.Session, error) {
	p := l.p
	started := time.Now()
	s, found, err := l.Session(key)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrTrailingChanged
	}
	if pt, ok := TrailingOf(s); !ok || pt.TurnID != turnID || !s.ConfirmLast(turnID, "confirm_trailing") {
		return s, ErrTrailingChanged
	}
	events := s.TakeEvents()
	if err := p.store.SaveSession(s, events, s.TakeRenames()); err != nil {
		// the stored state is the last good one; reload it next time
		p.forgetSession(key)
		return nil, err
	}
	p.mu.Lock()
	p.parentChanged(key)
	p.mu.Unlock()
	if p.Observed != nil {
		p.Observed(s, events, started, time.Since(started).Milliseconds())
	}
	if len(events) > 0 && p.Changed != nil {
		p.Changed(s)
	}
	return s, nil
}

// Diagnostics reports processing counts for /diagnostics.
func (p *Pipeline) Diagnostics() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{"snapshots_applied": p.applied, "resent_skipped": p.resent, "process_failures": p.failures, "process_last_error": p.lastError, "sessions": len(p.sessions)}
}
