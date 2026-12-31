package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestWave3AwarenessDeliveryParity(t *testing.T) {
	// Reuse the MariaDB controls which verify the actual delivery lanes and
	// output for concealed aliases, omitted basis, pins and both placements.
	t.Run("shared_book", TestWave1AwarenessMatchesDeliverMariaDB)
	t.Run("parent_completion", TestWave1AwarenessParentCompletionMariaDB)
	for _, edge := range []string{"direct", "was", "basis", "below", "at"} {
		t.Run(edge, func(t *testing.T) {
			db := testDB(t)
			scope, input, id := awareness18Scene(t, db, edge, "", "", false, false)
			view, err := db.awarenessSnapshot(scope)
			if err != nil {
				t.Fatal(err)
			}
			p, ok := view.Evaluator.Project(id, nil, nil, AwarenessPlacement{})
			got := bundleDelivery(t, db, scope, DeliveryRequest{Input: "은열쇠와 창고의 상태는?", Payload: printsOf(input), Chars: 4000, Secret: 4000})
			if !ok || !p.Protection.Protected() || !slices.Contains(got.IDs, id) || p.Protection.Retained != got.SecretIDs[id] {
				t.Fatalf("%s: view %+v, delivered %v, retained %+v", id, p.Protection, got.IDs, got.SecretIDs)
			}
		})
	}
}

func TestWave3TurnAwarenessMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, first := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Mina","type":"person"},{"id":"n2","name":"Theo","type":"person"}],"memories":[
		{"id":"m1","kind":"fact","body":"CIPHER_NIGHTFALL","q":"CIPHER_QUOTE","hide_from":["n1"]},
		{"id":"m2","kind":"event","body":"Public practice"}]}`)
	secret, public, mina, theo := first.Memories[0].ID, first.Memories[1].ID, first.Names[0].ID, first.Names[1].ID
	disclose := func(pos int, ref, who, via, extent string) {
		t.Helper()
		detailSave(t, db, turnSource(s, pos), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":%q,"extent":%q,"q":"SECRET_EVIDENCE","part":"SECRET_PART"}]}]}`, ref, who, via, extent))
	}
	disclose(1, secret, mina, "추측", "부분")
	disclose(2, secret, mina, "전언", "부분")
	disclose(3, secret, mina, "직접", "전부")
	disclose(4, secret, mina, "직접", "전부")
	disclose(5, public, theo, "직접", "전부")
	for i, want := range []struct{ before, after, via, extent string }{
		{}, {"concealed", "partial", "guess", "partial"}, {}, {"partial", "confirmed", "direct", "full"}, {}, {},
	} {
		src := turnSource(s, i)
		diff, err := db.ReadTurnAwarenessDiff(t.Context(), s.Key, src.Turn)
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(diff)
		for _, text := range []string{"CIPHER_NIGHTFALL", "CIPHER_QUOTE", "SECRET_EVIDENCE", "SECRET_PART"} {
			if strings.Contains(string(wire), text) {
				t.Fatalf("turn %d leaked %q: %s", i, text, wire)
			}
		}
		if diff.Turn != i+1 || diff.TurnID != src.Turn {
			t.Fatalf("wrong target: %+v", diff)
		}
		if want.after == "" {
			if len(diff.Items) != 0 {
				t.Fatalf("turn %d invented knowledge: %+v", i, diff)
			}
			continue
		}
		if len(diff.Items) != 1 {
			t.Fatalf("turn %d: %+v", i, diff)
		}
		item := diff.Items[0]
		if item.PersonRef != mina || item.TargetID != secret || item.BeforeState != want.before ||
			item.AfterState != want.after || item.Via != want.via || item.Extent != want.extent ||
			item.Locator.TurnID != src.Turn || item.Locator.SourceKey != src.Key() {
			t.Fatalf("turn %d item %+v, want %+v", i, item, want)
		}
	}
	view, err := db.ReadAwareness(t.Context(), s.Key)
	if err != nil {
		t.Fatal(err)
	}
	known, unknown := view.CharacterKnowledge(mina, true, NewSpoilerRole(view.Evaluator, []string{theo}))
	if len(known) != 1 || len(unknown) != 0 || known[0].State != "confirmed" ||
		known[0].Via != "direct" || known[0].Extent != "full" || known[0].Turn != 0 ||
		known[0].TargetID != "" || known[0].Locator != nil || known[0].Preview != "" {
		t.Fatalf("audit: %+v %+v", known, unknown)
	}
	known, _ = view.CharacterKnowledge(mina, true, NewSpoilerRole(view.Evaluator, []string{mina}))
	if len(known) != 1 || known[0].Preview != "CIPHER_NIGHTFALL" || known[0].TargetID != secret ||
		known[0].Turn != 4 || known[0].Locator == nil || known[0].Locator.TurnID != turnSource(s, 3).Turn {
		t.Fatalf("authorized preview: %+v", known)
	}
	_, nobody := view.CharacterKnowledge(theo, false, nil)
	if len(nobody) != 1 || nobody[0].Preview != "" || nobody[0].State != "absent" {
		t.Fatalf("unknown: %+v", nobody)
	}

	// A branch shares the prefix only. The discarded parent disclosure
	// and the child's answer use different generation sources.
	old := s.ActiveTurns()[3]
	replacement := lifecycle.Revision{Seq: 2, Data: "Rerolled without disclosure", GenerationID: "wave3-reroll"}
	old.Responses[0].Gen = replacement.GenerationID
	old.Responses[0].Revisions = append(old.Responses[0].Revisions, replacement)
	detailSaveSession(t, db, s)
	diff, err := db.ReadTurnAwarenessDiff(t.Context(), s.Key, old.ID)
	if err != nil || len(diff.Items) != 0 {
		t.Fatalf("rerolled: %+v %v", diff, err)
	}
	base := s.ActiveTurns()[1]
	src := memory.SourceOf(s.Key, base)
	wire, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	copyTurn, childTurn := detailFixtureTurn(20, "copied"), detailFixtureTurn(21, "child disclosure")
	child := lifecycle.Restore("chat:wave3-child", []*lifecycle.Turn{copyTurn, childTurn}, nil)
	child.BranchOf = [2]string{s.Key, base.Responses[0].Key}
	child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{copyTurn.ID: {Own: memory.WholeSourceOf(child.Key, copyTurn).Key(), Source: string(wire)}})
	// Attach the first turn, which is earlier than the child's copied turn.
	past, _ := json.Marshal(turnSource(s, 0))
	detailSaveSession(t, db, child)
	if err := db.SetPast(child.Key, []lifecycle.PastTurn{{From: s.Key, Source: string(past)}}); err != nil {
		t.Fatal(err)
	}
	detailSave(t, db, memory.SourceOf(child.Key, childTurn), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"직접","extent":"전부"}]}]}`, secret, mina))
	diff, err = db.ReadTurnAwarenessDiff(t.Context(), child.Key, childTurn.ID)
	if err != nil || len(diff.Items) != 1 || diff.Items[0].BeforeState != "partial" || diff.Items[0].AfterState != "confirmed" ||
		diff.Items[0].Locator.SourceSession != child.Key {
		t.Fatalf("child scope: %+v %v", diff, err)
	}

	detailSave(t, db, turnSource(s, 6), fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, secret, mina))
	disclose(7, secret, mina, "직접", "전부")
	diff, err = db.ReadTurnAwarenessDiff(t.Context(), s.Key, turnSource(s, 7).Turn)
	if err != nil || len(diff.Items) != 1 || diff.Items[0].BeforeState != "concealed" || diff.Items[0].AfterState != "confirmed" {
		t.Fatalf("re-confirmation after a new boundary: %+v %v", diff, err)
	}
}

func TestWave3SpoilerLifecycleV20(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	source, turn := wave2PropFixture(t, db, "chat:wave3-source", 7)
	copyChat, _ := wave2PropFixture(t, db, "chat:wave3-copy", 22)
	moveChat, _ := wave2PropFixture(t, db, "chat:wave3-move", 41)
	_, items := detailSave(t, db, memory.SourceOf(source.Key, turn), wave2PropOutput)
	keep, merge := items.Names[0].ID, items.Names[1].ID
	// Simulate a pre-Wave 3 installation already stamped at v20.
	wave2SQL(t, db, `DROP TABLE chat_spoiler_roles`)
	for range 2 {
		if err := MigrateToV20(ctx, dbDSNForTest(t), OpenOptions{}); err != nil {
			t.Fatal(err)
		}
		wave2Count(t, db, `SELECT schema_version FROM ac2_schema_meta WHERE id=1`, 20)
		wave2Count(t, db, `SELECT COUNT(*) FROM chat_spoiler_roles`, 0)
	}
	assertRole := func(chat string, want ...string) {
		t.Helper()
		got, err := db.SpoilerPlayerRefs(ctx, chat)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: refs %v, error %v, want %v", chat, got, err, want)
		}
	}
	if err := db.SetSpoilerPlayerRefs(ctx, source.Key, []string{merge, keep, merge}); err != nil {
		t.Fatal(err)
	}
	assertRole(source.Key, merge, keep)
	// The merge preview includes the role's cross-chat reference.
	wave2SQL(t, db, `INSERT INTO chat_spoiler_roles(session_key,name_ref) VALUES (?,?)`, "chat:preview", merge)
	preview, err := db.PreviewMergeNames(source.Key, keep, merge)
	if err != nil || preview.Counts["other_sessions"].Count == nil || *preview.Counts["other_sessions"].Count != 1 {
		t.Fatalf("role missing from merge preview: %+v %v", preview, err)
	}
	if _, err := db.MergeNames(source.Key, keep, merge); err != nil {
		t.Fatal(err)
	}
	assertRole(source.Key, keep)
	assertRole("chat:preview", keep)
	for _, c := range []struct{ op, to string }{{"copy", copyChat.Key}, {"move", moveChat.Key}} {
		if _, err := db.ChatOperation(c.op, source.Key, c.to, false); err != nil {
			t.Fatal(err)
		}
		var mergeID int64
		var copiedKeep, copiedMerge string
		if err := db.sql.QueryRow(`SELECT id,keep_ref,merge_ref FROM name_merges WHERE session_key=? AND undone_at IS NULL`, c.to).
			Scan(&mergeID, &copiedKeep, &copiedMerge); err != nil {
			t.Fatal(err)
		}
		if copiedKeep == keep || copiedMerge == merge {
			t.Fatal("role was not copied to destination IDs")
		}
		assertRole(c.to, copiedKeep)
		if _, err := db.UnmergeNames(c.to, mergeID); err != nil {
			t.Fatal(err)
		}
		assertRole(c.to, copiedMerge, copiedKeep)
	}
	assertRole(source.Key)
	if _, err := db.ChatOperation("delete", copyChat.Key, "", false); err != nil {
		t.Fatal(err)
	}
	assertRole(copyChat.Key)
	if err := db.ResetData(ctx); err != nil {
		t.Fatal(err)
	}
	wave2Count(t, db, `SELECT COUNT(*) FROM chat_spoiler_roles`, 0)
	wave2Count(t, db, `SELECT COUNT(*) FROM name_ref_changes WHERE row_table='chat_spoiler_roles'`, 0)
}

func TestWave3EffectKnowledgeMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, items := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","name":"Mina","type":"person"},{"id":"n2","name":"Theo","type":"person"}],
		"memories":[{"id":"m1","kind":"event","body":"A ledger was updated.","effects":[{"about":"n2","slot":"balance","value":"60"}]}]}`)
	person, effect := items.Names[0].ID, items.Memories[0].ID+".1"
	detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[{"ref":%q,"hide_from":[%q]}]}`, effect, person))
	detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q,"via":"직접","extent":"전부"}]}]}`, effect, person))
	diff, err := db.ReadTurnAwarenessDiff(t.Context(), s.Key, turnSource(s, 2).Turn)
	if err != nil || len(diff.Items) != 1 || diff.Items[0].TargetID != effect || diff.Items[0].TargetKind != "effect" ||
		diff.Items[0].BeforeState != "concealed" || diff.Items[0].AfterState != "confirmed" {
		t.Fatalf("effect disclosure: %+v %v", diff, err)
	}
}

func TestWave3DeliveryDoesNotReadRole(t *testing.T) {
	db := testDB(t)
	reader, meter := wave2Meter(t)
	s := p1Scene(t, db)
	_, items := detailSave(t, db, turnSource(s, 0), `{"entities":[{"id":"n1","type":"person","name":"Mina"}],"memories":[{"id":"m1","kind":"event","body":"Silent plan","hide_from":["n1"]}]}`)
	deliver := func() Delivery {
		t.Helper()
		got := p1Delivery(t, reader, s, 4000, items.Memories[0])
		return got
	}
	before := deliver()
	rawBefore, _ := json.Marshal(before)
	queryCount := len(meter.queries)
	if err := db.SetSpoilerPlayerRefs(t.Context(), s.Key, []string{items.Names[0].ID}); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		if err := db.SetAwarenessViewsEnabled(t.Context(), enabled); err != nil {
			t.Fatal(err)
		}
		*meter = traceReadMeter{}
		got := deliver()
		raw, _ := json.Marshal(got)
		if string(rawBefore) != string(raw) || before.PDFBlock != got.PDFBlock || before.RetainedBlock != got.RetainedBlock {
			t.Fatalf("deliver differs with enabled=%t", enabled)
		}
		if len(meter.queries) != queryCount {
			t.Fatalf("delivery SQL count changed from %d to %d", queryCount, len(meter.queries))
		}
		for _, q := range meter.queries {
			if strings.Contains(q, "chat_spoiler_roles") || strings.Contains(q, awarenessViewsSetting) {
				t.Fatalf("delivery checked role or view setting: %s", q)
			}
		}
		refs, err := db.SpoilerPlayerRefs(t.Context(), s.Key)
		if err != nil || !slices.Equal(refs, []string{items.Names[0].ID}) {
			t.Fatalf("toggle changed role: %v %v", refs, err)
		}
	}
}
