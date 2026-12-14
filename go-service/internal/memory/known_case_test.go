package memory

import "testing"

func TestKnownNameInTextCase(t *testing.T) {
	for _, c := range []struct {
		text, name string
		want       bool
	}{
		{"Academy gate", "Academy", true},
		{"we went to the academy.", "Academy", true},
		{"academy의 정문", "Academy", true},
		{"ACADEMY", "Academy", true},
		{"The Academy", "academy", true},
		{"academic year", "Academy", false},
		{"annual report", "Ann", false},
		{"a banner", "Ann", false},
		{"ann said hi", "Ann", true},
		{"(ann)", "Ann", true},
		{"Annual", "Ann", true}, // literal substring keeps matching as before
		{"unit r2d2x", "R2D2", false},
		{"unit r2d2.", "R2D2", true},
		{"9r2d2", "R2D2", false},
		{"서라희가 왔다", "서라희", true},
		{"서라희가 왔다", "서라", true}, // literal substring unchanged
		{"서라희가 왔다", "강도윤", false},
		{"東京へ", "東京", true},
		{"anything", "", false},
		{"", "Ann", false},
	} {
		if got := nameInText(c.text)(c.name); got != c.want {
			t.Errorf("nameInText(%q)(%q) = %v, want %v", c.text, c.name, got, c.want)
		}
	}
}

// End to end: a stored "Academy" is a starting point for "the academy
// opened", but a stored "Ann" is not one for "annual report".
func TestSelectKnownNameCase(t *testing.T) {
	k := Known{Names: []KnownName{{ID: "N1", Name: "Academy", Type: "place", Turn: 1}, {ID: "N2", Name: "Ann", Type: "person", Turn: 1}}}
	k.Memories = []KnownMemory{
		{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", About: "N1", Body: "gates are iron"}},
		{ID: "M2", Turn: 1, Memory: Memory{Kind: "fact", About: "N2", Body: "plays cello"}},
	}
	shown := func(sel Selection) map[string]bool {
		out := map[string]bool{}
		for _, n := range sel.Names {
			out[n.ID] = true
		}
		for _, m := range sel.Memories {
			out[m.ID] = true
		}
		return out
	}
	got := shown(Select(k, "the academy opened", nil))
	if !got["N1"] || !got["M1"] {
		t.Fatalf("Academy not selected for lowercase mention: %v", got)
	}
	if got["N2"] || got["M2"] {
		t.Fatalf("Ann selected without a mention: %v", got)
	}
	got = shown(Select(k, "the annual report", nil))
	if got["N2"] || got["M2"] {
		t.Fatalf("Ann selected inside annual: %v", got)
	}
}
