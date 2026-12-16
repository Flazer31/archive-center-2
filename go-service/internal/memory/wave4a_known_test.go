package memory

import (
	"reflect"
	"testing"
)

func TestWave4AMemoizedNames(t *testing.T) {
	words := []string{"", "Ann", "Anna", "Joanna", "안", "안나", "unrelated", "Anna", "unrelated"}
	for _, names := range [][]string{{}, {""}, {"", "Anna", "안나"}, {"", "Joanna"}} {
		match := memoizedNames(names)
		for _, word := range words {
			if got, want := match(word), isName(word, names); got != want {
				t.Fatalf("word %q, names %v: got %v, want %v", word, names, got, want)
			}
		}
	}
}

func TestWave4AKnownProjection(t *testing.T) {
	k := Known{Memories: []KnownMemory{
		{ID: "M1", Turn: 1, Memory: Memory{Kind: "fact", Slot: "appearance", Body: "old jacket"}},
		{ID: "M2", Turn: 2, Memory: Memory{Kind: "fact", Slot: "sleeves", Was: []string{"M1"}}},
		{ID: "M3", Turn: 4, Memory: Memory{Kind: "fact", Slot: "collar", Was: []string{"M1"}}},
		{ID: "M4", Turn: 2, Memory: Memory{Kind: "fact", Mode: "의무", Body: "bring a compass"}},
		{ID: "M5", Turn: 4, Memory: Memory{Kind: "event", Effects: []Effect{{About: "M4", Status: "fulfilled"}}}},
		{ID: "M6", Turn: 3, Memory: Memory{Kind: "event", Effects: []Effect{{About: "M4", Status: "active"}}}},
	}}
	status := StatusEffects(k)
	p := ProjectKnown(k, status)
	if got := status["M4"]; got.Status != "fulfilled" || got.Ref != "M5.1" {
		t.Fatalf("latest status: %+v", got)
	}
	if !reflect.DeepEqual(p.Superseded, Superseded(k)) ||
		!reflect.DeepEqual(p.PartlyChanged, PartlyChanged(k)) ||
		!reflect.DeepEqual(p.CurrentFacts, CurrentFacts(k)) {
		t.Fatalf("projected state differs: %+v", p)
	}
	if !reflect.DeepEqual(p.PartlyChanged["M1"], []string{"sleeves", "collar"}) {
		t.Fatalf("changed slots: %v", p.PartlyChanged)
	}
	for _, m := range p.CurrentFacts {
		if m.ID == "M4" {
			t.Fatal("fulfilled obligation is still current")
		}
	}
}
