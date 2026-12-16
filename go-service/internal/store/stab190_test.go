package store

import (
	"encoding/json"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

// C5: a composite about splits on "," and "+", keeps its separators when
// mapped, and leaves a single or empty about exactly as written.
func TestStab190SplitMapAbout(t *testing.T) {
	for _, tc := range []struct {
		in    string
		parts []string
		up    string
	}{
		{"N2,N3", []string{"N2", "N3"}, "n2,n3"},
		{"N2+N3", []string{"N2", "N3"}, "n2+n3"},
		{" N2 , N3 ", []string{"N2", "N3"}, " n2 , n3 "},
		{"N2", []string{"N2"}, "n2"},
		{" N2 ", []string{" N2 "}, " n2 "},
		{"", nil, ""},
	} {
		if got := memory.SplitAbout(tc.in); !slices.Equal(got, tc.parts) {
			t.Errorf("SplitAbout(%q)=%q, want %q", tc.in, got, tc.parts)
		}
		lower := memory.MapAbout(tc.in, func(s string) string {
			b := []byte(s)
			for i, c := range b {
				if c == 'N' {
					b[i] = 'n'
				}
			}
			return string(b)
		})
		if lower != tc.up {
			t.Errorf("MapAbout(%q)=%q, want %q", tc.in, lower, tc.up)
		}
		if same := memory.MapAbout(tc.in, func(s string) string { return s }); same != tc.in {
			t.Errorf("identity MapAbout(%q)=%q", tc.in, same)
		}
	}
}

// C5: every subject of a composite about (memory or effect) is a name the
// memory refers to, and the document reads each one's name.
func TestStab190CompositeAboutRefsAndDoc(t *testing.T) {
	m := memory.Memory{Kind: "fact", About: "N2,N3", Body: "둘은 약혼했다",
		Effects: []memory.Effect{{About: "N4+N5", Slot: "mood", Value: "calm"}}}
	refs := memory.NameRefs(m)
	for _, id := range []string{"N2", "N3", "N4", "N5"} {
		if !slices.Contains(refs, id) {
			t.Errorf("NameRefs %q lacks %s", refs, id)
		}
	}
	if slices.Contains(refs, "N2,N3") || slices.Contains(refs, "N4+N5") {
		t.Errorf("NameRefs %q keeps a joined about", refs)
	}
	// search_refs indexes each subject of a composite about, never the joined text
	var about, effect []string
	for _, e := range memory.MemoryRefs(m) {
		switch e.Field {
		case "about":
			about = append(about, e.Value)
		case "effect":
			effect = append(effect, e.Value)
		}
	}
	if !slices.Equal(about, []string{"N2", "N3"}) || !slices.Equal(effect, []string{"N4", "N5"}) {
		t.Errorf("MemoryRefs about %q effect %q", about, effect)
	}
	names := map[string]string{"N2": "미나", "N3": "준", "N4": "세라", "N5": "토마"}
	doc := memory.DocText(memory.KnownMemory{Memory: m}, names)
	if want := "fact 미나,준 둘은 약혼했다 [세라,토마 mood -> calm]"; doc != want {
		t.Errorf("DocText=%q, want %q", doc, want)
	}
	// a single about and plain text with a comma read as before
	single := memory.Memory{Kind: "fact", About: "N2", Body: "x"}
	if got := memory.DocText(memory.KnownMemory{Memory: single}, names); got != "fact 미나 x" {
		t.Errorf("single DocText=%q", got)
	}
	text := memory.Memory{Kind: "fact", About: "the king, the queen", Body: "x"}
	if got := memory.DocText(memory.KnownMemory{Memory: text}, names); got != "fact the king, the queen x" {
		t.Errorf("plain-text DocText=%q", got)
	}
}

// C5 + N2: generation resolves each subject of a composite about (memory and
// effect) and the views a view is unlike.
func TestStab190ResolverCompositeAboutAndUnlike(t *testing.T) {
	r := resolver{ids: map[string]string{"n1": "N10", "n2": "N11", "m1": "M5"}, effects: map[string]int{}}
	m := r.memory(memory.Memory{Kind: "view", Owner: "n1", About: "n1,n2", Unlike: memory.Refs{"m1"},
		Effects: []memory.Effect{{About: "n1+n2"}}})
	if m.About != "N10,N11" || m.Effects[0].About != "N10+N11" || !slices.Equal(m.Unlike, memory.Refs{"M5"}) {
		t.Fatalf("resolved %+v", m)
	}
	if one := r.memory(memory.Memory{About: "n1"}); one.About != "N10" {
		t.Fatalf("single about %q", one.About)
	}
}

// C5: a composite about is one journal slot per subject; a single about keeps
// the "about" path existing journals use.
func TestStab190AboutReferenceSlots(t *testing.T) {
	paths := func(m memory.Memory) []string {
		var out []string
		memoryReferenceSlots(&m, func(path string, p *string) {
			if *p != "" {
				out = append(out, path+"="+*p)
			}
		})
		return out
	}
	got := paths(memory.Memory{About: "N10,N11", Effects: []memory.Effect{{About: "N12+N13"}}})
	want := []string{"about.0=N10", "about.1=N11", "effects.1.about.0=N12", "effects.1.about.1=N13"}
	if !slices.Equal(got, want) {
		t.Fatalf("composite slots %q, want %q", got, want)
	}
	if got := paths(memory.Memory{About: "N10", Effects: []memory.Effect{{About: "N12"}}}); !slices.Equal(got, []string{"about=N10", "effects.1.about=N12"}) {
		t.Fatalf("single slots %q", got)
	}
	// a slot rewritten in place changes only its own part
	m := memory.Memory{About: "N10, N11"}
	memoryReferenceSlots(&m, func(path string, p *string) {
		if path == "about.1" {
			*p = "N30"
		}
	})
	if m.About != "N10, N30" {
		t.Fatalf("rewritten about %q", m.About)
	}
	r := &resolver{ids: map[string]string{"N11": "N30"}}
	if !memoryHoldsAlias(&memory.Memory{About: "N10,N11"}, r) {
		t.Fatal("an alias inside a composite about was not found")
	}
}

// N3: a scan stores a non-human species it did not have, and refines a
// recorded profile only by what it lacks.
func TestStab190ScannedProfileSpecies(t *testing.T) {
	ev := func(sex, species, stage string) memory.BodyEvent {
		return memory.BodyEvent{Kind: "profile", Sex: sex, Species: species, Stage: stage}
	}
	for _, tc := range []struct {
		name            string
		existing, prior bodyProfile
		in              memory.BodyEvent
		ok              bool
		want            memory.BodyEvent
	}{
		{"same batch adds species", bodyProfile{}, bodyProfile{sex: "female"}, ev("female", "엘프", ""), true, ev("female", "엘프", "")},
		{"same batch repeats", bodyProfile{}, bodyProfile{sex: "female", species: "엘프"}, ev("female", "엘프", ""), false, ev("female", "엘프", "")},
		{"recorded lacks species", bodyProfile{sex: "female"}, bodyProfile{sex: "female"}, ev("female", "엘프", ""), true, ev("", "엘프", "")},
		{"recorded has species", bodyProfile{sex: "female", species: "인간"}, bodyProfile{sex: "female", species: "인간"}, ev("female", "엘프", ""), false, ev("", "", "")},
		{"recorded same sex", bodyProfile{sex: "female"}, bodyProfile{sex: "female"}, ev("female", "", ""), false, ev("female", "", "")},
		{"child refinement", bodyProfile{sex: "female"}, bodyProfile{sex: "female"}, ev("", "", "child"), true, ev("", "", "child")},
		{"recorded child", bodyProfile{stage: "child"}, bodyProfile{stage: "child"}, ev("female", "엘프", ""), false, ev("female", "엘프", "")},
		{"new sex", bodyProfile{}, bodyProfile{}, ev("female", "", ""), true, ev("female", "", "")},
		{"same batch keeps first species", bodyProfile{}, bodyProfile{sex: "female", species: "엘프"}, ev("female", "인간", ""), false, ev("female", "", "")},
		{"same batch child keeps first species", bodyProfile{}, bodyProfile{sex: "female", species: "엘프"}, ev("female", "인간", "child"), true, ev("female", "", "child")},
	} {
		got, ok := scannedProfileEvent(tc.existing, tc.prior, tc.in)
		same := got.Sex == tc.want.Sex && got.Species == tc.want.Species && got.Stage == tc.want.Stage
		if ok != tc.ok || (ok && !same) {
			t.Errorf("%s: got %+v %v, want %+v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// An Unlike-only dependency is indexed, so search_refs and remake keep it.
func TestStab190MemoryRefsUnlike(t *testing.T) {
	refs := memory.MemoryRefs(memory.Memory{Unlike: memory.Refs{"m1", "m2"}})
	var got []string
	for _, e := range refs {
		if e.Field == "unlike" {
			got = append(got, e.Value)
		}
	}
	if !slices.Equal(got, []string{"m1", "m2"}) {
		t.Fatalf("MemoryRefs unlike %+v", refs)
	}
}

// D1-2: the chats a past reads are its chats, sources and own sources.
func TestStab190PastChats(t *testing.T) {
	src, _ := json.Marshal(memory.Source{Session: "chat:S", Turn: 1})
	own, _ := json.Marshal(memory.Source{Session: "chat:O", Turn: 1})
	got := pastChats([]lifecycle.PastTurn{{From: "chat:F", Source: string(src), Own: string(own)}})
	if !slices.Equal(got, []string{"chat:F", "chat:S", "chat:O"}) {
		t.Fatalf("pastChats %q", got)
	}
}
