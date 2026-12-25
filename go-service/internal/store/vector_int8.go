package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Two-stage vector reads (2.1). Stage 1 decides from an 8-bit copy of a
// stored vector, kept in memory, with a certified error bound; stage 2 reads
// the stored float32 vector and computes with the original functions
// (leaveOneOutScores, scoreVectorsSeen) whatever stage 1 cannot decide. Only
// answers that stage 2 would certainly repeat are taken from stage 1, so the
// results are those of a full read. Nothing here is approximate or top-K.
//
// The cache is off until SetVectorCache(true): with it off the three entry
// points below are the original reads.

const (
	// vectorInt8MaxBytes bounds the cache: 8-bit vectors, population sums and
	// their bookkeeping together.
	vectorInt8MaxBytes = 32 << 20
	// vectorInt8Overhead is charged for each entry besides its numbers: the
	// entry (80 bytes), its value (64), and its map slot (40 bytes at a load
	// of at least 7/16), rounded up.
	vectorInt8Overhead = 320
	// vectorInt8MinIDs: below it the plain read is one or two short pages, and
	// a key query first would not save anything.
	vectorInt8MinIDs = 64
	// roundoff is the unit roundoff u of float64.
	roundoff = 0x1p-53
)

// vectorKey names one stored vector as one memory uses it: the hash of the
// embedding space with its dimension, the document hash, the document
// revision and the time the vector row was written.
//
// It is read from the database in every request, so a changed document, an
// edited revision or a removed link gives another key or none, and an old
// entry is never found again (it leaves by eviction). SetDocHashes therefore
// has nothing to drop. SaveEmbeddings keeps a vector that is already stored;
// a vector deleted (ForgetVectors, a chat's deletion, ResetData) and embedded
// again has a new created_at, so the entry of its first life is not found
// either. AdoptCanonicalLegacySpace copies the vector bytes under another
// space, which is another key. No statement of the service changes the vector
// bytes of an existing row.
type vectorKey [sha256.Size]byte

// vectorInt8 is an 8-bit copy of a unit vector v. It stands for the real
// vector v^ with v^_i = scale*q_i. Immutable once made.
type vectorInt8 struct {
	q      []int8
	scale  float64 // max|v_i|/127
	err    float64 // at least the norm of v-v^ (see quantizeInt8)
	square float64 // the squared norm of v^
	norm   float64 // at least the norm of v^
}

// vectorSum is the exact float64 sum of a population's unit vectors, in the
// order the original read adds them, and their count. Immutable once made.
type vectorSum struct {
	sum   []float64
	count int
}

type vectorInt8Entry struct {
	key        vectorKey
	vector     *vectorInt8
	sum        *vectorSum
	size       int64
	prev, next *vectorInt8Entry
}

// vectorInt8Cache is a least-recently-used cache bounded in bytes. The zero
// value is ready and off.
type vectorInt8Cache struct {
	mu      sync.Mutex
	on      bool
	entries map[vectorKey]*vectorInt8Entry
	newest  *vectorInt8Entry
	oldest  *vectorInt8Entry
	bytes   int64
	limit   int64 // 0 is vectorInt8MaxBytes; tests set a smaller one
}

func (d *DB) currentVectorEpoch() uint64 {
	if d == nil {
		return 0
	}
	return d.vectorEpoch.Load()
}

// vectorSnapshotState reads the writer count and epoch as one state.
func (d *DB) vectorSnapshotState() (epoch uint64, busy bool) {
	d.vectorWriteMu.Lock()
	defer d.vectorWriteMu.Unlock()
	return d.vectorEpoch.Load(), d.vectorWriters != 0
}

// VectorEpoch counts vector write transitions and memory invalidations.
func (d *DB) VectorEpoch() uint64 { return d.currentVectorEpoch() }

// SetVectorCache turns the two-stage vector reads on or off (off, the
// default, also drops what is cached).
func (d *DB) SetVectorCache(on bool) {
	c := &d.vectors
	c.mu.Lock()
	defer c.mu.Unlock()
	c.on = on
	if !on {
		c.entries, c.newest, c.oldest, c.bytes = nil, nil, nil, 0
	}
}

func (c *vectorInt8Cache) enabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.on
}

func (c *vectorInt8Cache) capacity() int64 {
	if c.limit > 0 {
		return c.limit
	}
	return vectorInt8MaxBytes
}

func (c *vectorInt8Cache) unlink(e *vectorInt8Entry) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		c.newest = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		c.oldest = e.prev
	}
	e.prev, e.next = nil, nil
}

func (c *vectorInt8Cache) pushNewest(e *vectorInt8Entry) {
	e.next = c.newest
	if c.newest != nil {
		c.newest.prev = e
	} else {
		c.oldest = e
	}
	c.newest = e
}

func (c *vectorInt8Cache) get(key vectorKey) (*vectorInt8, *vectorSum) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil {
		return nil, nil
	}
	c.unlink(e)
	c.pushNewest(e)
	return e.vector, e.sum
}

func (c *vectorInt8Cache) put(key vectorKey, vector *vectorInt8, sum *vectorSum) {
	size := int64(0)
	if vector != nil {
		size += vectorInt8Size(len(vector.q))
	}
	if sum != nil {
		size += vectorSumSize(len(sum.sum))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.on || size > c.capacity() || c.entries[key] != nil {
		return
	}
	if c.entries == nil {
		c.entries = map[vectorKey]*vectorInt8Entry{}
	}
	e := &vectorInt8Entry{key: key, vector: vector, sum: sum, size: size}
	c.entries[key] = e
	c.pushNewest(e)
	c.bytes += size
	for c.bytes > c.capacity() {
		last := c.oldest
		c.unlink(last)
		delete(c.entries, last.key)
		c.bytes -= last.size
	}
}

// The allocator rounds a slice up by at most one eighth.
func vectorInt8Size(dim int) int64 { return vectorInt8Overhead + int64(dim) + int64(dim)/8 }
func vectorSumSize(dim int) int64  { return vectorInt8Overhead + 9*int64(dim) }

// quantizeInt8 makes the 8-bit copy of raw/length, the unit vector the
// original reads compute (length is 1 for one already divided). Nil when it
// has none.
//
// err covers, outward: the computed distance (each difference has a relative
// error of at most 2u and an absolute one of u*|v^_i|, the sum and root at
// most (n+4)u together), and the distance between any two float64 evaluations
// of the unit vector or the real one, each within (n/2+4)u of the real unit
// vector (norm: gamma_n of the squares, halved by the root; one division), so
// it holds for every copy of v the original reads make. 4(n+16)u, relative
// and absolute, is more than all of them.
func quantizeInt8(raw []float64, length float64) *vectorInt8 {
	var top float64
	for _, x := range raw {
		top = max(top, math.Abs(x))
	}
	scale := top / length / 127
	if !(scale > 0) || math.IsInf(scale, 0) {
		return nil
	}
	v := &vectorInt8{q: make([]int8, len(raw)), scale: scale}
	var squares int64
	var rest float64
	for i, x := range raw {
		x /= length
		// the rounding rule does not matter to the bound: rest measures it
		q := max(-127, min(127, math.Round(x/scale)))
		v.q[i] = int8(q)
		squares += int64(q) * int64(q)
		diff := x - q*scale
		rest += diff * diff
	}
	v.square = scale * scale * float64(squares)
	v.norm = math.Sqrt(v.square) * (1 + 0x1p-40)
	slack := 4 * float64(len(raw)+16) * roundoff
	v.err = math.Sqrt(rest)*(1+slack) + slack*(1+v.norm)
	if math.IsNaN(v.err) || math.IsInf(v.err, 0) {
		return nil
	}
	return v
}

// dot is v^.w, computed within gamma_(n+2)*|v^||w|.
func (v *vectorInt8) dot(w []float64) float64 {
	q := v.q
	w = w[:len(q)]
	var a, b, c, d float64
	i := 0
	for ; i+4 <= len(q); i += 4 {
		a += float64(q[i]) * w[i]
		b += float64(q[i+1]) * w[i+1]
		c += float64(q[i+2]) * w[i+2]
		d += float64(q[i+3]) * w[i+3]
	}
	for ; i < len(q); i++ {
		a += float64(q[i]) * w[i]
	}
	return (a + b + c + d) * v.scale
}

// floatMargin bounds every float64 rounding between a score the original
// functions compute and the center computed here, n being the dimension and
// size at least the sum of the norms on either side of each product.
//
// With gamma_k = ku/(1-ku), a sum of n products of factors that carry j
// relative errors is within gamma_(n+j) of the products' absolute sum, which
// is at most the product of the norms (Cauchy-Schwarz).
//
// Contrast. The original computes, for the float64 vectors v, q and S (S as
// it is, already rounded, on both sides), sum (v_i-m_i)(q_i-m_i), where m_i
// is (S_i-v_i)/(N-1) with two roundings. Let V bound |v|, |q| and |v^| and
// M = (|S|+V)/(N-1) bound the mean:
//   - the products and their sum: gamma_(n+3)(V+M)^2;
//   - the two roundings of m_i: 2.01u*M*(2V+2M) <= 4.02u(V+M)^2;
//   - the center here: the dot with the weights gamma_(n+12)*3(V+M)^2 (their
//     norm is at most 3(V+M)), the squared norm term 2(n+8)uV^2, S.S
//     (n+8)uM^2, S.q (n+8)uMV, and the additions 40u(V+M)^2.
//
// Together under 10(n+16)u(V+M)^2. S grows with N but only ever appears
// divided by N-1, so M stays near 1 for large populations and is large, and
// the margin with it, only when S is.
//
// Similarity. The original computes dot/(length*qnorm) over the stored values
// and not over unit vectors: gamma_(n+1) for the dot, (n/2+2)u for each norm,
// 2u for the product and quotient, all relative to a cosine of at most 1; the
// center here is within gamma_(n+2)|v^| and the unit query within (n/2+4)u of
// the real one: under 5(n+16)uV^2 with M=0. (The unit vector's own rounding
// is in err.)
//
// 32 is taken for both, which also covers the rounding of the bounds
// themselves. At 1024 dimensions it is 3.7e-12*size^2, far below the
// quantization radius of any vector that is not one-hot, so its width costs
// nothing.
func floatMargin(n int, size float64) float64 {
	return 32 * float64(n+16) * roundoff * size * size
}

// normAbove is at least the norm of x.
func normAbove(x []float64) float64 {
	var sum float64
	for _, v := range x {
		sum += v * v
	}
	return math.Sqrt(sum) * (1 + 4*float64(len(x)+16)*roundoff)
}

// contrastBound bounds the contrast of a vector against an exact sum S. With
// a = 1/(N-1) and mean^ = a(S-v^) for a member of the population, the score's
// center (v^-mean^).(q-mean^) is one dot of v^ with fixed weights:
//
//	v^.((1+a)q - a(1+2a)S) + a(1+a)|v^|^2 + a^2 S.S - a S.q
//
// and |score-center| <= err*((1+a)|q-mean^| + a|v^-mean^|) + a(1+a)err^2.
// An outside record is not in S: with a = 1/N and mean = aS it is
//
//	v^.(q - aS) + a^2 S.S - a S.q,  |score-center| <= err*|q-mean|.
//
// The norms that depend on v^ are taken from above by the triangle inequality
// (|q-mean^| <= |q-aS| + a|v^| and |v^-mean^| <= |v^| + a(|S|+|v^|)), which
// costs a rescore at most. S is never quantized.
type contrastBound struct {
	outside bool
	a       float64
	weights []float64
	base    float64 // a^2 S.S - a S.q
	spread  float64 // at least |q-aS|
	sum     float64 // at least |S|
}

func newContrastBound(q, sum []float64, count int, outside bool) *contrastBound {
	b := &contrastBound{outside: outside, a: 1 / float64(count-1), weights: make([]float64, len(q)), sum: normAbove(sum)}
	if outside {
		b.a = 1 / float64(count)
	}
	a := b.a
	apart := make([]float64, len(q))
	var ss, sq float64
	for i, s := range sum {
		apart[i] = q[i] - a*s
		if outside {
			b.weights[i] = apart[i]
		} else {
			b.weights[i] = (1+a)*q[i] - a*(1+2*a)*s
		}
		ss += s * s
		sq += s * q[i]
	}
	b.base = a*a*ss - a*sq
	b.spread = normAbove(apart) + 4*float64(len(q)+16)*roundoff*(2+a*b.sum)
	return b
}

// interval gives the center and a radius certain to hold the score the
// original computes. A sum or vector that is not finite gives NaN, which no
// comparison certifies.
func (b *contrastBound) interval(v *vectorInt8) (center, radius float64) {
	center = v.dot(b.weights) + b.base
	size := 2 + v.norm
	mean := b.a * (b.sum + size)
	if b.outside {
		radius = v.err * b.spread
	} else {
		center += b.a * (1 + b.a) * v.square
		radius = v.err*((1+b.a)*(b.spread+b.a*v.norm)+b.a*(v.norm+mean)) + b.a*(1+b.a)*v.err*v.err
	}
	return center, radius*(1+0x1p-40) + floatMargin(len(v.q), size+mean)
}

// similarityInterval is the same for the cosine similarity; q is the unit
// query.
func similarityInterval(v *vectorInt8, q []float64) (center, radius float64) {
	return v.dot(q), v.err*(1+0x1p-40) + floatMargin(len(v.q), 2+v.norm)
}

// vectorKeys reads the present key of each record that has a stored vector,
// through the join the vectors are read with, without the vectors. order is
// the records in the order read.
func (d *DB) vectorKeys(model string, dim int, ids []string) (order []string, keys map[string]vectorKey, err error) {
	keys = make(map[string]vectorKey, len(ids))
	space := embeddingSpaceKey(model, dim)
	for start := 0; start < len(ids); start += 500 {
		part := ids[start:min(start+500, len(ids))]
		join, args := documentJoin(model, dim)
		for _, id := range part {
			args = append(args, strings.TrimPrefix(id, "M"))
		}
		stmt := "SELECT m.id,e.text_hash,m.doc_revision,e.created_at FROM memories m" + join + " WHERE m.id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ")"
		err := d.each(stmt, args, func(rows *sql.Rows) error {
			var id, revision int64
			var hash, created string
			if err := rows.Scan(&id, &hash, &revision, &created); err != nil {
				return err
			}
			name := "M" + strconv.FormatInt(id, 10)
			if _, read := keys[name]; !read {
				order = append(order, name)
			}
			keys[name] = sha256.Sum256(fmt.Appendf(nil, "vector\x00%s\x00%s\x00%d\x00%s", space, hash, revision, created))
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return order, keys, nil
}

// populationKey names the exact sum of a read of ids: the ids as asked, and
// the records read with the key of each.
func populationKey(ids, order []string, keys map[string]vectorKey) vectorKey {
	h := sha256.New()
	fmt.Fprintf(h, "sum\x00%d\x00", len(ids))
	for _, id := range ids {
		h.Write([]byte(id))
		h.Write([]byte{0})
	}
	for _, id := range order {
		key := keys[id]
		h.Write([]byte(id))
		h.Write([]byte{0})
		h.Write(key[:])
	}
	return vectorKey(h.Sum(nil))
}

// vectorScan is one request's view: the present keys of its records and the
// 8-bit vectors at hand for them. room bounds the vectors one request holds
// to half the cache, so a population larger than the cache keeps a stable
// part of itself there and the rest takes the exact read.
type vectorScan struct {
	epoch  uint64
	busy   bool
	db     *DB
	model  string
	dim    int
	order  []string
	keys   map[string]vectorKey
	at     map[string]*vectorInt8
	fresh  map[string]*vectorInt8
	room   int64
	charge int64
}

func (d *DB) scanVectors(model string, dim int, ids []string) (*vectorScan, error) {
	epoch, busy := d.vectorSnapshotState()
	order, keys, err := d.vectorKeys(model, dim, ids)
	if err != nil {
		return nil, err
	}
	s := &vectorScan{epoch: epoch, busy: busy, db: d, model: model, dim: dim, order: order, keys: keys,
		at: make(map[string]*vectorInt8, len(order)), fresh: map[string]*vectorInt8{},
		room: d.vectors.capacity() / 2, charge: vectorInt8Size(dim)}
	for _, id := range order {
		if s.room < s.charge {
			break
		}
		if v, _ := d.vectors.get(keys[id]); v != nil {
			s.at[id] = v
			s.room -= s.charge
		}
	}
	return s, nil
}

// see takes a copy of a vector an exact read passes by.
func (s *vectorScan) see(id string, raw []float64, length float64) {
	if _, keyed := s.keys[id]; !keyed || s.at[id] != nil || s.room < s.charge {
		return
	}
	if v := quantizeInt8(raw, length); v != nil {
		s.at[id], s.fresh[id] = v, v
		s.room -= s.charge
	}
}

func (s *vectorScan) freshEpoch() bool {
	epoch, busy := s.db.vectorSnapshotState()
	return !s.busy && !busy && s.epoch == epoch
}

// keep caches the copies taken from an exact read only when both the key
// and the vector epoch match. A link may return to its original key while
// the intervening vector is being read.
func (s *vectorScan) keep() {
	if len(s.fresh) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(s.fresh))
	_, now, err := s.db.vectorKeys(s.model, s.dim, ids)
	s.db.vectorWriteMu.Lock()
	defer s.db.vectorWriteMu.Unlock()
	if err != nil || s.busy || s.db.vectorWriters != 0 || s.epoch != s.db.currentVectorEpoch() {
		return // nothing cached; the results are the exact read's
	}
	for _, id := range ids {
		if now[id] == s.keys[id] {
			s.db.vectors.put(s.keys[id], s.fresh[id], nil)
		}
	}
	clear(s.fresh)
}

// contrastSigns keeps of each contrast whether it is above zero.
func contrastSigns(scores map[string]float64, err error) (map[string]bool, error) {
	if scores == nil {
		return nil, err
	}
	out := make(map[string]bool, len(scores))
	for id, v := range scores {
		out[id] = v > 0
	}
	return out, err
}

// contrastPositive is sceneContrastIDs with only the sign of each score: the
// same records, true where that score is above zero.
func (d *DB) contrastPositive(model string, query []float32, ids []string) (map[string]bool, error) {
	exact := func() (map[string]bool, error) {
		return contrastSigns(d.sceneContrastIDs(ids, DeliveryRequest{Model: model, Query: query}))
	}
	q := unitContrastQuery(query)
	if len(q) == 0 || len(ids) < vectorInt8MinIDs || !d.vectors.enabled() {
		return exact()
	}
	scan, err := d.scanVectors(model, len(q), ids)
	if err != nil {
		return exact()
	}
	if len(scan.order) == 0 {
		if !scan.freshEpoch() {
			return exact()
		}
		return map[string]bool{}, nil
	}
	name := populationKey(ids, scan.order, scan.keys)
	_, center := d.vectors.get(name)
	if center == nil {
		// The sum is always the original read's. The same pass gives the 8-bit
		// copies, so the second pass is left with what they cannot decide.
		sum, count, err := d.unitVectorSum(model, len(q), ids, func(id string, v []float64) { scan.see(id, v, 1) })
		if err != nil {
			return nil, err
		}
		_, now, err := d.vectorKeys(model, len(q), ids)
		d.vectorWriteMu.Lock()
		if err != nil || scan.busy || d.vectorWriters != 0 || scan.epoch != d.currentVectorEpoch() || !maps.Equal(now, scan.keys) {
			d.vectorWriteMu.Unlock()
			// A document changed during the read, so recompute the center.
			return exact()
		}
		center = &vectorSum{sum: sum, count: count}
		for id, v := range scan.fresh {
			d.vectors.put(scan.keys[id], v, nil)
		}
		clear(scan.fresh)
		d.vectors.put(name, nil, center)
		d.vectorWriteMu.Unlock()
	}
	out, err := scan.positive(q, center.sum, center.count, nil)
	if err == nil && !scan.freshEpoch() {
		return exact()
	}
	return out, err
}

// vectorPopulation records which IDs contributed to a sum and the state
// before its first read (including any later reads added to that sum). The
// general records and the rest are read in separate passes: in one list they
// would share a page, whose rows come in another order, and the float64 sum
// could differ in its last bits.
type vectorPopulation struct {
	general []string
	rest    []string
	epoch   uint64
	busy    bool
}

func (d *DB) vectorPopulation(general []string) vectorPopulation {
	epoch, busy := d.vectorSnapshotState()
	return vectorPopulation{general: slices.Clone(general), epoch: epoch, busy: busy}
}

// sum reads the population's sum and count again in the order prepareDelivery
// adds them: the general records, then the rest onto that same sum.
func (p vectorPopulation) sum(d *DB, model string, dim int) ([]float64, int, error) {
	sum, count, err := d.unitVectorSum(model, dim, p.general, nil)
	if err != nil {
		return nil, 0, err
	}
	if err := d.unitVectors(model, dim, p.rest, func(_ string, v []float64) {
		count++
		for i := range sum {
			sum[i] += v[i]
		}
	}); err != nil {
		return nil, 0, err
	}
	return sum, count, nil
}

// contrastPositiveAgainst is contrastAgainst with only the sign of each score.
func (d *DB) contrastPositiveAgainst(model string, query []float32, sum []float64, count int, ids []string, outside func(string) bool, pop vectorPopulation) (map[string]bool, error) {
	q := unitContrastQuery(query)
	if len(q) == 0 {
		return map[string]bool{}, nil
	}
	fresh := func() bool {
		epoch, busy := d.vectorSnapshotState()
		return !pop.busy && !busy && epoch == pop.epoch
	}
	// Re-read both the population and the scored vectors in one repeatable
	// read transaction when the original sum may have become stale.
	recompute := func() (map[string]bool, error) {
		tx, err := d.sql.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		reader := &DB{sql: snapshotSQL{tx: tx}}
		sum, count, err := pop.sum(reader, model, len(q))
		if err != nil {
			return nil, err
		}
		return contrastSigns(reader.leaveOneOutContrast(model, q, sum, count, ids, outside))
	}
	exact := func() (map[string]bool, error) {
		if !fresh() {
			return recompute()
		}
		out, err := contrastSigns(d.leaveOneOutContrast(model, q, sum, count, ids, outside))
		if err == nil && !fresh() {
			return recompute()
		}
		return out, err
	}
	if !fresh() || count <= 1 || len(sum) != len(q) || len(ids) < vectorInt8MinIDs || !d.vectors.enabled() {
		return exact()
	}
	scan, err := d.scanVectors(model, len(q), ids)
	if err != nil {
		return exact()
	}
	out, err := scan.positive(q, sum, count, outside)
	if err == nil && (!scan.freshEpoch() || !fresh()) {
		return recompute()
	}
	return out, err
}

// positive decides the sign of each record's contrast from the bounds, and
// reads the stored vectors of those it cannot decide.
func (s *vectorScan) positive(q, sum []float64, count int, outside func(string) bool) (map[string]bool, error) {
	out := make(map[string]bool, len(s.order))
	if count <= 1 {
		return out, nil
	}
	member := newContrastBound(q, sum, count, false)
	var entrant *contrastBound
	var rest []string
	for _, id := range s.order {
		v := s.at[id]
		if v == nil {
			rest = append(rest, id)
			continue
		}
		bound := member
		if outside != nil && outside(id) {
			if entrant == nil {
				entrant = newContrastBound(q, sum, count, true)
			}
			bound = entrant
		}
		switch center, radius := bound.interval(v); {
		case center-radius > 0:
			out[id] = true
		case center+radius <= 0:
			out[id] = false
		default:
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return out, nil
	}
	scores, err := s.db.leaveOneOutScores(s.model, q, sum, count, rest, outside, func(id string, v []float64) { s.see(id, v, 1) })
	for id, v := range scores {
		out[id] = v > 0
	}
	if err != nil {
		return out, err
	}
	s.keep()
	return out, nil
}

// similaritiesPassing is similarities for a caller that only uses those a
// monotone test passes (true for a value stays true for every larger one).
// Every record whose similarity passes is in the result with exactly that
// similarity. A record left out has none, or one certain not to pass; a
// record that does not pass may be there too, with its exact similarity.
func (d *DB) similaritiesPassing(model string, query []float32, ids []string, passes func(float64) bool) (map[string]float64, error) {
	unit := unitContrastQuery(query) // nil for a zero or not finite query
	if len(unit) == 0 || len(ids) < vectorInt8MinIDs || !d.vectors.enabled() {
		return d.similarities(model, query, ids)
	}
	raw, norm, err := similarityQuery(query)
	if err != nil {
		return nil, err
	}
	scan, err := d.scanVectors(model, len(unit), ids)
	if err != nil {
		return d.similarities(model, query, ids)
	}
	var rest []string
	for _, id := range scan.order {
		if v := scan.at[id]; v != nil {
			// passes is monotone: failing at the top of the interval, the
			// similarity fails too
			center, radius := similarityInterval(v, unit)
			if top := center + radius; !math.IsNaN(top) && !passes(top) {
				continue
			}
		}
		rest = append(rest, id)
	}
	if len(rest) == 0 {
		if !scan.freshEpoch() {
			return d.similarities(model, query, ids)
		}
		return map[string]float64{}, nil
	}
	out, _, _, _, err := d.scoreVectorsSeen(model, rest, raw, norm, nil, 0, false, scan.see)
	if err != nil {
		return nil, err
	}
	scan.keep()
	if !scan.freshEpoch() {
		return d.similarities(model, query, ids)
	}
	return out, nil
}
