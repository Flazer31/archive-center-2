package main

import (
	"fmt"
	"testing"
)

// 1.10: GET /memory/detail shows awareness_edit; POST /memory/edit takes
// awareness_ops (old body/imp/patch calls unchanged); an inherited boundary
// is refused with its origin.
func TestMemoryAwarenessHTTP(t *testing.T) {
	db, pipe, srcs := u3Fixture(t)
	j := u3Save(t, db, srcs[0], `{"entities":[{"id":"n1","name":"Ada"},{"id":"n2","name":"Ben"}],"memories":[{"id":"m1","kind":"event","body":"Ada hid the letter","q":"letter","hide_from":["n2"]}]}`)
	ids, _ := db.ItemIDs(j.ID)
	a, ada, ben := ids["memories/0"], ids["entities/0"], ids["entities/1"]
	j2 := u3Save(t, db, srcs[1], fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":"Ada burned what she hid","q":"burned","was":[%q]}]}`, a))
	ids2, _ := db.ItemIDs(j2.ID)
	b := ids2["memories/0"]
	h := memoriesHandler(pipe, db, nil, nil)
	detail := func(id string, turn int) map[string]any {
		t.Helper()
		v := callMem(t, h, "GET", fmt.Sprintf("/memory/detail?chat_id=U3&turn_id=%d&id=%s", turn, id), "")
		if v.Code != 200 {
			t.Fatal(v.Raw)
		}
		aw, ok := v.V["awareness_edit"].(map[string]any)
		if !ok || v.V["memory"] == nil {
			t.Fatalf("detail: %s", v.Raw)
		}
		return aw
	}
	has := func(list any, want map[string]any) bool {
		for _, x := range list.([]any) {
			m, ok := x.(map[string]any), true
			for k, v := range want {
				ok = ok && m[k] == v
			}
			if ok {
				return true
			}
		}
		return false
	}
	aw := detail(a, srcs[0].Turn)
	if aw["editable"] != true || !has(aw["direct"], map[string]any{"target": a, "kind": "hide_from", "person_id": ben, "name": "Ben"}) ||
		!has(aw["known_people"], map[string]any{"id": ada, "name": "Ada"}) {
		t.Fatalf("awareness_edit of %s: %v", a, aw)
	}
	edit := func(id, ops string) memAnswer {
		return callMem(t, h, "POST", "/memory/edit", fmt.Sprintf(`{"chat_id":"U3","id":%q,"awareness_ops":%s}`, id, ops))
	}
	if r := edit(a, fmt.Sprintf(`[{"op":"add","kind":"knows","person_id":%q}]`, ada)); r.Code != 200 {
		t.Fatal(r.Raw)
	}
	if aw = detail(a, srcs[0].Turn); !has(aw["direct"], map[string]any{"target": a, "kind": "knows", "person_id": ada, "manual": true}) {
		t.Fatalf("manual add: %v", aw)
	}
	aw = detail(b, srcs[1].Turn)
	if !has(aw["inherited"], map[string]any{"person_id": ben, "origin_id": a}) {
		t.Fatalf("inherited of %s: %v", b, aw)
	}
	r := edit(b, fmt.Sprintf(`[{"op":"remove","kind":"hide_from","person_id":%q}]`, ben))
	if r.Code != 400 || r.V["code"] != "inherited_awareness_read_only" || r.V["origin_id"] != a {
		t.Fatalf("inherited removal: %d %s", r.Code, r.Raw)
	}
	if r = edit(a, `[{"op":"add","kind":"knows","person_id":"N999999"}]`); r.Code != 400 || r.V["code"] != "bad_awareness_op" {
		t.Fatalf("unknown person: %d %s", r.Code, r.Raw)
	}
	// old calls are unchanged
	if r = callMem(t, h, "POST", "/memory/edit", fmt.Sprintf(`{"chat_id":"U3","id":%q,"imp":4}`, a)); r.Code != 200 {
		t.Fatal(r.Raw)
	}
}
