package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
)

func w2b1Hidden(t *testing.T, book *AwarenessBook, who, id string) bool {
	t.Helper()
	got := book.PersonKnowsRecord(who, id, AwarenessPlacement{})
	if got.Status == HiddenOrUnaware && !got.SecretLane && !got.Secret {
		t.Errorf("%s hidden from %s outside every protected lane: %+v", id, who, got)
	}
	return got.Status == HiddenOrUnaware
}

// C-V2V: a secret fact M1, a view M2 about M1 and a view M3 whose basis is M2
// keep M1's boundary on every step, in any order, through cycles and
// diamonds, and release it only on disclosure.
func TestW2B1ViewToViewChain(t *testing.T) {
	names := []memory.KnownName{{ID: "N1", Name: "세라", Type: "person"}, {ID: "N2", Name: "도윤", Type: "person"}}
	secret := memory.KnownMemory{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "세라는 금고 열쇠를 숨겼다."}}
	v2 := memory.KnownMemory{ID: "M2", Turn: 2, Job: 2, Memory: memory.Memory{Kind: "view", Aspect: "belief", Owner: "N1", About: "M1", Body: "열쇠 일이 들킬까 걱정한다."}}
	v3 := memory.KnownMemory{ID: "M3", Turn: 3, Job: 3, Memory: memory.Memory{Kind: "view", Aspect: "intent", Owner: "N1", About: "N1", Body: "그 걱정 때문에 밤에 다시 확인하려 한다.", Basis: &memory.Basis{Ref: "M2"}}}
	hide := memory.KnownAwareness{Target: "M1", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N2"}}
	check := func(t *testing.T, k memory.Known, ids ...string) {
		t.Helper()
		book := NewAwarenessBook(k)
		for _, id := range ids {
			if !w2b1Hidden(t, book, "N2", id) {
				t.Errorf("%s lost M1's boundary", id)
			}
			if p := book.RecordProtection(id, AwarenessPlacement{OmitBasis: true}); !slices.Contains(book.Hidden(p), "N2") || !p.Retained {
				t.Errorf("%s protection with the basis muted: %+v", id, p)
			}
		}
	}
	t.Run("chain", func(t *testing.T) {
		check(t, memory.Known{Names: names, Memories: []memory.KnownMemory{secret, v2, v3}, Awareness: []memory.KnownAwareness{hide}}, "M1", "M2", "M3")
	})
	t.Run("reversed query and storage order", func(t *testing.T) {
		check(t, memory.Known{Names: names, Memories: []memory.KnownMemory{v3, v2, secret}, Awareness: []memory.KnownAwareness{hide}}, "M3", "M2", "M1")
	})
	t.Run("four steps", func(t *testing.T) {
		v4 := memory.KnownMemory{ID: "M4", Turn: 4, Job: 4, Memory: memory.Memory{Kind: "view", Aspect: "emotion", Owner: "N1", About: "M3", Body: "확인하고 나니 안심한다."}}
		check(t, memory.Known{Names: names, Memories: []memory.KnownMemory{secret, v2, v3, v4}, Awareness: []memory.KnownAwareness{hide}}, "M4", "M3", "M2")
	})
	t.Run("cycle", func(t *testing.T) {
		c2 := v2
		c2.Basis = &memory.Basis{Ref: "M3"}
		k := memory.Known{Names: names, Memories: []memory.KnownMemory{secret, c2, v3}, Awareness: []memory.KnownAwareness{hide}}
		check(t, k, "M3", "M2")
		check(t, k, "M2", "M3")
	})
	t.Run("diamond", func(t *testing.T) {
		a := memory.KnownMemory{ID: "M5", Turn: 2, Job: 5, Memory: memory.Memory{Kind: "view", Owner: "N1", About: "M1", Body: "가"}}
		b := memory.KnownMemory{ID: "M6", Turn: 2, Job: 6, Memory: memory.Memory{Kind: "view", Owner: "N1", About: "M1", Body: "나"}}
		top := memory.KnownMemory{ID: "M7", Turn: 3, Job: 7, Memory: memory.Memory{Kind: "view", Owner: "N1", About: "M5", Body: "다", Basis: &memory.Basis{Ref: "M6", From: "M5,M6"}}}
		k := memory.Known{Names: names, Memories: []memory.KnownMemory{top, a, b, secret}, Awareness: []memory.KnownAwareness{hide}}
		check(t, k, "M7", "M5", "M6")
		check(t, k, "M6", "M7")
	})
	t.Run("disclosed", func(t *testing.T) {
		k := memory.Known{Names: names, Memories: []memory.KnownMemory{secret, v2, v3}, Awareness: []memory.KnownAwareness{hide,
			{Target: "M1", Turn: 5, Kind: "knows", Knows: memory.Knows{Who: "N2"}}}}
		book := NewAwarenessBook(k)
		for _, id := range []string{"M1", "M2", "M3"} {
			if got := book.PersonKnowsRecord("N2", id, AwarenessPlacement{}); got.Status == HiddenOrUnaware {
				t.Errorf("%s still hidden after disclosure: %+v", id, got)
			}
		}
	})
}

// M-09: a joint about written with "+" is split as "," is: a joint subject
// and a joint record reference both keep their parts' protection.
func TestW2B1CompoundAbout(t *testing.T) {
	names := map[string]string{"N1": "미나", "N2": "소라"}
	for _, about := range []string{"N1+N2", "N1,N2", "N1 + N2", "N1+N2+N1"} {
		if got := awarenessAboutParts(about, names); !slices.Equal(got, []string{"N1", "N2"}) {
			t.Errorf("%q parts %v", about, got)
		}
	}
	if got := awarenessAboutParts("N1+N9", names); got != nil {
		t.Errorf("an unknown part must leave the about whole: %v", got)
	}
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "미나", Type: "person"}, {ID: "N2", Name: "소라", Type: "person"}, {ID: "N3", Name: "도윤", Type: "person"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "미나는 빚이 있다."}},
			{ID: "M2", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N2", Body: "소라는 이사를 간다."}},
			{ID: "M3", Turn: 2, Job: 2, Memory: memory.Memory{Kind: "view", Owner: "N1", About: "M1+M2", Body: "둘 다 걱정이다."}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N3"}},
			{Target: "M2", Turn: 1, Kind: "unaware", Knows: memory.Knows{Who: "N1"}},
		},
	}
	book := NewAwarenessBook(k)
	if !w2b1Hidden(t, book, "N3", "M3") {
		t.Errorf("joint record about lost M1's boundary")
	}
	if !w2b1Hidden(t, book, "N1", "M3") {
		t.Errorf("joint record about lost M2's boundary")
	}
	if keys := book.aboutKeys("N1+N2"); !slices.Equal(keys, []string{"N1", "N2"}) {
		t.Errorf("about keys %v", keys)
	}
}

func w2b1PregnancyNames() []memory.KnownName {
	return []memory.KnownName{
		{ID: "N1", Name: "미나", Type: "person"}, {ID: "N2", Name: "소라", Type: "person"},
		{ID: "N3", Name: "도윤", Type: "person"}, {ID: "N4", Name: "지호", Type: "person"},
	}
}

// M-13: a joint about naming two pregnant people, in either order and
// either attribution, keeps both people's boundaries; a record about one
// of them takes only hers.
func TestW2B1JointPregnancyClauses(t *testing.T) {
	bodies := []memory.KnownBodyBoundary{
		{Job: 1, Who: "N2", EpisodeID: "E-sora", EpisodeStart: 1, Awareness: []memory.KnownAwareness{{Kind: "hide_from", Turn: 1, Knows: memory.Knows{Who: "N3"}}}},
		{Job: 1, Who: "N1", EpisodeID: "E-mina", EpisodeStart: 1, Awareness: []memory.KnownAwareness{{Kind: "hide_from", Turn: 1, Knows: memory.Knows{Who: "N4"}}}},
	}
	for _, tc := range []struct {
		name, about, body string
		sora, mina        bool
	}{
		{"sora first", "N1,N2", "소라가 임신했다. 미나가 임신 중이다.", true, true},
		{"mina first", "N2,N1", "미나가 임신 중이다. 소라가 임신했다.", true, true},
		{"plus", "N2+N1", "소라가 임신했다. 미나가 임신 중이다.", true, true},
		{"possessive", "N1,N2", "소라의 임신과 미나의 임신이 같은 달에 확인됐다.", true, true},
		{"single other", "N1", "미나가 임신 중이다.", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{Names: w2b1PregnancyNames(), BodyBoundaries: bodies, Memories: []memory.KnownMemory{
				{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: tc.about, Body: tc.body}},
			}}
			book := NewAwarenessBook(k)
			if got := w2b1Hidden(t, book, "N3", "M1"); got != tc.sora {
				t.Errorf("소라's boundary (도윤): hidden=%t, want %t", got, tc.sora)
			}
			if got := w2b1Hidden(t, book, "N4", "M1"); got != tc.mina {
				t.Errorf("미나's boundary (지호): hidden=%t, want %t", got, tc.mina)
			}
		})
	}
}

// M-12: the subject is not the knower. A doctor's obligation to keep a
// pregnancy the subject does not know herself carries her own unaware too.
func TestW2B1SubjectUnawareObligation(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "소라", Type: "person"}, {ID: "N2", Name: "윤서", Type: "person"}, {ID: "N3", Name: "도윤", Type: "person"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 5, Job: 5, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "소라는 임신 6주다."}},
			{ID: "M2", Turn: 5, Job: 5, Memory: memory.Memory{Kind: "fact", Mode: "의무", About: "N2", To: memory.Who{"N1"}, Body: "윤서는 소라의 임신을 비밀로 지켜야 한다."}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1", Turn: 5, Kind: "unaware", Knows: memory.Knows{Who: "N1"}},
			{Target: "M1", Turn: 5, Kind: "hide_from", Knows: memory.Knows{Who: "N3"}},
		},
	}
	book := NewAwarenessBook(k)
	if !w2b1Hidden(t, book, "N1", "M2") {
		t.Errorf("the subject's own unaware was stripped from the obligation")
	}
	if !w2b1Hidden(t, book, "N3", "M2") {
		t.Errorf("the obligation lost the partner's boundary")
	}
}

// M-10: a later standalone record of the same pregnancy episode stays
// protected until it is disclosed; after the episode it is another time's.
func TestW2B1SameEpisodeLaterRecord(t *testing.T) {
	later := memory.KnownMemory{ID: "M5", Turn: 13, Job: 13, Memory: memory.Memory{Kind: "fact", About: "N2", Body: "소라는 임신 8주다."}}
	base := memory.KnownBodyBoundary{Job: 12, Who: "N2", EpisodeID: "E1", EpisodeStart: 12,
		Awareness: []memory.KnownAwareness{{Kind: "hide_from", Turn: 12, Knows: memory.Knows{Who: "N3"}}}}
	read := func(b memory.KnownBodyBoundary, m memory.KnownMemory) bool {
		return w2b1Hidden(t, NewAwarenessBook(memory.Known{Names: w2b1PregnancyNames(), BodyBoundaries: []memory.KnownBodyBoundary{b}, Memories: []memory.KnownMemory{m}}), "N3", m.ID)
	}
	if !read(base, later) {
		t.Errorf("T13 record of the T12 secret pregnancy leaked")
	}
	disclosed := base
	disclosed.Awareness = append(slices.Clone(base.Awareness), memory.KnownAwareness{Kind: "knows", Turn: 14, Knows: memory.Knows{Who: "N3"}})
	if read(disclosed, later) {
		t.Errorf("a disclosed pregnancy is still hidden")
	}
	ended := base
	ended.EpisodeEnd = 20
	after := later
	after.Turn, after.Job = 25, 25
	if read(ended, after) {
		t.Errorf("a record after the episode ended took its boundary")
	}
	if !read(ended, later) {
		t.Errorf("a record inside the ended episode lost its boundary")
	}
}

// M-11: a second pregnancy disclosed (publicly or to the hidden person) never
// lifts the first episode's secrecy, after a birth or a loss.
func TestW2B1EpisodesIndependent(t *testing.T) {
	first := memory.KnownBodyBoundary{Job: 1, Who: "N2", EpisodeID: "E1", EpisodeStart: 1, EpisodeEnd: 10,
		Awareness: []memory.KnownAwareness{{Kind: "hide_from", Turn: 1, Knows: memory.Knows{Who: "N3"}}}}
	record := memory.KnownMemory{ID: "M3", Turn: 2, Job: 2, Memory: memory.Memory{Kind: "fact", About: "N2", Body: "소라는 임신 중이다."}}
	for _, tc := range []struct {
		name      string
		disclosed memory.KnownAwareness
	}{
		{"public", memory.KnownAwareness{Kind: "public", Turn: 15}},
		{"told the hidden person", memory.KnownAwareness{Kind: "knows", Turn: 15, Knows: memory.Knows{Who: "N3"}}},
		{"told a third party", memory.KnownAwareness{Kind: "knows", Turn: 15, Knows: memory.Knows{Who: "N4"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			second := memory.KnownBodyBoundary{Job: 15, Who: "N2", EpisodeID: "E2", EpisodeStart: 15, EpisodeAfter: 10,
				Awareness: []memory.KnownAwareness{tc.disclosed}}
			k := memory.Known{Names: w2b1PregnancyNames(), BodyBoundaries: []memory.KnownBodyBoundary{first, second}, Memories: []memory.KnownMemory{record}}
			if !w2b1Hidden(t, NewAwarenessBook(k), "N3", "M3") {
				t.Errorf("the second pregnancy's disclosure lifted the first episode")
			}
		})
	}
}

// M-14 / M-78: a view with its own boundary A and a basis fact with
// boundary B exposes both, with the basis muted or not, and its lanes agree.
func TestW2B1RecordProtectionBothParties(t *testing.T) {
	k := memory.Known{
		Names: w2b1PregnancyNames(),
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Job: 1, Memory: memory.Memory{Kind: "fact", About: "N1", Body: "미나는 이직을 준비한다."}},
			{ID: "M2", Turn: 2, Job: 2, Memory: memory.Memory{Kind: "view", Owner: "N2", About: "N1", Body: "소라는 미나가 떠날까 불안하다.", Basis: &memory.Basis{Ref: "M1"}}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1", Turn: 1, Kind: "hide_from", Knows: memory.Knows{Who: "N3"}},
			{Target: "M2", Turn: 2, Kind: "hide_from", Knows: memory.Knows{Who: "N4"}},
		},
	}
	book := NewAwarenessBook(k)
	for _, p := range []AwarenessPlacement{{}, {OmitBasis: true}, {AlongsideParent: true, OmitBasis: true}} {
		got := book.RecordProtection("M2", p)
		hidden := book.Hidden(got)
		if !slices.Contains(hidden, "N3") || !slices.Contains(hidden, "N4") || !got.Protected() {
			t.Errorf("placement %+v: %+v", p, got)
		}
		if !got.Retained || got.Inherited == got.SecretLane {
			t.Errorf("placement %+v lanes disagree: %+v", p, got)
		}
		aw := book.PersonKnowsRecord("N3", "M2", p)
		if aw.SecretLane != got.SecretLane {
			t.Errorf("placement %+v: delivery lane %t, protection lane %t", p, aw.SecretLane, got.SecretLane)
		}
	}
}

// M-41: conflicting date variables give no scene day, the same on the
// delivery clock (turnCalendar), the body's (body.DayOf) and the scene day
// the store reads for both (turnSceneDay).
func TestW2B1OneSceneClock(t *testing.T) {
	conflict := memory.DateText(map[string]string{"a": "2026/03/01", "b": "2026/04/01"})
	if _, ok := turnCalendar(conflict); ok {
		t.Errorf("delivery read a day from %q", conflict)
	}
	if d := body.DayOf(conflict); d.Known() {
		t.Errorf("body read %v from %q", d, conflict)
	}
	if d := turnSceneDay(conflict); d.Known() {
		t.Errorf("scene day %v from %q", d, conflict)
	}
	same := memory.DateText(map[string]string{"a": "2026/03/15", "b": "2026/03/15 09:00"})
	cal, ok := turnCalendar(same)
	d := turnSceneDay(same)
	if !ok || !d.Known() || d != body.DayOf(same) || d.Text() != cal.Format("2006/01/02") || d.Text() != "2026/03/15" {
		t.Errorf("one day: delivery %v %t, scene %v, body %v", cal, ok, d, body.DayOf(same))
	}
	if d := turnSceneDay("Day 12"); d != (body.Day{Axis: "day", N: 12}) {
		t.Errorf("Day N: %v", d)
	}
}

// M-15: in one job confirming both, "미나는 소라의 임신을 안다" (about 미나)
// is about 소라's pregnancy: its boundary never reaches 미나's own.
func TestW2B1ObserverIsNotThePregnantOne(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	t1 := p17Turn("chat:w2b1-observer", 1, "2026/03/01")
	_, it, _ := a24Save(t, db, t1, `{"entities":[{"id":"n1","name":"미나","type":"person"},{"id":"n2","name":"소라","type":"person"},{"id":"n3","name":"도윤","type":"person"}],`+
		`"memories":[{"id":"m1","kind":"fact","about":"n1","body":"미나는 소라의 임신을 알고 있다.","hide_from":["n3"],"q":"장면"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","q":"장면"},{"kind":"pregnancy_confirmed","who":"n2","visibility":"private","q":"장면"}]}`)
	_, ids := p17Names(it)
	states, err := db.BodyStates(t1.Session, []memory.ScopedTurn{{Source: t1, Confirmed: true}})
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, st := range states {
		if st.Pregnancy == nil {
			continue
		}
		switch st.Who {
		case ids["소라"]:
			found++
			if !slices.Contains(st.Pregnancy.HiddenFrom, ids["도윤"]) {
				t.Errorf("소라's pregnancy lost the boundary: %+v", st.Pregnancy)
			}
		case ids["미나"]:
			found++
			if slices.Contains(st.Pregnancy.HiddenFrom, ids["도윤"]) || slices.Contains(st.Pregnancy.KnownBy, ids["미나"]) {
				t.Errorf("미나's pregnancy took the observer's row: %+v", st.Pregnancy)
			}
		}
	}
	if found != 2 {
		t.Fatalf("pregnancies read: %d of %+v", found, states)
	}
}

// M-92: an automatic save from a stale read keeps a manual edit made meanwhile.
func TestW2B1SetBodyAutomaticPreservesManualEdits(t *testing.T) {
	db := testDB(t)
	const chat = "chat:w2b1-automatic"
	drawn := body.Intensity{Cramps: 1, PMS: 1, Nausea: 1, Discomfort: 1, Recovery: 1}
	pinned := body.Intensity{Cramps: 3, PMS: 2, Nausea: 3, Discomfort: 2, Recovery: 3}
	for _, tc := range []struct {
		who          string
		manual, want *body.Intensity
	}{
		{"N1", &pinned, &pinned},
		{"N2", nil, &drawn},
	} {
		if err := db.SetBodyPerson(chat, body.Person{Who: tc.who, Spec: body.DefaultSpec()}); err != nil {
			t.Fatal(err)
		}
		stale, err := db.BodyPerson(chat, tc.who)
		if err != nil {
			t.Fatal(err)
		}
		manual := stale
		manual.Spec.CycleDays = 32
		manual.Spec.GestationDays = 270
		manual.Spec.CanConceive = false
		manual.Traits = body.Traits{Fertility: "infertile", Tracking: "on", Pinned: []string{"cycle_days", "fertility"}}
		manual.Intensity = tc.manual
		if err := db.SetBodyPerson(chat, manual); err != nil {
			t.Fatal(err)
		}
		ref := body.DayOf("2026/03/01")
		if err := db.SetBodyAutomatic(chat, stale, ref, &drawn); err != nil {
			t.Fatal(err)
		}
		want := manual
		want.Ref, want.Intensity = ref, tc.want
		if got, err := db.BodyPerson(chat, tc.who); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: settings %+v, want %+v, err %v", tc.who, got, want, err)
		}
	}
}

// M-90: a stored body event outside the present story cannot lift suppression.
func TestW2B1FutureRecordDoesNotLiftFirstEncounter(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, event string }{
		{"future", `"when":"2026/04/01"`},
		{"flashback", `"when":"2026/02/01","scope":"flashback"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := "chat:w2b1-first-" + tc.name
			src := p17Turn(chat, 1, "2026/03/01")
			job, it, _ := a24Save(t, db, src, `{"entities":[{"id":"n1","name":"Ada","type":"person"}],`+
				`"body_events":[{"kind":"profile","who":"n1","sex":"female"},{"kind":"period_start","who":"n1","q":"장면",`+tc.event+`}]}`)
			_, ids := p17Names(it)
			var count int
			if err := db.sql.QueryRow(`SELECT COUNT(*) FROM body_events WHERE job_id=? AND kind='period_start'`, job.ID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("stored period event: count=%d, err=%v", count, err)
			}
			scope := []memory.ScopedTurn{{Source: src, Confirmed: true}}
			read := func() body.State {
				t.Helper()
				states, err := db.BodyStates(chat, scope)
				if err != nil {
					t.Fatal(err)
				}
				for _, st := range states {
					if st.Who == ids["Ada"] {
						return st
					}
				}
				t.Fatalf("Ada missing: %+v", states)
				return body.State{}
			}
			st := read()
			if !st.FirstEncounter || st.Cycle == nil || len(body.TendencyLines([]body.State{st}, func(id string) string { return id })) != 0 ||
				strings.Contains(strings.Join(body.Lines([]body.State{st}, func(id string) string { return id }), "\n"), "[calculated, private") {
				t.Fatalf("unreached event lifted suppression: %+v", st)
			}
			next := p17Turn(chat, 2, "2026/03/02")
			a24Save(t, db, next, `{"body_events":[{"kind":"period_start","who":"`+ids["Ada"]+`","q":"장면"}]}`)
			scope = append(scope, memory.ScopedTurn{Source: next, Confirmed: true})
			if st := read(); st.FirstEncounter {
				t.Fatalf("current observation failed to lift suppression: %+v", st)
			}
		})
	}
}

// M-11: even reused persisted episode IDs cannot connect separate pregnancies.
func TestW2B1DBReusedEpisodeIDIndependent(t *testing.T) {
	db := testDB(t)
	const chat = "chat:w2b1-reused-episode"
	var sources []memory.Source
	save := func(date, raw string) (Job, Items) {
		t.Helper()
		src := p17Turn(chat, len(sources)+1, date)
		sources = append(sources, src)
		j, it, _ := a24Save(t, db, src, raw)
		return j, it
	}
	j1, first := save("2026/03/01", `{"entities":[{"id":"n1","name":"Ada","type":"person"},{"id":"n2","name":"Bob","type":"person"}],`+
		`"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Ada is pregnant"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"n1","hide_from":{"who":"n2"}}]}`)
	_, ids := p17Names(first)
	who, viewer := ids["Ada"], ids["Bob"]
	save("2026/04/01", `{"body_events":[{"kind":"pregnancy_ended","who":"`+who+`","outcome":"loss"}]}`)
	j3, second := save("2026/08/01", `{"memories":[{"id":"m1","kind":"fact","about":"`+who+`","body":"Ada is pregnant again"}],`+
		`"body_events":[{"kind":"pregnancy_confirmed","who":"`+who+`","visibility":"public"}]}`)
	result, err := db.sql.Exec(`UPDATE body_events SET episode_id='reused' WHERE job_id IN (?,?) AND kind='pregnancy_confirmed'`, j1.ID, j3.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 2 {
		t.Fatalf("reused ID fixture: %d rows, err %v", n, err)
	}
	k, err := db.KnownFor(sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.BodyBoundaries) != 2 || k.BodyBoundaries[0].EpisodeID == "" || k.BodyBoundaries[1].EpisodeID == "" ||
		k.BodyBoundaries[0].EpisodeID == k.BodyBoundaries[1].EpisodeID || k.BodyBoundaries[0].EpisodeEnd != 2 || k.BodyBoundaries[1].EpisodeStart != 3 {
		t.Fatalf("episode identities: %+v", k.BodyBoundaries)
	}
	book := NewAwarenessBook(k)
	if !w2b1Hidden(t, book, viewer, first.Memories[0].ID) || w2b1Hidden(t, book, viewer, second.Memories[0].ID) {
		t.Fatal("the second pregnancy's disclosure failed to stay independent")
	}
}
