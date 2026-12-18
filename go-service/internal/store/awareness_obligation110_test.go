package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

const (
	viewObligationQuote = "준혁이한테는 절대 말하지 마."
	viewObligationBody  = "윤오가 털어놓은 계획(동업 정리 및 제주 이주)을 준혁에게 절대 말하지 않기로 약속함"
	publicDeliveryBody  = "내일 오전까지 주문한 의자를 준혁에게 납품하기로 약속함"
)

// viewObligationScene is a private plan told at an event (a view of 윤오's
// that 은비 knows and 준혁 must not), and 은비's promise to 준혁 at the same
// event to keep it.
func viewObligationScene() memory.Known {
	return memory.Known{
		Names: []memory.KnownName{
			{ID: "N38", Name: "윤오", Type: "person"},
			{ID: "N39", Name: "준혁", Type: "person"},
			{ID: "N49", Name: "은비", Type: "person"},
		},
		Memories: []memory.KnownMemory{
			{ID: "M254", Job: 160, Turn: 10, Memory: memory.Memory{
				Kind: "event", Body: "윤오가 은비의 카페를 방문하여 준혁에게는 비밀로 해달라고 요청하며, 내년 봄에 공방 동업을 정리하고 제주에 혼자 작업실을 차리고 싶다는 계획을 털어놓았다.",
			}},
			{ID: "M255", Job: 160, Turn: 10, Memory: memory.Memory{
				Kind: "view", At: "M254", About: "N38",
				Body: "내년 봄에 공방 동업을 정리하고 제주로 내려가 혼자 작업실을 차리고 싶어 함",
				Q:    "공방 동업을 정리하고 내년 봄에 제주로 내려가 혼자 작업실을 차리고 싶다고",
			}},
			{ID: "M256", Job: 160, Turn: 10, Memory: memory.Memory{
				Kind: "fact", Mode: "의무", At: "M254", About: "N49", To: memory.Who{"N39"}, Status: "active",
				Body: viewObligationBody, Q: "준혁이한테는 내 입으로 절대 안 꺼낼게.",
			}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M255", Turn: 10, Kind: "knows", Knows: memory.Knows{Who: "N49", Q: viewObligationQuote}},
			{Target: "M255", Turn: 10, Kind: "unaware", Knows: memory.Knows{Who: "N39"}},
			{Target: "M255", Turn: 10, Kind: "hide_from", Knows: memory.Knows{Who: "N39"}},
		},
	}
}

func viewBoundaries(k memory.Known) []memory.KnownAwareness {
	return []memory.KnownAwareness{k.Awareness[1], k.Awareness[2]}
}

func sameAwarenessSet(got, want []memory.KnownAwareness) bool {
	got, want = uniqueAwareness(got), uniqueAwareness(want)
	if len(got) != len(want) {
		return false
	}
	for _, a := range want {
		if !slices.Contains(got, a) {
			return false
		}
	}
	return true
}

func assertViewObligation(t *testing.T, k memory.Known, id string, want []memory.KnownAwareness) {
	t.Helper()
	book := NewAwarenessBook(k)
	got := book.PersonKnowsRecord("준혁", id, AwarenessPlacement{})
	if len(want) == 0 {
		if got.Status != PublicDefault || got.SecretLane || len(got.Unresolved) != 0 {
			t.Fatalf("%s: expected a public obligation, got %+v", id, got)
		}
		return
	}
	if got.Status != HiddenOrUnaware || !got.SecretLane || !got.Secret || !sameAwarenessSet(got.Unresolved, want) {
		t.Fatalf("%s: expected hidden in the secret lane with %+v, got %+v", id, want, got)
	}
	line := book.resolveRecordAwareness(id, AwarenessPlacement{})
	label := namedBoundary(renderedRecord{memory: book.byID[id], carried: line.rows},
		map[string]string{"N39": "준혁"}, book.secret, nil, book.whoKey)
	// Both kinds name 준혁: "unaware, hide from: 준혁" (or each listed apart).
	if !strings.Contains(label.suffix, "unaware") || !strings.Contains(label.suffix, "hide from: 준혁") {
		t.Fatalf("%s: missing unaware/hide from label for 준혁 in %q", id, label.suffix)
	}
	// The holder and the owner are not hidden from.
	for _, viewer := range []string{"은비", "윤오"} {
		if s := book.PersonKnowsRecord(viewer, id, AwarenessPlacement{}).Status; s == HiddenOrUnaware {
			t.Fatalf("%s: %s should not be hidden from, got %s", id, viewer, s)
		}
	}
}

func TestObligationViewSiblingInherits(t *testing.T) {
	k := viewObligationScene()
	assertViewObligation(t, k, "M256", viewBoundaries(k))
	rows := NewAwarenessBook(k).obligationProtection(&k.Memories[2], awarenessPath{"M256": true})
	if !sameAwarenessSet(rows, viewBoundaries(k)) {
		t.Fatalf("expected both direct view boundaries, got %+v", rows)
	}
}

func TestObligationViewSiblingLinks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*memory.Known)
		hidden bool
	}{
		{"topic words only", func(k *memory.Known) {
			k.Memories[2].Body, k.Memories[2].Q = "동업 정리와 제주 이주 계획을 비밀로 지키기로 함", ""
		}, true},
		{"secrecy words of the knows quote only", func(k *memory.Known) {
			k.Memories[2].Body, k.Memories[2].Q = "준혁에게 절대 말하지 않기로 약속함", ""
		}, true},
		{"explicit basis", func(k *memory.Known) {
			k.Memories[2].Body, k.Memories[2].Q = "준혁에게 입 다물기로 약속함", ""
			k.Memories[2].Basis = &memory.Basis{Ref: "M255"}
		}, true},
		{"public delivery promise", func(k *memory.Known) {
			k.Memories[2].Body, k.Memories[2].Q = publicDeliveryBody, "내일 오전까지 의자 갖다 줄게."
		}, false},
		{"only names and promise words shared", func(k *memory.Known) {
			k.Memories[2].Body, k.Memories[2].Q = "은비가 준혁에게 약속함", "준혁이한테 약속했다"
		}, false},
		{"public promise sharing generic intensifier", func(k *memory.Known) {
			k.Memories[2].Body, k.Memories[2].Q = "절대 늦지 않게 의자를 납품하기로 약속함", ""
		}, false},
		{"basis names another record", func(k *memory.Known) {
			// An unrelated public record with no secret children: M254 itself
			// would carry M255's boundary through basis protection.
			k.Memories = append(k.Memories, memory.KnownMemory{ID: "M250", Job: 160, Turn: 9, Memory: memory.Memory{
				Kind: "fact", About: "N49", Body: "은비의 카페는 매일 오전 아홉 시에 문을 연다",
			}})
			k.Memories[2].Body, k.Memories[2].Q = "준혁에게 입 다물기로 약속함", ""
			k.Memories[2].Basis = &memory.Basis{Ref: "M250"}
		}, false},
		{"holder does not know the view", func(k *memory.Known) { k.Awareness = k.Awareness[1:] }, false},
		{"view without a boundary", func(k *memory.Known) { k.Awareness = k.Awareness[:1] }, false},
		{"sub-reference mismatch", func(k *memory.Known) {
			k.Memories[0].Effects = []memory.Effect{{About: "N38"}, {About: "N49"}}
			k.Memories[1].At, k.Memories[2].At = "M254.1", "M254.2"
		}, false},
		{"same sub-reference", func(k *memory.Known) {
			k.Memories[0].Effects = []memory.Effect{{About: "N38"}}
			k.Memories[1].At, k.Memories[2].At = "M254.1", "M254.1"
		}, true},
		{"parent is not an event", func(k *memory.Known) { k.Memories[0].Kind = "fact" }, false},
		{"viewer is the holder", func(k *memory.Known) { k.Memories[2].About, k.Memories[2].To = "N39", nil }, false},
		{"not an obligation", func(k *memory.Known) { k.Memories[2].Mode = "상태" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := viewObligationScene()
			tc.edit(&k)
			var want []memory.KnownAwareness
			if tc.hidden {
				want = []memory.KnownAwareness{
					{Target: "M255", Turn: 10, Kind: "unaware", Knows: memory.Knows{Who: "N39"}},
					{Target: "M255", Turn: 10, Kind: "hide_from", Knows: memory.Knows{Who: "N39"}},
				}
			}
			assertViewObligation(t, k, "M256", want)
		})
	}
}

// The real promise and an unrelated public one at the same event, with the
// same holder, owner and recipient: only the real one is protected.
func TestObligationViewSiblingPublicPromise(t *testing.T) {
	k := viewObligationScene()
	k.Memories = append(k.Memories, memory.KnownMemory{ID: "M257", Job: 160, Turn: 10, Memory: memory.Memory{
		Kind: "fact", Mode: "의무", At: "M254", About: "N49", To: memory.Who{"N39"}, Status: "active",
		Body: publicDeliveryBody,
	}})
	assertViewObligation(t, k, "M256", viewBoundaries(k))
	assertViewObligation(t, k, "M257", nil)
}

func TestObligationCompoundNouns(t *testing.T) {
	for _, tc := range []struct{ name, character, view, obligation string }{
		{"asymmetric particle stripping", "", "진주목걸이 발견", "진주목걸이를 숨기기로 약속함"},
		{"contains a name", "진주", "진주목걸이를 훔쳤다", "진주목걸이를 숨기기로 약속함"},
		{"contains a given name", "김진주", "진주목걸이 발견", "진주목걸이를 숨기기로 약속함"},
		{"promise location", "", "약속장소는 폐교", "약속장소를 숨기기로 약속함"},
		{"promise time", "", "약속시간은 자정", "약속시간을 숨기기로 약속함"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := viewObligationScene()
			if tc.character != "" {
				k.Names = append(k.Names, memory.KnownName{ID: "N50", Name: tc.character, Type: "person"})
			}
			k.Memories[1].Body, k.Memories[1].Q = tc.view, ""
			k.Memories[2].Body, k.Memories[2].Q = tc.obligation, ""
			k.Awareness[0].Q = ""
			assertViewObligation(t, k, "M256", viewBoundaries(k))
		})
	}
}

func TestObligationNamesStayPublic(t *testing.T) {
	for _, tc := range []struct{ name, quote, obligation string }{
		{"Evan Reed", "Don't tell Evan.", "Promised Evan to deliver the chair"},
		{"김준혁", "준혁오빠한테는 절대 말하지 마.", "준혁오빠한테 의자를 납품하기로 약속함"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := viewObligationScene()
			k.Names[1].Name = tc.name
			k.Memories[1].Q = ""
			k.Awareness[0].Q = tc.quote
			k.Memories[2].Body, k.Memories[2].Q = tc.obligation, ""
			got := NewAwarenessBook(k).PersonKnowsRecord(tc.name, "M256", AwarenessPlacement{})
			if got.Status != PublicDefault || got.SecretLane || len(got.Unresolved) != 0 {
				t.Fatalf("expected a public obligation, got %+v", got)
			}
		})
	}
}

func TestObligationNameWord(t *testing.T) {
	b := NewAwarenessBook(memory.Known{Names: []memory.KnownName{
		{ID: "N39", Name: "김준혁", Type: "person"}, {ID: "N49", Name: "은비", Type: "person"}, {ID: "N50", Name: "진주", Type: "person"},
		{ID: "N51", Name: "Evan Reed", Type: "person"},
	}})
	for w, want := range map[string]bool{
		"준혁": true, "준혁이한테": true, "준혁이한테는": true, "은비씨": true, "은비야": true, "진주와": true,
		"김준혁": true, "준혁에게": true, "은비가": true, "준혁오빠한테는": true, "evan reed": true, "evan": true, "reed": true,
		"진주목걸이": false, "진주색": false, "준": false, "목걸이": false,
	} {
		if got := b.nameWord(w); got != want {
			t.Errorf("nameWord(%q) = %v, want %v", w, got, want)
		}
	}
}

// Time words and English function words tie no public promise to a view.
func TestObligationGenericWordsStayPublic(t *testing.T) {
	for _, tc := range []struct {
		name     string
		viewBody string
		body     string
	}{
		{"tomorrow", "내일 제주로 떠날 계획", "내일 의자를 준혁에게 납품하기로 약속함"},
		{"generic words with particles", "내일은 약속을 지켜야 한다", "내일은 약속을 어기지 않기로 약속함"},
		{"next year", "", "내년 봄까지 의자를 준혁에게 납품하기로 약속함"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := viewObligationScene()
			if tc.viewBody != "" {
				k.Memories[1].Body = tc.viewBody
			}
			k.Memories[2].Body, k.Memories[2].Q = tc.body, ""
			assertViewObligation(t, k, "M256", nil)
		})
	}
	t.Run("english", func(t *testing.T) {
		k := memory.Known{
			Names: []memory.KnownName{
				{ID: "N1", Name: "Alice", Type: "person"},
				{ID: "N2", Name: "Bob", Type: "person"},
				{ID: "N3", Name: "Carol", Type: "person"},
			},
			Memories: []memory.KnownMemory{
				{ID: "M1", Job: 1, Turn: 1, Memory: memory.Memory{Kind: "event", Body: "Alice told Bob her plan."}},
				{ID: "M2", Job: 1, Turn: 1, Memory: memory.Memory{
					Kind: "view", At: "M1", About: "N1", Body: "Will leave for the island tomorrow",
				}},
				{ID: "M3", Job: 1, Turn: 1, Memory: memory.Memory{
					Kind: "fact", Mode: "의무", At: "M1", About: "N2", To: memory.Who{"N3"}, Status: "active",
					Body: "Will deliver the chair tomorrow",
				}},
			},
			Awareness: []memory.KnownAwareness{
				{Target: "M2", Turn: 1, Kind: "knows", Knows: memory.Knows{Who: "N2"}},
				{Target: "M2", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N3"}},
			},
		}
		book := NewAwarenessBook(k)
		if got := book.PersonKnowsRecord("Carol", "M3", AwarenessPlacement{}); got.Status != PublicDefault || got.SecretLane || len(got.Unresolved) != 0 {
			t.Fatalf("expected a public obligation, got %+v", got)
		}
		// The same scene with a shared content word is protected.
		k.Memories[2].Body = "Will not mention the island to Carol"
		if got := NewAwarenessBook(k).PersonKnowsRecord("Carol", "M3", AwarenessPlacement{}); got.Status != HiddenOrUnaware || !got.SecretLane {
			t.Fatalf("expected the island promise hidden, got %+v", got)
		}
	})
}

func TestObligationViewSiblingResolution(t *testing.T) {
	knows := func(target string, turn int) memory.KnownAwareness {
		return memory.KnownAwareness{Target: target, Turn: turn, Kind: "knows", Knows: memory.Knows{Who: "N39"}}
	}
	for _, tc := range []struct {
		name    string
		edit    func(*memory.Known)
		cleared bool
	}{
		{"later disclosure", func(k *memory.Known) { k.Awareness = append(k.Awareness, knows("M255", 11)) }, true},
		{"disclosure on the same turn", func(k *memory.Known) { k.Awareness = append(k.Awareness, knows("M255", 10)) }, true},
		{"earlier knowledge", func(k *memory.Known) { k.Awareness = append(k.Awareness, knows("M255", 9)) }, false},
		{"guess", func(k *memory.Known) {
			a := knows("M255", 11)
			a.Via = "추측"
			k.Awareness = append(k.Awareness, a)
		}, false},
		{"different target", func(k *memory.Known) {
			k.Awareness = append(k.Awareness, knows("M254", 11), knows("M256", 11))
		}, false},
		{"effect-only knowledge", func(k *memory.Known) {
			k.Memories[1].Effects = []memory.Effect{{About: "N38", Slot: "계획"}}
			k.Awareness = append(k.Awareness, knows("M255.1", 11))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := viewObligationScene()
			tc.edit(&k)
			var want []memory.KnownAwareness
			if !tc.cleared {
				want = viewBoundaries(k)
			}
			assertViewObligation(t, k, "M256", want)
		})
	}
}

// A view under another event of the same job is not a sibling, even with the
// same holder, recipient and topic.
func TestObligationViewSiblingCrossEvent(t *testing.T) {
	k := memory.Known{
		Names: viewObligationScene().Names,
		Memories: []memory.KnownMemory{
			{ID: "M717", Job: 300, Turn: 20, Memory: memory.Memory{Kind: "event", Body: "윤오가 은비에게 계획을 털어놓았다."}},
			{ID: "M718", Job: 300, Turn: 20, Memory: memory.Memory{
				Kind: "view", At: "M717", About: "N38", Body: "공방 동업을 정리하고 제주로 내려가고 싶어 함",
			}},
			{ID: "M719", Job: 300, Turn: 20, Memory: memory.Memory{Kind: "event", Body: "은비가 준혁과 만났다."}},
			{ID: "M720", Job: 300, Turn: 20, Memory: memory.Memory{
				Kind: "fact", Mode: "의무", At: "M719", About: "N49", To: memory.Who{"N39"}, Status: "active",
				Body: viewObligationBody,
			}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M718", Turn: 20, Kind: "knows", Knows: memory.Knows{Who: "N49", Q: viewObligationQuote}},
			{Target: "M718", Turn: 20, Kind: "unaware", Knows: memory.Knows{Who: "N39"}},
			{Target: "M718", Turn: 20, Kind: "hide_from", Knows: memory.Knows{Who: "N39"}},
		},
	}
	assertViewObligation(t, k, "M720", nil)
	k.Memories[3].At = "M717"
	assertViewObligation(t, k, "M720", k.Awareness[1:])
}

// Sibling views are read directly: wide and cyclic views at one event never
// enter the graph, and the caller's path is left as it was.
func TestObligationViewSiblingNoRecursion(t *testing.T) {
	k := viewObligationScene()
	const wide = 400
	for i := 0; i < wide; i++ {
		id := fmt.Sprintf("M%d", 1000+i)
		next := fmt.Sprintf("M%d", 1000+(i+1)%wide)
		k.Memories = append(k.Memories, memory.KnownMemory{ID: id, Job: 160, Turn: 10, Memory: memory.Memory{
			Kind: "view", At: "M254", About: "N38", Body: "동업 정리 계획", Was: memory.Refs{next},
			Basis: &memory.Basis{Ref: next},
		}})
		k.Awareness = append(k.Awareness,
			memory.KnownAwareness{Target: id, Turn: 10, Kind: "knows", Knows: memory.Knows{Who: "N49"}},
			memory.KnownAwareness{Target: id, Turn: 10, Kind: "hide_from", Knows: memory.Knows{Who: "N39"}},
		)
	}
	// The original view's basis closes a cycle through the wide views.
	k.Memories[1].Basis = &memory.Basis{Ref: "M1000"}
	book := NewAwarenessBook(k)
	path := awarenessPath{"M256": true, "M999": true}
	start := time.Now()
	rows := book.obligationProtection(book.byID["M256"], path)
	elapsed := time.Since(start)
	t.Logf("resolved %d sibling views in %v", wide+1, elapsed)
	if book.computed != 1 {
		t.Fatalf("expected only the obligation's own call to be evaluated, got %d", book.computed)
	}
	for key := range book.memo {
		if key.kind != memoObligation {
			t.Fatalf("a sibling view entered the graph: %+v", key)
		}
	}
	if len(path) != 2 || !path["M256"] || !path["M999"] {
		t.Fatalf("path changed: %v", path)
	}
	if len(rows) != 2+wide {
		t.Fatalf("expected %d direct boundaries, got %d", 2+wide, len(rows))
	}
	if elapsed > 2*time.Second {
		t.Fatalf("sibling views took %v", elapsed)
	}
	got := book.PersonKnowsRecord("준혁", "M256", AwarenessPlacement{})
	if got.Status != HiddenOrUnaware || !got.SecretLane {
		t.Fatalf("expected the obligation hidden, got %+v", got)
	}
}
