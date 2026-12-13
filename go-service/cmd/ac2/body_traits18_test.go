package main

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/pipeline"
)

// 1.8 A3: POST /body/person keeps the traits it is given and, given none,
// the ones kept; GET /body shows them; the model start and intensity stay.
func TestBodyTraitsRoundTrip18(t *testing.T) {
	db := modelsDB(t)
	p := pipeline.New(db)
	h := bodyHandler(p, db)
	bodyCall(t, h, "POST", "/body/settings", `{"cycle_tracking_enabled":true,"automatic_pregnancy_enabled":true}`, 200)
	ids := mergeChat(t, p, db, "TR", "period_start")
	who := ids[0]
	get := func() bodyPerson {
		t.Helper()
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("GET", "/body?chat_id=TR", nil))
		var v struct {
			People []bodyPerson `json:"people"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || len(v.People) != 1 {
			t.Fatalf("GET body: %v %s", err, rec.Body.String())
		}
		return v.People[0]
	}
	first := get()
	kept, err := db.BodyPerson("chat:TR", who)
	if err != nil || first.Intensity == nil || !first.Traits.IsZero() {
		t.Fatalf("before: %+v %v", first, err)
	}
	tr := body.Traits{Fertility: "infertile", Feeding: "breastfeeding", Tracking: "on", Pinned: []string{"fertility", "viability"}}
	b, _ := json.Marshal(map[string]any{"chat_id": "TR", "who": who, "spec": first.Spec, "traits": tr})
	bodyCall(t, h, "POST", "/body/person", string(b), 200)
	after := get()
	if !reflect.DeepEqual(after.Traits, tr) || after.Intensity == nil || *after.Intensity != *first.Intensity {
		t.Fatalf("traits saved: %+v", after)
	}
	// a save without traits keeps them, the model start too
	b, _ = json.Marshal(map[string]any{"chat_id": "TR", "who": who, "spec": first.Spec})
	bodyCall(t, h, "POST", "/body/person", string(b), 200)
	again, _ := db.BodyPerson("chat:TR", who)
	if !reflect.DeepEqual(again.Traits, tr) || again.Ref != kept.Ref || *again.Intensity != *kept.Intensity {
		t.Fatalf("kept: %+v vs %+v", again, kept)
	}
	// the last pin alone: kept by a save without traits, cleared by
	// "traits":{"pinned":[]}
	spec, _ := json.Marshal(first.Spec)
	bodyCall(t, h, "POST", "/body/person", `{"chat_id":"TR","who":"`+who+`","spec":`+string(spec)+`,"traits":{"pinned":["fertility"]}}`, 200)
	bodyCall(t, h, "POST", "/body/person", `{"chat_id":"TR","who":"`+who+`","spec":`+string(spec)+`}`, 200)
	if pinned := get(); !reflect.DeepEqual(pinned.Traits, body.Traits{Pinned: []string{"fertility"}}) {
		t.Fatalf("pin kept: %+v", pinned.Traits)
	}
	bodyCall(t, h, "POST", "/body/person", `{"chat_id":"TR","who":"`+who+`","spec":`+string(spec)+`,"traits":{"pinned":[]}}`, 200)
	if cleared := get(); !cleared.Traits.IsZero() || cleared.Intensity == nil || *cleared.Intensity != *first.Intensity {
		t.Fatalf("last pin not cleared: %+v", cleared)
	}
	if again, _ := db.BodyPerson("chat:TR", who); !again.Traits.IsZero() || again.Ref != kept.Ref {
		t.Fatalf("cleared: %+v", again)
	}
	bad, _ := json.Marshal(map[string]any{"chat_id": "TR", "who": who, "spec": first.Spec, "traits": map[string]any{"tracking": "maybe"}})
	bodyCall(t, h, "POST", "/body/person", string(bad), 400)
}
