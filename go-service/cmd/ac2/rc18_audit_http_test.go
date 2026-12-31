package main

import (
	"fmt"
	"slices"
	"testing"

	"archivecenter2/goservice/internal/store"
)

func TestRC18PropsHTTPRequiresBothFlagsToUnmaskSavedRole(t *testing.T) {
	h := hudFixture(t, "", 0)
	const chat = "rc18-prop-unmask"
	scope, _ := injectionSeed(t, h, chat)
	items := injectionSave(t, h.db, scope[1].Source, `{"entities":[{"id":"n1","name":"Viewer","type":"person"}],
		"memories":[{"id":"m1","kind":"fact","body":"The report was concealed.","hide_from":["n1"]}]}`)
	turnID := scope[1].OwnSource().Turn
	prop := rc16ArchiveAssistant(t, h, chat, turnID, store.Prop{Title: "Private archive", Secret: true, MemoryID: items["memories/0"]})
	rc2AuditRole(t, h, chat, items["entities/0"])
	handler := rc2AuditHandler(h, h.st)
	turnPath := fmt.Sprintf("/v2/props/turn-rows?chat_id=%s&turn_id=%d", chat, turnID)
	for _, query := range []string{"", "&include_secret=1", "&unmask_spoiler=1", "&include_secret=1&unmask_spoiler=1"} {
		t.Run(query, func(t *testing.T) {
			var result struct{ Rows []store.PropTurnRow }
			rc10HTTPRead(t, handler, turnPath+query, &result)
			path := rc17OpenPropPath(chat, prop.ID, query)
			if query != "&include_secret=1&unmask_spoiler=1" {
				rc17AssertPropList(t, handler, chat, query)
				rc2AuditGET(t, handler, path, 403)
				if len(result.Rows) != 0 {
					t.Errorf("masked turn exposed rows: %+v", result.Rows)
				}
				return
			}
			rc17AssertPropList(t, handler, chat, query, prop.ID)
			var opened store.OpenPropResult
			rc10HTTPRead(t, handler, path, &opened)
			if opened.Status != store.SourceAvailable || opened.Prop.ID != prop.ID || opened.Text == "" {
				t.Errorf("explicitly unmasked archive: %+v", opened)
			}
			if !slices.ContainsFunc(result.Rows, func(row store.PropTurnRow) bool {
				return row.RowKey == prop.Locator.RowKey && row.Text != ""
			}) {
				t.Errorf("explicitly unmasked turn omitted source row: %+v", result.Rows)
			}
		})
	}
}
