package store

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"sync"
	"unsafe"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

// Bounds of the known cache: both hold at once, and a chat's memory larger
// than knownCacheEntryMax is read from the database every time.
const (
	knownCacheEntries  = 32
	knownCacheBytes    = 24 << 20
	knownCacheEntryMax = 4 << 20
)

// knownCache keeps the hydrated stored items (readKnownWithDates) of the
// last read scopes. The zero value caches nothing; SetKnownCache turns it on.
//
// Which jobs a chat reads, their turns and their dates are read from the
// database on every read and are the key, so a reroll, a remake, a changed
// date or another scope is another key. What the key cannot show is a stored
// row changed in place (an edit, a hold, a rename or merge, a body scan, a
// scrub): every writer calls DB.invalidateKnown after its commit, which
// drops all entries and moves the epoch, and a read that began before the
// move stores nothing (put).
//
// An entry is never handed out or kept as the caller holds it: it is copied
// whole both ways, so a caller changing its Known changes no later read.
type knownCache struct {
	mu      sync.Mutex
	on      bool
	epoch   uint64
	entries map[knownKey]*list.Element
	order   list.List // *knownEntry, the most recently used first
	bytes   int
}

type knownKey [sha256.Size]byte

type knownEntry struct {
	key   knownKey
	known memory.Known
	bytes int
}

// SetKnownCache turns the cache of read memories on or off. On is only right
// for a handle every write of the database goes through (the backend's own):
// rows written by another handle or by hand are not seen as changes.
func (d *DB) SetKnownCache(on bool) {
	if d == nil {
		return
	}
	c := &d.known
	c.mu.Lock()
	defer c.mu.Unlock()
	c.on = on
	c.drop()
}

// invalidateKnown drops every cached memory read. Each write of stored items
// (names, relations, memories, mentions, awareness, links, scene marks, body
// events, merges, jobs) calls it after its commit, also when the commit's
// outcome is not known: a missed one could deliver a memory as it was before
// it became a secret.
func (d *DB) invalidateKnown() {
	if d == nil {
		return
	}
	d.vectorEpoch.Add(1) // stored memory edits can also change document links
	c := &d.known
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drop()
}

// KnownEpoch counts invalidations of hydrated memories.
func (d *DB) KnownEpoch() uint64 { return d.knownEpoch() }

// knownEpoch counts the invalidations so far. A read notes it before its
// first query; what it read may be kept only while the epoch is the same.
func (d *DB) knownEpoch() uint64 {
	if d == nil {
		return 0
	}
	c := &d.known
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epoch
}

// drop empties the cache and moves the epoch; the caller holds mu.
func (c *knownCache) drop() {
	c.epoch++
	c.entries = nil
	c.order.Init()
	c.bytes = 0
}

// get gives a copy of the entry under the key.
func (c *knownCache) get(key knownKey) (memory.Known, bool) {
	c.mu.Lock()
	e, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return memory.Known{}, false
	}
	c.order.MoveToFront(e)
	known := e.Value.(*knownEntry).known
	c.mu.Unlock()
	return cloneKnown(known), true // an entry's data is never written again
}

// put keeps a copy of what a read that began at epoch gave, unless the cache
// is off, something was written since, or the entry is too large.
func (c *knownCache) put(key knownKey, epoch uint64, k memory.Known) {
	c.mu.Lock()
	stale := !c.on || c.epoch != epoch
	c.mu.Unlock()
	if stale {
		return
	}
	size := knownSize(k)
	if size > knownCacheEntryMax {
		return
	}
	entry := &knownEntry{key: key, known: cloneKnown(k), bytes: size}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.on || c.epoch != epoch {
		return
	}
	if c.entries == nil {
		c.entries = map[knownKey]*list.Element{}
	}
	if old, ok := c.entries[key]; ok {
		c.remove(old)
	}
	c.entries[key] = c.order.PushFront(entry)
	c.bytes += size
	for len(c.entries) > knownCacheEntries || c.bytes > knownCacheBytes {
		c.remove(c.order.Back())
	}
}

// remove takes one entry out; the caller holds mu.
func (c *knownCache) remove(e *list.Element) {
	entry := c.order.Remove(e).(*knownEntry)
	delete(c.entries, entry.key)
	c.bytes -= entry.bytes
}

// enabled reports whether reads are kept, with the epoch now.
func (c *knownCache) enabled() (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.epoch, c.on
}

// knownKeyOf is the exact input of one hydration: the jobs in read order,
// each with its turn and date, the pending turn's day, and whether mentions
// are read. Each text is written with its length, so no two inputs share one
// encoding.
func knownKeyOf(jobs []int64, turn map[int64]int, date map[int64]string, pendingDay body.Day, mentions bool) knownKey {
	h := sha256.New()
	var b []byte
	text := func(s string) {
		b = binary.AppendUvarint(b, uint64(len(s)))
		b = append(b, s...)
	}
	b = binary.AppendUvarint(b, uint64(len(jobs)))
	text(pendingDay.Axis)
	b = binary.AppendVarint(b, int64(pendingDay.N))
	if mentions {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	for _, j := range jobs {
		b = binary.AppendVarint(b, j)
		b = binary.AppendVarint(b, int64(turn[j]))
		text(date[j])
		if len(b) >= 4096 {
			h.Write(b)
			b = b[:0]
		}
	}
	h.Write(b)
	var key knownKey
	h.Sum(key[:0])
	return key
}

// cloneKnown copies a Known with everything it points to: the copy and the
// original share no slice and no pointer. nil stays nil and an empty list
// stays an empty list.
func cloneKnown(k memory.Known) memory.Known {
	k.Names = slices.Clone(k.Names)
	k.Relations = slices.Clone(k.Relations)
	k.Memories = slices.Clone(k.Memories)
	for i := range k.Memories {
		m := &k.Memories[i]
		m.OriginJob = clonePointer(m.OriginJob)
		m.BodyWords = slices.Clone(m.BodyWords)
		m.Changed = slices.Clone(m.Changed)
		cloneMemoryInto(&m.Memory)
	}
	// KnownAwareness, KnownLink and KnownScene hold only texts and numbers.
	k.Awareness = slices.Clone(k.Awareness)
	k.Links = slices.Clone(k.Links)
	k.Scenes = slices.Clone(k.Scenes)
	k.BodyBoundaries = slices.Clone(k.BodyBoundaries)
	for i := range k.BodyBoundaries {
		k.BodyBoundaries[i].Awareness = slices.Clone(k.BodyBoundaries[i].Awareness)
	}
	return k
}

// cloneMemoryInto replaces what m points to with copies.
func cloneMemoryInto(m *memory.Memory) {
	m.Imp = clonePointer(m.Imp)
	m.Was = slices.Clone(m.Was)
	if m.Roles != nil {
		r := *m.Roles
		r.Actor = slices.Clone(r.Actor)
		r.Target = slices.Clone(r.Target)
		r.Object = slices.Clone(r.Object)
		r.Place = slices.Clone(r.Place)
		r.Speaker = slices.Clone(r.Speaker)
		r.Listener = slices.Clone(r.Listener)
		m.Roles = &r
	}
	m.Effects = slices.Clone(m.Effects)
	for i := range m.Effects {
		m.Effects[i].Was = slices.Clone(m.Effects[i].Was)
	}
	m.SeenBy = slices.Clone(m.SeenBy)
	m.To = slices.Clone(m.To)
	m.Basis = clonePointer(m.Basis)
	m.Affect = clonePointer(m.Affect)
	m.Unlike = slices.Clone(m.Unlike)
	m.Knows = slices.Clone(m.Knows)
	m.Unaware = slices.Clone(m.Unaware)
	m.HideFrom = slices.Clone(m.HideFrom)
	m.AllowTo = slices.Clone(m.AllowTo)
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// allocationBytes covers size-class rounding and large allocation pages.
func allocationBytes(n int) int {
	if n == 0 {
		return 0
	}
	if n >= 32768 {
		return (n + 8191) &^ 8191
	}
	return (n + n/4 + 15) &^ 15
}

// knownSize estimates the memory a Known holds: its structs, and each text
// rounded up as it is allocated. The copy kept shares its texts with the copy
// a caller holds, so this is rather too much than too little.
func knownSize(k memory.Known) int {
	// Charge the bounded map and list bookkeeping, including retained buckets.
	n := 4096 + 64 + allocationBytes(int(unsafe.Sizeof(knownEntry{})))
	text := func(list ...string) {
		for _, s := range list {
			n += allocationBytes(len(s))
		}
	}
	texts := func(list []string) {
		n += allocationBytes(cap(list) * int(unsafe.Sizeof("")))
		text(list...)
	}
	knows := func(a memory.Knows) { text(a.Who, a.Via, a.From, a.Extent, a.Part, a.Ref, a.Q) }
	aware := func(list []memory.KnownAwareness) {
		n += allocationBytes(cap(list) * int(unsafe.Sizeof(memory.KnownAwareness{})))
		for i := range list {
			text(list[i].Target, list[i].Kind)
			knows(list[i].Knows)
		}
	}
	n += allocationBytes(cap(k.Names) * int(unsafe.Sizeof(memory.KnownName{})))
	for i := range k.Names {
		v := &k.Names[i]
		text(v.ID, v.Name, v.Type, v.Q, v.PersonUID, v.Body)
	}
	n += allocationBytes(cap(k.Relations) * int(unsafe.Sizeof(memory.KnownRelation{})))
	for i := range k.Relations {
		v := &k.Relations[i]
		text(v.ID, v.Name, v.SameAs, v.How, v.Q)
	}
	n += allocationBytes(cap(k.Memories) * int(unsafe.Sizeof(memory.KnownMemory{})))
	for i := range k.Memories {
		m := &k.Memories[i]
		text(m.LogicalID, m.ID, m.Date, m.Ref, m.Memory.ID, m.Kind, m.Body, m.Q, m.At, m.Scene, m.Time, m.Outcome, m.Setting,
			m.About, m.Slot, m.Mode, m.Scope, m.Terms, m.Status, m.Owner, m.Aspect, m.Expressed, m.Differs)
		n += 32 // the numbers OriginJob and Imp point to
		texts(m.BodyWords)
		texts(m.Changed)
		texts(m.Was)
		texts(m.SeenBy)
		texts(m.To)
		texts(m.Unlike)
		texts(m.Unaware)
		texts(m.HideFrom)
		texts(m.AllowTo)
		if r := m.Roles; r != nil {
			n += allocationBytes(int(unsafe.Sizeof(*r)))
			for _, list := range [][]string{r.Actor, r.Target, r.Object, r.Place, r.Speaker, r.Listener} {
				texts(list)
			}
		}
		n += allocationBytes(cap(m.Effects) * int(unsafe.Sizeof(memory.Effect{})))
		for j := range m.Effects {
			e := &m.Effects[j]
			text(e.About, e.Slot, e.Before, e.Value, e.Delta, e.Status, e.How)
			texts(e.Was)
		}
		if b := m.Basis; b != nil {
			n += allocationBytes(int(unsafe.Sizeof(*b)))
			text(b.Via, b.From, b.Ref, b.Confidence)
		}
		if a := m.Affect; a != nil {
			n += allocationBytes(int(unsafe.Sizeof(*a)))
			text(a.Intensity, a.Persistence)
		}
		n += allocationBytes(cap(m.Knows) * int(unsafe.Sizeof(memory.Knows{})))
		for j := range m.Knows {
			knows(m.Knows[j])
		}
	}
	aware(k.Awareness)
	n += allocationBytes(cap(k.Links) * int(unsafe.Sizeof(memory.KnownLink{})))
	for i := range k.Links {
		v := &k.Links[i]
		text(v.ID, v.From, v.Rel, v.To)
	}
	n += allocationBytes(cap(k.Scenes) * int(unsafe.Sizeof(memory.KnownScene{})))
	for i := range k.Scenes {
		text(k.Scenes[i].ID, k.Scenes[i].Change)
	}
	n += allocationBytes(cap(k.BodyBoundaries) * int(unsafe.Sizeof(memory.KnownBodyBoundary{})))
	for i := range k.BodyBoundaries {
		v := &k.BodyBoundaries[i]
		text(v.Who, v.EpisodeID)
		aware(v.Awareness)
	}
	return n
}
