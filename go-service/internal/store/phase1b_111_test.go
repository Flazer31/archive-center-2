package store

import (
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// crossSubjectObligationScene is J343: 소율's pregnancy is hidden from 시안
// (M583, plus a body boundary), and 다인 promises 소율 at another event not
// to tell 시안 (M582). The two differ in about, at and quote.
func crossSubjectObligationScene(obligation string, body bool) memory.Known {
	k := memory.Known{
		Names: []memory.KnownName{
			{ID: "N81", Name: "소율", Type: "person"},
			{ID: "N84", Name: "다인", Type: "person"},
			{ID: "N85", Name: "시안", Type: "person"},
		},
		Memories: []memory.KnownMemory{
			{ID: "M581", Job: 343, Turn: 40, Memory: memory.Memory{Kind: "event", Body: "소율이 다인에게 비밀을 털어놓았다."}},
			{ID: "M582", Job: 343, Turn: 40, Memory: memory.Memory{
				Kind: "fact", Mode: "의무", About: "N84", To: memory.Who{"N81"}, At: "M581", Body: obligation,
			}},
			{ID: "M583", Job: 343, Turn: 40, Memory: memory.Memory{
				Kind: "fact", Mode: "정체", About: "N81", Body: "소율의 임신 6주 상태", Q: "나 임신했어.",
			}},
			{ID: "M584", Job: 343, Turn: 40, Memory: memory.Memory{
				Kind: "fact", Mode: "상태", About: "N82", At: "M582", Body: "다인이 약속을 지키려 입을 다물고 있음",
			}},
		},
	}
	if body {
		k.BodyBoundaries = []memory.KnownBodyBoundary{{Job: 343, Who: "N81", Awareness: []memory.KnownAwareness{
			{Turn: 40, Kind: "hide_from", Knows: memory.Knows{Who: "N85"}},
		}}}
	} else {
		k.Awareness = []memory.KnownAwareness{
			{Target: "M583", Turn: 40, Kind: "unaware", Knows: memory.Knows{Who: "N85"}},
			{Target: "M583", Turn: 40, Kind: "hide_from", Knows: memory.Knows{Who: "N85"}},
		}
	}
	return k
}

func TestCrossSubjectSecretObligation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		hidden     bool
	}{
		{"J343 M582", "소율의 부탁으로 시안에게 소율의 임신 사실을 아직 말하지 않아야 함.", true},
		{"promise inflection", "시안에게 소율의 임신을 말하지 않겠다고 약속했지만 마음이 무거움", true},
		{"vow", "소율의 임신은 시안에게 끝까지 비밀로 하겠다고 맹세함", true},
		{"pledge to keep it", "다인은 소율에게 임신 이야기를 꺼내지 않기로 다짐했다", true},
		{"unrelated promise to the same person", "다인이 소율에게 내일 우산을 돌려주기로 약속함", false},
		{"unrelated promise naming the hidden person", "다인이 시안에게 저녁을 사기로 약속했지만 잊어버림", false},
	} {
		for _, body := range []bool{false, true} {
			k := crossSubjectObligationScene(tc.body, body)
			book := NewAwarenessBook(k)
			got := book.PersonKnowsRecord("시안", "M582", AwarenessPlacement{})
			if tc.hidden != (got.Status == HiddenOrUnaware && got.SecretLane) {
				t.Fatalf("%s (body=%v): hidden=%v, got %+v", tc.name, body, tc.hidden, got)
			}
			if tc.hidden {
				for _, viewer := range []string{"소율", "다인"} {
					if s := book.PersonKnowsRecord(viewer, "M582", AwarenessPlacement{}).Status; s == HiddenOrUnaware {
						t.Fatalf("%s: %s must not be hidden from, got %s", tc.name, viewer, s)
					}
				}
				// A fact at the obligation, and a line completing it, are not bare either.
				for _, p := range []AwarenessPlacement{{}, {Completes: "M582"}} {
					if got := book.PersonKnowsRecord("시안", "M584", p); got.Status != HiddenOrUnaware {
						t.Fatalf("%s: completing fact leaked (%+v): %+v", tc.name, p, got)
					}
				}
			} else if got.Status != PublicDefault || len(got.Unresolved) != 0 {
				t.Fatalf("%s: ordinary obligation over-protected: %+v", tc.name, got)
			}
		}
	}
}

func TestCrossSubjectObligationNeedsSameJob(t *testing.T) {
	k := crossSubjectObligationScene("소율의 부탁으로 시안에게 소율의 임신 사실을 아직 말하지 않아야 함.", false)
	k.Memories[1].Job = 999
	if got := NewAwarenessBook(k).PersonKnowsRecord("시안", "M582", AwarenessPlacement{}); got.Status == HiddenOrUnaware {
		t.Fatalf("another job's obligation must not read this job's secret: %+v", got)
	}
}

func TestCrossSubjectObligationResolvedBoundary(t *testing.T) {
	k := crossSubjectObligationScene("소율의 부탁으로 시안에게 소율의 임신 사실을 아직 말하지 않아야 함.", false)
	k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: "M583", Turn: 41, Kind: "knows", Knows: memory.Knows{Who: "N85"}})
	if got := NewAwarenessBook(k).PersonKnowsRecord("시안", "M582", AwarenessPlacement{}); got.Status == HiddenOrUnaware {
		t.Fatalf("a disclosed secret must not keep the obligation hidden: %+v", got)
	}
}

// A row stored with an empty kind (J400 M663, saved before Parse read the
// missing kind) reads back as the fact Parse now makes of it; a row with no
// fact fields stays without a kind. The stored row is not changed.
func TestLegacyMissingKindRowReadsAsFact(t *testing.T) {
	db := testDB(t)
	s := twoTurnSession()
	j1, err := db.JobFor(turnSource(s, 0))
	if err != nil {
		t.Fatal(err)
	}
	out := memory.Output{Memories: []memory.Memory{
		{ID: "m1", Mode: "의무", Body: "앞으로 몇 주는 무리하지 말고 산후 회복에 집중해야 함."},
		{ID: "m2", Body: "missing kind without fields"},
		{ID: "m3", Kind: "unknown", Body: "invalid kind without fields"},
	}}
	if _, err := db.SaveGeneration(j1, Generation{Output: out}); err != nil {
		t.Fatal(err)
	}
	it, err := db.ItemsOf([]int64{j1.ID})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"fact", "", ""} {
		if it.Memories[i].Kind != want {
			t.Errorf("memory %d kind = %q, want %q", i, it.Memories[i].Kind, want)
		}
	}
	var stored string
	if err := db.sql.QueryRow(`SELECT kind FROM memories WHERE CONCAT('M',id)=?`, it.Memories[0].ID).Scan(&stored); err != nil || stored != "" {
		t.Errorf("stored kind = %q, err %v (no migration)", stored, err)
	}
	k, err := db.KnownOf([]int64{j1.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Memories) == 0 || k.Memories[0].Kind != "fact" || k.Memories[0].Mode != "의무" {
		t.Errorf("known memory = %+v", k.Memories)
	}
}

func TestObligationStopwordsInflectionsAndContractions(t *testing.T) {
	for _, w := range []string{"약속했지만", "약속하자", "약속할게", "약속드릴게요", "맹세", "다짐", "ll", "don", "won", "didn", "can", "isn", "aren", "wasn", "weren", "ve", "re"} {
		if !genericObligationWord(w) {
			t.Fatalf("%q should be generic", w)
		}
	}
	book := NewAwarenessBook(memory.Known{})
	words := book.obligationContentWords("I'll keep it, I won't say. I don't, I didn't, we've, they're")
	for _, w := range []string{"ll", "won", "don", "didn", "ve", "re"} {
		for _, got := range words {
			if got == w {
				t.Fatalf("contraction fragment %q kept as content: %v", w, words)
			}
		}
	}
	for _, w := range []string{"임신", "비밀", "제주"} {
		if genericObligationWord(w) {
			t.Fatalf("%q is content", w)
		}
	}
}
