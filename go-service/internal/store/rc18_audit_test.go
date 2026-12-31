package store

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"github.com/go-sql-driver/mysql"
)

func TestRC18PaddedEffectSubjectHidesPriorValues(t *testing.T) {
	for _, subject := range []string{"M07.01", "m07.01", "Viewer+M07.01"} {
		for _, literal := range []string{"731", "PRIVATE43"} {
			t.Run(subject+"/"+literal, func(t *testing.T) {
				db := testDB(t)
				const body, priorRef = "The code was updated.", "M7.1"
				s := lifecycle.Restore("chat:rc18-padded-effect", []*lifecycle.Turn{
					detailFixtureTurn(1, "The witness departs."), detailFixtureTurn(2, "The original code was filed."),
					detailFixtureTurn(3, body), detailFixtureTurn(4, "The original entry was sealed."),
				}, nil)
				detailSaveSession(t, db, s)
				wave2SQL(t, db, `ALTER TABLE memories AUTO_INCREMENT=7`)
				_, witness := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n2","name":"Off-turn Witness","type":"person"}]}`)
				_, prior := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
					"memories":[{"id":"m1","kind":"event","body":"The original code was filed.","effects":[
					{"about":"n1+%s","slot":"code","value":%q}]}]}`, witness.Names[0].ID, literal))
				if prior.Memories[0].EffectRef(0) != priorRef {
					t.Fatalf("expected predecessor %s, got %s", priorRef, prior.Memories[0].EffectRef(0))
				}
				_, current := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":%q,"effects":[
					{"about":%q,"slot":"code","before":%q,"delta":%q,"value":"PUBLIC44"},
					{"slot":"status","value":"reviewed"}]}]}`, body, priorRef, literal, "from "+literal))
				id := current.Memories[0].ID
				wave2SQL(t, db, `UPDATE memories SET detail=JSON_SET(detail,'$.effects[0].about',?) WHERE id=?`, subject, strings.TrimPrefix(id, "M"))
				wave2SQL(t, db, `UPDATE logical_turns SET off=TRUE WHERE session_key=? AND turn_id=1`, s.Key)

				role := rc9Player(t, db, s.Key, prior.Names[0].ID)
				if !role.Allows(priorRef) || role.AllowsTargetMeta(priorRef) {
					t.Fatal("fixture needs a readable coordinate with a concealed composite subject")
				}
				m := role.evaluator.book.byID[id]
				effect := m.Effects[0]
				if effect.About != subject || effect.Before != literal || len(effect.Was)+len(m.Was) != 0 {
					t.Fatalf("fixture needs the edited coordinate and prior value without a was edge: %+v", effect)
				}
				if role.evaluator.beforeAllowed(m, effect, RecordProtection{}, role) {
					t.Error("spoiler role allowed the concealed prior value")
				}
				detail, masked, err := db.ReadSpoilerMemoryDetail(s.Key, 3, id, "", 20, role)
				if err != nil || masked || !slices.ContainsFunc(detail.Memory.Effects, func(e memory.Effect) bool { return e.Value == "reviewed" }) {
					t.Fatalf("expected the independent effect in the spoiler role detail: %+v, masked=%t, err=%v", detail, masked, err)
				}
				for _, effect := range detail.Memory.Effects {
					if strings.Contains(effect.Before+effect.Delta, literal) {
						t.Errorf("spoiler role detail exposed the concealed prior value: %+v", effect)
					}
				}

				detailSave(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":["Guard"]}]}`, priorRef))
				d := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: body, Chars: 4000, Only: map[string]bool{id: true}})
				if !slices.Contains(d.IDs, id) || !strings.Contains(d.PDFBlock, "PUBLIC44") || strings.Contains(d.PDFBlock, literal) {
					t.Errorf("public delivery should retain the new value and omit the prior value: %q", d.PDFBlock)
				}
			})
		}
	}
}

func TestRC18PropsReadSavedRoleAndDataInOneSnapshot(t *testing.T) {
	for _, read := range []string{"list", "open", "turn rows"} {
		t.Run(read, func(t *testing.T) {
			db := testDB(t)
			ctx := t.Context()
			wave2SetPropsEnabled(t, db, true)
			s, turn := wave2PropFixture(t, db, "chat:rc18-prop-snapshot", 7)
			job, items := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
				"memories":[{"id":"m1","kind":"fact","body":"The report was filed."}]}`)
			viewer, id := items.Names[0].ID, items.Memories[0].ID
			p := wave2MakeProp(t, db, wave2PropDraft(s, turn, job, "assistant", "rune"), "Old archive", id, "", false)
			if err := db.SetAwarenessViewsEnabled(ctx, true); err != nil {
				t.Fatal(err)
			}
			if err := db.SetSpoilerPlayerRefs(ctx, s.Key, []string{viewer}); err != nil {
				t.Fatal(err)
			}
			cfg, err := mysql.ParseDSN(dbDSNForTest(t))
			if err != nil {
				t.Fatal(err)
			}
			connector, err := mysql.NewConnector(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var newID int64
			probe := &rc15SnapshotProbe{beforeRoleRead: func() error {
				// The props setting has pinned the reader's snapshot. Conceal the
				// memory and add a linked archive in one concurrent commit.
				tx, err := db.sql.BeginTx(ctx, nil)
				if err != nil {
					return err
				}
				defer tx.Rollback()
				if _, err := tx.Exec(`INSERT INTO awareness (session_key,job_id,target,kind,who,via,from_who,extent,part,ref,q)
					VALUES (?,?,?,'hide_from',?,'','','','','','')`, s.Key, job.ID, id, viewer); err != nil {
					return err
				}
				added := p
				added.Title = "New archive"
				newID, err = insertProp(ctx, tx, added)
				if err != nil {
					return err
				}
				return tx.Commit()
			}}
			traced := &DB{sql: sql.OpenDB(rc15SnapshotConnector{Connector: connector, probe: probe})}
			defer traced.Close()
			for _, reader := range []*DB{traced, db} {
				old := reader == traced
				switch read {
				case "list":
					enabled, list, err := reader.ListPropsForSavedRole(ctx, s.Key, true, true)
					if err != nil || !enabled || old && (len(list) != 1 || list[0].ID != p.ID || list[0].Status != SourceAvailable) || !old && len(list) != 0 {
						t.Errorf("list, old snapshot=%t: %+v (%v)", old, list, err)
					}
				case "open":
					opened, err := reader.OpenPropForSavedRole(ctx, s.Key, p.ID, true, true)
					if old && (err != nil || opened.Status != SourceAvailable || opened.Text != string([]rune(wave2PropText)[1:3])) || !old && !errors.Is(err, ErrPropSecret) {
						t.Errorf("open, old snapshot=%t: %+v (%v)", old, opened, err)
					}
				case "turn rows":
					rows, err := reader.PropTurnRowsForSavedRole(ctx, s.Key, turn.ID, true, true)
					if err != nil || old && !slices.ContainsFunc(rows, func(row PropTurnRow) bool { return row.RowRole == "assistant" && row.Text == wave2PropText }) || !old && len(rows) != 0 {
						t.Errorf("turn rows, old snapshot=%t: %+v (%v)", old, rows, err)
					}
				}
			}
			wantOpts := driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead), ReadOnly: true}
			if probe.begins != 1 || probe.roleReads != 1 || probe.outsideRead || probe.opts != wantOpts {
				t.Errorf("incorrect transaction boundaries: begins=%d role reads=%d outside read=%t options=%+v", probe.begins, probe.roleReads, probe.outsideRead, probe.opts)
			}
			_, list, err := db.ListPropsForSavedRole(ctx, s.Key, true, false)
			if err != nil || newID == 0 || len(list) != 2 || list[0].ID != p.ID || list[1].ID != newID {
				t.Errorf("unmasked list did not observe the committed archive: %+v (%v)", list, err)
			}
		})
	}
}

func TestRC18PropOverlapVerifiesLiveSpanAcrossRevisions(t *testing.T) {
	for _, tc := range []struct {
		name, original, edited, text  string
		secretStart, secretEnd, start int
		end                           int
		blocked                       bool
	}{
		{"appended suffix", "SECRET public", "SECRET public!", "public", 0, 6, 7, 13, false},
		{"shifted secret", "Intro. PRIVATE43 tail", "Longer intro text. PRIVATE43 tail", "PRIVATE43", 7, 16, 19, 28, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			ctx := t.Context()
			wave2SetPropsEnabled(t, db, true)
			turn := detailFixtureTurn(2, "The account was recorded.")
			reply := turn.Responses[0]
			reply.Revisions[0].Data = tc.original
			s := lifecycle.Restore("chat:rc18-overlap", []*lifecycle.Turn{detailFixtureTurn(1, "A viewer arrives."), turn}, nil)
			detailSaveSession(t, db, s)
			_, people := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Viewer","type":"person"}]}`)
			const output = `{"memories":[{"id":"m1","kind":"fact","body":"Public notes were filed."}]}`
			job, _ := detailSave(t, db, turnSource(s, 1), output)
			loc := wave2PropDraft(s, turn, job, "assistant", "utf16")
			loc.Start, loc.End = tc.secretStart, tc.secretEnd
			secret := wave2MakeProp(t, db, loc, "Private selection", "", "", true)

			reply.Revisions = append(reply.Revisions, lifecycle.Revision{Seq: 2, Data: tc.edited, GenerationID: reply.Gen})
			detailSaveSession(t, db, s)
			job, _ = detailSave(t, db, turnSource(s, 1), output)
			role := rc9Player(t, db, s.Key, people.Names[0].ID)
			for _, unit := range []string{"utf16", "rune"} {
				t.Run(unit, func(t *testing.T) {
					loc := wave2PropDraft(s, turn, job, "assistant", unit)
					loc.Start, loc.End = tc.start, tc.end
					p := wave2MakeProp(t, db, loc, "Public selection", "", "", false)
					if p.Locator.RevisionID == secret.Locator.RevisionID {
						t.Fatal("fixture needs archives from different revisions of the same row")
					}
					wave2OpenProp(t, db, s.Key, p.ID, SourceAvailable, tc.text)
					for _, viewer := range []*SpoilerRole{nil, role} {
						includeSecret := viewer != nil
						_, list, err := db.ListProps(ctx, s.Key, includeSecret, viewer)
						listed := slices.ContainsFunc(list, func(item PropListItem) bool {
							return item.ID == p.ID && item.Status == SourceAvailable
						})
						if err != nil || listed == tc.blocked || slices.ContainsFunc(list, func(item PropListItem) bool { return item.ID == secret.ID }) {
							t.Errorf("list, saved role=%t: %+v (%v)", includeSecret, list, err)
						}
						opened, err := db.OpenProp(ctx, s.Key, p.ID, includeSecret, viewer)
						if tc.blocked && (!errors.Is(err, ErrPropSecret) || opened.Text != "") ||
							!tc.blocked && (err != nil || opened.Status != SourceAvailable || opened.Text != tc.text) {
							t.Errorf("open, saved role=%t: %+v (%v)", includeSecret, opened, err)
						}
					}
				})
			}
		})
	}
}

func TestRC18PropOverlapFailsClosedWithoutLiveRow(t *testing.T) {
	for _, unit := range []string{"utf16", "rune"} {
		secret := Prop{ID: 1, Secret: true, Locator: SourceLocator{TurnID: 1, RowRole: "assistant", RowKey: "a1",
			SpanUnit: unit, Start: 0, End: 6, ContentHash: sourceHash("SECRET")}}
		candidate := Prop{ID: 2, Locator: SourceLocator{TurnID: 1, RowRole: "assistant", RowKey: "a1",
			SpanUnit: unit, Start: 7, End: 13, ContentHash: sourceHash("public")}}
		if !protectedPropOverlap(candidate, []Prop{secret}, memory.Source{}, false, nil, nil) {
			t.Errorf("missing row was treated as disjoint for %s", unit)
		}
	}
}
