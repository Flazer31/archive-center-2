package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/store"
)

func rc20AssertPropHTTP(t *testing.T, handler http.Handler, chat, query string, prop store.Prop, visible bool) {
	t.Helper()
	var result struct{ Rows []store.PropTurnRow }
	path := fmt.Sprintf("/v2/props/turn-rows?chat_id=%s&turn_id=%d%s", chat, prop.Locator.TurnID, query)
	rc10HTTPRead(t, handler, path, &result)
	if got := slices.ContainsFunc(result.Rows, func(row store.PropTurnRow) bool {
		return row.RowRole == prop.Locator.RowRole && row.RowKey == prop.Locator.RowKey
	}); got != visible {
		t.Errorf("prop source row visible=%t, want %t", got, visible)
	}
	if visible {
		rc17AssertPropList(t, handler, chat, query, prop.ID)
		rc2AuditGET(t, handler, rc17OpenPropPath(chat, prop.ID, query), http.StatusOK)
	} else {
		rc17AssertPropList(t, handler, chat, query)
		rc2AuditGET(t, handler, rc17OpenPropPath(chat, prop.ID, query), http.StatusForbidden)
	}
}

func TestRC20LegacyMentionProtectsPropSourceHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc20-mention"
	scope, _ := injectionSeed(t, h, chat)
	conn := rc2AuditSQL(t)
	if _, err := conn.Exec(`ALTER TABLE memories AUTO_INCREMENT=7`); err != nil {
		t.Fatal(err)
	}
	prior := injectionSave(t, h.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"An entry was filed.","effects":[
		{"about":"n1","slot":"code","value":"PRIVATE43"}]}]}`)
	if prior["memories/0"] != "M7" {
		t.Fatalf("unexpected prior memory: %v", prior)
	}
	if _, err := conn.Exec(`INSERT INTO awareness(session_key,job_id,target,kind,who,part,q)
		SELECT session_key,job_id,'M7.1','hide_from',?,'','' FROM memories WHERE id=7`, prior["entities/0"]); err != nil {
		t.Fatal(err)
	}
	public := injectionSave(t, h.db, scope[1].Source, `{"memories":[{"id":"m1","kind":"fact","body":"A routine check."}]}`)
	prop := rc16ArchiveAssistant(t, h, chat, scope[1].OwnSource().Turn, store.Prop{Title: "Public archive"})
	handler := rc2AuditHandler(h, h.st)
	rc20AssertPropHTTP(t, handler, chat, "&include_secret=0", prop, true)
	if _, err := conn.Exec(`INSERT INTO mentions(session_key,job_id,target,q)
		SELECT session_key,job_id,?,'' FROM memories WHERE id=?`, " m07.01 ", public["memories/0"][1:]); err != nil {
		t.Fatal(err)
	}
	rc20AssertPropHTTP(t, handler, chat, "&include_secret=0", prop, false)
	rc2AuditRole(t, h, chat, prior["entities/0"])
	rc20AssertPropHTTP(t, handler, chat, "&include_secret=1", prop, false)
}

func TestRC20RelationAndLinkPropOwnersHTTP(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc20-prop-owners"
	scope, _ := injectionSeed(t, h, chat)
	conn := rc2AuditSQL(t)
	if _, err := conn.Exec(`ALTER TABLE memories AUTO_INCREMENT=7`); err != nil {
		t.Fatal(err)
	}
	prior := injectionSave(t, h.db, scope[0].Source, `{"entities":[
		{"id":"n1","name":"Viewer","type":"person"},{"id":"n2","name":"Clerk","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"An entry was filed.","effects":[
		{"about":"n2","slot":"code","value":"PRIVATE43"}]}]}`)
	viewer, clerk := prior["entities/0"], prior["entities/1"]
	if prior["memories/0"] != "M7" {
		t.Fatalf("unexpected prior memory: %v", prior)
	}
	if _, err := conn.Exec(`INSERT INTO name_relations(id,session_key,job_id,name_ref,same_as,how,q)
		SELECT 2,session_key,job_id,?,?,'disguise','' FROM memories WHERE id=7`, clerk, viewer); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO links(id,session_key,job_id,from_ref,rel,to_ref,q)
		SELECT 2,session_key,job_id,?,'follows',?,'' FROM memories WHERE id=7`, " m07.01 ", clerk); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO awareness(session_key,job_id,target,kind,who,part,q)
		SELECT session_key,job_id,'R2','hide_from',?,'','' FROM memories WHERE id=7
		UNION ALL SELECT session_key,job_id,'M7.1','hide_from',?,'','' FROM memories WHERE id=7`, viewer, viewer); err != nil {
		t.Fatal(err)
	}
	injectionSave(t, h.db, scope[1].Source, `{"memories":[{"id":"m1","kind":"fact","body":"A routine check."}]}`)
	prop := rc16ArchiveAssistant(t, h, chat, scope[1].OwnSource().Turn, store.Prop{Title: "Public archive"})
	handler := rc2AuditHandler(h, h.st)
	for _, mode := range []struct {
		label, query string
		role         bool
	}{
		{"public", "&include_secret=0", false},
		{"spoiler", "&include_secret=1", true},
	} {
		t.Run(mode.label, func(t *testing.T) {
			if mode.role {
				rc2AuditRole(t, h, chat, viewer)
			}
			for _, owner := range []string{"", "R2", " r02 ", "L2", " l02 "} {
				t.Run(owner, func(t *testing.T) {
					if _, err := conn.Exec(`UPDATE prop_archives SET owner_ref=? WHERE id=?`, owner, prop.ID); err != nil {
						t.Fatal(err)
					}
					rc20AssertPropHTTP(t, handler, chat, mode.query, prop, owner == "")
				})
			}
		})
	}
}
