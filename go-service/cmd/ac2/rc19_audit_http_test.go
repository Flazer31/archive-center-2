package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestRC19ConcealedEffectSubjectHTTP(t *testing.T) {
	for _, subject := range []string{"m07.01", " m07.01 "} {
		t.Run(subject, func(t *testing.T) {
			h := hudFixture(t, "", 0)
			const chat = "rc19-effect"
			scope, rows := injectionSeed(t, h, chat)
			conn := rc2AuditSQL(t)
			if _, err := conn.Exec(`ALTER TABLE memories AUTO_INCREMENT=7`); err != nil {
				t.Fatal(err)
			}
			witness := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Off-turn Witness","type":"person"}]}`)
			prior := injectionSave(t, h.db, scope[1].Source, fmt.Sprintf(`{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Clerk","type":"person"}],
				"memories":[{"id":"m1","kind":"event","body":"A code was filed.","effects":[{"about":"n1+%s","slot":"code","value":"PRIVATE43"}]}]}`,
				witness["entities/0"]))
			if got := prior["memories/0"]; got != "M7" {
				t.Fatalf("predecessor is %s, want M7", got)
			}
			viewer, clerk := prior["entities/0"], prior["entities/1"]
			current := injectionSave(t, h.db, scope[2].Source, `{"memories":[{"id":"m1","kind":"event","body":"The code was updated.",
				"effects":[{"about":"M7.1","slot":"code","value":"PUBLIC44"},{"slot":"status","value":"reviewed"}]}]}`)
			id := current["memories/0"]
			if _, err := conn.Exec(`UPDATE memories SET detail=JSON_SET(detail,'$.effects[0].about',?) WHERE id=?`, subject, id[1:]); err != nil {
				t.Fatal(err)
			}
			for i, who := range []string{viewer, clerk} {
				target := fmt.Sprintf("%s.%d", id, i+1)
				if _, err := conn.Exec(`INSERT INTO awareness(session_key,job_id,target,kind,who,extent,part,q)
					SELECT ?,job_id,?,'knows',?,'partial','','' FROM memories WHERE id=?`, "chat:"+chat, target, who, id[1:]); err != nil {
					t.Fatal(err)
				}
			}
			for i := range rows[:2] {
				rows[i] = strings.TrimSuffix(rows[i], "}") + `,"disabled":true}`
			}
			if _, err := h.pipe.Process([]observe.Record{memEvent(2, "load", chat, rows...)}); err != nil {
				t.Fatal(err)
			}

			handler := rc2AuditHandler(h, h.st)
			detailPath := rc13DetailPath(chat, scope[2], id)
			var detail store.MemoryDetail
			rc10HTTPRead(t, handler, detailPath, &detail)
			if es := detail.Memory.Effects; len(es) != 2 || es[0].About != subject || es[0].Value != "PUBLIC44" {
				t.Fatalf("unrestricted detail needs the exact legacy subject and value: %+v", es)
			}
			graphPath := "/v2/memories/graph?chat_id=" + chat
			var graph struct{ Records []graphRecord }
			rc10HTTPRead(t, handler, graphPath, &graph)
			knowsPartly := func(who string) bool {
				return slices.ContainsFunc(graph.Records, func(r graphRecord) bool {
					return r.ID == id && slices.ContainsFunc(r.PartialAwareness, func(a memory.KnownAwareness) bool {
						return a.Who == who
					})
				})
			}
			if !knowsPartly(viewer) || !knowsPartly(clerk) {
				t.Fatalf("unrestricted graph needs both effect coordinates: %+v", graph.Records)
			}
			rc2AuditRole(t, h, chat, viewer)
			snapshot, err := h.db.ReadAwareness(t.Context(), "chat:"+chat)
			if err != nil {
				t.Fatal(err)
			}
			role := store.NewSpoilerRole(snapshot.Evaluator, []string{viewer})
			if !role.Allows("M7.1") || role.AllowsTargetMeta("M7.1") || !role.Allows(id+".1") {
				t.Fatal("fixture needs an accessible effect coordinate whose subject metadata is concealed")
			}
			i := slices.IndexFunc(snapshot.Known.Memories, func(m memory.KnownMemory) bool { return m.ID == id })
			if i < 0 {
				t.Fatalf("memory %s missing from snapshot", id)
			}
			detail = store.MemoryDetail{}
			rc10HTTPRead(t, handler, detailPath, &detail)
			for view, effects := range map[string][]memory.Effect{
				"list":           rc10ListedMemory(t, handler, chat, id).Effects,
				"detail":         detail.Memory.Effects,
				"VisibleEffects": role.VisibleEffects(snapshot.Known.Memories[i]),
			} {
				if len(effects) != 1 || effects[0].Value != "reviewed" {
					t.Errorf("%s should retain only the independent effect: %+v", view, effects)
				}
			}
			rc10HTTPRead(t, handler, graphPath, &graph)
			if knowsPartly(viewer) || !knowsPartly(clerk) {
				t.Errorf("graph should retain metadata only for the independent effect: %+v", graph.Records)
			}
		})
	}
}

func TestRC19ProtectedPropOwnerReferenceHTTP(t *testing.T) {
	for _, owner := range []string{"m07.01", " m07.01 "} {
		t.Run(owner, func(t *testing.T) {
			h := hudFixture(t, "", 0)
			const chat = "rc19-prop-owner"
			scope, _ := injectionSeed(t, h, chat)
			if _, err := rc2AuditSQL(t).Exec(`ALTER TABLE memories AUTO_INCREMENT=7`); err != nil {
				t.Fatal(err)
			}
			prior := injectionSave(t, h.db, scope[0].Source, `{"entities":[
				{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Hidden Owner","type":"person","hide_from":["n1"]}],
				"memories":[{"id":"m1","kind":"event","body":"An entry was filed.","effects":[{"about":"n2","slot":"code","value":"PRIVATE43"}]}]}`)
			if prior["memories/0"] != "M7" {
				t.Fatalf("owner's memory is %s, want M7", prior["memories/0"])
			}
			injectionSave(t, h.db, scope[1].Source, `{"memories":[{"id":"m1","kind":"fact","body":"A routine check."}]}`)
			viewer := prior["entities/0"]
			turnID := scope[1].OwnSource().Turn
			handler := rc2AuditHandler(h, h.st)
			turnPath := fmt.Sprintf("/v2/props/turn-rows?chat_id=%s&turn_id=%d&include_secret=1", chat, turnID)
			rc2AuditRole(t, h, chat, viewer)
			if rc13HTTPRole(t, h, chat, viewer).AllowsTargetMeta("M7.1") {
				t.Fatal("fixture needs a concealed owner coordinate")
			}
			prop := rc16ArchiveAssistant(t, h, chat, turnID, store.Prop{Title: "An archive", OwnerRef: owner})
			if prop.OwnerRef != owner || prop.Secret || prop.MemoryID != "" {
				t.Fatalf("fixture needs protection from the exact owner ref alone: %+v", prop)
			}
			// With the same role, removing the owner link makes the source readable.
			conn := rc2AuditSQL(t)
			if _, err := conn.Exec(`UPDATE prop_archives SET owner_ref='' WHERE id=?`, prop.ID); err != nil {
				t.Fatal(err)
			}
			assertRow := func(want bool) {
				t.Helper()
				var result struct{ Rows []store.PropTurnRow }
				rc10HTTPRead(t, handler, turnPath, &result)
				if got := slices.ContainsFunc(result.Rows, func(r store.PropTurnRow) bool {
					return r.RowRole == prop.Locator.RowRole && r.RowKey == prop.Locator.RowKey
				}); got != want {
					t.Errorf("archive source row visible=%t, want %t: %+v", got, want, result.Rows)
				}
			}
			const query = "&include_secret=1"
			rc17AssertPropList(t, handler, chat, query, prop.ID)
			rc2AuditGET(t, handler, rc17OpenPropPath(chat, prop.ID, query), 200)
			assertRow(true)
			if _, err := conn.Exec(`UPDATE prop_archives SET owner_ref=? WHERE id=?`, owner, prop.ID); err != nil {
				t.Fatal(err)
			}
			assertRow(false)
			rc2AuditGET(t, handler, rc17OpenPropPath(chat, prop.ID, query), 403)
			rc17AssertPropList(t, handler, chat, query)
		})
	}
}
