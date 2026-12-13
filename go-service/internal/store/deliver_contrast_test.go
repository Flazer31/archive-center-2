package store

import (
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestDeliverContrastKeepsSecretLane(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "event", Scene: "S1", Body: "비밀 회의가 열린다.", Awareness: memory.Awareness{HideFrom: memory.Who{"N1"}}},
		{Kind: "event", Scene: "S1", Body: "낡은 종이 울린다."},
		{Kind: "event", Scene: "S1", Body: "새로운 종이 울린다."},
	}
	db := fixtureDB(t, &contrastFixture{memories: mems,
		vectors: map[int64][]float32{1: {-1, 0}, 2: {-1, 0}, 3: {1, 0}}})
	scope, req := shownSubjectRequest()
	scores, err := db.sceneContrast(contrastKnown(3), req)
	if err != nil || len(scores) != 3 || scores["M1"] >= 0 || scores["M2"] >= 0 {
		t.Fatalf("fixture needs negative contrast in both lanes: %v, %v", scores, err)
	}
	// The oversized general candidate also puts the general lane under
	// budget pressure for comparison variants that trim only then.
	mems = append(mems, memory.Memory{Kind: "event", Scene: "S1", Body: strings.Repeat("커다란 종 ", 600)})
	db = fixtureDB(t, &contrastFixture{memories: mems,
		vectors: map[int64][]float32{1: {-1, 0}, 2: {-1, 0}, 3: {1, 0}}})
	got := bundleDelivery(t, db, scope, req)
	if !got.SecretIDs["M1"] || !slices.Contains(got.IDs, "M1") || got.SecretChars >= req.Secret {
		t.Fatalf("negative contrast discarded a selected secret: %v", got.Trace)
	}
	if slices.Contains(got.IDs, "M2") || !slices.ContainsFunc(got.Trace, func(r TraceRow) bool {
		return r.ID == "M2" && r.Result == "contrast_removed"
	}) {
		t.Fatalf("general contrast did not trim its negative candidate: %v", got.Trace)
	}
}
