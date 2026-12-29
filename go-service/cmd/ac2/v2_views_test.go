package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/packageupdate"
	"archivecenter2/goservice/internal/pipeline"
	"archivecenter2/goservice/internal/store"
	"archivecenter2/goservice/internal/updateapi"
)

func TestV2RecoveryBoundaries(t *testing.T) {
	day := func(n int) body.Day { return body.Day{Axis: "day", N: n} }
	for _, c := range []struct {
		outcome      string
		speed, total int
		preterm      bool
	}{
		{"birth", 1, 59, false}, {"birth", 2, 84, false}, {"birth", 3, 118, false},
		{"birth", 1, 84, true}, {"birth", 2, 118, true}, {"birth", 3, 118, true},
		{"loss", 1, 20, false}, {"loss", 2, 28, false}, {"loss", 3, 40, false},
		{"birth", 0, 84, false}, {"birth", 4, 84, false},
	} {
		for _, elapsed := range []int{0, c.total - 1, c.total} {
			in := body.Intensity{Recovery: c.speed}
			born := 278
			if c.preterm {
				born = 247
			}
			recs := []body.Record{
				{ID: 1, Kind: "period_start", Day: day(0)},
				{ID: 2, Kind: "conception_exposure", Day: day(11), Result: &body.Exposure{Version: body.ModelVersion, Status: "evaluated", Implanted: true, ExposureDay: 11, OvulationDay: 12, ImplantationDay: 20, BirthDay: 278}},
				{ID: 3, Kind: "pregnancy_ended", Day: day(born), Outcome: c.outcome},
			}
			st, _, _ := body.Assess(body.Toggles{Cycle: true, Pregnancy: true}, "v2", body.Person{Who: "N1", Spec: body.DefaultSpec(), Intensity: &in}, recs, day(born+elapsed))
			p := body.RecoveryView(st, in)
			if p == nil || p.TotalDays != c.total || p.Active != (elapsed < c.total) || p.Day != elapsed+1 {
				t.Fatalf("%+v elapsed=%d: %+v", c, elapsed, p)
			}
		}
	}
}

func TestV2ActualCycleWheel(t *testing.T) {
	for _, tc := range []struct {
		length, slots int
	}{
		{1, 1}, {26, 26}, {27, 27}, {33, 33}, {36, 36}, {37, 28}, {60, 28},
	} {
		t.Run(fmt.Sprintf("length=%d", tc.length), func(t *testing.T) {
			const start = 100
			currentDay, ovDay, periodDays := min(13, tc.length), min(19, tc.length), min(6, tc.length)
			st := body.State{Now: body.Day{Axis: "day", N: start + currentDay - 1}, Cycle: &body.Cycle{
				Status: "estimated", CycleDay: body.Range{Min: currentDay, Max: currentDay},
				NextPeriod: body.Range{Min: start + tc.length, Max: start + tc.length},
				Ovulation:  body.Range{Min: start + ovDay - 1, Max: start + ovDay - 1}, PeriodDays: periodDays,
			}}
			w := cycleWheel(st)
			if w == nil || w.Length != tc.length || w.CurrentDay != currentDay || w.OvulationDay != ovDay || len(w.Slots) != tc.slots {
				t.Fatalf("unexpected wheel: %+v", w)
			}
			var current, ovulation, prevEnd int
			for i, slot := range w.Slots {
				if slot.Slot != i+1 || slot.DayStart != prevEnd+1 || slot.DayEnd < slot.DayStart {
					t.Fatalf("slot %d does not continue the partition after day %d: %+v", i+1, prevEnd, slot)
				}
				if tc.slots == tc.length && (slot.DayStart != i+1 || slot.DayEnd != i+1) {
					t.Fatalf("slot %d must represent exactly day %d: %+v", i+1, i+1, slot)
				}
				prevEnd = slot.DayEnd
				var wantPeriod, wantFertile, wantCurrent, wantOvulation bool
				for day := slot.DayStart; day <= slot.DayEnd; day++ {
					wantPeriod = wantPeriod || day <= periodDays
					wantFertile = wantFertile || (day >= ovDay-5 && day <= ovDay)
					wantCurrent = wantCurrent || day == currentDay
					wantOvulation = wantOvulation || day == ovDay
				}
				if slot.Period != wantPeriod || slot.Fertile != wantFertile || slot.Current != wantCurrent || slot.Ovulation != wantOvulation {
					t.Fatalf("incorrect markers in slot %+v", slot)
				}
				if slot.Current {
					current++
				}
				if slot.Ovulation {
					ovulation++
				}
			}
			if prevEnd != tc.length || current != 1 || ovulation != 1 {
				t.Fatalf("last day=%d, current markers=%d, ovulation markers=%d", prevEnd, current, ovulation)
			}
		})
	}
	t.Run("current and ovulation share a bin", func(t *testing.T) {
		const start, length, currentDay, ovDay = 100, 60, 47, 46
		st := body.State{Now: body.Day{Axis: "day", N: start + currentDay - 1}, Cycle: &body.Cycle{
			Status: "estimated", CycleDay: body.Range{Min: currentDay, Max: currentDay},
			NextPeriod: body.Range{Min: start + length, Max: start + length},
			Ovulation:  body.Range{Min: start + ovDay - 1, Max: start + ovDay - 1}, PeriodDays: 6,
		}}
		w := cycleWheel(st)
		if w == nil || w.CurrentDay != currentDay || w.OvulationDay != ovDay {
			t.Fatalf("unexpected wheel: %+v", w)
		}
		var marked int
		for _, slot := range w.Slots {
			if slot.Current || slot.Ovulation {
				if !slot.Current || !slot.Ovulation || slot.DayStart != 46 || slot.DayEnd != 47 {
					t.Fatalf("unexpected markers in slot %+v", slot)
				}
				marked++
			}
		}
		if marked != 1 {
			t.Fatalf("expected one shared bin, got %d", marked)
		}
	})
	t.Run("invalid fertile window", func(t *testing.T) {
		for _, length := range []int{28, 60} {
			t.Run(fmt.Sprintf("length=%d", length), func(t *testing.T) {
				st := body.State{Now: body.Day{Axis: "day", N: 100}, Cycle: &body.Cycle{
					Status: "estimated", CycleDay: body.Range{Min: 1, Max: 1}, NextPeriod: body.Range{Min: 100 + length, Max: 100 + length},
					Ovulation: body.Range{Min: 106, Max: 100},
				}}
				w := cycleWheel(st)
				if w == nil || w.OvulationDay != 0 {
					t.Fatalf("unexpected wheel: %+v", w)
				}
				for _, slot := range w.Slots {
					if slot.Fertile || slot.Period || slot.Ovulation {
						t.Fatalf("empty range marked in slot %+v", slot)
					}
				}
				encoded, err := json.Marshal(w)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(encoded), `"ovulation_day"`) {
					t.Fatalf("invalid ovulation day exposed in JSON: %s", encoded)
				}
			})
		}
	})
	t.Run("overdue cycle", func(t *testing.T) {
		const start, length, currentDay, ovDay = 100, 28, 32, 14
		st := body.State{Now: body.Day{Axis: "day", N: start + currentDay - 1}, Cycle: &body.Cycle{
			Status: "estimated", CycleDay: body.Range{Min: currentDay, Max: currentDay},
			NextPeriod: body.Range{Min: start + length, Max: start + length},
			Ovulation:  body.Range{Min: start + ovDay - 1, Max: start + ovDay - 1}, PeriodDays: 6,
		}}
		w := cycleWheel(st)
		if w == nil || w.CurrentDay != currentDay {
			t.Fatalf("unexpected wheel: %+v", w)
		}
		for _, slot := range w.Slots {
			if slot.Current {
				t.Fatalf("overdue day marked in slot %+v", slot)
			}
		}
	})
}

func TestV2BodyLaneChars(t *testing.T) {
	facts, tendency := bodySectionChars([]string{"몸", body.TendencyHeader, "성향"})
	if facts != len([]rune(body.Header))+3 || tendency != len([]rune(body.TendencyHeader))+4 {
		t.Fatalf("%d %d", facts, tendency)
	}
	facts, tendency = bodySectionChars([]string{body.TendencyHeader, "성향"})
	if facts != 0 || tendency != len([]rune(body.TendencyHeader))+4 {
		t.Fatalf("tendency only: %d %d", facts, tendency)
	}
}

func TestV2WorldlinePartialCut(t *testing.T) {
	turn := &lifecycle.Turn{ID: 17, Members: []*lifecycle.Member{{Key: "u1", State: lifecycle.Active, Cut: true}},
		Responses: []*lifecycle.ResponseRow{{Key: "a1", State: lifecycle.Active, Off: true}, {Key: "old", State: lifecycle.Deleted, Cut: true}}}
	c := worldlineCut(turn)
	if !c.Partial || c.All || len(c.Members) != 1 || len(c.Responses) != 0 || len(c.OffResponses) != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestV2MemoriesGraphAttachedPastKeepsTurnID(t *testing.T) {
	db := modelsDB(t)
	pipe := pipeline.New(db)
	load := func(chat string, seq, turns int) *lifecycle.Session {
		var rows []string
		for i := range turns {
			rows = append(rows, memRow(i*2, "user", fmt.Sprint(chat, "u", i), "", "Question"), memRow(i*2+1, "char", fmt.Sprint(chat, "a", i), "", "Answer"))
		}
		if _, err := pipe.Process([]observe.Record{memEvent(seq, "load", chat, rows...)}); err != nil {
			t.Fatal(err)
		}
		var s *lifecycle.Session
		if err := pipe.WithSession("chat:"+chat, func(v *lifecycle.Session) { s = v }); err != nil {
			t.Fatal(err)
		}
		return s
	}
	save := func(src memory.Source, raw string) string {
		job, err := db.JobFor(src)
		if err != nil {
			t.Fatal(err)
		}
		o, notes := memory.Parse(raw)
		if _, err := db.SaveGeneration(job, store.Generation{Output: o, Response: raw, Notes: notes}); err != nil {
			t.Fatal(err)
		}
		ids, err := db.ItemIDs(job.ID)
		if err != nil || ids["memories/0"] == "" {
			t.Fatalf("failed to load fixture item ID: %v (%v)", ids, err)
		}
		return ids["memories/0"]
	}
	parent, child := load("P", 1, 3), load("C", 2, 2)
	past := memory.SourceOf(parent.Key, parent.ActiveTurns()[2])
	priorID := save(past, `{"memories":[{"id":"m1","kind":"fact","body":"Old charter"}]}`)
	attCall(t, attachHandler(pipe, db, nil), "POST", "/chats/attach", `{"chat_id":"C","chats":["P"]}`, 200)
	own := memory.SourceOf(child.Key, child.ActiveTurns()[1])
	ownID := save(own, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":"New charter","was":%q}]}`, priorID))
	w := httptest.NewRecorder()
	v2Graph(pipe, db)(w, httptest.NewRequest("GET", "/v2/memories/graph?chat_id=C", nil))
	var got struct{ Records []graphRecord }
	if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || err != nil {
		t.Fatalf("graph: HTTP %d, %s (%v)", w.Code, w.Body, err)
	}
	if !slices.ContainsFunc(got.Records, func(r graphRecord) bool { return r.ID == ownID && r.Turn == 2 }) {
		t.Fatalf("graph lost the child's stored turn_id: %+v", got.Records)
	}
	child, ok, err := db.LoadSession(child.Key)
	if err != nil || !ok {
		t.Fatalf("read attached chat: found=%t (%v)", ok, err)
	}
	list, err := db.ChatMemories(child.Key, memory.ScopeOf(child))
	if err != nil || !slices.ContainsFunc(list, func(m store.ListedMemory) bool { return m.ID == priorID && m.Replaced }) {
		t.Fatalf("attached-past record was not superseded: %+v (%v)", list, err)
	}
}

func TestV2GraphSharedAndPartialAwareness(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "A", Type: "person"}, {ID: "N2", Name: "B", Type: "person"}, {ID: "N3", Name: "C", Type: "person"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Roles: &memory.Roles{Actor: []string{"N1"}, Target: []string{"N2"}}, Body: "secret"}},
			{ID: "M2", Turn: 2, Memory: memory.Memory{Kind: "fact", At: "M1", About: "N1", Body: "inherited"}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N1"}},
			{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N2"}},
			{Target: "M1", Kind: "unaware", Turn: 1, Knows: memory.Knows{Who: "N3"}},
			{Target: "M1", Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "N3", Extent: "partial"}},
		},
	}
	before, _ := json.Marshal(k)
	view := graphView(k, nil, nil)
	after, _ := json.Marshal(k)
	if string(before) != string(after) {
		t.Fatal("graph mutated Known")
	}
	edges := view["edges"].([]graphEdge)
	shared, barrier := false, false
	for _, e := range edges {
		if e.From == "N1" && e.To == "N2" {
			if len(e.Concealment) != 0 {
				t.Fatalf("shared secret counted as concealment: %+v", e)
			}
			shared = len(e.Shared) > 0
		}
		if e.To == "N3" && len(e.Concealment) > 0 {
			barrier = true
		}
	}
	records := view["records"].([]graphRecord)
	if !shared || !barrier || !records[0].MaskTitle || !records[0].MaskEditor || !records[0].MaskDetail || len(records[0].PartialAwareness) == 0 || !records[1].Inherited {
		t.Fatalf("%+v %+v", edges, records)
	}
	for i, record := range records {
		if !record.Protected || record.Preview != "" || record.Turn != k.Memories[i].Turn {
			t.Fatalf("protected graph record: %+v", record)
		}
	}
	payload, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "secret") || strings.Contains(string(payload), `"preview"`) {
		t.Fatal("protected graph preview leaked into JSON")
	}
}

func TestV2GraphPreviewMasking(t *testing.T) {
	longBody := strings.Repeat("\ud55c", 97)
	k := memory.Known{Memories: []memory.KnownMemory{
		{ID: "M1", Turn: 7, Memory: memory.Memory{Kind: "fact", Body: "  public\n\t memory  "}},
		{ID: "M2", Turn: 8, Memory: memory.Memory{Kind: "fact", Body: longBody}},
		{ID: "M3", Turn: 9, Memory: memory.Memory{Kind: "fact", Body: strings.Repeat("\ud55c", 96)}},
	}}
	records := graphView(k, nil, nil)["records"].([]graphRecord)
	want := []string{"public memory", strings.Repeat("\ud55c", 95) + "…", strings.Repeat("\ud55c", 96)}
	for i, record := range records {
		if record.Protected || record.Turn != k.Memories[i].Turn || record.Preview != want[i] || !utf8.ValidString(record.Preview) || utf8.RuneCountInString(record.Preview) > 96 {
			t.Fatalf("public graph record: %+v", record)
		}
	}
}

func TestV2GraphEntityTypes(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{
			{ID: "N1", Name: "A", Type: "person"},
			{ID: "N2", Name: "B", Type: "Person"},
			{ID: "N3", Name: "Hall", Type: "place"},
			{ID: "N4", Name: "Key", Type: "item"},
			{ID: "N5", Name: "Guild", Type: "group"},
			{ID: "N6", Name: "Secret object", Type: "object"},
		},
		Memories: []memory.KnownMemory{{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Roles: &memory.Roles{
			Actor: []string{"N1"}, Target: []string{"N2"}, Place: []string{"N3"}, Object: []string{"N4", "N5"},
		}}}},
		Awareness: []memory.KnownAwareness{{Target: "N6", Kind: "hide_from", Turn: 1, Knows: memory.Knows{Who: "N1"}}},
	}
	for _, tc := range []struct {
		query string
		ids   []string
	}{
		{"", []string{"N1", "N2"}},
		{"?include_places=1", []string{"N1", "N2", "N3"}},
		{"?places=true", []string{"N1", "N2", "N3"}},
		{"?include_other=1", []string{"N1", "N2", "N4", "N5", "N6"}},
		{"?include_places=1&include_other=1", []string{"N1", "N2", "N3", "N4", "N5", "N6"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/v2/memories/graph"+tc.query, nil)
			view := graphView(k, req.URL.Query(), nil)
			counts := view["entity_counts"].(map[string]int)
			if len(counts) != 3 || counts["person"] != 2 || counts["place"] != 1 || counts["other"] != 3 {
				t.Fatal(counts)
			}
			nodes := view["nodes"].([]map[string]any)
			if len(nodes) != len(tc.ids) {
				t.Fatal(nodes)
			}
			for i, node := range nodes {
				id := tc.ids[i]
				name := k.Names[int(id[1]-'1')]
				if node["id"] != id || node["type"] != name.Type {
					t.Fatal(node)
				}
				if id == "N6" && (node["name"] != "" || node["mask_title"] != true || node["mask_editor"] != true || !slices.Equal(node["hidden_from"].([]string), []string{"N1"})) {
					t.Fatal(node)
				}
			}
			refs := slices.DeleteFunc(slices.Clone(tc.ids), func(id string) bool { return id == "N6" })
			record := view["records"].([]graphRecord)[0]
			slices.Sort(record.EntityRefs)
			slices.Sort(record.Participants)
			if !slices.Equal(record.EntityRefs, refs) || !slices.Equal(record.Participants, refs) {
				t.Fatal(record)
			}
			if len(record.PersonAwareness) != 2 || record.PersonAwareness["N1"] != "full" || record.PersonAwareness["N2"] != "full" || !slices.Equal(record.FullPeople, []string{"N1", "N2"}) || len(record.PartialPeople) != 0 || len(record.HiddenPeople) != 0 {
				t.Fatal(record)
			}
			edges := view["edges"].([]graphEdge)
			if len(edges) != len(refs)*(len(refs)-1)/2 {
				t.Fatal(edges)
			}
			for _, e := range edges {
				if !slices.Contains(refs, e.From) || !slices.Contains(refs, e.To) || !slices.Equal(e.Shared, []string{"M1"}) {
					t.Fatal(e)
				}
			}
		})
	}
}

func TestR3GraphPartialAcrossTargets(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		partial := memory.KnownAwareness{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N2", Extent: "partial"}}
		full := memory.KnownAwareness{Target: "M1.1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N2"}}
		rows := []memory.KnownAwareness{partial, full}
		if reverse {
			rows[0], rows[1] = rows[1], rows[0]
		}
		k := memory.Known{
			Names:    []memory.KnownName{{ID: "N1", Type: "person"}, {ID: "N2", Type: "person"}, {ID: "N3", Type: "person"}},
			Memories: []memory.KnownMemory{{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Roles: &memory.Roles{Actor: []string{"N1"}, Target: []string{"N2"}}, Effects: []memory.Effect{{About: "N2"}}}}},
			Awareness: append(rows,
				memory.KnownAwareness{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N1"}},
				memory.KnownAwareness{Target: "M1", Kind: "unaware", Turn: 1, Knows: memory.Knows{Who: "N3"}}),
		}
		view := graphView(k, nil, nil)
		if got := view["records"].([]graphRecord)[0].PersonAwareness["N2"]; got != "partial" {
			t.Fatalf("reverse=%t awareness=%s", reverse, got)
		}
		found := false
		for _, e := range view["edges"].([]graphEdge) {
			if e.From == "N1" && e.To == "N2" {
				found = true
				if len(e.Shared) != 0 || len(e.Partial) != 1 || e.Partial[0] != "M1" {
					t.Fatalf("reverse=%t edge=%+v", reverse, e)
				}
			}
		}
		if !found {
			t.Fatal("missing partial edge")
		}
	}
}

func TestR2GraphPartialAndOpenObligations(t *testing.T) {
	mode := memory.NormalizeMemoryMode("obligation")
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Type: "person"}, {ID: "N2", Type: "person"}, {ID: "N3", Type: "person"}},
		Memories: []memory.KnownMemory{
			{ID: "M1", Turn: 1, Memory: memory.Memory{Kind: "event", Roles: &memory.Roles{Actor: []string{"N1"}, Target: []string{"N2"}}}},
			{ID: "M2", Turn: 1, Memory: memory.Memory{Kind: "fact", Mode: mode}},
			{ID: "M3", Turn: 1, Memory: memory.Memory{Kind: "fact", Mode: mode, Status: "fulfilled"}},
			{ID: "M4", Turn: 1, Memory: memory.Memory{Kind: "fact", Mode: mode}},
			{ID: "M5", Turn: 2, Memory: memory.Memory{Kind: "event", Effects: []memory.Effect{{About: "M4", Status: "fulfilled"}}}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N2", Extent: "부분"}},
		},
	}
	view := graphView(k, nil, nil)
	record := view["records"].([]graphRecord)[0]
	if record.PersonAwareness["N1"] != "full" || record.PersonAwareness["N2"] != "partial" || record.PersonAwareness["N3"] != "absent" {
		t.Fatal(record.PersonAwareness)
	}
	edges := view["edges"].([]graphEdge)
	if len(edges) != 1 || len(edges[0].Shared) != 0 || len(edges[0].Partial) != 1 || edges[0].Partial[0] != "M1" {
		t.Fatalf("edges: %+v", edges)
	}
	if view["open_obligations"] != 1 {
		t.Fatal(view["open_obligations"])
	}
}

func TestR2RecoveryPreservesMessage(t *testing.T) {
	result := newV2Response()
	result.WriteHeader(http.StatusConflict)
	_, _ = result.Write([]byte(`{"code":"recovery_failed","message":"backup identity does not match"}`))
	w := httptest.NewRecorder()
	v2ForwardError(w, result)
	var got map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["detail"] != "backup identity does not match" || w.Code != 409 {
		t.Fatalf("%d %s: %v", w.Code, w.Body.String(), err)
	}
}

func TestR2BodyStageFields(t *testing.T) {
	day := func(n int) body.Day { return body.Day{Axis: "day", N: n} }
	recs := []body.Record{
		{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "conception_exposure", Day: day(11), Result: &body.Exposure{Version: body.ModelVersion, Status: "evaluated", Implanted: true, ExposureDay: 11, OvulationDay: 12, ImplantationDay: 20, BirthDay: 278}},
	}
	person := body.Person{Who: "N1", Spec: body.DefaultSpec()}
	toggles := body.Toggles{Cycle: true, Pregnancy: true}
	st, _, _ := body.Assess(toggles, "v2", person, recs, day(53))
	stage := bodyStage(st, nil)
	if stage.Mode != "unaware" || stage.GestationalWeek != 7 || stage.GestationalDay != 6 || stage.Trimester != 1 || stage.StageLabel == "" {
		t.Fatalf("%+v", stage)
	}
	recs = append(recs, body.Record{ID: 3, Kind: "pregnancy_confirmed", Day: day(54)})
	st, _, _ = body.Assess(toggles, "v2", person, recs, day(60))
	if got := bodyStage(st, nil); got.Mode != "confirmed" {
		t.Fatal(got)
	}
	if got := bodyStage(body.State{Recovery: true}, nil); got.Mode != "postpartum" {
		t.Fatal(got)
	}
	if got := bodyStage(body.State{}, &body.RecoveryProgress{Active: false}); got.Mode != "cycle" {
		t.Fatal(got)
	}
	raw, err := json.Marshal(bodyStateOut{v2BodyStage: &stage})
	var wire map[string]any
	if err != nil || json.Unmarshal(raw, &wire) != nil || wire["gestational_week"] != float64(7) || wire["mode"] != "unaware" {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestStructuredBodySummary(t *testing.T) {
	day := func(n int) body.Day { return body.Day{Axis: "day", N: n} }
	names := map[string]string{"N1": "Alice (M)", "N2": "Bob; Jr", "N3": "Bob | B", "N4": "Child; A"}
	name := func(id string) string { return names[id] }
	undated, err := json.Marshal(pregnancyOut(&body.Pregnancy{Observed: true, Stage: "observed", Visibility: "private", Paternity: "confirmed", Candidates: []string{"N1"}}, body.Day{}, name))
	if err != nil || !strings.Contains(string(undated), `"since_text":""`) {
		t.Fatalf("undated pregnancy must serialize since_text: %s, %v", undated, err)
	}
	observed := &body.Pregnancy{Observed: true, Stage: "observed", Since: day(10), Paternity: "candidates",
		Candidates: []string{"N2", "N3"}, KnownBy: []string{"N1", "N2"}, HiddenFrom: []string{"N3"}, Unaware: []string{"N1"}}
	out := pregnancyOut(observed, day(31), name)
	if out.SinceText != "Day 10" || out.BirthDayText != "" || out.ConfirmedWeeksAgo != 3 || out.GestWeek != 0 || out.Trimester != "" ||
		!slices.Equal(out.CandidateNames, []string{"Bob; Jr", "Bob | B"}) || !slices.Equal(out.VisibleTo, []string{"Alice (M)", "Bob; Jr"}) ||
		!slices.Equal(out.HiddenFromNames, []string{"Bob | B"}) || !slices.Equal(out.UnawareNames, []string{"Alice (M)"}) {
		t.Fatalf("observed pregnancy: %+v", out)
	}
	for _, now := range []body.Day{day(9), day(16), {Axis: "calendar", N: 31}} {
		if got := pregnancyOut(observed, now, name); got.ConfirmedWeeksAgo != 0 {
			t.Fatalf("unexpected confirmation age at %v: %+v", now, got)
		}
	}
	recs := []body.Record{
		{ID: 1, Kind: "period_start", Day: day(0)},
		{ID: 2, Kind: "conception_exposure", Day: day(11), Partners: []string{"N2"}, Result: &body.Exposure{Version: body.ModelVersion, Status: "evaluated", Implanted: true, ExposureDay: 11, OvulationDay: 12, ImplantationDay: 20, BirthDay: 278}},
	}
	st, _, _ := body.Assess(body.Toggles{Cycle: true, Pregnancy: true}, "v2", body.Person{Who: "N1", Spec: body.DefaultSpec()}, recs, day(53))
	if got := pregnancyOut(st.Pregnancy, st.Now, name); got == nil || got.SinceText != "Day 20" || got.BirthDayText != "Day 278" || got.GestWeek != 7 || got.Trimester != "1st" || got.ConfirmedWeeksAgo != 0 {
		t.Fatalf("modeled pregnancy: %+v", got)
	}
	completed := *st.Pregnancy
	completed.Stage = "modeled_birth_completed"
	for _, p := range []*body.Pregnancy{&completed, {Observed: true, Stage: "modeled_birth_completed", Since: day(10), BirthDay: day(278)}} {
		if got := pregnancyOut(p, day(280), name); got.BirthDayText != "Day 278" || got.GestWeek != 0 || got.Trimester != "" || got.ConfirmedWeeksAgo != 0 {
			t.Fatalf("completed term: %+v", got)
		}
	}
	st = body.State{Who: "N1", Births: []body.Birth{
		{Day: day(300), Visibility: "private", Child: "N4", Paternity: "confirmed", Candidates: []string{"N2"}, Unaware: []string{"N3"}},
		{Day: day(600), Visibility: "public", Paternity: "candidates", Candidates: []string{"N2", "N3"}, Unaware: []string{"N1"}},
		{Day: day(900), Visibility: "private", Paternity: "modeled_link", ModeledParent: true, Candidates: []string{"N3"}},
		{Day: day(1200), Visibility: "public", Paternity: "modeled_link", Candidates: []string{"N2"}, Unaware: []string{"N1", "N3"}},
		{Day: day(1500), Visibility: "private", Paternity: "unknown", Unaware: []string{"N2"}},
		{Day: day(1800), Visibility: "private", Paternity: "candidates", ModeledParent: true, Candidates: []string{"N2", "N3"}},
	}}
	want := []bodyBirthOut{
		{Day: "Day 1800", Visibility: "private", Mother: "Alice (M)", Paternity: "candidates", ModeledParent: true, CandidateNames: []string{"Bob; Jr", "Bob | B"}},
		{Day: "Day 1500", Visibility: "private", Mother: "Alice (M)", Paternity: "unknown", UnawareNames: []string{"Bob; Jr"}},
		{Day: "Day 1200", Visibility: "public", Mother: "Alice (M)", Paternity: "modeled_link", CandidateNames: []string{"Bob; Jr"}, UnawareNames: []string{"Alice (M)", "Bob | B"}},
		{Day: "Day 900", Visibility: "private", Mother: "Alice (M)", Paternity: "modeled_link", ModeledParent: true, CandidateNames: []string{"Bob | B"}},
		{Day: "Day 600", Visibility: "public", Mother: "Alice (M)", Paternity: "candidates", CandidateNames: []string{"Bob; Jr", "Bob | B"}, UnawareNames: []string{"Alice (M)"}},
		{Day: "Day 300", Visibility: "private", Child: "Child; A", Mother: "Alice (M)", Paternity: "confirmed", CandidateNames: []string{"Bob; Jr"}, UnawareNames: []string{"Bob | B"}},
	}
	raw, err := json.Marshal(bodyStateOut{Pregnancy: out, Births: birthsOut(st, name), Lines: []string{}})
	var wire bodyStateOut
	if err != nil || json.Unmarshal(raw, &wire) != nil || !reflect.DeepEqual(wire.Births, want) || !reflect.DeepEqual(wire.Pregnancy, out) {
		t.Fatalf("structured body JSON: %s (%v)", raw, err)
	}
	st.Excluded = true
	if got := birthsOut(st, name); got != nil {
		t.Fatalf("excluded births: %+v", got)
	}
}

func TestV2WriteEnvelopeAndNoMutation(t *testing.T) {
	server := observe.NewServer(nil)
	server.Token = observe.FixedToken("test-token")
	calls := 0
	action := func(w http.ResponseWriter, r *http.Request) { calls++; v2JSON(w, map[string]bool{"ok": true}) }
	server.Routes = map[string]http.HandlerFunc{
		"/v2/body/scan": v2Route("POST", "/body/scan", action),
		"/body/scan":    action,
	}
	for _, path := range []string{"/v2/body/scan", "/body/scan"} {
		for _, raw := range []string{`{"a":`, `{} {}`, `{}` + strings.Repeat(" ", 8192)} {
			req := httptest.NewRequest("POST", path, strings.NewReader(raw))
			req.Header.Set(observe.TokenHeader, "test-token")
			w := httptest.NewRecorder()
			server.Public().ServeHTTP(w, req)
			var e map[string]string
			if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &e) != nil || e["status"] != "error" || e["code"] == "" || e["detail"] == "" || calls != 0 {
				t.Fatalf("%d %s calls=%d", w.Code, w.Body.String(), calls)
			}
		}
	}
	req := httptest.NewRequest("GET", "/v2/body/scan", nil)
	req.Header.Set(observe.TokenHeader, "test-token")
	w := httptest.NewRecorder()
	server.Public().ServeHTTP(w, req)
	if w.Code != 405 || calls != 0 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestV2CacheUsageAndTiming(t *testing.T) {
	h := requestHistory{chats: map[string]*chatRequestHistory{"A": {monitorID: 7, monitor: &cacheGuard{UsageStatus: "unreported", Reasons: []string{"pocketrisu_system_hoisted"}}}}}
	v := h.cacheView("A", 7)
	if v["usage_status"] != "unreported" || v["system_hoist_risk"] != true {
		t.Fatal(v)
	}
	zero := 0
	h.chats["A"].monitor = &cacheGuard{UsageStatus: "attributed", MeasuredUsage: &memory.MeasuredCacheUsage{DeliveryID: 7, CachedInputTokens: &zero}}
	v = h.cacheView("A", 7)
	if v["usage_status"] != "attributed" || *v["usage"].(*memory.MeasuredCacheUsage).CachedInputTokens != 0 {
		t.Fatal(v)
	}
	if h.cacheView("A", 8)["usage_status"] != "unavailable" {
		t.Fatal("wrong delivery attribution")
	}
	in := &injection{TotalMS: 40, Stages: []store.DeliveryStage{{Name: "observe", MS: 2}, {Name: "session", MS: 3}, {Name: "embed", MS: 5}, {Name: "body", MS: 7}, {Name: "select", MS: 11}, {Name: "preprocess", MS: 0}, {Name: "narrative", MS: 3}, {Name: "other", MS: 4}}}
	timing := deliveryTiming(in)
	if len(timing["stages"].([]map[string]any)) != 5 || *timing["residual_ms"].(*int64) != 5 {
		t.Fatal(timing)
	}
}

func TestV2D8WireFields(t *testing.T) {
	raw, err := json.Marshal(hudTurn{})
	if err != nil || strings.Contains(string(raw), `"ids"`) {
		t.Fatalf("HUD ids still exposed: %s", raw)
	}
	raw, err = json.Marshal(cacheGuard{DiffActor: "host", TTLWindow: "5m", TTLGuardBypass: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"diff_actor", "ttl_window", "ttl_guard_bypass"} {
		if !strings.Contains(string(raw), `"`+field+`"`) {
			t.Fatalf("missing consumed field %s", field)
		}
	}
}

func TestV2Capabilities(t *testing.T) {
	c := v2ModelCapabilities("gemini", "google/gemma-4", "high", "")
	if c["reasoning_value"] != "on" || len(c["reasoning_choices"].([]string)) != 3 || c["tier_support"] != "gemini" {
		t.Fatal(c)
	}
	c = v2ModelCapabilities("claude", "claude-model", "low", "")
	if c["reasoning_value"] != "low" || c["claude_cache_supported"] != true {
		t.Fatal(c)
	}
	for _, mode := range store.MemoryTransportModes {
		if store.MemoryTransportMode(mode) != mode {
			t.Fatalf("transport %s rejected", mode)
		}
	}
}

func TestV2AllDomainMethodsAndAuth(t *testing.T) {
	server := observe.NewServer(nil)
	server.Token = observe.FixedToken("test-token")
	server.Routes = map[string]http.HandlerFunc{}
	registerV2(server, map[string]http.HandlerFunc{}, &hud{}, &status{}, &maintenance{})
	registerV2System(server, t.TempDir(), nil)
	public := server.Public()
	for i, path := range []string{"runtime", "deliveries/latest", "memories", "memories/graph", "body", "names", "worldline", "chats", "settings", "system", "recovery"} {
		req := httptest.NewRequest("GET", "/v2/"+path, nil)
		req.RemoteAddr = fmt.Sprintf("127.0.0.%d:12345", i+1)
		w := httptest.NewRecorder()
		public.ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatalf("%s unauthorized=%d", path, w.Code)
		}
		req = httptest.NewRequest("DELETE", "/v2/"+path, strings.NewReader("{}"))
		req.Header.Set(observe.TokenHeader, "test-token")
		w = httptest.NewRecorder()
		public.ServeHTTP(w, req)
		var e map[string]string
		if w.Code != 405 || json.Unmarshal(w.Body.Bytes(), &e) != nil || e["status"] != "error" || e["code"] != "method_not_allowed" || e["detail"] == "" {
			t.Fatalf("%s wrong method: %d %s", path, w.Code, w.Body.String())
		}
	}
}

// v2UpdateFixture is a backend whose v2 recovery routes are wired as in main,
// with a release server offering latest to an installed 1.0.0.
func v2UpdateFixture(t *testing.T, latest string, shutdown func(int)) *observe.Server {
	t.Helper()
	pack := func(root, version string) {
		t.Helper()
		paths := updateapi.RequiredPackageFiles(runtime.GOOS)
		for _, rel := range paths {
			data := []byte(version + ":" + rel)
			if rel == packageupdate.PackageReleaseStatusName {
				data, _ = json.Marshal(map[string]any{"contract_version": packageupdate.PackageReleaseStatusContract, "target_version": version, "release_ready": true, "automatic_update_apply": true})
			}
			path := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := packageupdate.WritePackageManifest(root, version, paths); err != nil {
			t.Fatal(err)
		}
	}
	root, candidate := t.TempDir(), t.TempDir()
	pack(root, "1.0.0")
	pack(filepath.Join(candidate, "candidate"), latest)
	var asset bytes.Buffer
	zw := zip.NewWriter(&asset)
	if err := errors.Join(zw.AddFS(os.DirFS(candidate)), zw.Close()); err != nil {
		t.Fatal(err)
	}
	var release *httptest.Server
	release = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/package.zip" {
			_, _ = w.Write(asset.Bytes())
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v" + latest, "assets": []map[string]any{
			{"name": "ac2-" + latest + "-" + runtime.GOOS + "-" + runtime.GOARCH + ".zip", "browser_download_url": release.URL + "/package.zip"},
		}})
	}))
	t.Cleanup(release.Close)
	server := observe.NewServer(nil)
	server.Token = observe.FixedToken("test-token")
	server.Routes = updateapi.New(updateapi.Config{Root: root, Repository: "fixture/project", APIBase: release.URL, CurrentVersion: "1.0.0", RequestShutdown: shutdown}).Routes()
	registerV2System(server, root, nil)
	return server
}

func v2ApplyRequest(method, body string) *http.Request {
	req := httptest.NewRequest(method, "/v2/recovery/apply", strings.NewReader(body))
	req.Header.Set(observe.TokenHeader, "test-token")
	return req
}

func checkV2ApplyAccepted(t *testing.T, code int, header http.Header, body []byte) {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Errorf("acknowledgement JSON: %v %q", err, body)
		return
	}
	if code != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "application/json") || header.Get("Access-Control-Allow-Origin") != "*" ||
		out["status"] != "accepted" || out["shutdown_requested"] != true || out["exit_code"] != float64(updateapi.ApplyExitCode) {
		t.Errorf("acknowledgement: %d %v %s", code, header, body)
	}
}

// v2FlushSpy records what reached the transport, and how much of it was
// flushed.
type v2FlushSpy struct {
	header                    http.Header
	codes                     []int
	body                      bytes.Buffer
	flushedCount, flushedSize int
}

func (s *v2FlushSpy) Header() http.Header         { return s.header }
func (s *v2FlushSpy) WriteHeader(code int)        { s.codes = append(s.codes, code) }
func (s *v2FlushSpy) Write(p []byte) (int, error) { return s.body.Write(p) }
func (s *v2FlushSpy) Flush()                      { s.flushedCount++; s.flushedSize = s.body.Len() }

func TestV2RecoveryApplyFlushesBeforeShutdown(t *testing.T) {
	spy := &v2FlushSpy{header: http.Header{}}
	shutdowns := 0
	server := v2UpdateFixture(t, "1.1.0", func(code int) {
		shutdowns++
		if code != updateapi.ApplyExitCode || spy.flushedCount < 1 || !slices.Equal(spy.codes, []int{http.StatusOK}) {
			t.Errorf("shutdown before the flushed acknowledgement: code=%d flushes=%d statuses=%v", code, spy.flushedCount, spy.codes)
			return
		}
		checkV2ApplyAccepted(t, spy.codes[0], spy.header, spy.body.Bytes()[:spy.flushedSize])
	})
	server.Public().ServeHTTP(spy, v2ApplyRequest("POST", "{}"))
	if shutdowns != 1 || len(spy.codes) != 1 || spy.body.Len() != spy.flushedSize {
		t.Fatalf("shutdowns=%d statuses=%v body=%d flushed=%d: %s", shutdowns, spy.codes, spy.body.Len(), spy.flushedSize, spy.body.String())
	}
}

func TestV2RecoveryApplyOverHTTP(t *testing.T) {
	// the shutdown waits until the client holds the whole acknowledgement
	received := make(chan struct{})
	exits := make(chan int, 1)
	server := v2UpdateFixture(t, "1.1.0", func(code int) {
		select {
		case <-received:
			exits <- code
		case <-time.After(10 * time.Second):
			t.Error("the client did not get the acknowledgement before the shutdown")
			exits <- -1
		}
	})
	ts := httptest.NewServer(server.Public())
	defer ts.Close()
	req, err := http.NewRequest("POST", ts.URL+"/v2/recovery/apply", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(observe.TokenHeader, "test-token")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var ack json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&ack); err != nil {
		t.Fatal(err)
	}
	checkV2ApplyAccepted(t, resp.StatusCode, resp.Header, ack)
	if t.Failed() {
		return // no shutdown was requested, or it reported the failure itself
	}
	close(received)
	if code := <-exits; code != updateapi.ApplyExitCode {
		t.Fatalf("exit code=%d", code)
	}
}

func TestV2RecoveryApplyErrors(t *testing.T) {
	for _, c := range []struct {
		name, latest, method, body string
		noFlush                    bool
		status                     int
		code                       string
	}{
		{"not newer", "1.0.0", "POST", "{}", false, 409, "update_not_newer"},
		{"invalid json", "1.1.0", "POST", "{", false, 400, "bad_request"},
		{"wrong current version", "1.1.0", "POST", `{"current_version":"9.9.9"}`, false, 400, "bad_request"},
		{"transport without flush", "1.1.0", "POST", "{}", true, 500, "update_ack_flush_unsupported"},
		{"wrong method", "1.1.0", "GET", "", false, 405, "method_not_allowed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := v2UpdateFixture(t, c.latest, func(int) { t.Error("shutdown requested") })
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if c.noFlush {
				w = struct{ http.ResponseWriter }{rec} // hides Flush
			}
			server.Public().ServeHTTP(w, v2ApplyRequest(c.method, c.body))
			var e map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || rec.Code != c.status || len(e) != 3 || e["status"] != "error" || e["code"] != c.code || e["detail"] == "" {
				t.Fatalf("%d %s (%v)", rec.Code, rec.Body.String(), err)
			}
		})
	}
}

func TestV2ForwardFlush(t *testing.T) {
	forward := func(handler http.HandlerFunc) *v2FlushSpy {
		spy := &v2FlushSpy{header: http.Header{"X-Outer": {"kept"}}}
		v2Forward(spy, httptest.NewRequest("GET", "/", nil), handler)
		return spy
	}
	// http.ResponseController must flush the buffer too, and a second status
	// must not reach the transport
	spy := forward(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Inner", "sent")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("one "))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("two"))
		w.(http.Flusher).Flush()
	})
	if !slices.Equal(spy.codes, []int{http.StatusAccepted}) || spy.body.String() != "one two" || spy.flushedCount != 2 || spy.flushedSize != len("one two") ||
		spy.header.Get("X-Outer") != "kept" || spy.header.Get("X-Inner") != "sent" {
		t.Fatalf("stream: statuses=%v flushes=%d header=%v body=%q", spy.codes, spy.flushedCount, spy.header, spy.body.String())
	}
	// a flushed error is normalized, once
	spy = forward(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"busy","message":"wait"}`))
		w.(http.Flusher).Flush()
	})
	if !slices.Equal(spy.codes, []int{http.StatusConflict}) || strings.TrimSpace(spy.body.String()) != `{"code":"busy","detail":"wait","status":"error"}` || spy.flushedCount != 1 {
		t.Fatalf("error: statuses=%v flushes=%d body=%q", spy.codes, spy.flushedCount, spy.body.String())
	}
	// without a Flush the answer is sent once, at the end
	spy = forward(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("plain")) })
	if !slices.Equal(spy.codes, []int{http.StatusOK}) || spy.body.String() != "plain" || spy.flushedCount != 0 {
		t.Fatalf("buffered: statuses=%v flushes=%d body=%q", spy.codes, spy.flushedCount, spy.body.String())
	}
}

type waitingVectorsMeter struct {
	*store.DB
	calls int
}

func (m *waitingVectorsMeter) VectorsWaiting(model string) (int, error) {
	m.calls++
	return m.DB.VectorsWaiting(model)
}

func TestV2RuntimeComputesVectorsWaitingOnce(t *testing.T) {
	h := hudFixture(t, "", 0)
	st := h.st
	st.observe = observe.NewServer(store.RawSink{DB: h.db})
	chat := "runtime-fixture"
	in := &injection{Chat: chat, At: time.Now().UTC(), TotalMS: 18, Stages: []store.DeliveryStage{{Name: "select", MS: 18}}}
	st.last[chat] = in
	meter := &waitingVectorsMeter{DB: h.db}
	st.mods.db = meter
	hv, err := h.view(chat)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"status": st.view(chat), "hud": hv, "delivery_timing": deliveryTiming(in),
		"critic_cache_read_tokens": 0, "critic_cache_write_tokens": 0, "critic_prompt_tokens": 0,
	}
	meter.calls = 0
	rec := httptest.NewRecorder()
	v2Runtime(h, st).ServeHTTP(rec, httptest.NewRequest("GET", "/v2/runtime?chat_id="+chat, nil))
	if rec.Code != 200 || meter.calls != 1 {
		t.Fatalf("runtime status = %d, VectorsWaiting calls = %d, body = %s", rec.Code, meter.calls, rec.Body)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var mem map[string]json.RawMessage
	if err := json.Unmarshal(got["memory"], &mem); err != nil {
		t.Fatal(err)
	}
	if fields := slices.Sorted(maps.Keys(mem)); !slices.Equal(fields, []string{"combined_private_bytes", "combined_working_set_bytes", "processes"}) {
		t.Fatalf("memory JSON fields = %v", fields)
	}
	delete(got, "memory") // live process measurements vary per request
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]json.RawMessage
	if err := json.Unmarshal(wantJSON, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("runtime payload = %s, want %s plus memory", rec.Body, wantJSON)
	}
}

func TestV2DomainsMariaDB(t *testing.T) {
	h := hudFixture(t, "", 0)
	m, db, pipe, worker := h.st.mods, h.db, h.pipe, h.worker
	s := observe.NewServer(store.RawSink{DB: db})
	s.DatabaseReady = (store.RawSink{DB: db}).Ready
	s.Token = observe.FixedToken("v2-token")
	h.st.observe = s
	registerDatabaseRoutes(s, newRelayBroker(), h, &maintenance{db: db, pipe: pipe, mods: m, worker: worker, server: s, status: h.st})
	root := t.TempDir()
	for path, handler := range updateapi.New(updateapi.Config{Root: root, CurrentVersion: observe.MachineVersion}).Routes() {
		s.Routes[path] = handler
	}
	registerV2System(s, root, db)
	for _, path := range []string{"runtime", "deliveries/latest", "memories", "memories/graph", "body", "names", "worldline", "chats", "settings", "system", "recovery"} {
		req := httptest.NewRequest("GET", "/v2/"+path+"?chat_id=A", nil)
		w := httptest.NewRecorder()
		s.Public().ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatalf("%s unauthenticated: %d %s", path, w.Code, w.Body.String())
		}
		req.Header.Set(observe.TokenHeader, "v2-token")
		w = httptest.NewRecorder()
		s.Public().ServeHTTP(w, req)
		if w.Code != 200 || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s %d %s", path, w.Code, w.Body.String())
		}
		if path == "settings" {
			if strings.Contains(w.Body.String(), "synthetic-key") {
				t.Fatal("raw key escaped")
			}
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			p := out["policy"].(map[string]any)
			for _, key := range []string{"gemma_reasoning", "preset_targets", "tier_support", "claude_cache_modes", "transport_modes", "ttl_guard_default_seconds", "concurrency_modes", "relay_roles", "input_rewrite_position", "name_memory_categories", "saved_key_status_fields"} {
				if _, ok := p[key]; !ok {
					t.Fatalf("missing policy %s", key)
				}
			}
			if !reflect.DeepEqual(p["preset_kinds"], []any{"chat", "decision", "embedding"}) {
				t.Fatalf("wrong preset kinds: %v", p["preset_kinds"])
			}
			targets := p["preset_targets"].(map[string]any)
			if !reflect.DeepEqual(targets["voyageai"], []any{"embedding"}) {
				t.Fatalf("wrong VoyageAI preset targets: %v", targets["voyageai"])
			}
		}
	}
	t.Run("independent_body_budgets", func(t *testing.T) {
		call := func(method, path, payload string, code int) map[string]any {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(payload))
			req.Header.Set(observe.TokenHeader, "v2-token")
			w := httptest.NewRecorder()
			s.Public().ServeHTTP(w, req)
			var out map[string]any
			if w.Code != code || json.Unmarshal(w.Body.Bytes(), &out) != nil {
				t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
			}
			return out
		}
		assertBudgets := func(out map[string]any, want map[string]int) {
			t.Helper()
			for key, n := range want {
				if out[key] != float64(n) {
					t.Fatalf("%s: got %v, want %d", key, out[key], n)
				}
			}
		}
		const path = "/v2/settings/memory"
		assertBudgets(call("GET", path, "", 200), map[string]int{"body_chars": 3000, "tendency_chars": 3000, "memory_chars": 3000, "secret_chars": 4000})
		want := map[string]int{"body_chars": 0, "tendency_chars": 6000, "memory_chars": 3000, "secret_chars": 4000}
		assertBudgets(call("POST", path, `{"body_chars":0,"tendency_chars":6000}`, 200), want)
		assertBudgets(call("GET", path, "", 200), want)
		want["memory_chars"] = 1200
		assertBudgets(call("POST", path, `{"memory_chars":1200}`, 200), want)
		for _, payload := range []string{`{"body_chars":-1,"tendency_chars":1,"memory_chars":1}`, `{"tendency_chars":-1,"body_chars":1,"secret_chars":1}`} {
			if out := call("POST", path, payload, 400); out["code"] != "invalid_budget" {
				t.Fatalf("negative budget: %v", out)
			}
			assertBudgets(call("GET", path, "", 200), want)
		}
		if err := db.SaveMemorySettings(1200, 4000, "auto", "", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		assertBudgets(call("GET", path, "", 200), want)
		if err := db.SetBodyTracking(body.Toggles{Cycle: true, Pregnancy: true}); err != nil {
			t.Fatal(err)
		}
		mergeChat(t, pipe, db, "Budgets", "period_start")
		view := call("GET", "/v2/body?chat_id=Budgets", "", 200)
		assertBudgets(view, map[string]int{"budget": 0, "tendency_budget": 6000})
		people := view["people"].([]any)
		if len(people) != 1 || len(people[0].(map[string]any)["state"].(map[string]any)["lines"].([]any)) < 2 {
			t.Fatalf("body preview lost: %v", view)
		}
		settings := call("GET", "/v2/settings", "", 200)
		assertBudgets(settings["budgets"].(map[string]any), map[string]int{"body": 0, "tendency": 6000, "body_default": 3000, "tendency_default": 3000})
		for _, route := range []string{"/v2/turn", "/v2/deliveries/latest"} {
			turn := call("GET", route+"?chat_id=Budgets", "", 200)
			for _, key := range []string{"ceilings", "configured_ceilings"} {
				assertBudgets(turn[key].(map[string]any), map[string]int{"body": 0, "tendency": 6000})
			}
		}
		var scope []memory.ScopedTurn
		if err := pipe.WithSession("chat:Budgets", func(session *lifecycle.Session) { scope = memory.ScopeOf(session) }); err != nil {
			t.Fatal(err)
		}
		checkDelivery := func(factsOn, tendenciesOn bool) {
			t.Helper()
			lines, _, err := bodyLines(db, "chat:Budgets", scope, 1, "")
			if err != nil {
				t.Fatal(err)
			}
			facts, tendencies := bodySectionChars(lines)
			d, err := db.Deliver(scope, store.DeliveryRequest{Body: lines})
			if err != nil || (facts > 0) != factsOn || (tendencies > 0) != tendenciesOn || d.BodyChars != facts+tendencies || strings.Contains(d.Block, body.Header) != factsOn || strings.Contains(d.Block, body.TendencyHeader) != tendenciesOn {
				t.Fatalf("body delivery facts=%d tendencies=%d body=%d block=%q err=%v", facts, tendencies, d.BodyChars, d.Block, err)
			}
		}
		checkDelivery(false, true)
		before, err := db.ScopeRevisionMark(t.Context(), scope)
		if err != nil {
			t.Fatal(err)
		}
		want["body_chars"] = 6000
		assertBudgets(call("POST", path, `{"body_chars":6000}`, 200), want)
		after, err := db.ScopeRevisionMark(t.Context(), scope)
		if err != nil || before == after {
			t.Fatalf("body budget change did not invalidate replay: %v", err)
		}
		checkDelivery(true, true)
		want["tendency_chars"] = 0
		assertBudgets(call("POST", path, `{"tendency_chars":0}`, 200), want)
		checkDelivery(true, false)
		want["body_chars"] = 0
		assertBudgets(call("POST", path, `{"body_chars":0}`, 200), want)
		checkDelivery(false, false)
	})
}
