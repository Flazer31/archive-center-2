package pipeline

import (
	"cmp"
	"slices"
	"strings"
	"sync"
)

// Locks, always taken in this order: the generation worker's own (a chat
// operation) or observe.Server's (its applyMu, then the batch's place in each
// of its chats' queues), gate, the chats' (by key, in order), a store
// transaction. A branch's parent is read as stored, without its lock. mu
// is the innermost and only guards the maps and counters: nothing that can
// wait (a load, a save, a callback) runs under it.
//
// Observations and reads of different chats run at the same time: each holds
// gate for reading and its own chats' locks. An operation on several chats
// (Locked) or on all of them (Reset) holds gate alone, and needs no chat's
// lock then.

// defaultSessions is how many chats' sessions are kept in memory besides
// those in use; a chat let go is loaded again when it is needed.
const defaultSessions = 64

// chatLock is one chat's lock. refs counts who holds it or waits for it: the
// lock and the chat's session stay while there is one, so a chat never has
// two sessions that both change.
type chatLock struct {
	mu   sync.Mutex
	refs int
}

// lockChats takes the locks of these chats and returns their release. The
// order of the keys is the same for everyone, so two events that name the
// same two chats the other way round do not wait for each other.
func (p *Pipeline) lockChats(keys ...string) (release func()) {
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	held := make([]*chatLock, len(keys))
	p.mu.Lock()
	for i, key := range keys {
		l := p.locks[key]
		if l == nil {
			l = &chatLock{}
			p.locks[key] = l
		}
		l.refs++
		held[i] = l
	}
	p.mu.Unlock()
	for _, l := range held {
		l.mu.Lock()
	}
	return func() {
		for _, l := range held {
			l.mu.Unlock()
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		for i, key := range keys {
			if held[i].refs--; held[i].refs == 0 {
				delete(p.locks, key)
			}
		}
		p.evict()
	}
}

// evict lets go of the sessions used longest ago beyond the limit, never one
// in use, with the chat's texts. Call it with mu held.
func (p *Pipeline) evict() {
	if len(p.sessions) <= p.limit {
		return
	}
	idle := make([]string, 0, len(p.sessions))
	for key := range p.sessions {
		if p.locks[key] == nil {
			idle = append(idle, key)
		}
	}
	if len(idle) <= p.limit {
		return
	}
	slices.SortFunc(idle, func(a, b string) int { return cmp.Compare(p.used[a], p.used[b]) })
	for _, key := range idle[:len(idle)-p.limit] {
		p.drop(key)
		// a chat without id shares its texts' key with other such chats
		if chat, ok := strings.CutPrefix(key, "chat:"); ok && chat != "" {
			p.texts.Release(chat)
		}
	}
}

// drop takes a session out of memory; the stored one is loaded next time.
// Call it with mu held.
func (p *Pipeline) drop(key string) {
	delete(p.sessions, key)
	delete(p.used, key)
	delete(p.labels, key)
	delete(p.shown, key)
	delete(p.unmatched, key)
}

// forgetSession drops a session whose save failed: what is stored is the
// last good state.
func (p *Pipeline) forgetSession(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sessions, key)
	delete(p.used, key)
	delete(p.shown, key)
	delete(p.unmatched, key)
}
