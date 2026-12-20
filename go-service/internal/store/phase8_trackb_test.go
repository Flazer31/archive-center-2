package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestPhase8TrackBPregnancyEpisode(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{
			{ID: "N1", Name: "소율", Type: "person"},
			{ID: "N2", Name: "시안", Type: "person"},
			{ID: "N3", Name: "다인", Type: "person"},
		},
		BodyBoundaries: []memory.KnownBodyBoundary{{Job: 12, Who: "N1", Awareness: []memory.KnownAwareness{
			{Kind: "hide_from", Turn: 12, Knows: memory.Knows{Who: "N2"}},
		}}},
	}
	add := func(id string, turn int, m memory.Memory) {
		k.Memories = append(k.Memories, memory.KnownMemory{ID: id, Job: int64(turn), Turn: turn, Memory: m})
	}
	add("M1", 12, memory.Memory{Kind: "event", Body: "소율이 화장실에서 임신 테스트기 두 개를 확인했고, 모두 선명한 두 줄이었다"})
	add("M2", 11, memory.Memory{Kind: "fact", About: "N1", Body: "가방 안에 임신 테스트기 두 개"})
	add("M3", 12, memory.Memory{Kind: "fact", About: "N3", Body: "다인의 임신 테스트기"})
	add("M4", 12, memory.Memory{Kind: "fact", About: "N1", Body: "소율은 할아버지의 유산을 상속받았다"})
	add("M5", 12, memory.Memory{Kind: "event", About: "N3", Body: "소율이 다인의 임신 테스트기를 확인했다"})
	add("M6", 6, memory.Memory{Kind: "fact", About: "N1", Body: "소율의 임신 검사"})
	add("M7", 12, memory.Memory{Kind: "event", Body: "소율의 임신 검사", SeenBy: memory.Who{"N2"}})
	add("M8", 11, memory.Memory{Kind: "event", Body: "소율의 임신 검사", Roles: &memory.Roles{Listener: []string{"N2"}}})
	add("M9", 12, memory.Memory{Kind: "fact", About: "N1", Body: "소율의 임신 검사"})
	k.Awareness = append(k.Awareness, memory.KnownAwareness{Target: "M9", Kind: "knows", Turn: 12, Knows: memory.Knows{Who: "N2"}})
	add("M10", 11, memory.Memory{Kind: "view", Owner: "N1", Body: "임신이 걱정된다"})
	add("M11", 12, memory.Memory{Kind: "event", Body: "소율이 테스트기 두 줄을 확인하고 다인에게 숨겨 달라고 했다"})
	add("M12", 12, memory.Memory{Kind: "fact", About: "N1", Body: "소율은 다인이 임신 사실을 알까 봐 테스트기를 숨겼다"})
	check := func(book *AwarenessBook, id string, hidden bool) {
		t.Helper()
		got := book.PersonKnowsRecord("N2", id, AwarenessPlacement{})
		if (got.Status == HiddenOrUnaware) != hidden || got.SecretLane != hidden {
			t.Fatalf("%s: hidden=%v, got %+v", id, hidden, got)
		}
	}
	book := NewAwarenessBook(k)
	for _, id := range []string{"M1", "M2", "M10", "M11", "M12"} {
		check(book, id, true)
		if !slices.ContainsFunc(book.RecordProvenance(id), func(p AwarenessProvenance) bool {
			return p.Target == "body:pregnancy:N1"
		}) {
			t.Fatalf("%s lacks pregnancy provenance", id)
		}
	}
	for _, id := range []string{"M3", "M4", "M5", "M6", "M7", "M8", "M9"} {
		check(book, id, false)
	}
	// An earlier disclosure ends the previous episode before a new concealment.
	k.BodyBoundaries = append(k.BodyBoundaries, memory.KnownBodyBoundary{Job: 11, Who: "N1",
		Awareness: []memory.KnownAwareness{{Kind: "public", Turn: 11}}})
	check(NewAwarenessBook(k), "M2", false)
	check(NewAwarenessBook(k), "M1", true)
	for _, disclosure := range []memory.KnownAwareness{
		{Kind: "knows", Turn: 20, Knows: memory.Knows{Who: "N2"}},
		{Kind: "public", Turn: 20},
	} {
		revealed := k
		revealed.BodyBoundaries = append(slices.Clone(k.BodyBoundaries), memory.KnownBodyBoundary{
			Job: 20, Who: "N1", Awareness: []memory.KnownAwareness{disclosure},
		})
		for _, id := range []string{"M1", "M2", "M10", "M11"} {
			check(NewAwarenessBook(revealed), id, false)
		}
	}
}

func TestPhase8PregnancySubjects(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{
			{ID: "N1", Name: "Ada", Type: "person"},
			{ID: "N2", Name: "준", Type: "person"},
			{ID: "N3", Name: "Cy", Type: "person"},
			{ID: "N4", Name: "소라", Type: "person"},
		},
		BodyBoundaries: []memory.KnownBodyBoundary{{Job: 12, Who: "N1", Awareness: []memory.KnownAwareness{
			{Kind: "hide_from", Turn: 12, Knows: memory.Knows{Who: "N2"}},
		}}},
	}
	for i, tc := range []struct {
		m      memory.Memory
		hidden bool
	}{
		{memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 알게 되면 떠날까 두렵다"}, true},
		{memory.Memory{Kind: "event", About: "N1", Body: "Her pregnancy test was positive"}, true},
		{memory.Memory{Kind: "event", Body: "Ada checked Cy's pregnancy test"}, false},
		{memory.Memory{Kind: "event", About: "N1", Body: "Ada checked Cy's pregnancy test"}, false},
		{memory.Memory{Kind: "view", Owner: "N1", About: "N1", Body: "Ada checked Cy's pregnancy test"}, false},
		{memory.Memory{Kind: "view", Owner: "N1", About: "N3", Body: "Cy is pregnant"}, false},
		{memory.Memory{Kind: "fact", About: "N1", Body: "Ada의 언니가 임신했다"}, false},
		{memory.Memory{Kind: "fact", About: "N1", Body: "Ada가 소라의 임신을 축하했다"}, false},
		{memory.Memory{Kind: "event", Body: "Ada가 소라의 임신을 축하했다"}, false},
		{memory.Memory{Kind: "event", Body: "The pregnancy test was positive", Roles: &memory.Roles{Actor: []string{"N1"}}}, true},
		{memory.Memory{Kind: "view", Owner: "N1", About: "N1", Body: "Ada fears 준 will learn about her pregnancy"}, true},
	} {
		id := fmt.Sprintf("M%d", i+1)
		m := memory.KnownMemory{ID: id, Job: 12, Turn: 12, Memory: tc.m}
		current := k
		current.Memories = []memory.KnownMemory{m}
		book := NewAwarenessBook(current)
		got := book.PersonKnowsRecord("N2", id, AwarenessPlacement{})
		if (got.Status == HiddenOrUnaware) != tc.hidden || got.SecretLane != tc.hidden {
			t.Errorf("%q: %+v, want hidden=%v", m.Body, got, tc.hidden)
		}
	}
	k.Names[1].Name = "Ben"
	names := awarenessNames(k)
	aware := map[string][]memory.KnownAwareness{}
	publicIDs := awarenessPublicIDs(k, aware, names)
	protect := secretObjectProtectionWithOrigins(k, aware, awarenessWhoKey(names, publicIDs), publicIDs)
	m := memory.KnownMemory{ID: "M20", Job: 12, Turn: 12, Memory: memory.Memory{
		Kind: "view", Owner: "N1", About: "N1", Body: "Ada fears Ben will learn about her pregnancy",
	}}
	var origins []string
	rows, secret := protect(&m, m.Job, nil, false, &origins)
	if !secret || len(rows) != 1 || !slices.Equal(origins, []string{"body:pregnancy:N1"}) {
		t.Fatalf("duplicate or missing pregnancy boundary: %+v, %v", rows, origins)
	}
}

func TestPhase8PregnancyKoreanSubjects(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{
			{ID: "N1", Name: "미나", Type: "person"},
			{ID: "N2", Name: "준", Type: "person"},
			{ID: "N3", Name: "소라", Type: "person"},
		},
		BodyBoundaries: []memory.KnownBodyBoundary{{Job: 12, Who: "N1", Awareness: []memory.KnownAwareness{
			{Kind: "hide_from", Turn: 12, Knows: memory.Knows{Who: "N2"}},
		}}},
	}
	for _, tc := range []struct {
		m      memory.Memory
		hidden bool
	}{
		{memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신 사실을 알게 되면 떠날까 두렵다"}, true},
		{memory.Memory{Kind: "fact", About: "N1", Body: "미나가 소라의 임신을 축하했다"}, false},
		{memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신했다"}, false},
		{memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신 중이다"}, false},
	} {
		k.Memories = []memory.KnownMemory{{ID: "M1", Job: 12, Turn: 12, Memory: tc.m}}
		got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M1", AwarenessPlacement{})
		if (got.Status == HiddenOrUnaware) != tc.hidden || got.SecretLane != tc.hidden {
			t.Errorf("%q: %+v, want hidden=%v", tc.m.Body, got, tc.hidden)
		}
	}
}

func TestPhase8PregnancyAttributionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		subject, viewer, third string
		m                      memory.Memory
		hidden                 bool
	}{
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신한 나를 떠날까 두렵다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신 중인 미나를 걱정한다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신했던 나를 떠났다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신 중이던 미나를 도왔다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신하고 있는 미나를 돌본다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신하게 된 미나를 위로했다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신했다는 사실을 알면 떠날까 두렵다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신 중이라는 걸 알면"}, true},
		{"Ada", "Ben", "Cy", memory.Memory{Kind: "fact", About: "N1", Body: "Ben's pregnant wife Ada"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "view", Owner: "N1", About: "N2", Body: "준이 임신 사실을 알게 되면 떠날까 두렵다"}, true},
		{"소율", "시안", "다인", memory.Memory{Kind: "fact", About: "N1", Body: "소율은 다인이 임신 사실을 알까 봐 테스트기를 숨겼다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "미나가 소라의 임신 사실을 확인했다"}, false},
		{"Ada", "Ben", "Cy", memory.Memory{Kind: "event", About: "N1", Body: "Ada checked Cy's pregnancy test"}, false},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신했다"}, false},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신 중이다"}, false},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신 중 주의사항을 미나에게 알려줬다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신 중 복용 가능한 약을 임신 8주인 미나에게 추천했다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신 중, 복용 가능한 약을 임신 8주인 미나에게 추천했다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신했다. 미나도 임신 8주다"}, true},
		{"미나", "준", "소라", memory.Memory{Kind: "fact", About: "N1", Body: "소라가 임신 중이다. 미나도 임신했다"}, true},
	} {
		k := memory.Known{
			Names: []memory.KnownName{
				{ID: "N1", Name: tc.subject, Type: "person"},
				{ID: "N2", Name: tc.viewer, Type: "person"},
				{ID: "N3", Name: tc.third, Type: "person"},
			},
			BodyBoundaries: []memory.KnownBodyBoundary{{Job: 12, Who: "N1", Awareness: []memory.KnownAwareness{
				{Kind: "hide_from", Turn: 12, Knows: memory.Knows{Who: "N2"}},
			}}},
			Memories: []memory.KnownMemory{{ID: "M1", Job: 12, Turn: 12, Memory: tc.m}},
		}
		names := map[string][]string{"N1": {tc.subject}, "N2": {tc.viewer}, "N3": {tc.third}}
		if got := pregnancyAttributedElsewhere(tc.m.Body, "N1", "N2", names); got == tc.hidden {
			t.Errorf("%q: attributedElsewhere=%v, want %v", tc.m.Body, got, !tc.hidden)
		}
		got := NewAwarenessBook(k).PersonKnowsRecord("N2", "M1", AwarenessPlacement{})
		if (got.Status == HiddenOrUnaware) != tc.hidden || got.SecretLane != tc.hidden {
			t.Errorf("%q: %+v, want hidden=%v", tc.m.Body, got, tc.hidden)
		}
	}
}

func TestPhase8TrackBPregnancyStoredEpisode(t *testing.T) {
	f := aeStart(t, "chat:p8b-body", 3)
	first, pre := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{
		"entities":[{"id":"n1","name":"소율"},{"id":"n2","name":"시안"},{"id":"n3","name":"다인"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","body":"가방 안에 임신 테스트기 두 개"}]
	}`)
	names := aeNames(pre)
	confirm, current := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[1]), fmt.Sprintf(`{
		"memories":[
			{"id":"m1","kind":"event","body":"소율이 임신 테스트기 두 개를 확인했다"},
			{"id":"m2","kind":"view","owner":%q,"body":"임신이 걱정된다"},
			{"id":"m3","kind":"fact","about":%q,"body":"다인의 임신 검사"},
			{"id":"m4","kind":"fact","about":%q,"body":"소율은 유산을 상속받았다"}
		],"body_events":[{"kind":"pregnancy_confirmed","who":%q,"visibility":"private","hide_from":[%q]}]
	}`, names["소율"], names["다인"], names["소율"], names["소율"], names["시안"]))
	ids := []string{pre.Memories[0].ID, current.Memories[0].ID, current.Memories[1].ID,
		current.Memories[2].ID, current.Memories[3].ID}
	check := func(jobs []int64, concealed bool) {
		t.Helper()
		k, err := f.db.KnownOf(jobs)
		if err != nil {
			t.Fatal(err)
		}
		book := NewAwarenessBook(k)
		for i, id := range ids {
			got := book.PersonKnowsRecord(names["시안"], id, AwarenessPlacement{})
			want := concealed && i < 3
			if (got.Status == HiddenOrUnaware) != want || got.SecretLane != want {
				t.Fatalf("%s: %+v, want hidden=%v", id, got, want)
			}
		}
	}
	check([]int64{first.ID, confirm.ID}, true)
	reveal, _ := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[2]), fmt.Sprintf(`{
		"body_events":[{"kind":"pregnancy_confirmed","who":%q,"visibility":"public"}]
	}`, names["소율"]))
	check([]int64{first.ID, confirm.ID, reveal.ID}, false)
}

func TestPhase8TrackBPregnancyReadWithoutViews(t *testing.T) {
	f := aeStart(t, "chat:p8b-body-read", 2)
	_, pre := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[0]), `{
		"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
		"memories":[{"id":"m1","kind":"fact","about":"n1","body":"Ada kept two pregnancy tests in her bag"}]
	}`)
	names := aeNames(pre)
	_, confirm := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[1]), fmt.Sprintf(`{
		"memories":[{"id":"m1","kind":"event","body":"Ada checked two positive pregnancy tests"}],
		"body_events":[{"kind":"pregnancy_confirmed","who":%q,"visibility":"private","hide_from":[%q]}]
	}`, names["Ada"], names["Ben"]))
	ids := []string{pre.Memories[0].ID, confirm.Memories[0].ID}
	k, err := f.db.CurrentKnown(f.s)
	if err != nil {
		t.Fatal(err)
	}
	if len(k.Memories) != 2 || slices.ContainsFunc(k.Memories, func(m memory.KnownMemory) bool {
		return m.Kind == "view" || isObligation(&m)
	}) {
		t.Fatalf("fixture must contain only pregnancy event and fact: %+v", k.Memories)
	}
	if len(k.BodyBoundaries) != 1 || k.BodyBoundaries[0].Who != names["Ada"] {
		t.Fatalf("pregnancy boundary missing from read: %+v", k.BodyBoundaries)
	}
	book := NewAwarenessBook(k)
	for _, id := range ids {
		got := book.PersonKnowsRecord(names["Ben"], id, AwarenessPlacement{})
		if got.Status != HiddenOrUnaware || !got.SecretLane {
			t.Fatalf("%s: pregnancy boundary lost: %+v", id, got)
		}
	}
	d, err := f.db.Deliver(memory.ScopeOf(f.s), DeliveryRequest{
		Input: "What happened with Ada's pregnancy tests?", Payload: []TextPrint{{Role: "user"}}, Chars: 2000, Secret: 4000,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if !slices.Contains(d.IDs, id) || !d.SecretIDs[id] {
			t.Fatalf("%s missing from secret delivery: %+v", id, d)
		}
	}
	if len(d.IDs) != 2 || d.PDFBlock != "" || d.RetainedBlock == "" {
		t.Fatalf("pregnancy records must be confined to retained delivery: %+v", d)
	}
	assertTransportLines(t, d)
}

func TestPhase8TrackBParaphrasedRemake(t *testing.T) {
	f := aeStart(t, "chat:p8b", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	const entities = `"entities":[{"id":"n1","name":"유건"},{"id":"n2","name":"시안"},{"id":"n3","name":"다인"}]`
	_, pre := detailSave(t, f.db, src, "{"+entities+`,"memories":[
		{"id":"m1","kind":"event","body":"유건의 할아버지를 만났다","q":"original event"},
		{"id":"m2","kind":"fact","about":"n1","at":"m1","body":"유건의 할아버지는 의사였다","q":"original fact","hide_from":["n2"]},
		{"id":"m3","kind":"fact","about":"n3","at":"m1","body":"다인은 그를 알았다","q":"original second fact","hide_from":["n2"]},
		{"id":"m4","kind":"event","body":"exact event","q":"exact","hide_from":["n2"]},
		{"id":"m5","kind":"event","body":"edited event","q":"edited","hide_from":["n2"]},
		{"id":"m6","kind":"event","body":"pinned event","q":"pinned","hide_from":["n2"]}
	]}`)
	people := aeNames(pre)
	viewer := people["시안"]
	remove := AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: viewer}
	for _, i := range []int{1, 3, 5} {
		if err := f.edit(pre.Memories[i].ID, remove); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.edit(pre.Memories[1].ID, AwarenessOp{Op: "add", Kind: "knows", PersonID: people["유건"]}); err != nil {
		t.Fatal(err)
	}
	edited := "user edited event"
	if _, err := f.db.EditMemoryAwareness(f.chat, pre.Memories[4].ID, &edited, nil, nil, []AwarenessOp{remove}, memory.WithPast(f.s)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SetMemoryHold(f.chat, pre.Memories[5].ID, HoldPin); err != nil {
		t.Fatal(err)
	}
	previous := pre.Memories
	for remake := 1; remake <= 2; remake++ {
		if err := f.db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		job, err := f.db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf("{"+entities+`,"memories":[
			{"id":"m1","kind":"event","body":"도유건의 할아버지를 만났다","q":"new event %d","hide_from":["n2"]},
			{"id":"m2","kind":"fact","about":"n1","at":"m1","body":"도유건의 할아버지는 의사였다","q":"new fact %d","hide_from":["n2"]},
			{"id":"m3","kind":"fact","about":"n3","at":"m1","body":"다인은 그 사람을 알았다","q":"new second fact %d","hide_from":["n2"]},
			{"id":"m4","kind":"event","body":"exact event","q":"exact","hide_from":["n2"]}
		]}`, remake, remake, remake)
		if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, raw)}); err != nil {
			t.Fatal(err)
		}
		now, err := f.db.ItemsOf([]int64{job.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(now.Memories) != 6 {
			t.Fatalf("remake %d: duplicate or missing records: %+v", remake, now.Memories)
		}
		for _, old := range previous {
			if old.ID == pre.Memories[3].ID || old.ID == pre.Memories[4].ID || old.ID == pre.Memories[5].ID {
				continue
			}
			if slices.ContainsFunc(now.Memories, func(m StoredMemory) bool { return m.ID == old.ID }) {
				t.Fatalf("remake %d carried stale memory %s", remake, old.ID)
			}
		}
		for _, m := range now.Memories {
			v := f.view(t, m.ID)
			_, hidden := aeHas(v, m.ID, "hide_from", viewer)
			wantHidden := strings.HasPrefix(m.Q, "new event") || strings.HasPrefix(m.Q, "new second fact")
			if hidden != wantHidden {
				t.Fatalf("remake %d: %s hide_from=%v, want %v", remake, m.ID, hidden, wantHidden)
			}
			if m.Kind == "fact" {
				grant, hasGrant := aeHas(v, m.ID, "knows", people["유건"])
				if hasGrant != (m.About == people["유건"]) || hasGrant && !grant.Manual {
					t.Fatalf("remake %d: incorrect added awareness: %+v", remake, v.Direct)
				}
				if m.About != people["유건"] {
					continue
				}
				var origin string
				if err := f.db.sql.QueryRow(`SELECT origin FROM memory_user_marks WHERE memory_id=?`, strings.TrimPrefix(m.ID, "M")).Scan(&origin); err != nil {
					t.Fatal(err)
				}
				if !slices.ContainsFunc(manualAwarenessOf(origin), func(op manualAwarenessOp) bool {
					return op.Op == "remove" && op.Kind == "hide_from" && op.Who == viewer
				}) {
					t.Fatalf("remake %d: removal not persisted for %s", remake, m.ID)
				}
			}
		}
		for i, id := range []string{pre.Memories[3].ID, pre.Memories[4].ID, pre.Memories[5].ID} {
			at := slices.IndexFunc(now.Memories, func(m StoredMemory) bool { return m.ID == id })
			if at < 0 || i == 1 && now.Memories[at].Body != edited {
				t.Fatalf("remake %d: existing anchor %s lost or changed", remake, id)
			}
		}
		var hold string
		if err := f.db.sql.QueryRow(`SELECT hold FROM memories WHERE id=?`, strings.TrimPrefix(pre.Memories[5].ID, "M")).Scan(&hold); err != nil || hold != HoldPin {
			t.Fatalf("pin lost: %q, %v", hold, err)
		}
		previous = now.Memories
	}
}

func TestPhase8TrackBReferencedAndDeleted(t *testing.T) {
	f := aeStart(t, "chat:p8b-refs", 2)
	src := memory.SourceOf(f.chat, f.turns[0])
	_, pre := detailSave(t, f.db, src, `{
		"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
		"memories":[
			{"id":"m1","kind":"event","body":"old anchor","q":"anchor"},
			{"id":"m2","kind":"fact","about":"n1","at":"m1","body":"old fact","q":"fact","hide_from":["n2"]},
			{"id":"m3","kind":"event","body":"deleted event","q":"deleted"}
		]
	}`)
	viewer := aeNames(pre)["Ben"]
	if err := f.edit(pre.Memories[1].ID, AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: viewer}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.DeleteMemory(f.chat, pre.Memories[2].ID); err != nil {
		t.Fatal(err)
	}
	detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[1]), fmt.Sprintf(`{
		"memories":[{"id":"m1","kind":"view","owner":%q,"about":%q,"body":"I remember that fact"}]
	}`, aeNames(pre)["Ada"], pre.Memories[1].ID))
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	job, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, `{
		"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","body":"paraphrased fact","q":"new fact","hide_from":["n2"]},
			{"id":"m2","kind":"event","body":"deleted event","q":"deleted"}
		]
	}`)}); err != nil {
		t.Fatal(err)
	}
	now, err := f.db.ItemsOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(now.Memories) != 3 || now.Memories[0].ID != pre.Memories[0].ID || now.Memories[1].ID != pre.Memories[1].ID {
		t.Fatalf("referenced record or its anchor lost, or deleted record restored: %+v", now.Memories)
	}
	if _, hidden := aeHas(f.view(t, pre.Memories[1].ID), pre.Memories[1].ID, "hide_from", viewer); hidden {
		t.Fatal("referenced record lost its manual removal")
	}
}

func TestPhase8TrackBParaphrasedMergedAwareness(t *testing.T) {
	f := aeStart(t, "chat:p8b-merge", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	const entities = `"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"},{"id":"n3","name":"Benjamin"},{"id":"n4","name":"Cy"}]`
	_, pre := detailSave(t, f.db, src, "{"+entities+`,"memories":[
		{"id":"m1","kind":"fact","about":"n1","body":"Ada kept the letter in her desk","hide_from":["n2"]}
	]}`)
	names := aeNames(pre)
	if err := f.edit(pre.Memories[0].ID,
		AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: names["Ben"]},
		AwarenessOp{Op: "add", Kind: "knows", PersonID: names["Cy"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.MergeNames(f.chat, names["Benjamin"], names["Ben"]); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	job, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, "{"+entities+`,"memories":[
		{"id":"m1","kind":"fact","about":"n1","body":"Ada kept the letter inside her desk","hide_from":["n2"]}
	]}`)}); err != nil {
		t.Fatal(err)
	}
	now, err := f.db.ItemsOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(now.Memories) != 1 || now.Memories[0].ID == pre.Memories[0].ID {
		t.Fatalf("unexpected active memories: %+v", now.Memories)
	}
	id := now.Memories[0].ID
	v := f.view(t, id)
	for _, who := range []string{names["Ben"], names["Benjamin"]} {
		if _, hidden := aeHas(v, id, "hide_from", who); hidden {
			t.Fatalf("merged viewer hidden again: %+v", v.Direct)
		}
	}
	if grant, ok := aeHas(v, id, "knows", names["Cy"]); !ok || !grant.Manual {
		t.Fatalf("manual grant lost: %+v", v.Direct)
	}
	var origin string
	if err := f.db.sql.QueryRow(`SELECT origin FROM memory_user_marks WHERE memory_id=?`, strings.TrimPrefix(id, "M")).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(manualAwarenessOf(origin), manualAwarenessOp{Op: "remove", Kind: "hide_from", Who: names["Benjamin"]}) {
		t.Fatalf("removal not persisted with canonical viewer: %s", origin)
	}
}

func TestPhase8ReplayIsolation(t *testing.T) {
	f := aeStart(t, "chat:p8-isolation", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	const entities = `"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"},{"id":"n3","name":"Cy"}]`
	_, old := detailSave(t, f.db, src, "{"+entities+`,"memories":[
		{"id":"m1","kind":"fact","about":"n1","body":"Ada kept a confidential letter in her desk","hide_from":["n2"]}
	]}`)
	ben := aeNames(old)["Ben"]
	if err := f.edit(old.Memories[0].ID, AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	job, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	raw := "{" + entities + `,"memories":[
		{"id":"m1","kind":"fact","about":"n1","body":"Ada kept a confidential letter inside her desk","hide_from":["n2"]},
		{"id":"m2","kind":"fact","about":"n3","body":"Cy kept a confidential letter in her desk","hide_from":["n2"]}
	]}`
	if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	now, err := f.db.ItemsOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(now.Memories) != 2 {
		t.Fatalf("unexpected records: %+v", now.Memories)
	}
	for _, m := range now.Memories {
		_, hidden := aeHas(f.view(t, m.ID), m.ID, "hide_from", ben)
		if m.ID == old.Memories[0].ID || hidden != (m.About == aeNames(old)["Cy"]) {
			t.Fatalf("misbound removal: %+v hidden=%v", m, hidden)
		}
	}
}

func TestPhase8ReplayMatching(t *testing.T) {
	if qualifiedSubjectMatch("현의진", "진") {
		t.Fatal("matched different names without a space boundary")
	}
	if qualifiedSubjectMatch("Ada, Ben", "Ben") {
		t.Fatal("matched a composite subject to a single person")
	}
	old := memory.Memory{Kind: "fact", About: "Ada", Owner: "Ben", Body: "Ada kept the confidential letter in her desk"}
	match := old
	match.Body = "Ada kept the confidential letter inside her desk"
	other := match
	other.About = "Cy"
	wrongOwner := match
	wrongOwner.Owner = "Cy"
	unrelated := old
	unrelated.Body = "The volcano erupted"
	candidates := []memory.Memory{other, wrongOwner, unrelated, match}
	all := func(int) bool { return true }
	if got := replayTarget(old, 1, candidates, all); got != 3 {
		t.Fatalf("expected unique target 3, got %d", got)
	}
	if got := replayTarget(old, 1, candidates, func(i int) bool { return i != 3 }); got != -1 {
		t.Fatalf("matched an ineligible candidate: %d", got)
	}
	if got := replayTarget(old, 1, append(candidates, match), all); got != -1 {
		t.Fatalf("matched an ambiguous candidate: %d", got)
	}
	short := memory.Memory{Kind: "fact", About: "외삼촌", Slot: "직업", Body: "의사"}
	similar := short
	similar.About = "로운의 외삼촌"
	if got := replayTarget(short, 1, []memory.Memory{similar}, all); got != 0 {
		t.Fatalf("short exact paraphrase failed: %d", got)
	}
	similar.Body = "교사"
	if got := replayTarget(short, 1, []memory.Memory{similar}, all); got != -1 {
		t.Fatalf("matched a different short body and coordinate: %d", got)
	}
	similar.About = short.About
	if got := replayTarget(short, 1, []memory.Memory{similar}, all); got != -1 {
		t.Fatalf("matched a different short body at identical coordinates: %d", got)
	}
	sibling := old
	sibling.Body = "Ada kept the stolen ring in her desk"
	regenerated := sibling
	regenerated.Body = "Ada kept the stolen ring inside her desk"
	if got := replayTarget(old, 1, []memory.Memory{regenerated}, all); got != 0 {
		t.Fatalf("fixture does not permit replay without sibling: %d", got)
	}
	for _, q := range []memory.Memory{sibling, old} {
		if got := replayTarget(old, 1, []memory.Memory{regenerated}, all, replayRecord{2, q, replayBody(q.Body)}); got != -1 {
			t.Fatalf("matched a candidate owned by an equally close or closer parent: %d", got)
		}
	}
	if got := replayTarget(old, 1, []memory.Memory{match}, all, replayRecord{2, sibling, replayBody(sibling.Body)}); got != 0 {
		t.Fatalf("a less similar sibling blocked the best match: %d", got)
	}
}

func TestPhase8ReplaySubjectBoundary(t *testing.T) {
	old := memory.Memory{Kind: "fact", About: "Ann", Owner: "Ada", Body: "A confidential letter was hidden"}
	other := old
	other.About = "JoAnn"
	for _, pair := range [][2]memory.Memory{{old, other}, {other, old}} {
		if got := replayTarget(pair[0], 1, []memory.Memory{pair[1]}, func(int) bool { return true }); got != -1 {
			t.Fatalf("matched different subjects %q and %q", pair[0].About, pair[1].About)
		}
	}
	for _, qualified := range []string{"로운의 외삼촌", "로운 외삼촌"} {
		if !qualifiedSubjectMatch(qualified, "외삼촌") || !qualifiedSubjectMatch("외삼촌", qualified) {
			t.Errorf("failed to match qualified subject %q", qualified)
		}
	}
	if qualifiedSubjectMatch("로운의외삼촌", "외삼촌") || qualifiedSubjectMatch("외삼촌", "로운의외삼촌") {
		t.Error("matched a qualified subject without a space boundary")
	}
}

func TestPhase8ReplayCompetingParentsScore(t *testing.T) {
	letter := memory.Memory{Kind: "fact", About: "Ada", Body: "Ada hid the confidential letter in her desk"}
	ring := memory.Memory{Kind: "fact", About: "Ada", Body: "Ada hid a stolen ring in her desk"}
	inside, drawer := ring, ring
	inside.Body = "Ada hid a stolen ring inside her desk"
	drawer.Body = "Ada hid a stolen ring in her drawer"
	candidates := []memory.Memory{inside, drawer}
	all := func(int) bool { return true }
	parents := []replayRecord{{1, letter, replayBody(letter.Body)}, {2, ring, replayBody(ring.Body)}}
	if got := replayTarget(letter, 1, candidates, all); got != 0 {
		t.Fatalf("fixture must permit hijacking without competing parents: %d", got)
	}
	if got := replayTarget(ring, 2, candidates, all); got != -1 {
		t.Fatalf("ring must have an ambiguous match: %d", got)
	}
	if got := replayTarget(letter, 1, candidates, all, parents...); got != -1 {
		t.Fatalf("letter hijacked a candidate owned by the ring: %d", got)
	}
	if got := replayTarget(ring, 2, candidates[:1], all, parents...); got != 0 {
		t.Fatalf("parent blocked its own unique match: %d", got)
	}
}

const p8ReplayEntities = `"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}]`
const p8ReplayOld = `{"id":"m1","kind":"event","body":"Ada hid a confidential letter in her desk","q":"old evidence","hide_from":["n2"]}`
const p8ReplayNew = `{"id":"m1","kind":"event","body":"Ada hid a confidential letter inside her desk","q":"new evidence","hide_from":["n2"]}`

func p8ReplayPreservesBoundary(t *testing.T, old, sibling, next string) {
	t.Helper()
	f := aeStart(t, "chat:p8-replay-boundary", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	records := old
	if sibling != "" {
		records += "," + sibling
	}
	_, pre := detailSave(t, f.db, src, "{"+p8ReplayEntities+`,"memories":[`+records+`]}`)
	ben := aeNames(pre)["Ben"]
	edited := pre.Memories[0]
	if err := f.edit(edited.ID, AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	job, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, "{"+p8ReplayEntities+`,"memories":[`+next+`]}`)}); err != nil {
		t.Fatal(err)
	}
	now, err := f.db.ItemsOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(now.Memories) != 2 {
		t.Fatalf("expected carried and regenerated records: %+v", now.Memories)
	}
	var regenerated memory.Memory
	if err := json.Unmarshal([]byte(next), &regenerated); err != nil {
		t.Fatal(err)
	}
	carried := false
	for _, m := range now.Memories {
		_, hidden := aeHas(f.view(t, m.ID), m.ID, "hide_from", ben)
		if m.ID == edited.ID {
			carried = true
			if m.Body != edited.Body || hidden {
				t.Fatalf("edited record changed: %+v hidden=%v", m, hidden)
			}
		} else if m.Body != regenerated.Body || !hidden {
			t.Fatalf("regenerated record changed or lost its boundary: %+v hidden=%v", m, hidden)
		}
	}
	if !carried {
		t.Fatal("edited record was not carried")
	}
}

const p8ReplayLetter = `{"id":"m1","kind":"fact","about":"n1","body":"Ada hid a confidential letter in her desk","hide_from":["n2"]}`
const p8ReplayRing = `{"id":"m2","kind":"fact","about":"n1","body":"Ada hid a stolen ring in her desk","hide_from":["n2"]}`

func TestPhase8ReplayNoHijackSiblingSecret(t *testing.T) {
	p8ReplayPreservesBoundary(t, p8ReplayLetter, p8ReplayRing, p8ReplayRing)
}

func TestPhase8ReplayNoHijackSiblingParaphrase(t *testing.T) {
	p8ReplayPreservesBoundary(t, p8ReplayLetter, p8ReplayRing, strings.ReplaceAll(p8ReplayRing, "in her desk", "inside her desk"))
}

func TestPhase8ReplayShortBodyNoMismatch(t *testing.T) {
	const old = `{"id":"m1","kind":"fact","about":"n1","slot":"직업","body":"의사","hide_from":["n2"]}`
	p8ReplayPreservesBoundary(t, old, "", strings.ReplaceAll(old, "의사", "교사"))
}

func p8ReplayCarry(t *testing.T, old, next string, effect, external bool, expected int) {
	t.Helper()
	f := aeStart(t, "chat:p8-carry", 2)
	src := memory.SourceOf(f.chat, f.turns[0])
	_, pre := detailSave(t, f.db, src, "{"+p8ReplayEntities+`,"memories":[`+old+`]}`)
	ben := aeNames(pre)["Ben"]
	for _, m := range pre.Memories {
		op := AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben}
		if effect {
			op = AwarenessOp{Op: "add", Target: m.ID + ".1", Kind: "unaware", PersonID: ben}
		}
		if err := f.edit(m.ID, op); err != nil {
			t.Fatal(err)
		}
	}
	if external {
		job, _ := detailSave(t, f.db, memory.SourceOf(f.chat, f.turns[1]), fmt.Sprintf(`{"body_events":[{"kind":"pregnancy_confirmed","who":%q,"knows":[{"who":%q,"ref":%q}]}]}`,
			aeNames(pre)["Ada"], ben, pre.Memories[0].ID))
		var raw string
		if err := f.db.sql.QueryRow("SELECT detail FROM body_events WHERE job_id=?", job.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var event memory.BodyEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil || len(event.Knows) != 1 || event.Knows[0].Ref != pre.Memories[0].ID {
			t.Fatalf("fixture body reference missing: %s, %v", raw, err)
		}
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	job, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, "{"+p8ReplayEntities+`,"memories":[`+next+`]}`)}); err != nil {
		t.Fatal(err)
	}
	now, err := f.db.ItemsOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(now.Memories) != expected {
		t.Fatalf("got %d records, want %d: %+v", len(now.Memories), expected, now.Memories)
	}
	for _, m := range pre.Memories {
		if !slices.ContainsFunc(now.Memories, func(n StoredMemory) bool { return n.ID == m.ID }) {
			t.Fatalf("failed to carry %s", m.ID)
		}
		view := f.view(t, m.ID)
		if effect {
			if row, ok := aeHas(view, m.ID+".1", "unaware", ben); !ok || !row.Manual {
				t.Fatalf("effect edit lost: %+v", view)
			}
		} else if _, hidden := aeHas(view, m.ID, "hide_from", ben); hidden {
			t.Fatalf("removal lost: %+v", view)
		}
	}
	for _, m := range now.Memories {
		if !slices.ContainsFunc(pre.Memories, func(n StoredMemory) bool { return n.ID == m.ID }) {
			if _, hidden := aeHas(f.view(t, m.ID), m.ID, "hide_from", ben); !hidden {
				t.Fatalf("unmatched new record lost boundary: %+v", m)
			}
		}
	}
}

func TestPhase8ReplayZeroTarget(t *testing.T) {
	p8ReplayCarry(t, p8ReplayOld, `{"id":"m1","kind":"event","body":"The volcano erupted","hide_from":["n2"]}`, false, false, 2)
}

func TestPhase8ReplayAmbiguous(t *testing.T) {
	p8ReplayCarry(t, p8ReplayOld, p8ReplayNew+","+strings.ReplaceAll(p8ReplayNew, `"m1"`, `"m2"`), false, false, 3)
}

func TestPhase8ReplayCollision(t *testing.T) {
	p8ReplayCarry(t, p8ReplayOld+","+strings.ReplaceAll(strings.ReplaceAll(p8ReplayOld, `"m1"`, `"m2"`), "old evidence", "other evidence"), p8ReplayNew, false, false, 3)
}

func TestPhase8ReplayNoHijackSubject(t *testing.T) {
	const old = `{"id":"m1","kind":"fact","about":"Ann","owner":"n1","body":"A confidential letter was hidden","hide_from":["n2"]}`
	p8ReplayCarry(t, old, strings.ReplaceAll(old, `"Ann"`, `"JoAnn"`), false, false, 2)
}

func TestPhase8ReplayCompetingPendingParents(t *testing.T) {
	letter := strings.ReplaceAll(p8ReplayLetter, "a confidential letter", "the confidential letter")
	inside := strings.ReplaceAll(p8ReplayRing, "in her desk", "inside her desk")
	drawer := strings.ReplaceAll(strings.ReplaceAll(p8ReplayRing, `"m2"`, `"m3"`), "in her desk", "in her drawer")
	p8ReplayCarry(t, letter+","+p8ReplayRing, inside+","+drawer, false, false, 4)
}

func TestPhase8ReplayEffect(t *testing.T) {
	old := strings.TrimSuffix(p8ReplayOld, "}") + `,"effects":[{"about":"n1","slot":"mood","value":"tense"}]}`
	p8ReplayCarry(t, old, p8ReplayNew, true, false, 2)
}

func TestPhase8ReplayBodyReference(t *testing.T) {
	p8ReplayCarry(t, p8ReplayOld, p8ReplayNew, false, true, 2)
}

func TestPhase8ReplayMissingRemoval(t *testing.T) {
	f := aeStart(t, "chat:p8-missing", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	_, old := detailSave(t, f.db, src, "{"+p8ReplayEntities+`,"memories":[`+p8ReplayOld+`]}`)
	ben := aeNames(old)["Ben"]
	if err := f.edit(old.Memories[0].ID, AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: ben}); err != nil {
		t.Fatal(err)
	}
	id := old.Memories[0].ID
	for i, next := range []string{strings.ReplaceAll(p8ReplayNew, `,"hide_from":["n2"]`, ""), strings.ReplaceAll(p8ReplayNew, "new evidence", "third evidence")} {
		if err := f.db.RemakeGeneration(src); err != nil {
			t.Fatal(err)
		}
		job, err := f.db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, "{"+p8ReplayEntities+`,"memories":[`+next+`]}`)}); err != nil {
			t.Fatal(err)
		}
		now, err := f.db.ItemsOf([]int64{job.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(now.Memories) != 1 || now.Memories[0].ID == id {
			t.Fatalf("remake %d: %+v", i, now.Memories)
		}
		id = now.Memories[0].ID
		if _, hidden := aeHas(f.view(t, id), id, "hide_from", ben); hidden {
			t.Fatalf("remake %d resurrected hide_from", i)
		}
		var origin string
		if err := f.db.sql.QueryRow("SELECT origin FROM memory_user_marks WHERE memory_id=?", strings.TrimPrefix(id, "M")).Scan(&origin); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(manualAwarenessOf(origin), manualAwarenessOp{Op: "remove", Kind: "hide_from", Who: ben}) {
			t.Fatalf("remake %d lost explicit removal: %s", i, origin)
		}
	}
}

func TestPhase8ReplayV3S5P2(t *testing.T) {
	f := aeStart(t, "chat:p8-v3s5p2", 1)
	src := memory.SourceOf(f.chat, f.turns[0])
	const entities = `"entities":[{"id":"n1","name":"로운"},{"id":"n2","name":"시안"}]`
	_, pre := detailSave(t, f.db, src, "{"+entities+`,"memories":[
		{"id":"m1","kind":"event","body":"로운은 ‘아무에게도 말하지 마’라고 부탁했다","hide_from":["n2"]},
		{"id":"m2","kind":"fact","about":"외삼촌","body":"외삼촌은 가족에게 비밀을 지켜 달라고 부탁했다","hide_from":["n2"]},
		{"id":"m3","kind":"fact","mode":"의무","about":"n1","body":"로운은 시안에게 그 비밀을 절대 알리지 않기로 했다","hide_from":["n2"]}
	]}`)
	viewer := aeNames(pre)["시안"]
	for _, m := range pre.Memories {
		if err := f.edit(m.ID, AwarenessOp{Op: "remove", Kind: "hide_from", PersonID: viewer}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	job, err := f.db.JobFor(src)
	if err != nil {
		t.Fatal(err)
	}
	raw := "{" + entities + `,"memories":[
		{"id":"m3","kind":"fact","mode":"의무","about":"n1","body":"로운은 시안에게 비밀을 절대로 알리지 않기로 했다","hide_from":["n2"]},
		{"id":"m1","kind":"event","body":"로운은 '아무에게도 말하지 마'라고 부탁했다","hide_from":["n2"]},
		{"id":"m2","kind":"fact","about":"로운의 외삼촌","body":"로운의 외삼촌은 가족에게 비밀을 지켜 달라고 부탁했다","hide_from":["n2"]}
	]}`
	if _, err := f.db.SaveGeneration(job, Generation{Output: parse(t, raw)}); err != nil {
		t.Fatal(err)
	}
	now, err := f.db.ItemsOf([]int64{job.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(now.Memories) != 3 {
		t.Fatalf("stale ghosts: %+v", now.Memories)
	}
	for _, m := range now.Memories {
		if slices.ContainsFunc(pre.Memories, func(n StoredMemory) bool { return n.ID == m.ID }) {
			t.Fatalf("stale ghost %s", m.ID)
		}
		if _, hidden := aeHas(f.view(t, m.ID), m.ID, "hide_from", viewer); hidden {
			t.Fatalf("resurrected hide_from on %s", m.ID)
		}
	}
}
