package memory

import (
	"strings"
	"testing"
)

// J400 M663: the critic left out "kind" on a 의무 fact. A missing kind is
// read from unambiguous fields; an explicitly invalid kind stays cleared.
func TestParseMissingKindRecovery(t *testing.T) {
	raw := `{"memories":[
		{"id":"m1","mode":"의무","about":"n1","body":"앞으로 몇 주는 무리하지 말고 산후 회복에 집중해야 함."},
		{"id":"m2","kind":"bogus","mode":"의무","about":"n1","body":"invalid kind"},
		{"id":"m3","slot":"지금/위치","about":"n1","body":"in the cellar"},
		{"id":"m4","owner":"n1","aspect":"belief","about":"n2","body":"thinks n2 lies"},
		{"id":"m5","mode":"의무","owner":"n1","aspect":"intent","body":"conflicting fields"},
		{"id":"m6","about":"n1","body":"no kind and no fields"},
		{"id":"m7","mode":"freeform","about":"n1","body":"unknown mode"},
		{"id":"m8","mode":"obligation","about":"n1","body":"english mode"},
		{"id":"m9","slot":"now/location","about":"n1","body":"english slot"},
		{"ref":"M1","q":"a re-mention","mode":"의무"}
	]}`
	out, notes := Parse(raw)
	want := []string{"fact", "", "fact", "view", "", "", "", "fact", "fact", ""}
	if len(out.Memories) != len(want) {
		t.Fatalf("memories = %+v, notes %v", out.Memories, notes)
	}
	for i, w := range want {
		if out.Memories[i].Kind != w {
			t.Errorf("memory %d kind = %q, want %q", i, out.Memories[i].Kind, w)
		}
	}
	if out.Memories[7].Mode != "의무" || out.Memories[8].Slot != PlaceStateSlot || out.Memories[6].Mode != "freeform" {
		t.Errorf("mode/slot labels: %+v %+v %+v", out.Memories[6], out.Memories[7], out.Memories[8])
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, `invalid kind "bogus" was cleared`) || !strings.Contains(joined, `missing kind was read as "fact"`) {
		t.Errorf("notes = %v", notes)
	}
}

func TestNormalizeMemoryModeAndSlot(t *testing.T) {
	for raw, want := range map[string]string{
		"identity": "정체", " State ": "상태", "trait": "성향", "speech": "말투", "habit": "습관", "relation": "관계",
		"boundary": "경계", "world rule": "세계 규칙", "obligation": "의무", "question/risk": "질문·위험",
		"shared goal": "공동 목표", "의무": "의무", "custom": "custom", "": "",
	} {
		if got := NormalizeMemoryMode(raw); got != want {
			t.Errorf("NormalizeMemoryMode(%q) = %q, want %q", raw, got, want)
		}
	}
	for raw, want := range map[string]string{
		"now/location": "지금/위치", "now/body": "지금/몸", "now/gear": "지금/차림·소지", "now": "지금",
		"location": "위치", "now/state": "지금/상태", "지금/위치": "지금/위치", "balance": "balance", "now/whatever": "now/whatever",
	} {
		if got := NormalizeMemorySlot(raw); got != want {
			t.Errorf("NormalizeMemorySlot(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestInferMemoryKindLeavesSetKinds(t *testing.T) {
	m := Memory{Kind: "event", Mode: "의무"}
	if InferMemoryKind(&m) || m.Kind != "event" {
		t.Fatalf("a set kind must not change: %+v", m)
	}
	if InferMemoryKind(nil) {
		t.Fatal("nil memory")
	}
}
