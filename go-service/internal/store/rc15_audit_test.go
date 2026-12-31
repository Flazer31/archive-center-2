package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"github.com/go-sql-driver/mysql"
)

func TestRC15ConcealedSiblingPriorValues(t *testing.T) {
	for _, about := range []string{"", "n2"} {
		for _, literal := range []string{"731", "PRIVATE43"} {
			t.Run(about+"/"+literal, func(t *testing.T) {
				db := testDB(t)
				const body, value = "The code was updated.", "CURRENT_CODE"
				s := lifecycle.Restore("chat:rc15-siblings", []*lifecycle.Turn{
					detailFixtureTurn(1, body), detailFixtureTurn(2, "The record was reviewed."),
				}, nil)
				detailSaveSession(t, db, s)
				_, first := detailSave(t, db, turnSource(s, 0), fmt.Sprintf(`{"entities":[
					{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Scout","type":"person"},
					{"id":"n3","name":"Guard","type":"person"}],
					"memories":[{"id":"m1","kind":"event","body":%q,"effects":[
					{"about":"n2","slot":"code","value":%q},
					{"about":%q,"slot":"code","before":%q,"delta":%q,"value":%q}]}]}`,
					body, literal, about, literal, "from "+literal, value))
				id, viewer, guard := first.Memories[0].ID, first.Names[0].ID, first.Names[2].ID
				detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
					{"ref":%q,"hide_from":[%q]},{"ref":%q,"knows":[{"who":%q}]}]}`, id+".1", guard, id, viewer))
				if _, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil {
					t.Fatal(err)
				}
				d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: body, Chars: 3000, Secret: 3000})
				if err != nil {
					t.Fatal(err)
				}
				index := slices.Index(d.IDs, id)
				if index < 0 {
					t.Fatalf("delivery omitted parent: %+v", d.IDs)
				}
				if strings.Contains(d.PDFBlock, literal) {
					t.Errorf("public delivery disclosed the concealed value: %q", d.PDFBlock)
				}
				for _, rendered := range []string{d.Block, d.WholeLine(index)} {
					if !strings.Contains(rendered, "code -> "+value) || strings.Contains(rendered, "from "+literal) {
						t.Errorf("delivery did not strip the visible effect's historical fields: %q", rendered)
					}
				}
				role := rc9Player(t, db, s.Key, viewer)
				if !role.Allows(id) || role.AllowsAwarenessTarget(id+".1") || !role.AllowsAwarenessTarget(id+".2") {
					t.Fatal("fixture needs a readable parent with one visible effect")
				}
				detail, masked, err := db.ReadSpoilerMemoryDetail(s.Key, 1, id, "", 20, role)
				if err != nil || masked || len(detail.Memory.Effects) != 1 {
					t.Fatalf("projected detail: %+v, masked=%t, err=%v", detail, masked, err)
				}
				effect := detail.Memory.Effects[0]
				if effect.EffectUID != 2 || effect.Value != value || effect.Before != "" || effect.Delta != "" {
					t.Errorf("projected effect contains sibling history: %+v", effect)
				}
			})
		}
	}
}

func TestRC15DetailRejectedFactProtectsPropsAndOriginals(t *testing.T) {
	db := testDB(t)
	wave2SetPropsEnabled(t, db, true)
	off := detailFixtureTurn(1, "A source leaves the story.")
	parent := detailFixtureTurn(2, "A result was recorded.")
	fact := detailFixtureTurn(3, "Sensitive dialogue for the result.")
	public := detailFixtureTurn(4, "An ordinary entry.")
	s := lifecycle.Restore("chat:rc15-props", []*lifecycle.Turn{off, parent, fact, public}, nil)
	detailSaveSession(t, db, s)
	_, offItems := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Off-turn witness","type":"person"}]}`)
	_, prior := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A result was recorded.","effects":[{"about":"n1+%s","slot":"code","value":"Hidden result"}]}]}`, offItems.Names[0].ID))
	effect := prior.Memories[0].ID + ".1"
	job, items := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":%q,"body":"A result was discussed."}]}`, effect))
	detailSave(t, db, turnSource(s, 3), `{"memories":[{"id":"m1","kind":"fact","body":"An ordinary entry."}]}`)
	if _, err := db.sql.Exec(`UPDATE logical_turns SET off=TRUE WHERE session_key=? AND turn_id=?`, s.Key, off.ID); err != nil {
		t.Fatal(err)
	}
	role := rc9Player(t, db, s.Key, prior.Names[0].ID)
	m := items.Memories[0]
	if m.About != effect || !role.Allows(m.ID) || role.AllowsAwarenessTarget(effect) ||
		role.AllowsMemoryDetail(MemoryDetail{ID: m.ID, Memory: m.Memory}) || role.RedactsPriorValues(m.ID) {
		t.Fatal("fixture needs a fact rejected only by its full detail")
	}
	rc10HiddenTurnAndArchive(t, db, s, fact, job, role)
	pages := [2]ComparePage{{TurnAfter: parent.ID}, {TurnAfter: parent.ID}}
	result, err := db.CompareChats(t.Context(), s.Key, s.Key, pages, [2]*SpoilerRole{nil, role})
	if err != nil {
		t.Fatal(err)
	}
	if len(result[0].Originals) != 2 || result[0].Originals[0]["turn_id"] != fact.ID ||
		len(result[1].Originals) != 1 || result[1].Originals[0]["turn_id"] != public.ID {
		t.Errorf("originals should omit only the detail-rejected fact's turn under the role: %+v", result)
	}
}

func TestRC15CompareReadsSavedRolesAndDataInOneSnapshot(t *testing.T) {
	db := testDB(t)
	const left, right = "chat:rc15-snapshot-left", "chat:rc15-snapshot-right"
	for _, chat := range []string{left, right} {
		s := lifecycle.Restore(chat, []*lifecycle.Turn{detailFixtureTurn(1, "Original dialogue.")}, nil)
		detailSaveSession(t, db, s)
		_, items := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
			"memories":[{"id":"m1","kind":"fact","body":"Only the old role hides this.","hide_from":["n1"]}]}`)
		if err := db.SetSpoilerPlayerRefs(t.Context(), chat, []string{items.Names[0].ID}); err != nil {
			t.Fatal(err)
		}
		if err := db.SetChatLabel(chat, "", "Before update"); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetAwarenessViewsEnabled(t.Context(), true); err != nil {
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
	probe := &rc15SnapshotProbe{}
	probe.beforeRoleRead = func() error {
		// Commit on a separate connection after compare established its view,
		// before either side has read the saved role or evaluated protection.
		tx, err := db.sql.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`DELETE FROM chat_spoiler_roles WHERE session_key IN (?,?)`, left, right); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE chat_labels SET chat_name='After update' WHERE session_key IN (?,?)`, left, right); err != nil {
			return err
		}
		return tx.Commit()
	}
	traced := &DB{sql: sql.OpenDB(rc15SnapshotConnector{Connector: connector, probe: probe})}
	defer traced.Close()
	result, err := traced.CompareChatsForSavedRoles(t.Context(), left, right, [2]ComparePage{})
	if err != nil {
		t.Fatal(err)
	}
	if probe.begins != 1 || probe.roleReads != 2 || probe.outsideRead || probe.opts != (driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead), ReadOnly: true}) {
		t.Errorf("compare used incorrect read transaction boundaries: %+v", probe)
	}
	for _, side := range result {
		if side.ChatName != "Before update" || side.Memories["total"] != 0 || len(side.Originals) != 0 {
			t.Errorf("comparison mixed old and new state: %+v", side)
		}
	}
	current, err := db.CompareChatsForSavedRoles(t.Context(), left, right, [2]ComparePage{})
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range current {
		if side.ChatName != "After update" || side.Memories["total"] != 1 || len(side.Originals) != 1 {
			t.Errorf("fresh snapshot did not observe the committed concurrent change: %+v", side)
		}
	}
}

type rc15SnapshotProbe struct {
	begins, roleReads int
	outsideRead       bool
	opts              driver.TxOptions
	beforeRoleRead    func() error
}

type rc15SnapshotConnector struct {
	driver.Connector
	probe *rc15SnapshotProbe
}

func (c rc15SnapshotConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &rc15SnapshotConn{Conn: conn, probe: c.probe}, nil
}

type rc15SnapshotConn struct {
	driver.Conn
	probe *rc15SnapshotProbe
	begun bool
}

func (c *rc15SnapshotConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	if err == nil {
		c.begun = true
		c.probe.begins++
		c.probe.opts = options
	}
	return tx, err
}

func (c *rc15SnapshotConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.probe.outsideRead = c.probe.outsideRead || !c.begun
	if strings.Contains(query, "FROM chat_spoiler_roles WHERE") {
		c.probe.roleReads++
		if c.probe.roleReads == 1 {
			if err := c.probe.beforeRoleRead(); err != nil {
				return nil, err
			}
		}
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
