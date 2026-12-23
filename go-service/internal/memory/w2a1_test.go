package memory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// Wave 2A-1 counterexample (M-01, M-02, M-60): a partial knows written as
// one object, a hide_from written as one object, a temporary id written
// twice with a boundary and an awareness update on it, and an answer cut off
// inside a later memory's effects. The complete memories and elapsed_days
// are read, no object inside the cut item becomes a memory, both m1 memories
// keep the concealment and neither is given the open knows, and the partial
// knower round-trips without becoming full knowledge.
func TestW2A1ParseFoldCounterexample(t *testing.T) {
	head := `{"elapsed_days":3,"boundaries":[{"on":"m1","hide_from":["N3"],"knows":["N4"]}],"memories":[` +
		`{"id":"m1","kind":"fact","about":"N1","body":"편지는 숨겨져 있다","knows":{"who":"N2","via":"전언","extent":"부분","part":"봉투","from":"N5","ref":"M7"},"hide_from":{"who":"N6"}},` +
		`{"id":"m1","kind":"fact","about":"N1","body":"반지는 금고에 있다"},` +
		`{"ref":"m1","unaware":["N8"],"knows":["N9"]},` +
		`{"id":"m3","kind":"event","body":"잘린 사건","effects":[{"about":"N1","slot":"돈","value":"5"},{"id":"m9","kind":"fact","body":"안쪽 객체"},`
	for name, raw := range map[string]string{
		"cut outside a string": head,
		"cut inside a string":  head + `{"about":"N1","slot":"위`,
	} {
		t.Run(name, func(t *testing.T) {
			out, notes := Parse(raw)
			if out.ElapsedDays != 3 {
				t.Fatalf("elapsed_days %d, notes %v", out.ElapsedDays, notes)
			}
			if len(out.Memories) != 3 {
				t.Fatalf("memories %+v notes %v", out.Memories, notes)
			}
			for _, m := range out.Memories {
				if m.Body == "안쪽 객체" || m.ID == "m9" || m.ID == "m3" {
					t.Fatalf("an object inside the cut item was read as a memory: %+v (notes %v)", m, notes)
				}
			}
			if !strings.Contains(strings.Join(notes, " "), "memories: an incomplete item was dropped") {
				t.Fatalf("notes %v", notes)
			}
			want := KnowsList{{Who: "N2", Via: "전언", Extent: "부분", Part: "봉투", From: "N5", Ref: "M7"}}
			if !slices.Equal(out.Memories[0].Knows, want) || !slices.Equal(out.Memories[0].HideFrom, Who{"N6"}) {
				t.Fatalf("first m1 awareness %+v", out.Memories[0].Awareness)
			}
			if len(out.Boundaries) != 1 || len(out.Boundaries[0].Knows) != 1 || out.Boundaries[0].Knows[0].Who != "N4" {
				t.Fatalf("boundaries %+v", out.Boundaries)
			}

			folded, fnotes := Fold(out, Known{})
			var m1 []Memory
			for _, m := range folded.Memories {
				if m.Ref == "m1" {
					t.Fatalf("the ambiguous awareness update was kept as an unresolved item: %+v", m)
				}
				if m.ID == "m1" {
					m1 = append(m1, m)
				}
			}
			if len(m1) != 2 {
				t.Fatalf("both m1 memories must be kept: %+v", folded.Memories)
			}
			for _, m := range m1 {
				if !slices.Contains(m.HideFrom, "N3") || !slices.Contains(m.Unaware, "N8") {
					t.Fatalf("m1 %q lost the concealment: %+v", m.Body, m.Awareness)
				}
				for _, k := range m.Knows {
					if k.Who == "N4" || k.Who == "N9" {
						t.Fatalf("an open knows was copied onto ambiguous m1 %q: %+v", m.Body, m.Knows)
					}
				}
			}
			if !slices.Equal(m1[0].Knows, want) || !m1[0].Knows[0].Partial() {
				t.Fatalf("partial knower changed: %+v", m1[0].Knows)
			}
			if !strings.Contains(strings.Join(fnotes, " "), "ambiguous temporary id m1") {
				t.Fatalf("fold notes %v", fnotes)
			}
			// lossless through the stored detail
			b, _ := json.Marshal(m1[0])
			var back Memory
			if err := json.Unmarshal(b, &back); err != nil || !slices.Equal(back.Knows, want) || !back.Knows[0].Partial() {
				t.Fatalf("round trip %+v %v", back.Knows, err)
			}
		})
	}
}

// An item that lacks its closing brace is skipped and the complete item
// written after it is still read (as before M-60's tracking).
func TestW2A1MissingBraceStillReadsTheNextItem(t *testing.T) {
	out, notes := Parse(`{"elapsed_days":1,"memories":[{"id":"m1","kind":"fact","body":"가","basis":{"via":"x"},{"id":"m2","kind":"fact","body":"나"},{"id":"m3","kind":"event","body":"다","effects":[{"id":"m4","body":"안"}`)
	var bodies []string
	for _, m := range out.Memories {
		bodies = append(bodies, m.Body)
	}
	if !slices.Equal(bodies, []string{"나"}) || out.ElapsedDays != 1 {
		t.Fatalf("bodies %v days %d notes %v", bodies, out.ElapsedDays, notes)
	}
	j := strings.Join(notes, " ")
	if !strings.Contains(j, "memories: 1 item(s) with broken JSON were skipped") || !strings.Contains(j, "memories: an incomplete item was dropped") {
		t.Fatalf("notes %v", notes)
	}
}

// A boundary's knower keeps every detail it was written with (M-01): a
// partial knower read from a boundary was a bare name, i.e. full knowledge.
func TestW2A1BoundaryKnowsKeepsDetails(t *testing.T) {
	out, notes := Parse(`{"memories":[{"id":"m1","kind":"fact","about":"N1","body":"비밀"}],"boundaries":[{"on":"m1","q":"들었다","knows":[{"who":"N2","extent":"부분","part":"이름만"},"N3"]}]}`)
	folded, _ := Fold(out, Known{})
	got := folded.Memories[0].Knows
	want := KnowsList{{Who: "N2", Extent: "부분", Part: "이름만", Q: "들었다"}, {Who: "N3", Q: "들었다"}}
	if !slices.Equal(got, want) {
		t.Fatalf("knows %+v want %+v (notes %v)", got, want, notes)
	}
	if !got[0].Partial() || got[1].Partial() {
		t.Fatalf("partial flags %v %v", got[0].Partial(), got[1].Partial())
	}
}

func TestW2A1KnowsListShapes(t *testing.T) {
	for raw, want := range map[string]KnowsList{
		`"N1"`:                            {{Who: "N1"}},
		`{"who":"N1","part":"x"}`:         {{Who: "N1", Part: "x"}},
		`["N1",{"name":"N2","via":"추측"}]`: {{Who: "N1"}, {Who: "N2", Via: "추측"}},
		`null`:                            nil,
	} {
		var got KnowsList
		if err := json.Unmarshal([]byte(raw), &got); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: %+v %v", raw, got, err)
		}
	}
}

func TestW2A1PartialRule(t *testing.T) {
	for _, tc := range []struct {
		k    Knows
		want bool
	}{
		{Knows{Who: "N1"}, false},
		{Knows{Who: "N1", Via: "직접"}, false},
		{Knows{Who: "N1", Via: "추측"}, true},
		{Knows{Who: "N1", Extent: "부분"}, true},
		{Knows{Who: "N1", Part: "이름"}, true},
		{Knows{Who: "N1", Part: "이름", Extent: "전부"}, false},
		{Knows{Who: "N1", Extent: "Partial "}, true},
		{Knows{Who: "N1", Extent: "일부만"}, true},
		{Knows{Who: "N1", Extent: "partial knowledge"}, true},
		{Knows{Who: "N1", Extent: "완전"}, false},
	} {
		if got := tc.k.Partial(); got != tc.want {
			t.Errorf("%+v: partial %v, want %v", tc.k, got, tc.want)
		}
	}
}

// M-61: a joint subject's parts are renumbered with the split every reader
// uses ("+" as well as ",").
func TestW2A1RenumberMapsJointParts(t *testing.T) {
	out := Output{
		Entities: []Entity{{ID: "n1", Name: "가"}, {ID: "n2", Name: "나"}},
		Memories: []Memory{
			{ID: "m1", Kind: "fact", About: "n1+n2", Body: "함께", Effects: []Effect{{About: "n1 + n2", Slot: "돈", Value: "1"}}},
			{ID: "m2", Kind: "view", Owner: "n1", About: "m1.1", Basis: &Basis{From: "n1,n2", Ref: "m1"}},
		},
	}
	got := Renumber(out, 1)
	if got.Memories[0].About != "n1001+n1002" || got.Memories[0].Effects[0].About != "n1001 + n1002" {
		t.Fatalf("joint about: %q, effect %q", got.Memories[0].About, got.Memories[0].Effects[0].About)
	}
	if got.Memories[1].About != "m1001.1" || got.Memories[1].Basis.From != "n1001,n1002" || got.Memories[1].Basis.Ref != "m1001" {
		t.Fatalf("view: %+v basis %+v", got.Memories[1], got.Memories[1].Basis)
	}
}

// M-62: two different people whose types are written differently ("Person",
// "person") are still two people: one's state never replaces the other's by
// was. The same person's was still does.
func TestW2A1PersonTypeBlocksCrossPersonWas(t *testing.T) {
	known := func(about string) Known {
		return Known{
			Names: []KnownName{{ID: "N1", Name: "가", Type: "Person"}, {ID: "N2", Name: "나", Type: "person"}},
			Memories: []KnownMemory{
				{ID: "M1", Memory: Memory{ID: "M1", Kind: "fact", About: "N1", Slot: "직업", Body: "상인"}},
				{ID: "M2", Memory: Memory{ID: "M2", Kind: "fact", About: about, Slot: "직업", Body: "기사", Was: Refs{"M1"}}},
			},
		}
	}
	if Superseded(known("N2"))["M1"] {
		t.Fatal("another person's fact was replaced by was")
	}
	if !Superseded(known("N1"))["M1"] {
		t.Fatal("the same person's was must still replace")
	}
	for _, typ := range []string{"person", "Person", " PERSON ", "인물"} {
		if !PersonType(typ) {
			t.Errorf("%q is a person", typ)
		}
	}
	if PersonType("place") || PersonType("") {
		t.Error("place and empty are not person types")
	}
}

// M-63: a name this answer introduces as an alias of a stored person, with a
// new place written under it, replaces that person's old place.
func TestW2A1NewAliasReplacesLocation(t *testing.T) {
	k := Known{
		Names:    []KnownName{{ID: "N1", Name: "리나", Type: "person"}},
		Memories: []KnownMemory{{ID: "M1", Memory: Memory{ID: "M1", Kind: "fact", Mode: "상태", Slot: PlaceStateSlot, About: "N1", Body: "집에 있다"}}},
	}
	out := Output{
		Entities: []Entity{{ID: "n1", Name: "검은 망토", Type: "person", SameAs: "N1", How: "alias"}},
		Memories: []Memory{{ID: "m1", Kind: "fact", Mode: "상태", Slot: PlaceStateSlot, About: "n1", Body: "시장에 있다"}},
	}
	got, _ := Fold(out, k)
	if !slices.Contains(got.Memories[0].Was, "M1") {
		t.Fatalf("the alias's new place does not replace the old one: was %v", got.Memories[0].Was)
	}
	// without the alias relation the new name is someone else
	out.Entities[0].SameAs = ""
	if got, _ := Fold(out, k); slices.Contains(got.Memories[0].Was, "M1") {
		t.Fatalf("an unrelated new name replaced N1's place: %v", got.Memories[0].Was)
	}
}

// M-64: a joint effect's members are each found once: KNOWN shows the value
// for a member named in the turn, and search reads each member once.
func TestW2A1JointEffectMembers(t *testing.T) {
	if got := SplitAbout("N1+N2,N1"); !slices.Equal(got, []string{"N1", "N2"}) {
		t.Fatalf("split %v", got)
	}
	var effect []string
	for _, e := range MemoryRefs(Memory{Kind: "event", Effects: []Effect{{About: "N1+N1+N2", Slot: "돈", Value: "3"}}}) {
		if e.Field == "effect" {
			effect = append(effect, e.Value)
		}
	}
	if !slices.Equal(effect, []string{"N1", "N2"}) {
		t.Fatalf("search refs of a joint effect %v", effect)
	}
	k := Known{
		Names: []KnownName{{ID: "N1", Name: "리나", Type: "person"}, {ID: "N2", Name: "서진", Type: "person"}},
		Memories: []KnownMemory{{ID: "M1", Turn: 1, Memory: Memory{ID: "M1", Kind: "event", Body: "공동 거래",
			Effects: []Effect{{About: "N1+N2", Slot: "돈", Value: "30냥"}}}}},
	}
	sel := Select(k, "서진이 왔다", nil)
	if len(sel.Effects) != 1 || sel.Effects[0].About != "N1+N2" {
		t.Fatalf("joint value for a named member: %+v", sel.Effects)
	}
}
