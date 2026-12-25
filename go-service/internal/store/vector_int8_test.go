package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

// int8Fake answers the two vector statements and the key statement from rows
// in memory; everything above the driver is the production code.
type int8Fake struct {
	mu   sync.Mutex
	rows map[int64]int8Row
	// statements answered, and vectors sent
	keyReads, vecReads, vectors int
	// key statements fail; there is no vector table
	failKeys, missing bool
	// the vector statement that fails
	failVec int
	// run before a vector statement is answered
	onVector func(f *int8Fake)
	onKey    func(f *int8Fake)
	// when set, the ids of each vector statement as asked, those of the read
	// transactions among them
	asked *[][]string
}

type int8Row struct {
	data     []byte
	hash     string
	revision int64
	created  string
}

type int8Connector struct{ f *int8Fake }

func (c int8Connector) Connect(context.Context) (driver.Conn, error) { return &int8Conn{f: c.f}, nil }
func (c int8Connector) Driver() driver.Driver                        { return contrastDriver{} }

type int8Conn struct {
	f        *int8Fake
	snapshot *int8Fake
}

func (int8Conn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("unexpected Prepare") }
func (int8Conn) Close() error                        { return nil }
func (int8Conn) Begin() (driver.Tx, error)           { return nil, fmt.Errorf("writes forbidden") }

func (c *int8Conn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if !opts.ReadOnly || opts.Isolation != driver.IsolationLevel(sql.LevelRepeatableRead) {
		return nil, fmt.Errorf("expected repeatable read, read-only transaction")
	}
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.snapshot = &int8Fake{rows: maps.Clone(c.f.rows), missing: c.f.missing, asked: c.f.asked}
	return c, nil
}

func (c *int8Conn) Commit() error   { c.snapshot = nil; return nil }
func (c *int8Conn) Rollback() error { c.snapshot = nil; return nil }

type int8Rows struct {
	cols []string
	rows [][]driver.Value
}

func (r *int8Rows) Columns() []string { return r.cols }
func (r *int8Rows) Close() error      { return nil }
func (r *int8Rows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func (c *int8Conn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.f
	if c.snapshot != nil {
		f = c.snapshot
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := strings.HasPrefix(q, "SELECT m.id,e.text_hash,m.doc_revision,e.created_at FROM memories m JOIN ")
	if !keys && !strings.HasPrefix(q, "SELECT m.id,e.vector FROM ") && !strings.HasPrefix(q, "SELECT m.id, e.`vector` FROM ") {
		return nil, fmt.Errorf("unexpected SQL: %s", q)
	}
	if keys {
		f.keyReads++
		if f.onKey != nil {
			f.onKey(f)
		}
		if f.failKeys {
			return nil, fmt.Errorf("synthetic key read failure")
		}
	} else {
		f.vecReads++
		if f.asked != nil {
			var ids []string
			for _, a := range args[1:] {
				ids = append(ids, "M"+a.Value.(string))
			}
			*f.asked = append(*f.asked, ids)
		}
		if f.vecReads == f.failVec {
			return nil, fmt.Errorf("synthetic vector read failure")
		}
		if f.onVector != nil {
			f.onVector(f)
		}
	}
	if f.missing {
		return nil, fmt.Errorf("table doesn't exist")
	}
	asked := map[int64]bool{}
	for _, a := range args[1:] {
		id, err := strconv.ParseInt(a.Value.(string), 10, 64)
		if err != nil {
			return nil, err
		}
		asked[id] = true
	}
	r := &int8Rows{cols: []string{"id", "vector"}}
	if keys {
		r.cols = []string{"id", "text_hash", "doc_revision", "created_at"}
	}
	for _, id := range slices.Sorted(maps.Keys(asked)) {
		row, ok := f.rows[id]
		if !ok {
			continue
		}
		if keys {
			r.rows = append(r.rows, []driver.Value{id, row.hash, row.revision, row.created})
			continue
		}
		f.vectors++
		r.rows = append(r.rows, []driver.Value{id, row.data})
	}
	return r, nil
}

func int8Bytes(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

// newInt8Fake stores vectors as M1, M2, ... and returns their ids and one id
// without a vector.
func newInt8Fake(vectors [][]float32) (*int8Fake, []string) {
	f := &int8Fake{rows: map[int64]int8Row{}}
	var ids []string
	for i, v := range vectors {
		f.rows[int64(i+1)] = int8Row{data: int8Bytes(v), hash: TextHash(fmt.Sprint("doc ", i)), revision: 1, created: "2026-01-01 00:00:00"}
		ids = append(ids, fmt.Sprintf("M%d", i+1))
	}
	return f, append(ids, "M999999")
}

func int8DB(t testing.TB, f *int8Fake, on bool) *DB {
	t.Helper()
	conn := sql.OpenDB(int8Connector{f})
	t.Cleanup(func() { conn.Close() })
	d := &DB{sql: conn}
	d.SetVectorCache(on)
	return d
}

// int8Vectors are records around a few topics, as embeddings of one chat are,
// with duplicates, one-hot vectors, values of very different size and vectors
// that cannot be compared (zero, not finite, another size) among them.
func int8Vectors(rng *rand.Rand, n, dim int) [][]float32 {
	topics := make([][]float64, 8)
	for i := range topics {
		topics[i] = make([]float64, dim)
		for j := range topics[i] {
			topics[i][j] = rng.NormFloat64()
		}
	}
	out := make([][]float32, n)
	for i := range out {
		v := make([]float32, dim)
		switch {
		case i%50 == 0:
			v[rng.Intn(dim)] = float32(rng.Intn(5) - 2) // zero at times
		case i%50 == 1:
			v[0] = float32(math.NaN())
		case i%50 == 2:
			v[0] = float32(math.Inf(1))
		case i%50 == 3:
			v = make([]float32, dim-1)
			v[0] = 1
		case i%50 < 10 && i > 50:
			copy(v, out[i-6])
			if len(out[i-6]) != dim {
				v[1] = 1
			}
		default:
			topic, size := topics[rng.Intn(len(topics))], math.Pow(10, 6*rng.Float64()-3)
			own := 0.3 + rng.Float64()
			for j := range v {
				v[j] = float32(size * (topic[j] + topics[0][j]/2 + own*rng.NormFloat64()))
			}
		}
		out[i] = v
	}
	return out
}

func int8Query(rng *rand.Rand, vectors [][]float32, kind, dim int) []float32 {
	q := make([]float32, dim)
	switch kind {
	case 0: // near a stored record
		copy(q, vectors[len(vectors)-1])
		for i := range q {
			q[i] *= 1 + float32(rng.NormFloat64())/2
		}
	case 1: // exactly a stored record
		copy(q, vectors[len(vectors)-2])
	case 2:
		q[rng.Intn(dim)] = -3
	default:
		for i := range q {
			q[i] = float32(rng.NormFloat64())
		}
	}
	return q
}

// Every score the original functions compute lies in the interval stage 1
// gives for it: similarities, members and outside records of a population,
// for its real sum, the sum of two records and sums of extreme size.
func TestInt8BoundsHoldTheExactScores(t *testing.T) {
	const n = 1200
	for _, dim := range []int{128, 255, 1024} {
		t.Run(strconv.Itoa(dim), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(dim)))
			vectors := int8Vectors(rng, n, dim)
			f, ids := newInt8Fake(vectors)
			d := int8DB(t, f, false)
			quantized := map[string]*vectorInt8{}
			sum, count, err := d.unitVectorSum("m", dim, ids, func(id string, v []float64) {
				quantized[id] = quantizeInt8(v, 1)
			})
			if err != nil || count < 1000 || len(quantized) != count {
				t.Fatalf("fixture: %d usable, %d quantized, %v", count, len(quantized), err)
			}
			two, _, err := d.unitVectorSum("m", dim, []string{"M12", "M13"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			large := make([]float64, dim)
			for i := range large {
				large[i] = 1e6 * rng.NormFloat64()
			}
			pairs, violated, worst := 0, 0, 0.0
			check := func(what, id string, exact, center, radius float64) {
				t.Helper()
				pairs++
				if !(math.Abs(exact-center) <= radius) {
					if violated++; violated <= 10 {
						t.Errorf("%s %s: exact %v, center %v, radius %v", what, id, exact, center, radius)
					}
				}
				worst = max(worst, math.Abs(exact-center)/radius)
			}
			for kind := range 4 {
				query := int8Query(rng, vectors, kind, dim)
				q := unitContrastQuery(query)
				sim, err := d.similarities("m", query, ids)
				if err != nil || len(sim) != count {
					t.Fatalf("similarities: %d of %d, %v", len(sim), count, err)
				}
				for id, exact := range sim {
					center, radius := similarityInterval(quantized[id], q)
					check("similarity", id, exact, center, radius)
				}
				for _, population := range []struct {
					sum   []float64
					count int
				}{{sum, count}, {two, 2}, {large, 2}, {large, count}, {make([]float64, dim), 2}} {
					for _, outside := range []bool{false, true} {
						exact, err := d.leaveOneOutContrast("m", q, population.sum, population.count, ids, func(string) bool { return outside })
						if err != nil || len(exact) != count {
							t.Fatalf("contrast: %d of %d, %v", len(exact), count, err)
						}
						bound := newContrastBound(q, population.sum, population.count, outside)
						for id, score := range exact {
							center, radius := bound.interval(quantized[id])
							check(fmt.Sprintf("contrast of %d (outside %t)", population.count, outside), id, score, center, radius)
						}
					}
				}
			}
			if violated != 0 {
				t.Fatalf("%d of %d bounds violated", violated, pairs)
			}
			t.Logf("dim %d: 0 of %d bounds violated, largest |exact-center|/radius %.3f", dim, pairs, worst)
		})
	}
}

func TestQuantizeInt8Unusable(t *testing.T) {
	for _, v := range [][]float64{nil, {0, 0}, {math.NaN(), 1}, {math.Inf(1), 1}} {
		if got := quantizeInt8(v, 1); got != nil {
			t.Fatalf("%v quantized: %+v", v, got)
		}
	}
	// a one-hot vector is exact in 8 bits up to rounding
	v := quantizeInt8([]float64{0, -4, 0}, 4)
	if v == nil || !reflect.DeepEqual(v.q, []int8{0, -127, 0}) || v.err > 1e-12 || math.Abs(v.square-1) > 1e-12 {
		t.Fatalf("one-hot: %+v", v)
	}
}

// signsOf is the relation contrastPositive has to sceneContrastIDs.
func signsOf(t *testing.T, scores map[string]float64, err error) map[string]bool {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for id, v := range scores {
		out[id] = v > 0
	}
	return out
}

// checkPassing asserts the contract of similaritiesPassing against the full
// read: all that pass, bit for bit, and nothing that is not exact.
func checkPassing(t *testing.T, what string, exact, got map[string]float64, passes func(float64) bool) {
	t.Helper()
	for id, v := range exact {
		if g, ok := got[id]; passes(v) && (!ok || math.Float64bits(g) != math.Float64bits(v)) {
			t.Fatalf("%s: %s passes with %v, got %v (%t)", what, id, v, g, ok)
		}
	}
	for id, g := range got {
		if v, ok := exact[id]; !ok || math.Float64bits(g) != math.Float64bits(v) {
			t.Fatalf("%s: %s returned %v, exact %v (%t)", what, id, g, v, ok)
		}
	}
}

// The three entry points give the answers of the full reads, with the cache
// cold, warm and off, at bars on and next to a score.
func TestVectorCacheMatchesFullReads(t *testing.T) {
	const n = 1300 // three pages
	for _, dim := range []int{128, 512, 1024} {
		t.Run(strconv.Itoa(dim), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(7 * dim)))
			vectors := int8Vectors(rng, n, dim)
			f, ids := newInt8Fake(vectors)
			plain := int8DB(t, f, false)
			outside := func(id string) bool { return strings.HasSuffix(id, "3") || strings.HasSuffix(id, "7") }
			for kind := range 4 {
				query := int8Query(rng, vectors, kind, dim)
				req := DeliveryRequest{Model: "m", Query: query}
				start := time.Now()
				scores, err := plain.sceneContrastIDs(ids, req)
				wantSigns := signsOf(t, scores, err)
				fullContrast := time.Since(start)
				sim, sum, count, err := plain.similaritiesWithSum("m", query, ids)
				if err != nil {
					t.Fatal(err)
				}
				against, err := plain.contrastAgainst(req, sum, count, ids, outside)
				wantAgainst := signsOf(t, against, err)
				values := slices.Sorted(maps.Values(sim))
				middle, high := values[len(values)/2], values[len(values)*9/10]
				bars := map[string]func(float64) bool{
					"on a score":       simBar{value: high, ok: true}.passes,
					"above a score":    simBar{value: math.Nextafter(high, 2), ok: true}.passes,
					"below a score":    simBar{value: math.Nextafter(high, -2), ok: true}.passes,
					"strictly a score": simBar{value: high, strict: true, ok: true}.passes,
					"middle":           simBar{value: middle, ok: true}.passes,
					"highest":          func(v float64) bool { return v >= values[len(values)-1] },
					"all":              func(float64) bool { return true },
					"none":             func(float64) bool { return false },
					"no bar":           simBar{}.passes,
				}
				cached := int8DB(t, f, true)
				for _, state := range []string{"cold", "warm", "off"} {
					if state == "off" {
						cached.SetVectorCache(false)
					}
					before := f.vectors
					start := time.Now()
					got, err := cached.contrastPositive("m", query, ids)
					took := time.Since(start)
					if err != nil || !reflect.DeepEqual(got, wantSigns) {
						t.Fatalf("kind %d %s: contrast signs differ (%d, want %d), %v", kind, state, len(got), len(wantSigns), err)
					}
					t.Logf("kind %d %s: contrast of %d read %d vectors in %v (full read %d in %v)", kind, state, len(got), f.vectors-before, took, 2*n, fullContrast)
					got, err = cached.contrastPositiveAgainst("m", query, sum, count, ids, outside, cached.vectorPopulation(ids))
					if err != nil || !reflect.DeepEqual(got, wantAgainst) {
						t.Fatalf("kind %d %s: contrast signs against a sum differ, %v", kind, state, err)
					}
					for _, name := range slices.Sorted(maps.Keys(bars)) {
						before := f.vectors
						passed, err := cached.similaritiesPassing("m", query, ids, bars[name])
						if err != nil {
							t.Fatal(err)
						}
						checkPassing(t, fmt.Sprintf("kind %d %s, bar %s", kind, state, name), sim, passed, bars[name])
						if kind == 0 {
							t.Logf("%s bar %q read %d of %d vectors", state, name, f.vectors-before, n)
						}
					}
				}
			}
			// a cold cache of its own for each entry point that is not contrast
			query := int8Query(rng, vectors, 0, dim)
			sim, sum, count, err := plain.similaritiesWithSum("m", query, ids)
			if err != nil {
				t.Fatal(err)
			}
			passes := simBar{value: 0.1, ok: true}.passes
			got, err := int8DB(t, f, true).similaritiesPassing("m", query, ids, passes)
			if err != nil {
				t.Fatal(err)
			}
			checkPassing(t, "cold", sim, got, passes)
			against, err := plain.contrastAgainst(DeliveryRequest{Model: "m", Query: query}, sum, count, ids, outside)
			want := signsOf(t, against, err)
			cold := int8DB(t, f, true)
			if signs, err := cold.contrastPositiveAgainst("m", query, sum, count, ids, outside, cold.vectorPopulation(ids)); err != nil || !reflect.DeepEqual(signs, want) {
				t.Fatalf("cold signs against a sum differ: %v", err)
			}
		})
	}
}

// A population whose contrasts are all exactly zero or tied is decided by the
// stored vectors; small and empty requests, a zero or not finite query and a
// missing table give what the full reads give.
func TestVectorCacheEdges(t *testing.T) {
	var vectors [][]float32
	for i := range 80 {
		vectors = append(vectors, [][]float32{{1, 0, 0}, {0, 1, 0}}[i%2])
	}
	f, ids := newInt8Fake(vectors)
	d := int8DB(t, f, true)
	query := []float32{1, 0, 0}
	for range 2 {
		got, err := d.contrastPositiveAgainst("m", query, []float64{1, 1, 0}, 2, ids, nil, d.vectorPopulation(ids[:2]))
		if err != nil || len(got) != 80 || !got["M1"] || got["M2"] {
			t.Fatalf("zero contrast: %v %v", got, err)
		}
	}
	// the outside records' contrast with this sum is the outside branch's
	req := DeliveryRequest{Model: "m", Query: query}
	all := func(string) bool { return true }
	scores, err := d.contrastAgainst(req, []float64{1, 1, 0}, 2, ids, all)
	want := signsOf(t, scores, err)
	if got, err := d.contrastPositiveAgainst("m", query, []float64{1, 1, 0}, 2, ids, all, d.vectorPopulation(ids[:2])); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("outside: %v, want %v (%v)", got, want, err)
	}
	same, sameIDs := newInt8Fake(slices.Repeat([][]float32{{3, 4, 12}}, 70))
	tied := int8DB(t, same, true)
	scores, err = tied.sceneContrastIDs(sameIDs, DeliveryRequest{Model: "m", Query: []float32{3, 4, 12}})
	want = signsOf(t, scores, err)
	for range 2 {
		if got, err := tied.contrastPositive("m", []float32{3, 4, 12}, sameIDs); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("one repeated vector: %v, want %v (%v)", got, want, err)
		}
	}
	for name, tc := range map[string]struct {
		query []float32
		ids   []string
	}{"zero query": {[]float32{0, 0, 0}, ids}, "no query": {nil, ids}, "infinite query": {[]float32{float32(math.Inf(1)), 0, 0}, ids}, "one record": {query, ids[:1]}, "none": {query, nil}, "another dimension": {[]float32{1, 0}, ids}} {
		if got, err := d.contrastPositive("m", tc.query, tc.ids); err != nil || got == nil || len(got) != 0 {
			t.Fatalf("%s: %v %v", name, got, err)
		}
	}
	if got, err := d.similaritiesPassing("m", []float32{0, 0, 0}, ids, anySimilarity); err != nil || len(got) != 0 {
		t.Fatalf("zero query similarities: %v %v", got, err)
	}
	if got, err := d.similaritiesPassing("m", []float32{float32(math.NaN()), 0, 0}, ids, anySimilarity); err == nil {
		t.Fatalf("not finite query compared: %v", got)
	}
	// two records of a population of many ids
	pair, pairIDs := newInt8Fake([][]float32{{4, 1, 0}, {4, -1, 0}})
	for i := range 70 {
		pairIDs = append(pairIDs, fmt.Sprintf("M%d", 1000+i))
	}
	if got, err := int8DB(t, pair, true).contrastPositive("m", query, pairIDs); err != nil || !reflect.DeepEqual(got, map[string]bool{"M1": true, "M2": true}) {
		t.Fatalf("two records: %v %v", got, err)
	}
	f.missing = true
	if got, err := d.contrastPositive("m", query, ids); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("missing table contrast: %v %v", got, err)
	}
	if got, err := d.similaritiesPassing("m", query, ids, anySimilarity); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("missing table similarities: %v %v", got, err)
	}
}

func anySimilarity(float64) bool { return true }

// Off (the zero value) the entry points are the original reads: the same
// statements and no key read. On, a failed key read falls back to them, and a
// failed vector read is an error as before.
func TestVectorCacheOffAndFailures(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	vectors := int8Vectors(rng, 300, 64)
	query := int8Query(rng, vectors, 0, 64)
	f, ids := newInt8Fake(vectors)
	off := int8DB(t, f, false)
	scores, err := off.sceneContrastIDs(ids, DeliveryRequest{Model: "m", Query: query})
	want := signsOf(t, scores, err)
	for name, d := range map[string]*DB{"off": off, "key failure": int8DB(t, f, true)} {
		f.failKeys = name == "key failure"
		f.vecReads, f.keyReads = 0, 0
		got, err := d.contrastPositive("m", query, ids)
		if err != nil || !reflect.DeepEqual(got, want) || f.vecReads != 2 {
			t.Fatalf("%s: %d reads, %v", name, f.vecReads, err)
		}
		if name == "off" && f.keyReads != 0 {
			t.Fatalf("off: %d key reads", f.keyReads)
		}
		if _, err := d.similaritiesPassing("m", query, ids, anySimilarity); err != nil || f.vecReads != 3 {
			t.Fatalf("%s: similarities: %d reads, %v", name, f.vecReads, err)
		}
	}
	f.failKeys = false
	for _, on := range []bool{false, true} {
		f.vecReads, f.failVec = 0, 1
		if _, err := int8DB(t, f, on).contrastPositive("m", query, ids); err == nil {
			t.Fatalf("on %t: failed vector read gave no error", on)
		}
		f.vecReads = 0
		if _, err := int8DB(t, f, on).similaritiesPassing("m", query, ids, anySimilarity); err == nil {
			t.Fatalf("on %t: failed similarity read gave no error", on)
		}
	}
}

// A changed document, a new revision, a vector deleted and stored again and a
// lost vector are read as they are now; a document that changes while its
// vector is read is not cached under either key.
func TestVectorCacheFollowsDocuments(t *testing.T) {
	const dim = 64
	rng := rand.New(rand.NewSource(11))
	vectors := int8Vectors(rng, 200, dim)
	query := int8Query(rng, vectors, 0, dim)
	f, ids := newInt8Fake(vectors)
	d, plain := int8DB(t, f, true), int8DB(t, f, false)
	same := func(what string) {
		t.Helper()
		scores, err := plain.sceneContrastIDs(ids, DeliveryRequest{Model: "m", Query: query})
		want := signsOf(t, scores, err)
		sim, err := plain.similarities("m", query, ids)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if got, err := d.contrastPositive("m", query, ids); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: signs differ, %v", what, err)
			}
			passes := simBar{value: 0.2, ok: true}.passes
			got, err := d.similaritiesPassing("m", query, ids, passes)
			if err != nil {
				t.Fatal(err)
			}
			checkPassing(t, what, sim, got, passes)
		}
	}
	opposite := make([]float32, dim)
	for i, x := range query {
		opposite[i] = -x
	}
	same("first")
	// records 20 to 60 take the query's own vector, then its opposite
	for step, change := range []func(int8Row) int8Row{
		func(r int8Row) int8Row { r.data, r.hash = int8Bytes(query), r.hash[:60]+"next"; return r },
		func(r int8Row) int8Row { r.data, r.revision = int8Bytes(opposite), r.revision+1; return r },
		func(r int8Row) int8Row { r.data, r.created = int8Bytes(query), "2026-01-02 00:00:00.000001"; return r },
	} {
		for id := int64(20); id < 60; id++ {
			f.rows[id] = change(f.rows[id])
		}
		same(fmt.Sprint("change ", step))
	}
	for id := int64(20); id < 40; id++ {
		delete(f.rows, id)
	}
	same("lost vectors")

	before := f.rows[50]
	after := int8Row{data: int8Bytes(opposite), hash: TextHash("edited"), revision: before.revision + 1, created: "2026-01-03 00:00:00"}
	d.SetVectorCache(false)
	d.SetVectorCache(true)
	f.onVector = func(f *int8Fake) { f.rows[50] = after }
	if _, err := d.contrastPositive("m", query, ids); err != nil {
		t.Fatal(err)
	}
	f.rows[50] = before
	if _, err := d.similaritiesPassing("m", query, ids, anySimilarity); err != nil {
		t.Fatal(err)
	}
	f.onVector = nil
	f.rows[50] = before
	same("changed while read, old key")
	f.rows[50] = after
	same("changed while read, new key")
}

// The cache stays inside its bound whatever passes through it, its count of
// bytes is that of its entries, and answers do not depend on what it holds.
func TestVectorCacheRejectsABA(t *testing.T) {
	for _, population := range []bool{false, true} {
		t.Run(fmt.Sprint(population), func(t *testing.T) {
			vectors := make([][]float32, vectorInt8MinIDs)
			for i := range vectors {
				vectors[i] = []float32{1, float32(i + 1)}
			}
			f, ids := newInt8Fake(vectors)
			d := int8DB(t, f, true)
			a := f.rows[1]
			b := a
			b.hash, b.data = TextHash("B"), int8Bytes([]float32{-1, 0})
			f.onVector = func(f *int8Fake) {
				f.rows[1] = b
				d.vectorEpoch.Add(1)
				f.onVector = nil
			}
			f.onKey = func(f *int8Fake) {
				if f.keyReads == 2 {
					f.rows[1] = a
					d.vectorEpoch.Add(1)
				}
			}
			query := []float32{1, 0}
			if population {
				if _, err := d.contrastPositive("m", query, ids); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := d.similaritiesPassing("m", query, ids, anySimilarity); err != nil {
					t.Fatal(err)
				}
			}
			if f.keyReads < 2 || d.VectorEpoch() != 2 || len(d.vectors.entries) != 0 {
				t.Fatalf("ABA: %d key reads, epoch %d, %d entries", f.keyReads, d.VectorEpoch(), len(d.vectors.entries))
			}
			f.onKey = nil
			got, err := d.contrastPositive("m", query, ids)
			want, exactErr := contrastSigns(d.sceneContrastIDs(ids, DeliveryRequest{Model: "m", Query: query}))
			if err != nil || exactErr != nil || !maps.Equal(got, want) {
				t.Fatalf("post ABA: %v / %v (%v / %v)", got, want, err, exactErr)
			}
		})
	}
}

func TestVectorCacheRejectsInFlightWrites(t *testing.T) {
	for _, population := range []bool{false, true} {
		t.Run(fmt.Sprint(population), func(t *testing.T) {
			f, ids := newInt8Fake(slices.Repeat([][]float32{{1, 0}}, vectorInt8MinIDs))
			d := int8DB(t, f, true)
			a := f.rows[1]
			b := a
			b.hash, b.data = TextHash("B"), int8Bytes([]float32{0, 1})
			endB := d.beginVectorWrite()
			endA := d.beginVectorWrite()
			f.onVector = func(f *int8Fake) {
				f.rows[1] = b // first commit visible after reading A's key
				f.onVector = nil
			}
			f.onKey = func(f *int8Fake) {
				if f.keyReads == 2 {
					f.rows[1] = a // second commit visible, epoch has not moved
				}
			}
			query := []float32{1, 0}
			var err error
			if population {
				_, err = d.contrastPositive("m", query, ids)
			} else {
				_, err = d.similaritiesPassing("m", query, ids, anySimilarity)
			}
			endB()
			if epoch, busy := d.vectorSnapshotState(); epoch != 3 || !busy {
				t.Fatalf("first writer ended: epoch %d, busy %t", epoch, busy)
			}
			endA()
			if epoch, busy := d.vectorSnapshotState(); epoch != 4 || busy {
				t.Fatalf("both writers ended: epoch %d, busy %t", epoch, busy)
			}
			if err != nil || f.keyReads < 2 || len(d.vectors.entries) != 0 {
				t.Fatalf("overlapping scan: %d key reads, %d entries, %v", f.keyReads, len(d.vectors.entries), err)
			}
			f.onKey = nil
			got, err := d.contrastPositive("m", query, ids)
			want, exactErr := contrastSigns(d.sceneContrastIDs(ids, DeliveryRequest{Model: "m", Query: query}))
			if err != nil || exactErr != nil || !maps.Equal(got, want) || len(d.vectors.entries) == 0 {
				t.Fatalf("stable scan: %v / %v (%v / %v), %d entries", got, want, err, exactErr, len(d.vectors.entries))
			}
		})
	}
}

func TestContrastPositiveAgainstRefreshesPopulation(t *testing.T) {
	for _, when := range []string{"before", "during", "busy population"} {
		for _, cache := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cache=%t", when, cache), func(t *testing.T) {
				f, ids := newInt8Fake(slices.Repeat([][]float32{{1, 0}}, vectorInt8MinIDs))
				d := int8DB(t, f, cache)
				query := []float32{1, 0}
				// The changed record contributes to the center, but is not
				// itself being scored by this call.
				scored := ids[1:]
				var end func()
				if when == "busy population" {
					end = d.beginVectorWrite()
				}
				pop := d.vectorPopulation(ids)
				_, sum, count, err := d.similaritiesWithSum("m", query, ids)
				if err != nil || count != vectorInt8MinIDs {
					t.Fatalf("population: %d, %v", count, err)
				}
				mutate := func() {
					if end == nil {
						end = d.beginVectorWrite()
					}
					row := f.rows[1]
					row.data, row.hash = int8Bytes([]float32{0, 1}), TextHash("changed")
					f.rows[1] = row
					if when != "busy population" {
						end()
					}
				}
				if when == "during" {
					f.onVector = func(f *int8Fake) { f.onVector = nil; mutate() }
				} else {
					mutate()
				}
				got, err := d.contrastPositiveAgainst("m", query, sum, count, scored, nil, pop)
				if when == "busy population" {
					end()
				}
				req := DeliveryRequest{Model: "m", Query: query}
				freshScores, freshErr := d.sceneContrastIDs(ids, req)
				want := signsOf(t, freshScores, freshErr)
				delete(want, ids[0])
				staleScores, staleErr := d.contrastAgainst(req, sum, count, scored, nil)
				stale := signsOf(t, staleScores, staleErr)
				if maps.Equal(stale, want) {
					t.Fatal("fixture did not distinguish stale and fresh centroids")
				}
				if err != nil || !maps.Equal(got, want) {
					t.Fatalf("contrast with changed population: %v, want %v (%v)", got, want, err)
				}
			})
		}
	}
}

// A recomputed center adds the general records and then the rest, each in its
// own statements, so its bits are those of prepareDelivery's two passes.
func TestVectorPopulationRecomputesInTwoPasses(t *testing.T) {
	const dim = 64
	rng := rand.New(rand.NewSource(17))
	f, ids := newInt8Fake(int8Vectors(rng, 300, dim))
	d := int8DB(t, f, true)
	// a page answers in id order, so one list of both would add the rest first
	general, rest := ids[100:300], ids[:100]
	bits := func(sum []float64) []uint64 {
		out := make([]uint64, len(sum))
		for i, v := range sum {
			out[i] = math.Float64bits(v)
		}
		return out
	}
	query := make([]float32, dim)
	query[0] = 1
	_, want, count, err := d.similaritiesWithSum("m", query, general)
	if err != nil {
		t.Fatal(err)
	}
	// deliver.go, the delivered order's center
	if err := d.unitVectors("m", dim, rest, func(_ string, v []float64) {
		count++
		for i := range want {
			want[i] += v[i]
		}
	}); err != nil {
		t.Fatal(err)
	}
	pop := d.vectorPopulation(general)
	pop.rest = rest
	got, gotCount, err := pop.sum(d, "m", dim)
	if err != nil || gotCount != count || !slices.Equal(bits(got), bits(want)) {
		t.Fatalf("recomputed center differs in its bits (%d records, want %d), %v", gotCount, count, err)
	}
	joined, _, err := d.unitVectorSum("m", dim, slices.Concat(general, rest), nil)
	if err != nil || slices.Equal(bits(joined), bits(want)) {
		t.Fatalf("fixture did not distinguish one pass from two, %v", err)
	}

	d.beginVectorWrite()() // the population is stale now
	var asked [][]string
	f.asked = &asked
	if _, err := d.contrastPositiveAgainst("m", query, want, count, ids, nil, pop); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 3 || !slices.Equal(asked[0], general) || !slices.Equal(asked[1], rest) || !slices.Equal(asked[2], ids) {
		t.Fatalf("recompute did not read the general records, the rest and the scored ones in turn: %d statements", len(asked))
	}
}

// writerFake is a database without rows that every write succeeds on. onTx is
// told of each write transaction's begin, commit and rollback.
type writerFake struct{ onTx func(step string) }

func (f *writerFake) Connect(context.Context) (driver.Conn, error) { return &writerConn{f: f}, nil }
func (f *writerFake) Driver() driver.Driver                        { return contrastDriver{} }

type writerConn struct {
	f        *writerFake
	readOnly bool
}

func (*writerConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("unexpected Prepare") }
func (*writerConn) Close() error                        { return nil }
func (*writerConn) Begin() (driver.Tx, error)           { return nil, fmt.Errorf("unexpected Begin") }
func (c *writerConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.readOnly = opts.ReadOnly
	c.step("begin")
	return c, nil
}
func (c *writerConn) step(name string) {
	if !c.readOnly {
		c.f.onTx(name)
	}
}
func (c *writerConn) Commit() error   { c.step("commit"); return nil }
func (c *writerConn) Rollback() error { c.step("rollback"); return nil }
func (c *writerConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}
func (c *writerConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	r := &int8Rows{cols: []string{"n"}}
	if strings.HasPrefix(q, "SELECT COUNT(*)") || strings.HasPrefix(q, "SELECT job_id FROM memories WHERE id=?") {
		r.rows = [][]driver.Value{{int64(1)}}
	}
	return r, nil
}

func errOnly[T any](_ T, err error) error { return err }

// Every writer that deletes vectors or changes a document's hash or revision
// is counted as a vector writer from before its transaction begins until
// after it has ended, so no read takes the time between a commit and
// invalidateKnown for a quiet one.
func TestVectorWritersCoverTheirTransactions(t *testing.T) {
	body := "edited"
	for _, tc := range []struct {
		name string
		run  func(d *DB) error
		last string // how the transaction ends on a database without rows
	}{
		{"chat deletion", func(d *DB) error { return errOnly(d.ChatOperation("delete", "chat:A", "", false)) }, "commit"},
		{"memory deletion", func(d *DB) error { return d.DeleteMemories("chat:A", nil) }, "commit"},
		{"memory edit", func(d *DB) error { return d.EditMemory("chat:A", "M1", &body, nil) }, "rollback"},
		{"generation", func(d *DB) error { return errOnly(d.SaveGeneration(Job{ID: 1}, Generation{})) }, "rollback"},
		{"name edit", func(d *DB) error { return errOnly(d.EditName("chat:A", "N1", "name")) }, "rollback"},
		{"name merge", func(d *DB) error { return errOnly(d.MergeNames("chat:A", "N1", "N2")) }, "rollback"},
		{"name dedup", func(d *DB) error { return errOnly(d.ApplyDedupNames("chat:A", nil, "token")) }, "rollback"},
		{"name unmerge", func(d *DB) error { return errOnly(d.UnmergeNames("chat:A", 1)) }, "rollback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &writerFake{}
			conn := sql.OpenDB(f)
			t.Cleanup(func() { conn.Close() })
			d := &DB{sql: conn}
			before := d.vectorPopulation(nil)
			var steps []string
			f.onTx = func(step string) {
				steps = append(steps, step)
				if epoch, busy := d.vectorSnapshotState(); !busy || epoch == before.epoch {
					t.Errorf("%s: epoch %d, busy %t", step, epoch, busy)
				}
			}
			err := tc.run(d)
			if (err == nil) != (tc.last == "commit") || !slices.Equal(steps, []string{"begin", tc.last}) {
				t.Fatalf("transaction steps %v, want one ended by %s (%v)", steps, tc.last, err)
			}
			if epoch, busy := d.vectorSnapshotState(); busy || epoch == before.epoch {
				t.Fatalf("after the write: epoch %d, busy %t", epoch, busy)
			}
		})
	}
	// a preview writes nothing and is no writer
	f := &writerFake{onTx: func(string) {}}
	conn := sql.OpenDB(f)
	defer conn.Close()
	d := &DB{sql: conn}
	if _, err := d.ChatOperation("delete", "chat:A", "", true); err != nil {
		t.Fatal(err)
	}
	if epoch, busy := d.vectorSnapshotState(); busy || epoch != 0 {
		t.Fatalf("preview: epoch %d, busy %t", epoch, busy)
	}
}

func TestVectorCacheBound(t *testing.T) {
	const dim = 128
	rng := rand.New(rand.NewSource(5))
	vectors := int8Vectors(rng, 400, dim)
	f, ids := newInt8Fake(vectors)
	d, plain := int8DB(t, f, true), int8DB(t, f, false)
	d.vectors.limit = 90 * vectorInt8Size(dim)
	check := func() {
		t.Helper()
		c := &d.vectors
		var bytes int64
		listed := 0
		for e := c.newest; e != nil; e = e.next {
			bytes += e.size
			listed++
			if c.entries[e.key] != e {
				t.Fatal("listed entry is not the mapped one")
			}
		}
		if bytes != c.bytes || listed != len(c.entries) || c.bytes > c.limit || listed == 0 {
			t.Fatalf("cache of %d listed, %d mapped, %d bytes counted %d, limit %d", listed, len(c.entries), bytes, c.bytes, c.limit)
		}
	}
	for i := range 12 {
		part := ids[20*i : 20*i+150]
		query := int8Query(rng, vectors, i%4, dim)
		scores, err := plain.sceneContrastIDs(part, DeliveryRequest{Model: "m", Query: query})
		want := signsOf(t, scores, err)
		if got, err := d.contrastPositive("m", query, part); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: signs differ, %v", i, err)
		}
		check()
		sim, err := plain.similarities("m", query, part)
		if err != nil {
			t.Fatal(err)
		}
		passes := simBar{value: 0.3, ok: true}.passes
		got, err := d.similaritiesPassing("m", query, part, passes)
		if err != nil {
			t.Fatal(err)
		}
		checkPassing(t, fmt.Sprint("round ", i), sim, got, passes)
		check()
	}
	// recently used entries stay, the oldest goes first, too large never enters
	small := &vectorInt8Cache{on: true, limit: 3 * vectorInt8Size(dim)}
	key := func(i byte) vectorKey { return vectorKey{i} }
	for i := byte(1); i <= 3; i++ {
		small.put(key(i), &vectorInt8{q: make([]int8, dim)}, nil)
	}
	small.get(key(1))
	small.put(key(4), &vectorInt8{q: make([]int8, dim)}, nil)
	small.put(key(5), &vectorInt8{q: make([]int8, 100*dim)}, nil)
	for i, kept := range map[byte]bool{1: true, 2: false, 3: true, 4: true, 5: false} {
		if v, _ := small.get(key(i)); (v != nil) != kept {
			t.Fatalf("entry %d kept %t, want %t", i, v != nil, kept)
		}
	}
	d.SetVectorCache(false)
	if len(d.vectors.entries) != 0 || d.vectors.bytes != 0 || d.vectors.newest != nil || d.vectors.oldest != nil {
		t.Fatal("off keeps entries")
	}
}

func TestVectorCacheConcurrentRequests(t *testing.T) {
	const dim = 128
	rng := rand.New(rand.NewSource(17))
	vectors := int8Vectors(rng, 400, dim)
	f, ids := newInt8Fake(vectors)
	d, plain := int8DB(t, f, true), int8DB(t, f, false)
	d.vectors.limit = 150 * vectorInt8Size(dim) // entries leave while others are read
	type request struct {
		query []float32
		ids   []string
		want  map[string]bool
		sim   map[string]float64
	}
	var requests []request
	for i := range 8 {
		r := request{query: int8Query(rng, vectors, i%4, dim), ids: ids[25*i : 25*i+200]}
		scores, err := plain.sceneContrastIDs(r.ids, DeliveryRequest{Model: "m", Query: r.query})
		r.want = signsOf(t, scores, err)
		if r.sim, err = plain.similarities("m", r.query, r.ids); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, r)
	}
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 6 {
				r := requests[(worker+i)%len(requests)]
				got, err := d.contrastPositive("m", r.query, r.ids)
				if err != nil || !reflect.DeepEqual(got, r.want) {
					t.Errorf("worker %d: signs differ, %v", worker, err)
				}
				near, err := d.similaritiesPassing("m", r.query, r.ids, func(v float64) bool { return v > 0.2 })
				if err != nil {
					t.Error(err)
				}
				for id, v := range r.sim {
					if g, ok := near[id]; v > 0.2 && (!ok || g != v) {
						t.Errorf("worker %d: %s %v, want %v", worker, id, g, v)
					}
				}
			}
		}()
	}
	wg.Wait()
}

// The batched writes on MariaDB: shared hashes, stale and missing revisions,
// an unreadable id, the first of equal hashes, a failed batch, small packets;
// then the two-stage reads of the stored rows against the full reads.
func TestVectorWritesAndCacheOnMariaDB(t *testing.T) {
	db := testDB(t)
	const n, dim = 2*docHashBatch + 30, 128
	items := make([]string, n)
	for i := range items {
		items[i] = fmt.Sprintf(`{"id":"m%d","kind":"event","body":"synthetic event number %d"}`, i+1, i+1)
	}
	j, err := db.JobFor(memory.Source{Session: "chat:int8", Turn: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveGeneration(j, Generation{Output: parse(t, `{"memories":[`+strings.Join(items, ",")+`]}`)}); err != nil {
		t.Fatal(err)
	}
	k, err := db.KnownOf([]int64{j.ID})
	if err != nil || len(k.Memories) != n {
		t.Fatalf("fixture: %d memories, %v", len(k.Memories), err)
	}
	const space = "space:synthetic"
	rng := rand.New(rand.NewSource(23))
	vectors := int8Vectors(rng, n, dim)
	hashes, revisions := map[string]string{}, map[string]int64{}
	var ids, hs []string
	var vs [][]float32
	for i, m := range k.Memories {
		if len(vectors[i]) != dim {
			vectors[i] = make([]float32, dim) // a stored size is one dimension
		}
		ids = append(ids, m.ID)
		hashes[m.ID] = TextHash(fmt.Sprint("doc ", i-i%10/9)) // every tenth shares one
		revisions[m.ID] = m.DocRevision
		hs = append(hs, hashes[m.ID])
		vs = append(vs, vectors[i])
	}
	stored := func() (map[string]string, map[string]string) {
		t.Helper()
		docs, links := map[string]string{}, map[string]string{}
		read := func(q string, into map[string]string, args ...any) {
			if err := db.each(q, args, func(rows *sql.Rows) error {
				var id, hash string
				if err := rows.Scan(&id, &hash); err != nil {
					return err
				}
				into[id] = hash
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		read(`SELECT CONCAT('M',id),doc_hash FROM memories`, docs)
		read(`SELECT CONCAT('M',l.memory_id),l.doc_hash FROM memory_embedding_links l JOIN memories m ON m.id=l.memory_id AND m.doc_revision=l.doc_revision WHERE l.space_key=?`, links, space)
		return docs, links
	}
	// an unreadable id among many writes nothing
	bad := maps.Clone(hashes)
	bad["Mx"] = TextHash("x")
	if err := db.SetSpaceDocHashes(space, bad, revisions); err == nil || !strings.Contains(err.Error(), `"Mx"`) {
		t.Fatalf("unreadable id: %v", err)
	}
	if docs, links := stored(); len(links) != 0 || docs[ids[0]] != "" {
		t.Fatalf("a refused call wrote: %d links, %q", len(links), docs[ids[0]])
	}
	// a stale revision and a missing one leave only their own rows
	observed := maps.Clone(revisions)
	observed[ids[3]]++
	delete(observed, ids[docHashBatch+5])
	if err := db.SetSpaceDocHashes(space, hashes, observed); err != nil {
		t.Fatal(err)
	}
	docs, links := stored()
	for i, id := range ids {
		want := hashes[id]
		if i == 3 || i == docHashBatch+5 {
			want = ""
		}
		if docs[id] != want || links[id] != want {
			t.Fatalf("record %d: document %q, link %q, want %q", i, docs[id], links[id], want)
		}
	}
	// without revisions the document hash is written and no link is made
	if err := db.SetDocHashes(hashes); err != nil {
		t.Fatal(err)
	}
	if docs, links = stored(); !reflect.DeepEqual(docs, hashes) || len(links) != n-2 {
		t.Fatalf("without revisions: %d links", len(links))
	}
	for range 2 { // the second time nothing differs
		if err := db.SetSpaceDocHashes(space, hashes, revisions); err != nil {
			t.Fatal(err)
		}
		if docs, links = stored(); !reflect.DeepEqual(docs, hashes) || !reflect.DeepEqual(links, hashes) {
			t.Fatal("document hashes or links differ from those given")
		}
	}

	// a row that fails takes the whole call with it
	if err := db.SaveEmbeddings(space, append(slices.Clone(hs), strings.Repeat("x", 300)), append(slices.Clone(vs), vs[0])); err == nil {
		t.Fatal("a hash longer than its column was stored")
	}
	if count(t, db, "embedding_vectors_128") != 0 || count(t, db, "embedding_models") != 0 {
		t.Fatal("a failed call left rows")
	}
	packet := db.maxAllowedPacket
	db.maxAllowedPacket = 4 * 3 * (4*dim + 512) // a few rows a statement
	if err := db.SaveEmbeddings(space, hs[:50], vs[:50]); err != nil {
		t.Fatal(err)
	}
	db.maxAllowedPacket = 1 // every row alone
	if err := db.SaveEmbeddings(space, hs[50:60], vs[50:60]); err != nil {
		t.Fatal(err)
	}
	db.maxAllowedPacket = packet
	if err := db.SaveEmbeddings(space, hs, vs); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings(space, hs[:5], vs[5:10]); err != nil { // stored vectors stay
		t.Fatal(err)
	}
	first := map[string][]float32{}
	for i, h := range hs {
		if _, ok := first[h]; !ok {
			first[h] = vs[i]
		}
	}
	if got := count(t, db, "embedding_vectors_128"); got != len(first) {
		t.Fatalf("%d vectors stored for %d hashes", got, len(first))
	}
	for h, want := range first {
		got, ok, err := db.Embedding(space, h)
		if err != nil || !ok || !slices.EqualFunc(got, want, func(a, b float32) bool { return math.Float32bits(a) == math.Float32bits(b) }) {
			t.Fatalf("vector of %s changed: %t %v", h, ok, err)
		}
	}

	same := func(what string) {
		t.Helper()
		for kind := range 4 {
			query := int8Query(rng, vs, kind, dim)
			db.SetVectorCache(false)
			scores, err := db.sceneContrastIDs(ids, DeliveryRequest{Model: space, Query: query})
			want := signsOf(t, scores, err)
			sim, sum, population, err := db.similaritiesWithSum(space, query, ids)
			if err != nil || len(want) == 0 {
				t.Fatalf("fixture: %d contrasts, %v", len(want), err)
			}
			outside := func(id string) bool { return strings.HasSuffix(id, "1") }
			against, err := db.contrastAgainst(DeliveryRequest{Model: space, Query: query}, sum, population, ids, outside)
			wantAgainst := signsOf(t, against, err)
			db.SetVectorCache(true)
			for _, state := range []string{"cold", "warm"} {
				if got, err := db.contrastPositive(space, query, ids); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s kind %d %s: signs differ, %v", what, kind, state, err)
				}
				if got, err := db.contrastPositiveAgainst(space, query, sum, population, ids, outside, db.vectorPopulation(ids)); err != nil || !reflect.DeepEqual(got, wantAgainst) {
					t.Fatalf("%s kind %d %s: signs against a sum differ, %v", what, kind, state, err)
				}
				for _, bar := range []float64{0.05, 0.4, sim[ids[60]], math.Nextafter(sim[ids[60]], 2)} {
					passes := simBar{value: bar, ok: true}.passes
					got, err := db.similaritiesPassing(space, query, ids, passes)
					if err != nil {
						t.Fatal(err)
					}
					checkPassing(t, what, sim, got, passes)
				}
			}
			if db.vectors.bytes == 0 || db.vectors.bytes > vectorInt8MaxBytes {
				t.Fatalf("cache of %d bytes", db.vectors.bytes)
			}
		}
	}
	same("stored")

	// The cache stays on and warm through a deletion with other vectors stored
	// under the same hashes, and through new document hashes.
	query := int8Query(rng, vs, 3, dim)
	compare := func(what string) {
		t.Helper()
		sim, err := db.similarities(space, query, ids)
		if err != nil {
			t.Fatal(err)
		}
		scores, err := db.sceneContrastIDs(ids, DeliveryRequest{Model: space, Query: query})
		want := signsOf(t, scores, err)
		if got, err := db.contrastPositive(space, query, ids); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: signs differ, %v", what, err)
		}
		passes := simBar{value: 0.05, ok: true}.passes
		got, err := db.similaritiesPassing(space, query, ids, passes)
		if err != nil {
			t.Fatal(err)
		}
		checkPassing(t, what, sim, got, passes)
	}
	compare("warm")
	if err := db.ForgetVectors(space, hs); err != nil {
		t.Fatal(err)
	}
	compare("forgotten")
	reversed := slices.Clone(vs)
	slices.Reverse(reversed)
	if err := db.SaveEmbeddings(space, hs, reversed); err != nil {
		t.Fatal(err)
	}
	compare("embedded again")
	swapped := maps.Clone(hashes)
	for i := 0; i+1 < n; i += 2 {
		swapped[ids[i]], swapped[ids[i+1]] = hashes[ids[i+1]], hashes[ids[i]]
	}
	if err := db.SetSpaceDocHashes(space, swapped, revisions); err != nil {
		t.Fatal(err)
	}
	compare("documents changed")
}

// BenchmarkVectorCache compares the full reads with the warm two-stage reads
// over the fake driver, which has no server or network cost to save.
func BenchmarkVectorCache(b *testing.B) {
	const n, dim = 3000, 1024
	rng := rand.New(rand.NewSource(1))
	vectors := int8Vectors(rng, n, dim)
	f, ids := newInt8Fake(vectors)
	query := int8Query(rng, vectors, 0, dim)
	for _, on := range []bool{false, true} {
		d := int8DB(b, f, on)
		passes := simBar{value: 0.5, ok: true}.passes
		for name, run := range map[string]func() error{
			"contrast": func() error { _, err := d.contrastPositive("m", query, ids); return err },
			"passing":  func() error { _, err := d.similaritiesPassing("m", query, ids, passes); return err },
		} {
			b.Run(fmt.Sprintf("%s/cache=%t", name, on), func(b *testing.B) {
				if err := run(); err != nil { // warm
					b.Fatal(err)
				}
				f.vectors = 0
				b.ReportAllocs()
				for b.Loop() {
					if err := run(); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(f.vectors)/float64(b.N), "vectors/op")
			})
		}
	}
}
