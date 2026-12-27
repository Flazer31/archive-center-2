package store

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// Scene contrast keeps the secret event and its completing fact protected.
func TestContrastKeepsSecretEventAndCompletingFactProtected(t *testing.T) {
	mems := []memory.Memory{
		// M1: the secret event of the open scene, against the scene
		{Kind: "event", Scene: "S1", Body: "몰래 장부를 옮겼다", Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}},
		// M2: a completion whose subject is the protected event itself.
		{Kind: "fact", Scene: "S2", About: "M1", Mode: "상태", At: "M1", Body: "장부는 창고 밑에 있다"},
	}
	f := &contrastFixture{memories: mems, vectors: map[int64][]float32{1: {0, 1}, 2: {1, 0}}}
	db := fixtureDB(t, f)
	req := syntheticRequest()
	baseReq := req
	baseReq.Query = nil
	base, err := db.Deliver(syntheticScope(), baseReq)
	if err != nil {
		t.Fatal(err)
	}
	// without contrast both are delivered: the event carries the protection
	if !has(base.IDs, "M1") || !has(base.IDs, "M2") || !base.SecretIDs["M1"] {
		t.Fatalf("baseline does not deliver the secret event with its fact: %+v", base)
	}
	got, err := db.Deliver(syntheticScope(), req)
	if err != nil {
		t.Fatal(err)
	}
	completed := false
	for _, tr := range got.Trace {
		if tr.ID == "M1" && tr.Result == "contrast_removed" {
			t.Fatalf("contrast removed the secret event: %+v", got)
		}
		completed = completed || tr.ID == "M2" && tr.Parent == "M1" && tr.Result == "taken"
	}
	if !completed {
		t.Fatalf("M2 did not complete M1: %+v", got.Trace)
	}
	// the fact attached to the event is not a candidate of its own (M-143)
	if got.Candidates != 1 {
		t.Fatalf("candidates %d, want the event alone: %+v", got.Candidates, got.Trace)
	}
	for _, id := range []string{"M1", "M2"} {
		if !got.SecretIDs[id] || !strings.Contains(completionLineOf(got, id), "hide from: 대상") {
			t.Fatalf("%s lost its protection: %+v", id, got)
		}
	}
	for _, m := range mems {
		if strings.Contains(got.PDFBlock, m.Body) || !strings.Contains(got.RetainedBlock, m.Body) {
			t.Fatalf("lanes: general %q secret %q", got.PDFBlock, got.RetainedBlock)
		}
	}
}

func completionLineOf(d Delivery, id string) string {
	for i, x := range d.IDs {
		if x == id {
			return d.Lines[i]
		}
	}
	return ""
}

// Audit 2026-11-10 (source trace only before 1.1): the text of a record
// recorded at a secret event keeps the event's protection wherever it is
// shown away from the event's line: quoted as a pinned view's basis, and on
// its own line, and along a record recorded at such a record. The secret
// event is muted. A record at an open event stays in the general lane.
func TestSecretEventFactKeepsProtectionWhenPinnedOrQuoted(t *testing.T) {
	secretText := "장부는 창고 밑에 있다"
	deliver := func(mems []memory.Memory, vectors map[int64][]float32, holds map[int64]string) Delivery {
		t.Helper()
		f := &contrastFixture{memories: mems, vectors: vectors, holds: holds}
		got, err := fixtureDB(t, f).Deliver(syntheticScope(), syntheticRequest())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	check := func(name string, mems []memory.Memory, vectors map[int64][]float32, holds map[int64]string, shown string) {
		t.Helper()
		got := deliver(mems, vectors, holds)
		if has(got.IDs, "M1") || !has(got.IDs, shown) {
			t.Fatalf("%s: want the event left out and %s delivered: %+v", name, shown, got)
		}
		if line := completionLineOf(got, shown); !got.SecretIDs[shown] || !strings.Contains(line, "hide from: 대상") {
			t.Fatalf("%s: %s, which shows the secret event's record, lacks its protection: secret %v line %q", name, shown, got.SecretIDs, line)
		}
		if strings.Contains(got.PDFBlock, secretText) || !strings.Contains(got.RetainedBlock, secretText) {
			t.Fatalf("%s: lanes: general %q secret %q", name, got.PDFBlock, got.RetainedBlock)
		}
	}
	event := memory.Memory{Kind: "event", Scene: "S1", Body: "몰래 장부를 옮겼다", Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}}
	fact := memory.Memory{Kind: "fact", Scene: "S2", About: "N2", Mode: "상태", At: "M1", Body: secretText}
	view := memory.Memory{Kind: "view", Scene: "S3", Owner: "N3", Body: "그는 장부가 안전하다고 믿는다", Basis: &memory.Basis{Via: "경험", Ref: "M2"}}
	two := map[int64][]float32{1: {0, 1}, 2: {1, 0}}
	three := map[int64][]float32{1: {0, 1}, 2: {1, 0}, 3: {1, 0}}
	// a pinned view of another scene quotes the fact
	check("pinned view", []memory.Memory{event, fact, view}, three, map[int64]string{1: HoldMute, 3: HoldPin}, "M3")
	// the fact itself is pinned
	check("pinned fact", []memory.Memory{event, fact}, two, map[int64]string{1: HoldMute, 2: HoldPin}, "M2")
	// a fact selected on its own inherits the same protection
	selectedFact := fact
	selectedFact.About = "N1"
	check("selected fact", []memory.Memory{event, selectedFact}, two, map[int64]string{1: HoldMute}, "M2")
	// a record recorded at the fact, pinned: the protection goes along
	deeper := memory.Memory{Kind: "fact", Scene: "S3", About: "N3", Mode: "상태", At: "M2", Body: "창고 열쇠는 " + secretText}
	check("record at the fact", []memory.Memory{event, fact, deeper}, map[int64][]float32{1: {0, 1}, 2: {0, 1}, 3: {1, 0}}, map[int64]string{1: HoldMute, 3: HoldPin}, "M3")
	// an event that is no secret: the pinned fact stays in the general lane
	open := event
	open.Awareness = memory.Awareness{}
	got := deliver([]memory.Memory{open, fact}, two, map[int64]string{2: HoldPin})
	if !has(got.IDs, "M2") || got.SecretIDs["M2"] || !strings.Contains(got.PDFBlock, secretText) {
		t.Fatalf("a fact at an event that is no secret moved to the secret lane: %+v", got)
	}
}
