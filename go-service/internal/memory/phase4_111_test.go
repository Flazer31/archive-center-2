package memory

import (
	"strings"
	"testing"
)

func phase4Who(w Who, id string) bool {
	for _, x := range w {
		if x == id {
			return true
		}
	}
	return false
}

// An event already recorded at another item (its provenance) keeps that "at";
// a boundary on it that says the secret still becomes a fact of its own with
// the awareness, and the event keeps the awareness as well (1.11).
func TestPhase4BoundaryOnEventWithProvenance(t *testing.T) {
	out, _ := Parse(`{"memories":[
	 {"id":"m1","kind":"event","at":"M10","body":"가람이 다온에게 밀서를 건넸다."}],
	 "boundaries":[{"on":"m1","what":"밀서는 북쪽 기사단의 명령서다.","whose":"N1","knows":["N2"],"unaware":["N7"],"hide_from":["N7"],"q":"밀서를"}]}`)
	got, notes := Fold(out, Known{})
	if len(notes) != 0 || len(got.Memories) != 2 {
		t.Fatalf("memories %d notes %v", len(got.Memories), notes)
	}
	ev, f := got.Memories[0], got.Memories[1]
	if ev.At != "M10" {
		t.Fatalf("event provenance overwritten: %+v", ev)
	}
	if !phase4Who(ev.Unaware, "N7") || !phase4Who(ev.HideFrom, "N7") || len(ev.Knows) != 0 {
		t.Fatalf("event not protected: %+v", ev)
	}
	if f.ID != "bd1" || f.Kind != "fact" || f.Mode != IdentityMode || f.About != "N1" || f.Body != "밀서는 북쪽 기사단의 명령서다." ||
		f.Q != "밀서를" || !phase4Who(f.Unaware, "N7") || !phase4Who(f.HideFrom, "N7") || len(f.Knows) != 1 || f.Knows[0].Who != "N2" {
		t.Fatalf("secret fact: %+v", f)
	}
}

// Two boundaries that say two secrets on one event keep both facts, each with
// its own audience; the second does not overwrite the first (1.11).
func TestPhase4TwoBoundariesOnOneEvent(t *testing.T) {
	out, _ := Parse(`{"memories":[
	 {"id":"m1","kind":"event","body":"가람이 상자를 마차에 실었다."}],
	 "boundaries":[
	  {"on":"m1","what":"상자에는 금괴가 들어 있다.","whose":"N1","unaware":["N5"],"hide_from":["N5"]},
	  {"on":"m1","what":"마차는 국경을 넘을 것이다.","whose":"N1","unaware":["N6"],"hide_from":["N6"]}]}`)
	got, notes := Fold(out, Known{})
	if len(notes) != 0 || len(got.Memories) != 3 {
		t.Fatalf("memories %d notes %v", len(got.Memories), notes)
	}
	ev, f1, f2 := got.Memories[0], got.Memories[1], got.Memories[2]
	if ev.At != "bd1" || f1.ID != "bd1" || f2.ID != "bd2" {
		t.Fatalf("event %+v first %+v second %+v", ev, f1, f2)
	}
	if f1.Body != "상자에는 금괴가 들어 있다." || !phase4Who(f1.Unaware, "N5") || !phase4Who(f1.HideFrom, "N5") ||
		phase4Who(f1.Unaware, "N6") || phase4Who(f1.HideFrom, "N6") {
		t.Fatalf("first secret: %+v", f1)
	}
	if f2.Body != "마차는 국경을 넘을 것이다." || f2.About != "N1" || !phase4Who(f2.Unaware, "N6") || !phase4Who(f2.HideFrom, "N6") ||
		phase4Who(f2.Unaware, "N5") || phase4Who(f2.HideFrom, "N5") {
		t.Fatalf("second secret: %+v", f2)
	}
	// the event is recorded at the first secret and keeps the second's awareness
	if !phase4Who(ev.Unaware, "N6") || !phase4Who(ev.HideFrom, "N6") {
		t.Fatalf("event not protected from the second audience: %+v", ev)
	}
}

// A partial (cover) explanation: the hidden truth is its own fact with the
// boundary; the public speech event and its effect keep no awareness (1.11).
func TestPhase4PartialConcealmentSplitFold(t *testing.T) {
	out, _ := Parse(`{"memories":[
	 {"id":"m1","kind":"event","body":"가람이 경비대에게 다리가 낡아서 막았다고 말했다.","roles":{"speaker":["N1"],"listener":["N2"]},
	  "effects":[{"about":"N9","slot":"지금","value":"통행 금지"}]},
	 {"id":"m2","kind":"fact","mode":"정체","about":"N9","body":"다리 밑에 밀수품이 숨겨져 있어 막았다."}],
	 "boundaries":[{"on":"m2","unaware":["N2"],"hide_from":["N2"]}]}`)
	got, notes := Fold(out, Known{})
	if len(notes) != 0 || len(got.Memories) != 2 {
		t.Fatalf("memories %d notes %v", len(got.Memories), notes)
	}
	ev, f := got.Memories[0], got.Memories[1]
	if ev.At != "" || len(ev.Unaware)+len(ev.HideFrom)+len(ev.Knows) != 0 {
		t.Fatalf("public event: %+v", ev)
	}
	if f.At != "" || !phase4Who(f.Unaware, "N2") || !phase4Who(f.HideFrom, "N2") {
		t.Fatalf("hidden truth: %+v", f)
	}
}

// The prompt says where ids go, how to split a cover explanation from the
// hidden truth, and that an agreed secret is hidden on both items (1.11).
func TestPhase4PromptRules(t *testing.T) {
	for _, want := range []string{
		`Inside "body" always write the actual names in the story's language, never an id.`,
		"Partial or cover explanation:",
		`do not set its "at" to the public speech event`,
		"on the secret fact itself AND on the obligation (의무)",
	} {
		if !strings.Contains(Instructions+StructureRules, want) {
			t.Fatalf("prompt lacks %q", want)
		}
	}
	if !strings.Contains(StructureRules, "mere absence do not establish a boundary") {
		t.Fatal("absence rule lost")
	}
}
