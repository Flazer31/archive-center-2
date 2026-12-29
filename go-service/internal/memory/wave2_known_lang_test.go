package memory

import (
	"crypto/sha256"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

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

// Freeze 150 readings from fa6a689's w2lbSelectWithin for repeatable
// slots. Single-valued slots gained implicit supersession in 2.3.
func TestWave2SelectWithinMatchesOldUnderCeiling(t *testing.T) {
	legacy := sha256.New()
	for seed := uint64(1); seed <= 150; seed++ {
		k, text, earlier := w2lbKnown(seed)
		sup := Superseded(k)
		whole, omitted := SelectWithin(k, text, earlier, 0)
		if omitted != 0 {
			t.Fatalf("seed %d: omitted %d without a ceiling", seed, omitted)
		}
		base := RenderKnown(whole, sup)
		chars := len([]rune(base))
		for _, budget := range []int{chars, chars + 1} {
			got, left := SelectWithin(k, text, earlier, budget)
			if left != 0 || !reflect.DeepEqual(got, whole) {
				t.Fatalf("seed %d, ceiling %d: left out %d\ngot:\n%s\nwant:\n%s", seed, budget, left, RenderKnown(got, sup), base)
			}
		}
		if again, _, _ := w2lbKnown(seed); !reflect.DeepEqual(k, again) {
			t.Fatalf("seed %d: the memory read was changed", seed)
		}
		for i := range k.Memories {
			m := &k.Memories[i]
			if m.Slot == PlaceStateSlot {
				m.Slot = "장소 기록"
			}
			for j := range m.Effects {
				if m.Effects[j].Slot == PlaceStateSlot {
					m.Effects[j].Slot = "장소 기록"
				}
			}
		}
		stable, _ := SelectWithin(k, text, earlier, 0)
		rendered := RenderKnown(stable, Superseded(k))
		fmt.Fprintln(legacy, len(rendered))
		fmt.Fprint(legacy, rendered)
	}
	const want = "c9421cdc7c0479e2a7e673fa26e0716a20c9ab4659b3fbe94dfcdabc7bb3b2d6"
	if got := fmt.Sprintf("%x", legacy.Sum(nil)); got != want {
		t.Fatalf("Wave 2 legacy readings changed: sha256 %s, want %s", got, want)
	}
}

func TestWave2PlaceStateSlotUnderCeiling(t *testing.T) {
	k := Known{
		Names: []KnownName{{ID: "N1", Name: "세아", Type: "person"}},
		Memories: []KnownMemory{
			{ID: "M1", Turn: 1, Memory: Memory{Kind: "event", Body: "항구에 도착했다", Effects: []Effect{
				{About: "N1", Slot: PlaceStateSlot, Value: "항구"},
			}}},
			{ID: "M2", Turn: 2, Memory: Memory{Kind: "fact", Mode: "상태", About: "N1", Slot: PlaceStateSlot, Body: "시장"}},
		},
	}
	want := Selection{Names: k.Names, Memories: k.Memories[1:]}
	budget := len([]rune(RenderKnown(want, nil)))
	sup := Superseded(k)
	if !sup["M1.1"] || sup["M2"] {
		t.Fatalf("current location did not replace only the earlier value: %v", sup)
	}
	for _, ceiling := range []int{budget, budget + 1} {
		got, _ := SelectWithin(k, "세아", nil, ceiling)
		if !reflect.DeepEqual(got.Memories, want.Memories) || len(got.Effects) != 0 {
			t.Fatalf("ceiling %d: location records %+v, effects %+v", ceiling, got.Memories, got.Effects)
		}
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
