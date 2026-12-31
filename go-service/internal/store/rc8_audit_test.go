package store

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestWave3RC8PriorSubjectWithoutNameHydration(t *testing.T) {
	db := testDB(t)
	definition := detailFixtureTurn(1, "A name was recorded.")
	prior := detailFixtureTurn(2, "An earlier balance was recorded.")
	current := detailFixtureTurn(3, "Public balance changed.")
	s := lifecycle.Restore("chat:rc8-no-name", []*lifecycle.Turn{definition, prior, current}, nil)
	detailSaveSession(t, db, s)
	_, people := detailSave(t, db, memory.SourceOf(s.Key, definition), `{"entities":[{"id":"n1","name":"Mina","type":"person"}]}`)
	subject := people.Names[0].ID
	_, hidden := detailSave(t, db, memory.SourceOf(s.Key, prior), fmt.Sprintf(`{"entities":[{"id":"n2","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"Earlier balance recorded.","hide_from":["n2"],
		"effects":[{"about":%q,"slot":"balance","value":"EMBER42"}]}]}`, subject))
	_, changes := detailSave(t, db, memory.SourceOf(s.Key, current), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"Public balance changed.","effects":[
		{"about":%q,"slot":"balance","before":"EMBER42","value":"PUBLIC43"},
		{"about":%q,"slot":"position","before":"Moved from EMBER42","value":"PUBLIC44"}]}]}`, subject, subject))
	wave2SQL(t, db, `UPDATE memories SET detail=JSON_SET(detail,'$.effects[0].about',?) WHERE id=?`,
		strings.ToLower(subject), strings.TrimPrefix(hidden.Memories[0].ID, "M"))
	definition.Off = true
	detailSaveSession(t, db, s)
	known, err := db.CurrentKnown(s)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(known.Names, func(n memory.KnownName) bool { return n.ID == subject }) {
		t.Fatal("the defining turn still hydrates the subject")
	}
	id := changes.Memories[0].ID
	d := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "Public balance changed.", Chars: 2000})
	for _, line := range []string{d.Block, d.WholeLine(slices.Index(d.IDs, id))} {
		if strings.Contains(line, "EMBER42") || !strings.Contains(line, "PUBLIC43") || !strings.Contains(line, "PUBLIC44") {
			t.Fatalf("public delivery did not preserve both current effects with masked priors: %q", line)
		}
	}
	role := NewSpoilerRole(NewAwarenessEvaluator(known, nil), []string{hidden.Names[0].ID})
	listed, err := db.InjectedMemories(s.Key, []string{id}, memory.ScopeOf(s), nil)
	if err != nil || len(listed) != 1 {
		t.Fatalf("current memory fixture: %+v (%v)", listed, err)
	}
	view, visible, redacted := role.ProjectMemoryView(listed[0].ListedMemory)
	if !visible || !redacted || !role.RedactsPriorValues(id) || len(view.Effects) != 0 {
		t.Fatalf("player projection: %+v, visible %t, redacted %t", view, visible, redacted)
	}
}

func TestWave2PropsRC8ProtectedSourceArchives(t *testing.T) {
	for _, scenario := range []string{"prior value", "concealed memory", "protected name in span"} {
		t.Run(scenario, func(t *testing.T) {
			db := testDB(t)
			wave2SetPropsEnabled(t, db, true)
			definition := detailFixtureTurn(1, "A character was introduced.")
			turn := detailFixtureTurn(2, "The ledger changed.")
			dialogue, output := "AX17", `{"memories":[{"id":"m1","kind":"event","body":"A vault visit.","hide_from":["Viewer"]}]}`
			if scenario == "prior value" {
				dialogue = "EMBER42 changed to PUBLIC43"
				output = `{"memories":[{"id":"m1","kind":"event","body":"Public balance changed.",
					"effects":[{"about":"Owner","slot":"balance","before":"EMBER42","value":"PUBLIC43"}]}]}`
			} else if scenario == "protected name in span" {
				dialogue = "Raven Vale"
				output = `{"memories":[{"id":"m1","kind":"event","body":"A vault visit."}]}`
			}
			turn.Responses[0].Revisions[0].Data = dialogue
			s := lifecycle.Restore("chat:rc8-prop-source", []*lifecycle.Turn{definition, turn}, nil)
			detailSaveSession(t, db, s)
			_, first := detailSave(t, db, memory.SourceOf(s.Key, definition), `{"entities":[{"id":"n1","name":"Viewer","type":"person"},
				{"id":"n2","name":"Raven Vale","type":"person","hide_from":["n1"]}],
				"memories":[{"id":"m1","kind":"event","body":"Earlier balance recorded.","hide_from":["n1"],
				"effects":[{"about":"Owner","slot":"balance","value":"EMBER42"}]}]}`)
			viewer := first.Names[0].ID
			output = strings.ReplaceAll(output, `"Viewer"`, strconv.Quote(viewer))
			job, items := detailSave(t, db, memory.SourceOf(s.Key, turn), output)
			loc := wave2PropDraft(s, turn, job, "assistant", "rune")
			loc.Start, loc.End = 0, len(dialogue)
			archived := wave2MakeProp(t, db, loc, "Public label", "", "", false)
			wave2OpenProp(t, db, s.Key, archived.ID, SourceAvailable, dialogue)
			snapshot, err := db.ReadAwareness(t.Context(), s.Key)
			if err != nil {
				t.Fatal(err)
			}
			role := NewSpoilerRole(snapshot.Evaluator, []string{viewer})
			id := items.Memories[0].ID
			if scenario == "prior value" && (!role.Allows(id) || !role.RedactsPriorValues(id)) {
				t.Fatal("fixture must expose the memory and redact its prior value")
			}
			for _, access := range []struct {
				includeSecret bool
				role          *SpoilerRole
			}{{false, nil}, {true, role}} {
				rows, err := db.PropTurnRows(t.Context(), s.Key, turn.ID, access.includeSecret, access.role)
				if err != nil || scenario != "protected name in span" && len(rows) != 0 ||
					slices.ContainsFunc(rows, func(row PropTurnRow) bool { return row.RowKey == loc.RowKey }) {
					t.Fatalf("protected source rows: %+v (%v)", rows, err)
				}
				if scenario != "protected name in span" {
					_, props, err := db.ListProps(t.Context(), s.Key, access.includeSecret, access.role)
					if err != nil || len(props) != 0 {
						t.Fatalf("protected source archives: %+v (%v)", props, err)
					}
				}
				if opened, err := db.OpenProp(t.Context(), s.Key, archived.ID, access.includeSecret, access.role); !errors.Is(err, ErrPropSecret) {
					t.Fatalf("protected source opened: %+v (%v)", opened, err)
				}
			}
			if scenario == "concealed memory" {
				wave2SQL(t, db, `UPDATE prop_archives SET job_id=0 WHERE id=?`, archived.ID)
				_, props, err := db.ListProps(t.Context(), s.Key, true, role)
				if err != nil || len(props) != 0 {
					t.Fatalf("protected live source archives after clearing job_id: %+v (%v)", props, err)
				}
			}
		})
	}
}

func TestWave2PropsRC8RepeatCopyBindsPreviouslyUnmatchedTurn(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	source, turn := wave2PropFixture(t, db, "chat:rc8-copy-source", 7)
	const destination = "chat:rc8-copy-destination"
	job, items := detailSave(t, db, memory.SourceOf(source.Key, turn), wave2PropOutput)
	wave2MakeProp(t, db, wave2PropDraft(source, turn, job, "assistant", "rune"), "Original", items.Memories[0].ID, items.Names[0].ID, false)
	if result, err := db.ChatOperation("copy", source.Key, destination, false); err != nil || result.UnmatchedTurns != 1 {
		t.Fatalf("first copy: %+v (%v)", result, err)
	}
	_, list, err := db.ListProps(t.Context(), destination, true)
	if err != nil || len(list) != 1 || list[0].Locator.TurnID != 0 || list[0].Status == SourceAvailable {
		t.Fatalf("unmatched archive: %+v (%v)", list, err)
	}
	oldID := list[0].ID
	title := "Local title"
	if _, err := db.UpdateProp(t.Context(), destination, oldID, PropPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	_, destTurn := wave2PropFixture(t, db, destination, 22)
	for range 2 {
		if result, err := db.ChatOperation("copy", source.Key, destination, false); err != nil {
			t.Fatalf("repeat copy: %+v (%v)", result, err)
		}
		_, list, err = db.ListProps(t.Context(), destination, true)
		if err != nil || len(list) != 1 || list[0].ID != oldID || list[0].Title != title ||
			list[0].Locator.TurnID != destTurn.ID || list[0].Status != SourceAvailable {
			t.Fatalf("rebound archive: %+v (%v)", list, err)
		}
		wave2Count(t, db, `SELECT COUNT(*) FROM memories WHERE session_key=? AND CONCAT('M',id)=?`, 1, destination, list[0].MemoryID)
		wave2Count(t, db, `SELECT COUNT(*) FROM names WHERE session_key=? AND CONCAT('N',id)=?`, 1, destination, list[0].OwnerRef)
	}
	wave2OpenProp(t, db, destination, oldID, SourceAvailable, "😀글")
	wave2Count(t, db, `SELECT COUNT(*) FROM prop_archives WHERE session_key=? AND turn_id=0`, 0, destination)
}

func TestWave3RC8RepeatCopyRemapsSpoilerPlayer(t *testing.T) {
	db := testDB(t)
	source, turn := wave2PropFixture(t, db, "chat:rc8-role-source", 7)
	destination, _ := wave2PropFixture(t, db, "chat:rc8-role-destination", 22)
	extra := detailFixtureTurn(8, "An unmatched turn.")
	source = lifecycle.Restore(source.Key, []*lifecycle.Turn{turn, extra}, nil)
	detailSaveSession(t, db, source)
	_, items := detailSave(t, db, memory.SourceOf(source.Key, turn), wave2PropOutput)
	_, unmatched := detailSave(t, db, memory.SourceOf(source.Key, extra), `{"entities":[{"id":"n3","name":"Visitor","type":"person"}]}`)
	if result, err := db.ChatOperation("copy", source.Key, destination.Key, false); err != nil || result.CopiedTurns != 1 {
		t.Fatalf("first copy: %+v (%v)", result, err)
	}
	original := items.Names[0].ID
	var copied string
	if err := db.sql.QueryRow(`SELECT CONCAT('N',id) FROM names WHERE session_key=? AND name='Alice'`, destination.Key).Scan(&copied); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSpoilerPlayerRefs(t.Context(), source.Key, []string{original, unmatched.Names[0].ID}); err != nil {
		t.Fatal(err)
	}
	if result, err := db.ChatOperation("copy", source.Key, destination.Key, false); err != nil || result.CopiedTurns != 0 || result.ExistingTurns != 1 {
		t.Fatalf("repeat copy: %+v (%v)", result, err)
	}
	if refs, err := db.SpoilerPlayerRefs(t.Context(), destination.Key); err != nil || copied == original || !slices.Equal(refs, []string{copied}) {
		t.Fatalf("destination role %v (%v), want %s, source %s", refs, err, copied, original)
	}
}

func TestWave1RC8HonorificSpeechSubject(t *testing.T) {
	names := map[string]string{"N1": "도윤"}
	for _, tc := range []struct {
		body string
		want int
	}{
		{"도윤이 떠나자 선생님께서 암호를 말했다", 1},
		{"도윤이 떠나자 선생님께서는 암호를 말했다", 1},
		{"도윤이 떠나자 선생님께서도 암호를 말했다", 1},
		{"도윤이 떠나자 선생님께서만 암호를 말했다", 1},
		{`도윤이 "서진은 배신자"라는 소문을 전했으나 진위는 아직 확인하지 못했다.`, 0},
	} {
		m := memory.KnownMemory{Memory: memory.Memory{Kind: "event", Body: tc.body, Roles: &memory.Roles{Speaker: memory.Who{"N1"}}}}
		got := deliveryEcholessWith(m, names, nil)
		if len(got.Roles.Speaker) != tc.want {
			t.Errorf("%q: speakers %v, want %d", tc.body, got.Roles.Speaker, tc.want)
		}
	}
}

func TestWave1RC8KoreanRestrictiveMan(t *testing.T) {
	for text, want := range map[string]bool{"반지만 돌려준다": true, "한 사람만 이동": true, "기억했지만": false} {
		if got := carriesCondition(text); got != want {
			t.Errorf("carriesCondition(%q) = %t, want %t", text, got, want)
		}
	}
}
