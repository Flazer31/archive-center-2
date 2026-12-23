package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
)

// 1.11 RP v3 S4-P6: the body screen's JSON names the people a pregnancy
// names by id, a man who is no card of the screen (the partner, a viewer)
// included; the id lists stay as they were.
func TestBodyPregnancyNamesResolved111(t *testing.T) {
	names := map[string]string{"N81": "서라희", "N84": "윤하", "N86": "백시안"}
	name := func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return id
	}
	p := &body.Pregnancy{Observed: true, Stage: "observed", Paternity: "candidates",
		Candidates: []string{"N86"}, KnownBy: []string{"N81", "N84", "N86"}, HiddenFrom: []string{"N84"}, Unaware: []string{"N81", "N99"}}
	got := pregnancyNames(p, name)
	if got == nil || !slices.Equal(got.KnownBy, []string{"서라희", "윤하", "백시안"}) || !slices.Equal(got.Candidates, []string{"백시안"}) ||
		!slices.Equal(got.HiddenFrom, []string{"윤하"}) || !slices.Equal(got.Unaware, []string{"서라희", "N99"}) {
		t.Fatalf("names: %+v", got)
	}
	out := bodyStateOut{Pregnancy: pregnancyOut(p, body.Day{}, name), PregnancyNames: got, Lines: []string{}}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	// the ids are kept for every client that reads them, every key of
	// body.Pregnancy as before; the names go beside them on state.pregnancy
	// (visible_to: who knows of it) and in pregnancy_names
	for _, want := range []string{`"Observed":true`, `"Stage":"observed"`, `"Paternity":"candidates"`,
		`"KnownBy":["N81","N84","N86"]`, `"Candidates":["N86"]`, `"HiddenFrom":["N84"]`, `"Unaware":["N81","N99"]`,
		`"visible_to":["서라희","윤하","백시안"]`, `"hidden_from_names":["윤하"]`, `"unaware_names":["서라희","N99"]`, `"candidate_names":["백시안"]`,
		`"pregnancy_names":{"known_by":["서라희","윤하","백시안"],"hidden_from":["윤하"],"unaware":["서라희","N99"],"candidates":["백시안"]}`} {
		if !strings.Contains(s, want) {
			t.Fatalf("JSON lacks %s: %s", want, s)
		}
	}
	// state.pregnancy carries exactly body.Pregnancy's keys plus the names and since_text
	var wire struct {
		State struct {
			Pregnancy map[string]json.RawMessage `json:"pregnancy"`
		} `json:"state"`
	}
	if err := json.Unmarshal([]byte(`{"state":`+s+`}`), &wire); err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal(p)
	var before map[string]json.RawMessage
	if err := json.Unmarshal(plain, &before); err != nil {
		t.Fatal(err)
	}
	for key, value := range before {
		if string(wire.State.Pregnancy[key]) != string(value) {
			t.Fatalf("key %s: %s, was %s", key, wire.State.Pregnancy[key], value)
		}
	}
	if len(wire.State.Pregnancy) != len(before)+5 {
		t.Fatalf("keys: %d, want %d + 5", len(wire.State.Pregnancy), len(before))
	}
	if string(wire.State.Pregnancy["since_text"]) != `""` {
		t.Fatalf("since_text: %s, want empty string", wire.State.Pregnancy["since_text"])
	}
	// a pregnancy naming nobody keeps no name keys
	if b, _ := json.Marshal(pregnancyOut(&body.Pregnancy{Observed: true}, body.Day{}, name)); strings.Contains(string(b), "visible_to") || !strings.Contains(string(b), `"Observed":true`) {
		t.Fatalf("a pregnancy naming nobody: %s", b)
	}
	if pregnancyOut(nil, body.Day{}, name) != nil {
		t.Fatal("a screen pregnancy for none")
	}
	// no pregnancy, or one naming nobody: no names object
	if pregnancyNames(nil, name) != nil || pregnancyNames(&body.Pregnancy{Observed: true}, name) != nil {
		t.Fatal("names for a pregnancy that names nobody")
	}
	b, _ = json.Marshal(bodyStateOut{Lines: []string{}})
	if strings.Contains(string(b), "pregnancy_names") {
		t.Fatalf("empty names on the wire: %s", b)
	}
}
