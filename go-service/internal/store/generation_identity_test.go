package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func TestGenerationIdentityReferenceSlots(t *testing.T) {
	output := parse(t, `{"entities":[{"name":"A","same_as":"n42","knows":[{"who":"N5","ref":"M61.2"}]}],
		"memories":[{"id":"m1","kind":"view","about":"M37+M38","basis":{"from":"N7,N9","ref":"M012.4"},
			"effects":[{"about":"M50","was":"m19.2"}],"unlike":["M16"]}],
		"links":[{"from":"M37","to":"M99"}],"body_events":[{"kind":"pregnancy_confirmed","who":"N41","knows":[{"who":"N6","ref":"M18"}]}]}`)
	got := outputIdentityReferences(output)
	slices.Sort(got.names)
	slices.Sort(got.memories)
	if !got.matchNames || !slices.Equal(got.names, []int64{5, 6, 7, 9, 41, 42}) ||
		!slices.Equal(got.memories, []int64{12, 16, 18, 19, 37, 38, 50, 61, 99}) {
		t.Fatalf("identity references %+v", got)
	}
}

func TestGenerationIdentityNarrowMembership(t *testing.T) {
	db := testDB(t)
	const turns = 5001
	const session = "chat:identity-scale"
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var rows []any
	var scope []memory.ScopedTurn
	for i := 1; i <= turns; i++ {
		src := memory.Source{Session: session, Turn: i}
		scope = append(scope, memory.ScopedTurn{Source: src})
		rows = append(rows, i, session, i, src.Key(), "{}", "done", "2026-01-01")
	}
	if err := insertRows(tx, "gen_jobs (job_id,session_key,turn_id,source_key,source,state,created_at)", 7, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO logical_turns(session_key,turn_id,greeting,confirmed,inactive,off)
		SELECT ?,seq,0,1,0,0 FROM seq_1_to_5001`, session); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO memories(id,session_key,job_id,kind,body,q,detail)
		SELECT seq,?,seq,'fact','','','{}' FROM seq_1_to_5001`, session); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO names(id,session_key,job_id,name,q)
		VALUES (1,?,1,'earlier',''),(2,?,5001,'future','')`, session, session); err != nil {
		t.Fatal(err)
	}
	j := Job{Session: session, Turn: turns}
	_, full, err := generationIdentities(tx, j, scope, true)
	if err != nil {
		t.Fatal(err)
	}
	refs := []string{"m1.7", "M0001", "m5001", "M0005001", "n1", "N02", "n2"}
	out := memory.Output{Memories: []memory.Memory{{Was: refs}}}
	requested := outputIdentityReferences(out)
	short, handled, err := identityScopeForOutput(tx, j, requested)
	if err != nil || !handled || len(short) != 1 || short[0].Source.Turn != 1 {
		t.Fatalf("narrow source scope: %d turns, handled %t (%v)", len(short), handled, err)
	}
	_, narrow, err := generationIdentities(tx, j, short, true, requested)
	if err != nil {
		t.Fatal(err)
	}
	wideResolver, narrowResolver := resolver{persistent: full}, resolver{persistent: narrow}
	if got, want := narrowResolver.list(refs), wideResolver.list(refs); !reflect.DeepEqual(got, want) ||
		!reflect.DeepEqual(narrowResolver.notes, wideResolver.notes) {
		t.Fatalf("narrow %v %v vs full %v %v", got, narrowResolver.notes, want, wideResolver.notes)
	}
	if len(full) != turns || !reflect.DeepEqual(narrow, map[string]bool{"M1": true, "N1": true}) {
		t.Fatalf("wide IDs = %d, narrow IDs = %v", len(full), narrow)
	}
}

func TestGenerationRemakeDropsFutureCanonicalReferences(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:causal-remake", "first", "second", "third")
	u2Save(t, db, s, 0, `{"memories":[{"id":"m1","kind":"fact","body":"first record"},{"id":"m2","kind":"fact","body":"second detail"},{"id":"m3","kind":"fact","body":"third detail"}]}`)
	u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"fourth detail"},{"id":"m2","kind":"fact","body":"fifth detail"},{"id":"m3","kind":"fact","body":"sixth detail"}]}`)
	_, future := u2Save(t, db, s, 2, `{"memories":[{"id":"m1","kind":"fact","body":"future value"}]}`)
	if len(future.Memories) != 1 || future.Memories[0].ID != "M7" {
		t.Fatalf("fixture did not assign M7 to T3: %+v", future.Memories)
	}
	if err := db.RemakeGeneration(turnSource(s, 1)); err != nil {
		t.Fatal(err)
	}
	_, remade := u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"corrected value","was":["M7","M007.1","M1"]}]}`)
	if len(remade.Memories) != 1 || !slices.Equal(c16Memory(t, db, remade.Memories[0].ID).Was, memory.Refs{"M1"}) {
		t.Fatalf("remake did not keep exactly the causal reference: %+v", remade.Memories)
	}
	k, err := db.CurrentKnown(s)
	if err != nil || !slices.ContainsFunc(k.Memories, func(m memory.KnownMemory) bool { return m.ID == "M7" }) || memory.Superseded(k)["M7"] {
		t.Fatalf("the future record is no longer active: %+v (%v)", k.Memories, err)
	}
}

func TestGenerationRemakeForbiddenHideFromFailsClosed(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:causal-concealment", "first", "second", "third")
	names := make([]string, 8)
	for i := range names {
		names[i] = fmt.Sprintf(`{"id":"n%d","name":"Witness %d"}`, i+1, i+1)
	}
	u2Save(t, db, s, 0, `{"entities":[`+strings.Join(names, ",")+`]}`)
	u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"superseded generation"}]}`)
	_, future := u2Save(t, db, s, 2, `{"entities":[{"id":"n1","name":"Later witness"}]}`)
	if len(future.Names) != 1 || future.Names[0].ID != "N9" {
		t.Fatalf("fixture did not assign N9 to T3: %+v", future.Names)
	}
	if err := db.RemakeGeneration(turnSource(s, 1)); err != nil {
		t.Fatal(err)
	}
	_, remade := u2Save(t, db, s, 1, `{"memories":[
		{"id":"m1","kind":"fact","body":"vault passphrase is orchid","hide_from":["N9"]},
		{"id":"m2","kind":"fact","body":"vault backup is jasmine","unaware":["N9"]}]}`)
	k, err := db.CurrentKnown(s)
	if err != nil {
		t.Fatal(err)
	}
	book := NewAwarenessBook(k)
	for _, m := range remade.Memories {
		p := book.RecordProtection(m.ID, AwarenessPlacement{})
		if !p.Retained || len(p.Unresolved) != 1 || p.Unresolved[0].Who != unresolvedSecret {
			t.Fatalf("lost the unresolved concealment for %s: %+v", m.ID, p)
		}
	}
	d := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "vault passphrase and backup", Chars: 3000, Secret: 3000})
	for _, value := range []string{"orchid", "jasmine"} {
		if strings.Contains(d.PDFBlock, value) || !strings.Contains(d.RetainedBlock, value) {
			t.Fatalf("%s was not confined to retained output: PDF %q, retained %q", value, d.PDFBlock, d.RetainedBlock)
		}
	}
}

func TestGenerationRemakeDropsLowercaseFutureBasisSource(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:causal-basis-source", "first", "second", "third")
	names := make([]string, 8)
	for i := range names {
		names[i] = fmt.Sprintf(`{"id":"n%d","name":"Witness %d"}`, i+1, i+1)
	}
	u2Save(t, db, s, 0, `{"entities":[`+strings.Join(names, ",")+`]}`)
	u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"superseded generation"}]}`)
	_, future := u2Save(t, db, s, 2, `{"entities":[{"id":"n1","name":"FuturePerson"}]}`)
	if len(future.Names) != 1 || future.Names[0].ID != "N9" {
		t.Fatalf("fixture did not assign N9 to T3: %+v", future.Names)
	}
	if err := db.RemakeGeneration(turnSource(s, 1)); err != nil {
		t.Fatal(err)
	}
	const view = "The dock seems safe."
	_, remade := u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"view","body":"`+view+`","basis":{"via":"report","from":"n9"}}]}`)
	if len(remade.Memories) != 1 {
		t.Fatalf("fixture did not save a single remade view: %+v", remade.Memories)
	}
	id := remade.Memories[0].ID
	if got := c16Memory(t, db, id).Basis; got == nil || got.From != "" {
		t.Fatalf("remade view kept the future basis source: %+v", got)
	}
	if ok, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil || !ok {
		t.Fatalf("pin %s: %t, %v", id, ok, err)
	}
	d := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "Is the dock safe?", Chars: 3000, Secret: 3000})
	if !strings.Contains(d.PDFBlock, view) || strings.Contains(d.PDFBlock+d.RetainedBlock, "FuturePerson") {
		t.Fatalf("future basis source reached delivery: public %q, retained %q", d.PDFBlock, d.RetainedBlock)
	}
}

func TestCausalResolverDropsLowercaseForbiddenReferences(t *testing.T) {
	r := resolver{causal: true, forbidden: map[string]bool{"N9": true, "M9": true}}
	view := r.memory(memory.Memory{Kind: "view", Owner: "N1", Body: "The dock seems safe.", Basis: &memory.Basis{Via: "report", From: "n9"}})
	if view.Basis.From != "" || !slices.Equal(r.notes, []string{"unresolved reference n9"}) {
		t.Fatalf("remade basis source %q, notes %q", view.Basis.From, r.notes)
	}
	if got := r.list([]string{"n009", "m009.01"}, true); !slices.Equal(got, []string{unresolvedSecret, unresolvedSecret}) {
		t.Fatalf("forbidden lowercase references did not fail closed: %q", got)
	}
	r.ids, r.effects = map[string]string{"n9": "N10", "m9": "M10"}, map[string]int{"m9": 1}
	if got := r.list([]string{"n9", "m9.1"}); !slices.Equal(got, []string{"N10", "M10.1"}) {
		t.Fatalf("local temporary IDs lost precedence: %q", got)
	}
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{view, {Kind: "fact", About: "N9", Body: "The witness arrived."}},
			jobs:     []int64{2, 3},
			holds:    map[int64]string{1: HoldPin},
		}},
		cast: []string{"Witness 2", "Witness 3", "Witness 4", "Witness 5", "Witness 6", "Witness 7", "Witness 8", "FuturePerson"},
	})
	d := bundleDelivery(t, db, ledgerScope(3), DeliveryRequest{Input: "Is the dock safe?", Chars: 3000, Secret: 3000})
	if line := lineWith(d.PDFBlock, view.Body); line == "" || strings.Contains(line, "FuturePerson") {
		t.Fatalf("future basis source reached the remade view: %q", d.PDFBlock)
	}
}

func TestCausalResolverDropsAmbiguousLowercaseForbiddenReference(t *testing.T) {
	for _, ref := range []string{"n9", "n009"} {
		t.Run(ref, func(t *testing.T) {
			r := resolver{causal: true, ids: map[string]string{ref: ""}, forbidden: map[string]bool{"N9": true}}
			awareness := memory.Awareness{HideFrom: memory.Who{ref}}
			view := r.memory(memory.Memory{Kind: "view", Body: "The dock seems safe.", Basis: &memory.Basis{From: ref}, Awareness: awareness})
			if view.Basis.From != "" || !slices.Equal(view.HideFrom, memory.Who{unresolvedSecret}) {
				t.Fatalf("remade view has basis source %q and hide_from %q", view.Basis.From, view.HideFrom)
			}
			if got := r.awareness(awareness).HideFrom; !slices.Equal(got, memory.Who{unresolvedSecret}) {
				t.Fatalf("concealment list kept a forbidden reference: %q", got)
			}
			want := "unresolved reference " + ref + " (ambiguous)"
			if !slices.Equal(r.notes, []string{want, want, want}) {
				t.Fatalf("ambiguous reference notes: %q", r.notes)
			}
			delete(r.forbidden, "N9")
			if got := r.ref(ref); got != ref {
				t.Fatalf("non-forbidden ambiguity must preserve %q, got %q", ref, got)
			}
		})
	}
}

func TestCausalResolverDropsAmbiguousDottedForbiddenReference(t *testing.T) {
	r := resolver{causal: true, ids: map[string]string{"m9": ""}, forbidden: map[string]bool{"M9": true}}
	if got := r.ref("m9.1"); got != "" {
		t.Fatalf("ambiguous dotted forbidden reference resolved to %q", got)
	}
	if got := r.list([]string{"m9.1"}, true); !slices.Equal(got, []string{unresolvedSecret}) {
		t.Fatalf("concealment list did not fail closed: %q", got)
	}
	t.Run("exact dotted duplicate", func(t *testing.T) {
		r := resolver{causal: true, ids: map[string]string{"m9.1": ""}, forbidden: map[string]bool{"M9": true}}
		if got := r.ref("m9.1"); got != "" {
			t.Fatalf("exact dotted duplicate escaped the forbidden base: %q", got)
		}
		if got := r.list([]string{"m9.1"}, true); !slices.Equal(got, []string{unresolvedSecret}) {
			t.Fatalf("concealment list did not fail closed: %q", got)
		}
	})
	t.Run("invalid_local_effect", func(t *testing.T) {
		r := resolver{
			causal: true, ids: map[string]string{"m9": "M10"}, effects: map[string]int{"m9": 0},
			forbidden: map[string]bool{"M9": true},
		}
		if got := r.ref("m9.1"); got != "" {
			t.Fatalf("invalid local effect resolved to %q", got)
		}
		if got := r.list([]string{"m9.1"}, true); !slices.Equal(got, []string{unresolvedSecret}) {
			t.Fatalf("concealment list did not fail closed: %q", got)
		}
	})
}

func TestGenerationRemakeForbiddenPaternityUnawareFailsClosed(t *testing.T) {
	db := testDB(t)
	if err := db.SetBodyTracking(body.Toggles{Pregnancy: true}); err != nil {
		t.Fatal(err)
	}
	s := u2Session(t, db, "chat:causal-paternity", "first", "second", "third")
	names := []string{`{"id":"n1","name":"Mina"}`, `{"id":"n2","name":"Ara"}`}
	for i := 3; i <= 8; i++ {
		names = append(names, fmt.Sprintf(`{"id":"n%d","name":"Witness %d"}`, i, i))
	}
	_, first := u2Save(t, db, s, 0, `{"entities":[`+strings.Join(names, ",")+`]}`)
	u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"superseded generation"}]}`)
	_, future := u2Save(t, db, s, 2, `{"entities":[{"id":"n1","name":"Later witness"}]}`)
	if len(future.Names) != 1 || future.Names[0].ID != "N9" {
		t.Fatalf("fixture did not assign N9 to T3: %+v", future.Names)
	}
	if err := db.RemakeGeneration(turnSource(s, 1)); err != nil {
		t.Fatal(err)
	}
	u2Save(t, db, s, 1, `{"body_events":[{"kind":"pregnancy_confirmed","who":"N1","visibility":"private",
		"paternity":{"status":"confirmed","candidates":["N2"],"unaware":["N9"]}}]}`)
	byID, _ := p17Names(first)
	states, line := p17Lines(t, db, byID, turnSource(s, 0), turnSource(s, 1), turnSource(s, 2))
	if p := states[0].Pregnancy; p == nil || !slices.Equal(p.Unaware, []string{unresolvedSecret}) {
		t.Fatalf("paternity lost its unresolved unaware entry: %+v", p)
	}
	if !strings.Contains(line, "parent established: Ara (secret: identity of an unaware person is unresolved)") ||
		strings.Contains(line, unresolvedSecret) || strings.Contains(line, "N9") {
		t.Fatalf("parentage lost its secrecy qualification: %q", line)
	}
}

func TestGenerationReplayPreservesCollidingCanonicalID(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:causal-collision", "first", "second")
	_, first := u2Save(t, db, s, 0, `{"memories":[{"id":"m1","kind":"fact","body":"first detail"},{"id":"m2","kind":"fact","body":"existing detail"}]}`)
	existing := first.Memories[1].ID
	_, next := u2Save(t, db, s, 1, fmt.Sprintf(`{"memories":[
		{"id":%q,"kind":"fact","body":"fresh detail","was":%q},
		{"id":"m1","kind":"view","body":"reasoning","basis":{"ref":%q}}]}`, existing, existing, existing))
	fresh, view := next.Memories[0].ID, next.Memories[1].ID
	if fresh == existing || !slices.Equal(c16Memory(t, db, fresh).Was, memory.Refs{existing}) {
		t.Fatalf("canonical predecessor %s changed: %+v", existing, c16Memory(t, db, fresh))
	}
	if basis := c16Memory(t, db, view).Basis; basis == nil || basis.Ref != existing {
		t.Fatalf("canonical basis %s changed: %+v", existing, basis)
	}
}

func TestGenerationRemakeBlankedMentionDoesNotWriteM0(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:causal-mention", "first", "second", "third")
	_, prior := u2Save(t, db, s, 0, `{"memories":[{"id":"m1","kind":"fact","body":"earlier detail"}]}`)
	u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"fact","body":"to be remade"}]}`)
	_, future := u2Save(t, db, s, 2, `{"memories":[{"id":"m1","kind":"fact","body":"future detail"}]}`)
	if err := db.RemakeGeneration(turnSource(s, 1)); err != nil {
		t.Fatal(err)
	}
	_, got := u2Save(t, db, s, 1, fmt.Sprintf(`{"memories":[
		{"ref":%q,"kind":"fact","body":"phantom record","q":"phantom search","was":%q,"hide_from":["visitor"]},
		{"ref":%q,"q":"earlier detail"}]}`, future.Memories[0].ID, prior.Memories[0].ID, prior.Memories[0].ID))
	if len(got.Memories) != 0 || len(got.Mentions) != 1 || got.Mentions[0].Target != prior.Memories[0].ID {
		t.Fatalf("unexpected remake items: %+v", got)
	}
	for _, condition := range []string{"search_words WHERE item='M0'", "awareness WHERE target='M0'", "memory_was WHERE memory_id=0"} {
		if n := count(t, db, condition); n != 0 {
			t.Errorf("%s: found %d orphan rows", condition, n)
		}
	}
}

func TestCurrentKnownWithTurnIDsBranchCopyUsesOwnTurn(t *testing.T) {
	db := testDB(t)
	parent := u2Session(t, db, "chat:turn-ids-parent", "earlier", "copied")
	child := u2Session(t, db, "chat:turn-ids-child", "copied")
	job, items := u2Save(t, db, parent, 1, `{"memories":[{"id":"m1","kind":"fact","body":"shared record"}]}`)
	parentTurn := turnSource(parent, 1)
	encoded, err := json.Marshal(parentTurn)
	if err != nil {
		t.Fatal(err)
	}
	own := memory.WholeSourceOf(child.Key, child.ActiveTurns()[0])
	branch := [2]string{parent.Key, parent.ActiveTurns()[1].Responses[0].Key}
	child.BranchOf = branch
	child.RecordCopies(branch, map[int]lifecycle.Copy{own.Turn: {Own: own.Key(), Source: string(encoded)}})
	if err := db.SaveSession(child, nil, nil); err != nil {
		t.Fatal(err)
	}
	scope := memory.ScopeOf(child)
	if len(scope) != 1 || !scope[0].Inherited || scope[0].Source.Turn != 2 || scope[0].OwnSource().Turn != 1 {
		t.Fatalf("fixture needs a copy with distinct parent and child turns: %+v", scope)
	}
	k, turnIDs, err := db.CurrentKnownWithTurnIDs(child)
	if err != nil || len(k.Memories) != 1 || k.Memories[0].ID != items.Memories[0].ID || turnIDs[job.ID] != scope[0].OwnSource().Turn {
		t.Fatalf("branch copy: memories %+v, turn IDs %v, error %v", k.Memories, turnIDs, err)
	}
}

func TestCurrentKnownAttachedPastWasUsesStoryOrder(t *testing.T) {
	db := testDB(t)
	texts := make([]string, 100)
	for i := range texts {
		texts[i] = fmt.Sprintf("Past turn %d", i+1)
	}
	past := u2Session(t, db, "chat:was-past", texts...)
	child := u2Session(t, db, "chat:was-child", "child begins", "change")
	priorJob, prior := u2Save(t, db, past, 99, `{"memories":[{"id":"m1","kind":"fact","body":"old charter"}]}`)
	source, err := json.Marshal(turnSource(past, 99))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetPast(child.Key, []lifecycle.PastTurn{{From: past.Key, Source: string(source)}}); err != nil {
		t.Fatal(err)
	}
	priorID := prior.Memories[0].ID
	childJob, current := u2Save(t, db, child, 1, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","body":"new charter","was":%q}]}`, priorID))
	if priorJob.Turn != 100 || childJob.Turn != 2 || !slices.Equal(current.Memories[0].Was, memory.Refs{priorID}) {
		t.Fatalf("fixture did not save was from turn %d to %d: %+v", childJob.Turn, priorJob.Turn, current.Memories)
	}
	child, ok, err := db.LoadSession(child.Key)
	if err != nil || !ok {
		t.Fatalf("reading child session: found=%t, err=%v", ok, err)
	}
	k, err := db.CurrentKnown(child)
	if err != nil || len(k.Memories) != 2 || k.Memories[0].Turn != 1 || k.Memories[1].Turn != 3 || !memory.Superseded(k)[priorID] {
		t.Fatalf("attached past was not superseded in story order: %+v (%v)", k.Memories, err)
	}
	list, err := db.ChatMemories(child.Key, memory.ScopeOf(child))
	if err != nil || !slices.ContainsFunc(list, func(m ListedMemory) bool { return m.ID == priorID && m.Replaced }) {
		t.Fatalf("memory list did not mark attached past as replaced: %+v (%v)", list, err)
	}
}

func TestGenerationBranchDropsFutureLineageCanonicalReferences(t *testing.T) {
	for _, attachment := range []string{"branch", "past"} {
		t.Run(attachment, func(t *testing.T) {
			db := testDB(t)
			parent := u2Session(t, db, "chat:causal-parent", "shared", "parent second", "parent third")
			child := u2Session(t, db, "chat:causal-child", "shared", "child second")
			_, shared := u2Save(t, db, parent, 0, `{"memories":[{"id":"m1","kind":"fact","body":"shared record"}]}`)
			u2Save(t, db, parent, 1, `{"memories":[{"id":"m1","kind":"fact","body":"parent second record"}]}`)
			_, future := u2Save(t, db, parent, 2, `{"memories":[{"id":"m1","kind":"fact","body":"parent future record"}]}`)
			first, err := json.Marshal(turnSource(parent, 0))
			if err != nil {
				t.Fatal(err)
			}
			if attachment == "branch" {
				child.BranchOf = [2]string{parent.Key, parent.ActiveTurns()[0].Responses[0].Key}
				own := memory.WholeSourceOf(child.Key, child.ActiveTurns()[0])
				child.RecordCopies(child.BranchOf, map[int]lifecycle.Copy{own.Turn: {Own: own.Key(), Source: string(first)}})
				if err := db.SaveSession(child, nil, nil); err != nil {
					t.Fatal(err)
				}
			} else if err := db.SetPast(child.Key, []lifecycle.PastTurn{{From: parent.Key, Source: string(first)}}); err != nil {
				t.Fatal(err)
			}

			sharedID, futureID := shared.Memories[0].ID, future.Memories[0].ID
			_, own := u2Save(t, db, child, 1, fmt.Sprintf(
				`{"memories":[{"id":"m1","kind":"fact","body":"child record","was":[%q,%q]}]}`, futureID, sharedID))
			childID := own.Memories[0].ID
			if got := c16Memory(t, db, childID).Was; !slices.Equal(got, memory.Refs{sharedID}) {
				t.Fatalf("child retained post-fork %s or lost shared %s: %v", futureID, sharedID, got)
			}

			if err := db.RemakeGeneration(turnSource(parent, 1)); err != nil {
				t.Fatal(err)
			}
			_, remade := u2Save(t, db, parent, 1, fmt.Sprintf(
				`{"memories":[{"id":"m1","kind":"fact","body":"parent remake","was":[%q,%q]}]}`, childID, sharedID))
			if got := c16Memory(t, db, remade.Memories[0].ID).Was; !slices.Equal(got, memory.Refs{sharedID}) {
				t.Fatalf("parent remake retained child %s or lost shared %s: %v", childID, sharedID, got)
			}
		})
	}
}

func TestCausalResolverPreservesIssuedAndTextReferences(t *testing.T) {
	r := resolver{causal: true, persistent: map[string]bool{"M2": true, "N3": true, "R4": true, "M8": true},
		forbidden: map[string]bool{"M7": true, "N9": true, "R2": true},
		ids:       map[string]string{"m1": "M8", "n1": "N3", "M2": "M8"}, effects: map[string]int{"m1": 1}}
	for in, want := range map[string]string{
		"M7": "", "M07.1": "", "N9": "", "R2": "", "M2": "M2", "M2.1": "M2.1", "N03": "N3", "R4": "R4",
		"M8": "M8", "m1.1": "M8.1", "n1": "N3", "M7 turns away": "M7 turns away", "Raven": "Raven",
		"M900": "M900", "N5": "N5", "R6": "R6",
	} {
		if got := r.ref(in); got != want {
			t.Errorf("ref(%q) = %q, want %q", in, got, want)
		}
	}
	r.notes = nil
	r.causal = false
	got := r.awareness(memory.Awareness{
		Unaware: []string{"N9", "N3"},
		Knows:   []memory.Knows{{Who: "N9", Ref: "M2"}, {Who: "N3", Ref: "M007.1"}},
	})
	if !slices.Equal(got.Unaware, []string{unresolvedSecret, "N3"}) || !slices.Equal(got.Knows, memory.KnowsList{{Who: "N3"}}) ||
		!slices.Equal(r.notes, []string{"unresolved reference N9", "unresolved reference N9", "unresolved reference M007.1"}) {
		t.Fatalf("filtered awareness %+v, notes %v", got, r.notes)
	}
}

func BenchmarkGenerationIdentityReferences(b *testing.B) {
	out := memory.Output{Memories: []memory.Memory{{Was: []string{"m1.7", "M05001"}, About: "N1+N2"}}}
	b.ReportAllocs()
	for b.Loop() {
		if got := outputIdentityReferences(out); len(got.memories) != 2 || len(got.names) != 2 {
			b.Fatal(got)
		}
	}
}
