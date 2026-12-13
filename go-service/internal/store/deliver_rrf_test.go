package store

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// 2nd step of the AC2 search plan: the sparse word rank (BM25 over the
// chat's records, no SQL) fused (RRF) with each lane's order, and vector
// entry of a record no anchor reached that is as close to the input as the
// scene's substantive records (UP10's baseline). The records are invented.

// rrfCase is one general order: sims is the input similarity the pool read
// returns; near what nearby returns (nil: nearby off).
type rrfCase struct {
	k        memory.Known
	input    string
	sims     map[string]float64
	near     map[string]float64
	selected map[string]bool
	sup      map[string]bool
	holds    map[string]string
	stale    []string // facts read as not current
	secret   []string
	parent   map[string]string
}

// rrfNear runs the general order of c; calls records each nearby read's ids.
func rrfNear(t *testing.T, c rrfCase) ([]string, map[string]string, [][]string) {
	t.Helper()
	current := map[string]bool{}
	for _, f := range memory.CurrentFacts(c.k) {
		current[f.ID] = true
	}
	for _, id := range c.stale {
		delete(current, id)
	}
	sup := map[string]bool{}
	for id, v := range memory.Superseded(c.k) {
		sup[id] = v
	}
	for id := range c.sup {
		sup[id] = true
	}
	holds := c.holds
	if holds == nil {
		holds = map[string]string{}
	}
	similar := func(ids []string) (map[string]float64, []float64, int, error) {
		out := map[string]float64{}
		for _, id := range ids {
			if v, ok := c.sims[id]; ok {
				out[id] = v
			}
		}
		if len(out) == 0 {
			return out, nil, 0, nil
		}
		return out, []float64{0}, len(out), nil
	}
	var calls [][]string
	opt := generalOptions{parent: c.parent}
	if c.near != nil {
		opt.nearby = func(ids []string) map[string]float64 {
			calls = append(calls, append([]string(nil), ids...))
			out := map[string]float64{}
			for _, id := range ids {
				if v, ok := c.near[id]; ok {
					out[id] = v
				}
			}
			return out
		}
	}
	order, _, why, _, _, _, err := generalOrderNear(c.k, map[int64]int{1: 0, 2: 1}, make([]memory.ScopedTurn, 2), 1, 2, c.input, sup, holds,
		c.selected, current, func(m *memory.KnownMemory) bool { return slices.Contains(c.secret, m.ID) }, similar, opt)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, x := range order {
		ids = append(ids, x.id)
	}
	return ids, why, calls
}

// up10Outside is the UP10 fixture with 도윤, whom the scene does not name,
// and his records: no anchor or Select reaches them.
func up10Outside(extra ...memory.KnownMemory) memory.Known {
	k := up10Known()
	k.Names = append(k.Names, memory.KnownName{ID: "N3", Name: "도윤", Type: "person", Turn: 1})
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M20", Turn: 1, Job: 1, Memory: memory.Memory{ID: "M20", Kind: "event",
		Body: "도윤이 성벽 아래로 이어진 땅굴을 몰래 팠다", Roles: &memory.Roles{Actor: []string{"N3"}}}})
	k.Memories = append(k.Memories, extra...)
	return k
}

// the input shares 은화 with the debt and the open promise (M9, M10): the
// scene's substantive records, average similarity 0.5
const rrfParaphrase = "리나는 아침으로 빵과 수프를 주문하고 은화를 꺼냈다"

func rrfSims() map[string]float64 {
	sims := map[string]float64{"M9": 0.5, "M10": 0.5}
	for _, id := range []string{"M1", "M2", "M3", "M4", "M5", "M6", "M7", "M8"} {
		sims[id] = 0.1
	}
	return sims
}

func TestRRFFuseTiesShareRank(t *testing.T) {
	got := rrfFuse(map[string]float64{"a": 2, "b": 2, "c": 1}, map[string]float64{"c": 5})
	if c := 1.0/63 + 0.25/61; got["a"] != got["b"] || got["a"] != 1.0/61 || got["c"]-c > 1e-15 || c-got["c"] > 1e-15 {
		t.Fatalf("fused %v: equal scores must share rank 1, the next takes rank 3", got)
	}
}

func TestRRFCalendarDateTokens(t *testing.T) {
	for _, field := range []string{"date", "time"} {
		for _, may := range []string{"2023/05/15", "2023-05-15", "2023/05"} {
			k := memory.Known{}
			for i, date := range []string{"2023/06/15", may, "2023/10/15"} {
				id := fmt.Sprintf("M%d", i+1)
				m := memory.KnownMemory{ID: id, Turn: 1, Job: 1, Memory: memory.Memory{ID: id, Kind: "event", Body: "A parcel arrived"}}
				if field == "date" {
					m.Date = "date = " + date
				} else {
					m.Time = date
				}
				k.Memories = append(k.Memories, m)
			}
			for _, tc := range []struct{ query, first string }{
				{"May 2023", "M2"}, {"5월", "M2"}, {"may", "M2"},
				{"October 2023", "M3"}, {"oct", "M3"}, {"10월", "M3"},
			} {
				got, _, _ := rrfNear(t, rrfCase{k: k, input: tc.query,
					selected: map[string]bool{"M1": true, "M2": true, "M3": true},
					sims:     map[string]float64{"M1": 0.5, "M2": 0.5, "M3": 0.5}})
				if len(got) != 3 || got[0] != tc.first {
					t.Fatalf("%s %s, %q: order %v, want %s first", field, may, tc.query, got, tc.first)
				}
			}
			l := newLexicon(k, "May 2023", "")
			if !l.words["may"] || l.bm25(&k.Memories[1].Memory, k.Memories[1].Date) <= l.bm25(&k.Memories[0].Memory, k.Memories[0].Date) {
				t.Fatal("May query did not boost the May memory's BM25 score")
			}
			if l.df["2023"] != 3 || l.df["2023-05"] != 1 || l.df["may"] != 1 || l.df["5월"] != 1 {
				t.Fatalf("date document frequencies: %v", l.df)
			}
			plain := newLexicon(k, "parcel", "")
			if plain.dates || plain.df["may"] != 0 {
				t.Fatalf("non-date query indexed calendar tokens: %v", plain)
			}
			for _, m := range k.Memories {
				if !reflect.DeepEqual(plain.documentWords(m.Memory, m.Date), memory.MemoryWords(m.Memory)) {
					t.Fatal("non-date query changed the document words")
				}
			}
		}
	}
	l := &lexicon{dates: true}
	for _, date := range []string{"2023/02/30", "2023-13-01", "2023/00/15", "12023/05/15"} {
		if ws := l.documentWords(memory.Memory{}, date); len(ws) != 0 {
			t.Fatalf("invalid calendar date %q indexed: %v", date, ws)
		}
	}
}

func TestRRFRelativeCalendarDateTokens(t *testing.T) {
	const turn = "clock = 12:00; date = 2023/05/31"
	k := memory.Known{}
	for i, spec := range [][2]string{{"event", "last week"}, {"fact", "next month"}, {"view", "last year"}, {"event", "tomorrow"}} {
		id := fmt.Sprintf("M%d", i+1)
		k.Memories = append(k.Memories, memory.KnownMemory{ID: id, Turn: 1, Job: 1, Date: turn, Memory: memory.Memory{
			ID: id, Kind: spec[0], Time: spec[1], Body: "A parcel arrived",
		}})
	}
	for _, tc := range []struct {
		query string
		first string
	}{
		{"June", "M2"}, {"jun", "M2"}, {"6월", "M2"},
	} {
		got, _, _ := rrfNear(t, rrfCase{k: k, input: tc.query,
			selected: map[string]bool{"M1": true, "M2": true, "M3": true, "M4": true},
			sims:     map[string]float64{"M1": 0.5, "M2": 0.5, "M3": 0.5, "M4": 0.5}})
		if len(got) != 4 || got[0] != tc.first {
			t.Errorf("%q: order %v, want %s first", tc.query, got, tc.first)
		}
	}

	l := newLexicon(k, "2022 June", "")
	year := newLexicon(k, "2022", "")
	if got := year.bm25(&k.Memories[2].Memory, turn); got <= 0 {
		t.Error("last year did not match the year query")
	}
	if got := year.bm25(&k.Memories[0].Memory, turn); got != 0 {
		t.Errorf("ambiguous time matched the year query: %v", got)
	}
	for i, want := range [][]string{
		{"2023", "2023-05", "may", "5월"},
		{"2023", "2023-05", "may", "5월", "2023-06", "june", "jun", "6월"},
		{"2023", "2023-05", "may", "5월", "2022"},
		{"2023", "2023-05", "may", "5월", "2023-06", "june", "jun", "6월"},
	} {
		var got []string
		for _, word := range l.documentWords(k.Memories[i].Memory, turn) {
			if word.Field == "date" {
				got = append(got, word.Value)
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			t.Errorf("%s date tokens %v, want %v", k.Memories[i].ID, got, want)
		}
	}
	for w, want := range map[string]int{"2022": 1, "2023": 4, "2023-06": 2, "june": 2, "january": 0} {
		if got := l.df[w]; got != want {
			t.Errorf("frequency of %q = %d, want %d", w, got, want)
		}
	}
	m := k.Memories[1].Memory
	plain := newLexicon(k, "parcel", "")
	if got := plain.documentWords(m, turn); !reflect.DeepEqual(got, memory.MemoryWords(m)) {
		t.Errorf("non-date query changed the document words: %v", got)
	}
	for _, dates := range [][]string{nil, {"day 1"}, {"2023/05/31", "2023/04/30"}} {
		for _, word := range l.documentWords(m, dates...) {
			if word.Field == "date" && word.Value == "june" {
				t.Errorf("resolved next month without a valid turn day: %v", dates)
			}
		}
	}
}

// The base order's rank 1 with no shared word stays ahead of its rank 60
// that shares the only word (equal weights put 1/120+1/61 over 1/61); a
// word still breaks a near tie (rank 2 with the word passes rank 1 without).
func TestRRFLexicalDoesNotOvertakeTopBase(t *testing.T) {
	base := map[string]float64{}
	for i := 1; i <= 60; i++ {
		base[fmt.Sprintf("v%02d", i)] = float64(100 - i)
	}
	got := rrfFuse(base, map[string]float64{"v60": 1})
	if got["v01"] <= got["v60"] {
		t.Fatalf("base rank 60 with a word (%v) overtook base rank 1 without (%v)", got["v60"], got["v01"])
	}
	got = rrfFuse(base, map[string]float64{"v02": 1})
	if got["v02"] <= got["v01"] {
		t.Fatalf("word did not break the near tie: rank 2 %v, rank 1 %v", got["v02"], got["v01"])
	}
}

func TestBM25DeterministicTies(t *testing.T) {
	l := &lexicon{docs: 100, avgLen: 12, words: map[string]bool{}, df: map[string]int{}}
	words := []string{"copper", "linen", "silver", "tunnel", "gate", "cart", "receipt", "promise"}
	for i, w := range words {
		l.words[w], l.df[w] = true, i*i+1
	}
	m := memory.Memory{Kind: "event", Body: "copper linen silver tunnel gate cart receipt promise copper silver silver"}
	want := l.bm25(&m)
	if want <= 0 {
		t.Fatal("fixture has no sparse score")
	}
	for i := 0; i < 512; i++ {
		if got := l.bm25(&m); got != want {
			t.Fatalf("identical records lost their exact tie: %.17g != %.17g", got, want)
		}
	}
}

// nearby off, or no input vector: the order is the one before vector entry.
func TestGeneralNearbyOffKeepsOrder(t *testing.T) {
	k := up10Outside()
	base := up10SceneOrder(t, k, make([]memory.ScopedTurn, 2), rrfParaphrase, rrfSims(), nil, nil)
	off, _, _ := rrfNear(t, rrfCase{k: k, input: rrfParaphrase, sims: rrfSims()})
	if !reflect.DeepEqual(base, off) {
		t.Fatalf("nearby nil changed the order:\n%v\n%v", base, off)
	}
	noQuery := up10SceneOrder(t, k, make([]memory.ScopedTurn, 2), rrfParaphrase, nil, nil, nil)
	got, _, calls := rrfNear(t, rrfCase{k: k, input: rrfParaphrase, near: map[string]float64{"M20": 0.99}})
	if !reflect.DeepEqual(noQuery, got) || len(calls) != 0 {
		t.Fatalf("without input similarities: %v (nearby reads %v), want %v", got, calls, noQuery)
	}
}

// A paraphrased question shares no word or name with 도윤's record; its
// vector brings it in when it is at least the substantive baseline.
func TestGeneralVectorEntryAtBaseline(t *testing.T) {
	for _, tc := range []struct {
		sim  float64
		want bool
	}{{0.55, true}, {0.5, true}, {0.45, false}, {0, false}} {
		got, why, calls := rrfNear(t, rrfCase{k: up10Outside(), input: rrfParaphrase, sims: rrfSims(), near: map[string]float64{"M20": tc.sim}})
		if slices.Contains(got, "M20") != tc.want {
			t.Fatalf("sim %v: entered=%v, want %v: %v", tc.sim, !tc.want, tc.want, got)
		}
		if tc.want && why["M20"] != WhyNear {
			t.Fatalf("entered record's why %q", why["M20"])
		}
		if len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"M20"}) {
			t.Fatalf("nearby read %v: only records outside the pool", calls)
		}
		for _, id := range up10Kept {
			if !slices.Contains(got, id) {
				t.Fatalf("%s lost: %v", id, got)
			}
		}
	}
}

// An entered record never moves the baseline: M3 (a name-only past event at
// 0.52) is kept by the baseline of 0.5 however close M20 is.
func TestGeneralVectorEntryKeepsBaseline(t *testing.T) {
	sims := rrfSims()
	for _, id := range []string{"M1", "M2", "M3", "M4", "M5", "M6"} {
		sims[id] = 0
	}
	sims["M3"] = 0.52
	got, _, _ := rrfNear(t, rrfCase{k: up10Outside(), input: rrfParaphrase, sims: sims, near: map[string]float64{"M20": 0.99}})
	if !slices.Contains(got, "M3") || !slices.Contains(got, "M20") {
		t.Fatalf("M3 and M20 both kept: %v", got)
	}
	for _, id := range []string{"M1", "M2", "M4", "M5", "M6"} {
		if slices.Contains(got, id) {
			t.Fatalf("ended event %s came back: %v", id, got)
		}
	}
}

// Scenario E with nearby on: nothing substantive, no baseline, no entry and
// no unrelated past.
func TestUP10UnrelatedSceneWithNearby(t *testing.T) {
	sims, near := map[string]float64{}, map[string]float64{"M20": 0}
	for _, m := range up10Outside().Memories {
		sims[m.ID] = 0
	}
	got, _, _ := rrfNear(t, rrfCase{k: up10Outside(), input: "리나는 아침으로 빵과 수프를 주문했다", sims: sims, near: near})
	for _, id := range append(slices.Clone(up10Past), "M20") {
		if slices.Contains(got, id) {
			t.Fatalf("unrelated %s delivered: %v", id, got)
		}
	}
	for _, id := range up10Kept {
		if !slices.Contains(got, id) {
			t.Fatalf("%s lost: %v", id, got)
		}
	}
}

// A secret, a replaced, a muted, a pinned, a stale fact or a record of the
// request's window never enters by its vector.
func TestGeneralVectorEntryBlocked(t *testing.T) {
	out := func(id, kind string, job int64) memory.KnownMemory {
		m := memory.KnownMemory{ID: id, Turn: 1, Job: job, Memory: memory.Memory{ID: id, Kind: kind, Body: "도윤이 성문 열쇠를 숨겼다 " + id}}
		if kind == "fact" {
			m.About, m.Slot, m.Mode = "N3", "열쇠"+id, "상태"
		} else {
			m.Roles = &memory.Roles{Actor: []string{"N3"}}
		}
		return m
	}
	k := up10Outside(out("M21", "event", 1), out("M22", "event", 1), out("M23", "event", 1), out("M24", "event", 1),
		out("M25", "event", 2), out("M26", "fact", 1), out("M27", "fact", 1))
	// The shown-window exclusion must not put M20's actor in the roster:
	// otherwise the control is anchor-reached, rather than an outside record.
	k.Names = append(k.Names, memory.KnownName{ID: "N4", Name: "서연", Type: "person", Turn: 1})
	for i := range k.Memories {
		if k.Memories[i].ID == "M25" {
			k.Memories[i].Body = "서연이 성문을 지켰다"
			k.Memories[i].Roles = &memory.Roles{Actor: []string{"N4"}}
		}
		if k.Memories[i].ID == "M27" {
			k.Memories[i].At = "M9"
		}
	}
	near := map[string]float64{}
	for _, id := range []string{"M20", "M21", "M22", "M23", "M24", "M25", "M26", "M27"} {
		near[id] = 0.99
	}
	got, _, calls := rrfNear(t, rrfCase{k: k, input: rrfParaphrase, sims: rrfSims(), near: near,
		secret: []string{"M21"}, sup: map[string]bool{"M22": true}, holds: map[string]string{"M23": HoldMute, "M24": HoldPin}, stale: []string{"M26"}, parent: map[string]string{"M27": "M9"}})
	if !slices.Contains(got, "M20") {
		t.Fatalf("control M20 did not enter: %v", got)
	}
	for _, id := range []string{"M21", "M22", "M23", "M24", "M25", "M26", "M27"} {
		if slices.Contains(got, id) || len(calls) != 1 || slices.Contains(calls[0], id) {
			t.Fatalf("%s entered or was read: %v (reads %v)", id, got, calls)
		}
	}
}

// Sparse words: with an input vector and equal similarity/recency, the event holding a
// word few records hold comes before those holding a common one, which keep
// their stored order among themselves (a tie); without a shared word the
// stored order stands.
func TestGeneralRareWordFirst(t *testing.T) {
	ev := func(id string, job int64, body string) memory.KnownMemory {
		return memory.KnownMemory{ID: id, Turn: int(job), Job: job, Memory: memory.Memory{ID: id, Kind: "event", Body: body, Roles: &memory.Roles{Actor: []string{"N1"}}}}
	}
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "리나", Type: "person", Turn: 1}},
		Memories: []memory.KnownMemory{
			ev("M1", 1, "리나가 장터에서 쉬었다"), ev("M2", 1, "리나가 장터에서 걸었다"),
			ev("M3", 1, "리나가 도르래를 고쳤다"), ev("M4", 1, "리나가 장터에서 노래했다"),
			ev("M11", 2, "리나가 식탁에 앉았다"),
		},
	}
	selected := map[string]bool{"M1": true, "M2": true, "M3": true, "M4": true}
	for _, tc := range []struct {
		input string
		want  []string
	}{
		{"장터에서 도르래를 보았다", []string{"M3", "M1", "M2", "M4"}},
		{"리나가 웃었다", []string{"M1", "M2", "M3", "M4"}},
	} {
		got, _, _ := rrfNear(t, rrfCase{k: k, input: tc.input, selected: selected,
			sims: map[string]float64{"M1": 0.5, "M2": 0.5, "M3": 0.5, "M4": 0.5}})
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q: %v, want %v", tc.input, got, tc.want)
		}
	}
	got, _, _ := rrfNear(t, rrfCase{k: k, input: "장터에서 도르래를 보았다", selected: selected})
	if want := []string{"M1", "M2", "M3", "M4"}; !slices.Equal(got, want) {
		t.Fatalf("recency mode reordered by sparse words: %v, want %v", got, want)
	}
	l := newLexicon(k, "장터에서 도르래를 보았다", "")
	if rare, common := l.bm25(&k.Memories[2].Memory), l.bm25(&k.Memories[0].Memory); !(rare > common && common > 0) {
		t.Fatalf("bm25 rare %v, common %v", rare, common)
	}
}

// The secret lane's fusion keeps a completing fact after its event even
// when only the fact shares a said word.
func TestSingleRankFusionKeepsParentFirst(t *testing.T) {
	mk := func(id, kind, body string) candidate {
		return candidate{id: id, mem: &memory.KnownMemory{ID: id, Memory: memory.Memory{ID: id, Kind: kind, Body: body}}}
	}
	k := memory.Known{Memories: []memory.KnownMemory{
		{ID: "M1", Memory: memory.Memory{Kind: "event", Body: "왕가의 회의가 열렸다"}},
		{ID: "M2", Memory: memory.Memory{Kind: "fact", Body: "리나는 비밀 통로를 안다"}},
		{ID: "M3", Memory: memory.Memory{Kind: "fact", Body: "도윤은 문지기다"}},
		{ID: "M4", Memory: memory.Memory{Kind: "fact", Body: "비밀 통로를 막았다"}},
	}}
	lex := newLexicon(k, "비밀 통로를", "")
	rank := map[string]int{"M1": 0, "M3": 1, "M2": 2, "M4": 3}
	order := []candidate{mk("M1", "event", "왕가의 회의가 열렸다"), mk("M3", "fact", "도윤은 문지기다"),
		mk("M2", "fact", "리나는 비밀 통로를 안다"), mk("M4", "fact", "비밀 통로를 막았다")}
	fuseSingleRank(order, rank, lex, map[string]string{"M2": "M1"})
	var got []string
	for _, c := range order {
		got = append(got, c.id)
	}
	// M4 shares the words and has no event: it moves up; M2 is capped at M1
	if want := []string{"M4", "M1", "M2", "M3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fused single rank %v, want %v", got, want)
	}
	plain := []candidate{mk("M1", "event", ""), mk("M3", "fact", "")}
	fuseSingleRank(plain, rank, newLexicon(k, "아무 말", ""), nil)
	if plain[0].id != "M1" || plain[1].id != "M3" {
		t.Fatalf("no shared word moved the order: %v", plain)
	}
}

// Through production Deliver with stored vectors (MariaDB): the paraphrased
// question's record enters the general lane by its vector; another chat's
// equally close record is never read; no vector table of the query's size,
// or a stored vector of another size, fails nothing and enters nothing.
const rrfRaw = `{"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"마크","type":"person"},{"id":"n3","name":"도윤","type":"person"}],"memories":[
 {"id":"m1","kind":"event","body":"리나가 대장간 풀무의 가죽을 새로 기웠다","roles":{"actor":["n1"]}},
 {"id":"m2","kind":"fact","about":"n1","slot":"일","mode":"상태","body":"리나는 마을 대장간을 운영한다"},
 {"id":"m3","kind":"event","body":"리나가 마크에게 은화 열 닢을 빌렸다","roles":{"actor":["n1"],"target":["n2"]},"effects":[{"about":"n1","slot":"빚","value":"은화 열 닢"}]},
 {"id":"m4","kind":"fact","about":"n1","to":["n2"],"mode":"의무","body":"리나는 보름까지 마크에게 은화를 갚기로 했다"},
 {"id":"m5","kind":"event","body":"도윤이 성벽 아래로 이어진 땅굴을 몰래 팠다","roles":{"actor":["n3"]}}]}`

func rrfVectors(t *testing.T, db *DB, vecs map[string][]float32) {
	t.Helper()
	hashes := map[string]string{}
	var hs []string
	var vs [][]float32
	for id, v := range vecs {
		h := TextHash("doc " + id)
		hashes[id] = h
		hs = append(hs, h)
		vs = append(vs, v)
	}
	if err := db.SetDocHashes(hashes); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveEmbeddings("m", hs, vs); err != nil {
		t.Fatal(err)
	}
}

func TestDeliverVectorEntry(t *testing.T) {
	db := testDB(t)
	input := "리나는 은화를 꺼내며 숨겨진 지하 통로가 있느냐고 물었다"
	s := chatOf(t, [][2]string{{"처음", "첫 답"}, {"둘째", "두 번째 답"}, {"오늘", "식탁에 앉았다"}}, input)
	_, it, _ := a24Save(t, db, turnSource(s, 0), rrfRaw)
	a24Save(t, db, turnSource(s, 2), `{"memories":[{"id":"m1","kind":"event","body":"리나가 식탁에 앉았다","roles":{"actor":["`+it.Names[0].ID+`"]}}]}`)
	// another chat's record, as close to the input as can be
	other := u2Session(t, db, "chat:B", "다른 채팅")
	_, ot, _ := a24Save(t, db, turnSource(other, 0), `{"memories":[{"id":"m1","kind":"event","body":"다른 채팅의 지하 통로 기록"}]}`)
	id := func(i int) string { return it.Memories[i].ID }
	vecs := map[string][]float32{id(0): {0, 1, 0}, id(1): {0, 1, 0}, id(2): {1, 1, 0}, id(3): {1, 1, 0}, id(4): {1, 0.5, 0}, ot.Memories[0].ID: {1, 0, 0}}
	rrfVectors(t, db, vecs)
	req := DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 2)), Model: "m", Chars: 2000, Secret: 4000}
	deliver := func(q []float32) Delivery {
		t.Helper()
		req.Query = q
		d, err := db.Deliver(memory.ScopeOf(s), req)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := deliver(nil); has(d.IDs, id(4)) {
		t.Fatalf("fixture: 도윤's record reached without a vector: %v", d.IDs)
	}
	d := deliver([]float32{1, 0, 0})
	if !has(d.IDs, id(4)) {
		t.Fatalf("paraphrased question's record %s (0.89 >= baseline 0.71) not delivered: %v", id(4), d.IDs)
	}
	if has(d.IDs, ot.Memories[0].ID) {
		t.Fatalf("another chat's record delivered: %v", d.IDs)
	}
	for _, r := range d.Trace {
		if r.ID == id(4) && r.Why != WhyNear {
			t.Fatalf("entered record's trace why %q", r.Why)
		}
	}
	// below the baseline
	setVector(t, db, id(4), []float32{0.5, 1, 0})
	if d := deliver([]float32{1, 0, 0}); has(d.IDs, id(4)) {
		t.Fatalf("record below the baseline entered: %v", d.IDs)
	}
	// a stored vector of another size, and no table of the query's size
	setVector(t, db, id(4), []float32{1, 0})
	if d := deliver([]float32{1, 0, 0}); has(d.IDs, id(4)) {
		t.Fatalf("record with a vector of another size entered: %v", d.IDs)
	}
	if d := deliver([]float32{1, 0, 0, 0}); has(d.IDs, id(4)) {
		t.Fatalf("record entered without a vector table: %v", d.IDs)
	}
}

// A single original vector cannot center contrast by itself, and an entered
// record never joins the center: it does not supply a second vector that
// scores both identical vectors zero and removes the original record.
func TestDeliverVectorEntryContrastWithOneOriginalVector(t *testing.T) {
	db := testDB(t)
	input := "리나는 은화를 꺼내며 숨겨진 지하 통로가 있느냐고 물었다"
	s := chatOf(t, [][2]string{{"처음", "첫 답"}, {"오늘", "리나가 식탁에 앉았다"}}, input)
	_, it, _ := a24Save(t, db, turnSource(s, 0), rrfRaw)
	a24Save(t, db, turnSource(s, 1), `{"memories":[{"id":"m1","kind":"event","body":"리나가 식탁에 앉았다","roles":{"actor":["`+it.Names[0].ID+`"]}}]}`)
	rrfVectors(t, db, map[string][]float32{
		it.Memories[2].ID: {1, 0},
		it.Memories[4].ID: {1, 0},
	})
	d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 1)), Model: "m", Query: []float32{1, 0}, Chars: 2000, Secret: 4000})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(d.Trace, func(r TraceRow) bool { return r.ID == it.Memories[4].ID && r.Why == WhyNear }) {
		t.Fatalf("fixture: %s did not enter by its vector: %v", it.Memories[4].ID, d.Trace)
	}
	for _, i := range []int{2, 4} {
		if slices.ContainsFunc(d.Trace, func(r TraceRow) bool {
			return r.ID == it.Memories[i].ID && r.Result == "contrast_removed"
		}) {
			t.Fatalf("an entered vector moved the center: %s removed by contrast: %v", it.Memories[i].ID, d.Trace)
		}
		if !has(d.IDs, it.Memories[i].ID) {
			t.Fatalf("%s not delivered: %v", it.Memories[i].ID, d.IDs)
		}
	}
}
