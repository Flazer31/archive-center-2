package memory

import (
	"math/rand/v2"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// w2lbSelectWithin is SelectWithin as it was before 2.1 Wave 2 (4ecb4e4): the
// projection of k is read again for every reading range measured.
func w2lbSelectWithin(k Known, text string, earlier []string, max int) (Selection, int) {
	all, _ := selectKnown(k, text, earlier, nil, nil, true, true)
	if max <= 0 {
		return all, 0
	}
	sup := Superseded(k)
	fits := func(sel Selection) bool { return len([]rune(RenderKnown(sel, sup))) <= max }
	if fits(all) {
		return all, 0
	}
	full, why := selectKnown(k, text, earlier, nil, nil, false, true)
	if fits(full) {
		return full, len(all.Memories) - len(full.Memories)
	}
	shown := map[string]bool{}
	for _, n := range full.Names {
		shown[n.ID] = true
	}
	for _, m := range full.Memories {
		shown[m.ID] = true
	}
	noShorter := func(m KnownMemory) bool {
		alone := Selection{Standing: full.Standing}
		for i, e := range m.Effects {
			e, keep := full.knownEffect(e)
			ref := m.EffectRef(i)
			about := strings.SplitN(e.About, ".", 2)[0]
			if keep && !sup[ref] && (e.Value != "" || e.Status != "") && (shown[about] || aboutIn(shown, e.About)) {
				alone.Effects = append(alone.Effects, KnownEffect{Ref: ref, Turn: m.Turn, Effect: e})
			}
		}
		if len(alone.Effects) == 0 {
			return false
		}
		whole := Selection{Memories: []KnownMemory{m}, Standing: full.Standing}
		return len([]rune(RenderKnown(alone, sup))) >= len([]rune(RenderKnown(whole, sup)))
	}
	pin := map[string]bool{}
	var cand []KnownMemory
	for _, m := range full.Memories {
		if why[m.ID] == shownKept || (m.Kind == "event" && noShorter(m)) {
			pin[m.ID] = true
		} else {
			cand = append(cand, m)
		}
	}
	sort.SliceStable(cand, func(i, j int) bool {
		if why[cand[i].ID] != why[cand[j].ID] {
			return why[cand[i].ID] > why[cand[j].ID]
		}
		return cand[i].Turn < cand[j].Turn
	})
	without := func(n int) Selection {
		exclude := map[string]bool{}
		for _, m := range cand[:n] {
			exclude[m.ID] = true
		}
		sel, _ := selectKnown(k, text, earlier, exclude, pin, false, true)
		return sel
	}
	if len(cand) == 0 {
		return full, len(all.Memories) - len(full.Memories)
	}
	var fit, short Selection
	found, shortSize := false, 0
	lo, hi := 1, len(cand)
	for lo <= hi {
		mid := (lo + hi) / 2
		sel := without(mid)
		size := len([]rune(RenderKnown(sel, sup)))
		if shortSize == 0 || size < shortSize {
			short, shortSize = sel, size
		}
		if size <= max {
			fit, found = sel, true
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	if !found {
		fit = short
	}
	return fit, len(all.Memories) - len(fit.Memories)
}

// w2lbKnown is a made-up chat's memory, its turn text and earlier turns; the
// same seed gives the same.
func w2lbKnown(seed uint64) (Known, string, []string) {
	r := rand.New(rand.NewPCG(seed, 21))
	pick := func(from ...string) string { return from[r.IntN(len(from))] }
	some := func(of int) bool { return r.IntN(of) == 0 }
	people := []string{"리나", "카이", "세라", "도윤"}
	words := []string{"성문", "횃불", "은화", "편지", "약속", "폭풍", "지하실", "열쇠", "감옥", "축제", "lantern", "harbor"}
	line := func(n int) string {
		var ws []string
		for range n {
			ws = append(ws, pick(words...))
		}
		return strings.Join(ws, " ")
	}
	var k Known
	for i, n := range people {
		k.Names = append(k.Names, KnownName{ID: "N" + strconv.Itoa(i+1), Name: n, Type: "person", Q: line(2)})
	}
	k.Names = append(k.Names, KnownName{ID: "N5", Name: "북문", Type: "place"}, KnownName{ID: "N6", Name: "리나", Type: "person", Q: "다른 리나"})
	if some(2) {
		k.Relations = append(k.Relations, KnownRelation{ID: "R1", Name: "N3", SameAs: "N1", How: "alias", Turn: 1})
	}
	name := func() string { return "N" + strconv.Itoa(1+r.IntN(6)) }
	count := 4 + r.IntN(22)
	for i := 1; i <= count; i++ {
		// a record before this one, or this one's own number at the start
		earlier := func() string { return "M" + strconv.Itoa(1+r.IntN(max(i-1, 1))) }
		m := KnownMemory{ID: "M" + strconv.Itoa(i), Turn: 1 + i/2, Job: int64(1 + i/2)}
		m.Kind, m.Body, m.Q = pick("fact", "fact", "event", "view"), line(1+r.IntN(9)), line(2)
		switch m.Kind {
		case "fact":
			m.About, m.Slot, m.Mode = pick(name(), name(), name()+"+"+name()), pick("지금/위치", "소지", "신분"), pick("상태", "상태", "정체", "의무", "질문·위험", "공동 목표")
			if some(4) {
				m.Status = pick("fulfilled", "changed", "cancelled")
			}
			if some(6) {
				m.Scope = "flashback"
			}
			m.Standing = StandingFlag(m.Mode == "의무" && some(2))
			if some(3) {
				m.At = earlier()
			}
		case "event":
			m.Roles = &Roles{Actor: []string{name()}, Target: []string{name()}}
			// a short event with long values is no shorter left out
			for range r.IntN(5) {
				e := Effect{About: pick(name(), name(), earlier(), name()+","+name()), Slot: pick("지금/위치", "소지"), Value: line(r.IntN(6))}
				if some(3) {
					e.Status = pick("fulfilled", "missed", "changed")
				}
				if some(4) {
					e.Was = Refs{earlier()}
				}
				m.Effects = append(m.Effects, e)
			}
			if some(3) {
				m.Body = "밤"
			}
		case "view":
			m.Owner, m.About, m.Aspect = name(), pick(name(), earlier()), "belief"
			m.Basis = &Basis{Via: "경험", Ref: earlier()}
		}
		if i > 1 && some(4) {
			m.Was = Refs{pick(earlier(), earlier()+".1")}
		}
		k.Memories = append(k.Memories, m)
		if some(6) {
			k.Awareness = append(k.Awareness, KnownAwareness{Target: pick(m.ID, m.ID+".1"), Kind: pick("hide_from", "unaware", "knows"), Turn: m.Turn, Knows: Knows{Who: name()}})
		}
		if i > 1 && some(6) {
			k.Links = append(k.Links, KnownLink{ID: "L" + strconv.Itoa(i), From: m.ID, Rel: "causes", To: earlier(), Turn: m.Turn})
		}
	}
	if some(2) {
		k.Scenes = append(k.Scenes, KnownScene{ID: "S1", Change: "open", Turn: 1 + r.IntN(1+count/2)})
	}
	text := pick(people...) + "는 " + line(3) + " " + pick(people...)
	var before []string
	for range r.IntN(4) {
		before = append(before, line(4))
	}
	return k, text, before
}

// The projection read once for all the reading ranges gives the selection
// and the count left out that reading it for each gave, at any ceiling.
func TestWave2SelectWithinMatchesOld(t *testing.T) {
	var cut, whole int
	for seed := uint64(1); seed <= 150; seed++ {
		k, text, earlier := w2lbKnown(seed)
		all, _ := w2lbSelectWithin(k, text, earlier, 0)
		size := len([]rune(RenderKnown(all, Superseded(k))))
		budgets := []int{-1, 0, 1, size - 1, size, size + 1}
		for i := 1; i < 12; i++ {
			budgets = append(budgets, size*i/12)
		}
		for _, budget := range budgets {
			want, wantLeft := w2lbSelectWithin(k, text, earlier, budget)
			got, left := SelectWithin(k, text, earlier, budget)
			if left != wantLeft || !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d, ceiling %d of %d: left out %d, want %d\ngot:\n%s\nwant:\n%s", seed, budget, size, left, wantLeft,
					RenderKnown(got, Superseded(k)), RenderKnown(want, Superseded(k)))
			}
			if left > 0 {
				cut++
			} else {
				whole++
			}
		}
		// nothing measured changes what the next reading starts from
		if again, _, _ := w2lbKnown(seed); !reflect.DeepEqual(k, again) {
			t.Fatalf("seed %d: the memory read was changed", seed)
		}
	}
	if cut < 100 || whole < 100 {
		t.Fatalf("fixture: %d selections left records out, %d did not", cut, whole)
	}
}

// w2lbKnownProse is KnownProse as it was before 2.1 Wave 2: all the prose
// joined into one string.
func w2lbKnownProse(k Known) string {
	var b strings.Builder
	for _, n := range k.Names {
		b.WriteString(n.Name + "\n")
	}
	for _, m := range k.Memories {
		b.WriteString(m.Body + "\n")
	}
	return b.String()
}

// w2lbDominant counts the majority script on its own, over one whole string.
func w2lbDominant(text string) script {
	count, total := map[script]int{}, 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		total++
		s := scriptOther
		switch {
		case unicode.In(r, unicode.Hangul):
			s = scriptHangul
		case unicode.In(r, unicode.Latin):
			s = scriptLatin
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			s = scriptJapanese
		case unicode.In(r, unicode.Han):
			s = scriptHan
		case unicode.In(r, unicode.Cyrillic):
			s = scriptCyrillic
		}
		count[s]++
	}
	if count[scriptJapanese] > 0 {
		count[scriptJapanese] += count[scriptHan]
		count[scriptHan] = 0
	}
	for s, n := range count {
		if 2*n > total {
			return s
		}
	}
	return scriptNone
}

// w2lbReminder is the reminder read from whole strings.
func w2lbReminder(src Source, known string) string {
	var reply, user strings.Builder
	for _, r := range src.Responses {
		reply.WriteString(r.Data + "\n")
	}
	for _, m := range src.Members {
		user.WriteString(m.Data + "\n")
	}
	rs := w2lbDominant(reply.String())
	switch {
	case rs == scriptNone:
		return ""
	case rs != scriptHangul:
		return reminderNotKorean
	}
	for _, s := range []script{w2lbDominant(user.String()), w2lbDominant(known)} {
		if s != scriptNone && s != rs {
			return reminderKorean
		}
	}
	return ""
}

// Counting text by text gives the script the joined prose gave: mixed and
// even texts, kana beside Han, separators, unreadable bytes and nothing.
func TestWave2KnownProseMatchesJoined(t *testing.T) {
	pieces := []string{"", " ", "\n", "... 100/100 !!", "가", "가나다라", "성문 앞에서 기다린다", "a", "abc", "Lena waits at the gate",
		"漢", "漢字東京", "かな", "カタカナ", "漢字とかな", "Привет", "ا", "سلام", "é", "e\u0301", "\xff", "가"[:2], "\x80나", "가\u200b나", "①②", "ªº"}
	r := rand.New(rand.NewPCG(4, 21))
	text := func() string {
		var b strings.Builder
		for range r.IntN(4) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		return b.String()
	}
	seen := map[script]int{}
	reminders := map[string]int{}
	for i := range 6000 {
		var k Known
		for range r.IntN(4) {
			k.Names = append(k.Names, KnownName{Name: text()})
		}
		for range r.IntN(5) {
			m := KnownMemory{}
			m.Body = text()
			k.Memories = append(k.Memories, m)
		}
		joined := w2lbKnownProse(k)
		want, got := w2lbDominant(joined), dominantScript(KnownProse(k))
		if got != want || dominantScript(joined) != want {
			t.Fatalf("case %d: %q: got %d, joined %d, want %d", i, joined, got, dominantScript(joined), want)
		}
		seen[want]++
		src := Source{Session: "chat:w2", Turn: 1}
		for range r.IntN(3) {
			src.Members = append(src.Members, SourceMember{Data: text()})
		}
		for range r.IntN(4) {
			src.Responses = append(src.Responses, SourceResponse{Data: text()})
		}
		was, now := w2lbReminder(src, joined), ReplyLanguageReminder(src, KnownProse(k))
		if was != now {
			t.Fatalf("case %d: %+v with %q: got %q, want %q", i, src, joined, now, was)
		}
		reminders[now]++
	}
	for s := scriptNone; s <= scriptOther; s++ {
		if seen[s] == 0 {
			t.Errorf("fixture: script %d never held the majority: %v", s, seen)
		}
	}
	if len(reminders) != 3 {
		t.Errorf("fixture: reminders seen: %v", reminders)
	}
}
