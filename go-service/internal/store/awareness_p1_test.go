package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
)

func p1Scene(t *testing.T, db *DB) *lifecycle.Session {
	t.Helper()
	var pairs [][2]string
	for i := 1; i <= 9; i++ {
		pairs = append(pairs, [2]string{fmt.Sprintf("Scene %d", i), fmt.Sprintf("Reply %d", i)})
	}
	s := chatOf(t, pairs, "What is remembered?")
	detailSaveSession(t, db, s)
	return s
}

func p1Delivery(t *testing.T, db *DB, s *lifecycle.Session, budget int, records ...StoredMemory) Delivery {
	t.Helper()
	var input []string
	for _, m := range records {
		input = append(input, m.Body)
	}
	d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{
		Input: strings.Join(input, "\n"), Payload: printsOf(turnSource(s, 8)), Chars: 4000, Secret: budget,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func p1Want(t *testing.T, d Delivery, m StoredMemory, budget int, protected bool) {
	t.Helper()
	line := lineOf(d, m.ID)
	if protected && budget == 0 {
		if line != "" || has(d.IDs, m.ID) || d.SecretIDs[m.ID] ||
			strings.Contains(d.Block, m.Body) || strings.Contains(d.PDFBlock, m.Body) || strings.Contains(d.RetainedBlock, m.Body) {
			t.Fatalf("%s escaped a zero secret budget:\n%s", m.ID, d.Block)
		}
		return
	}
	if !has(d.IDs, m.ID) || !strings.Contains(line, m.Body) || d.SecretIDs[m.ID] != protected ||
		strings.Contains(line, "hide from: Theo") != protected ||
		strings.Contains(d.PDFBlock, m.Body) == protected ||
		strings.Contains(d.RetainedBlock, m.Body) != protected {
		t.Fatalf("%s budget %d: want protected=%t, got %q\n%s", m.ID, budget, protected, line, d.Block)
	}
}

func p1Remake(t *testing.T, db *DB, src memory.Source, raw string) (Job, Items) {
	t.Helper()
	if err := db.RemakeGeneration(src); err != nil {
		t.Fatal(err)
	}
	return detailSave(t, db, src, raw)
}

func p1Knowledge(t *testing.T, db *DB, src memory.Source, id, qualification string) {
	t.Helper()
	detailSave(t, db, src, fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":"Theo"%s}]}]}`, id, qualification))
}

func TestP1MultiHopMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, roots := detailSave(t, db, turnSource(s, 0), `{
		"entities":[{"id":"n1","name":"Silver Lockbox","type":"object"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","slot":"contents","body":"Concealed coded receipt.","hide_from":["Theo"]},
			{"id":"m2","kind":"fact","body":"Ordinary market bell."},
			{"id":"m3","kind":"fact","body":"The Silver Lockbox reached the station."}]}`)
	root, public, object := roots.Memories[0], roots.Memories[1], roots.Memories[2]
	edges := func(ref string) []string {
		return []string{fmt.Sprintf(`"about":%q`, ref), fmt.Sprintf(`"basis":{"from":%q}`, ref), fmt.Sprintf(`"basis":{"ref":%q}`, ref)}
	}
	save := func(turn int, specs []string) Items {
		t.Helper()
		_, items := detailSave(t, db, turnSource(s, turn), `{"memories":[`+strings.Join(specs, ",")+`]}`)
		if len(items.Memories) != len(specs) {
			t.Fatalf("turn %d stored %d of %d records", turn, len(items.Memories), len(specs))
		}
		return items
	}
	var mids []string
	for i, edge := range append(edges(root.ID), fmt.Sprintf(`"was":[%q]`, root.ID)) {
		kind := `"kind":"fact"`
		if i < 3 {
			kind = `"kind":"view","owner":"Nora","aspect":"memory"`
		}
		mids = append(mids, fmt.Sprintf(`{"id":"m%d",%s,"body":"Intermediate signal %d.",%s}`, i+1, kind, i, edge))
	}
	middle := append(save(1, mids).Memories, object)
	var leaves []string
	for i, mid := range middle {
		for j, edge := range edges(mid.ID) {
			leaves = append(leaves, fmt.Sprintf(`{"id":"m%d","kind":"view","owner":"Nora","aspect":"memory",
				"body":"Derived signal path %d branch %d.",%s}`, len(leaves)+1, i, j, edge))
		}
	}
	leaves = append(leaves, fmt.Sprintf(`{"id":"m16","kind":"fact","body":"Public signal control.","about":%q}`, public.ID))
	last := save(2, leaves).Memories
	final := save(3, []string{fmt.Sprintf(`{"id":"m1","kind":"fact","body":"Terminal beacon inference.",
		"basis":{"from":[%q,%q]}}`, public.ID, last[0].ID+".p1")}).Memories[0]
	for _, budget := range []int{0, 4000} {
		for i, m := range append(last, final) {
			t.Run(fmt.Sprintf("path_%d_budget_%d", i, budget), func(t *testing.T) {
				p1Want(t, p1Delivery(t, db, s, budget, m), m, budget, m.ID != last[15].ID)
			})
		}
	}
	p1Knowledge(t, db, turnSource(s, 4), object.ID, "")
	for i := 12; i < 15; i++ {
		p1Want(t, p1Delivery(t, db, s, 0, last[i]), last[i], 0, false)
	}
	p1Want(t, p1Delivery(t, db, s, 0, final), final, 0, true)
	p1Knowledge(t, db, turnSource(s, 5), root.ID, "")
	for i, leaf := range append(last, final) {
		p1Want(t, p1Delivery(t, db, s, 0, leaf), leaf, 0, i >= 9 && i < 12)
	}
	p1Knowledge(t, db, turnSource(s, 6), middle[3].ID, "")
	for i := 9; i < 12; i++ {
		p1Want(t, p1Delivery(t, db, s, 0, last[i]), last[i], 0, false)
	}
}

func p1Book(t *testing.T, db *DB, s *lifecycle.Session) *AwarenessBook {
	t.Helper()
	k, err := db.CurrentKnown(s)
	if err != nil {
		t.Fatal(err)
	}
	return NewAwarenessBook(k)
}

func TestP1MultiHopCyclesMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, roots := detailSave(t, db, turnSource(s, 1), `{
		"entities":[{"id":"n1","name":"Theo"},{"id":"n2","name":"Teo","same_as":"n1","how":"alias"},{"id":"n3","name":"Mira"}],
		"memories":[
			{"id":"m1","kind":"fact","body":"Private skylight key.","about":"m2","hide_from":["n1","n3"]},
			{"id":"m2","kind":"fact","body":"Skylight loop note.","about":"m1"},
			{"id":"m3","kind":"fact","body":"Private cellar bolt.","hide_from":["n1"]},
			{"id":"m4","kind":"event","body":"Customs ledger entries.","effects":[{"value":"outer entry"},{"value":"inner entry"}]},
			{"ref":"m4.2","hide_from":["n1"]},
			{"id":"m5","kind":"fact","body":"Public ferry loop.","about":"m6"},
			{"id":"m6","kind":"fact","body":"Public ferry timetable.","basis":{"from":["m5","m6"]}}]}`)
	root, inner, other, effect := roots.Memories[0], roots.Memories[1], roots.Memories[2], roots.Memories[3]
	_, mids := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","body":"Skylight branching memo.","basis":{"from":["m2",%q]}},
		{"id":"m2","kind":"fact","body":"Skylight connected memo.","about":"m1"},
		{"id":"m3","kind":"fact","body":"Confirm the outer entry.","about":%q},
		{"id":"m4","kind":"fact","body":"Confirm the inner entry.","about":%q},
		{"id":"m5","kind":"fact","body":"Replacement skylight latch.","was":[%q]}]}`, inner.ID, effect.ID+".1", effect.ID+".2", root.ID))
	_, leaves := detailSave(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","body":"Eastern skylight inference.","about":%q},
		{"id":"m2","kind":"fact","body":"Joint cellar inference.","basis":{"from":[%q,%q]}},
		{"id":"m3","kind":"fact","body":"Outer first customs analysis.","basis":{"from":[%q,%q]}},
		{"id":"m4","kind":"fact","body":"Inner first customs analysis.","basis":{"from":[%q,%q]}},
		{"id":"m5","kind":"fact","body":"Replaced latch implication.","about":%q}]}`,
		mids.Memories[1].ID, mids.Memories[0].ID, other.ID, mids.Memories[2].ID, mids.Memories[3].ID,
		mids.Memories[3].ID, mids.Memories[2].ID, mids.Memories[4].ID))
	_, people := p17Names(roots)
	// A pre-causal database could contain knowledge predating its target.
	job, _ := detailSave(t, db, turnSource(s, 0), `{"memories":[]}`)
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := db.saveAwareness(tx, job, root.ID, memory.Awareness{Knows: []memory.Knows{{Who: people["Teo"]}}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	early := p1Book(t, db, s)
	if !slices.ContainsFunc(early.aware[root.ID], func(a memory.KnownAwareness) bool {
		return IsFullKnowledge(a) && a.Turn < early.byID[root.ID].Turn && early.whoKey(a.Who) == early.whoKey("Theo")
	}) {
		t.Fatal("the older full knowledge was not stored for Theo's alias")
	}
	check := func(rootHidden, wasHidden bool) {
		t.Helper()
		book := p1Book(t, db, s)
		wantTheo := [][]string{nil, {other.ID}, {effect.ID + ".2"}, {effect.ID + ".2"}, nil}
		if rootHidden {
			wantTheo[0] = []string{root.ID}
			wantTheo[1] = append(wantTheo[1], root.ID)
		}
		if wasHidden {
			wantTheo[4] = []string{mids.Memories[4].ID}
		}
		for i, leaf := range leaves.Memories {
			theo := book.PersonKnowsRecord("Teo", leaf.ID, AwarenessPlacement{})
			mira := book.PersonKnowsRecord("Mira", leaf.ID, AwarenessPlacement{})
			var coords []string
			for _, a := range theo.Unresolved {
				if book.whoKey(a.Who) == book.whoKey("Theo") {
					coords = append(coords, a.Target)
				}
			}
			slices.Sort(coords)
			slices.Sort(wantTheo[i])
			if !slices.Equal(slices.Compact(coords), wantTheo[i]) || (theo.Status == HiddenOrUnaware) != (len(coords) > 0) ||
				(mira.Status == HiddenOrUnaware) != (i < 2 || i == 4) || !theo.SecretLane || !theo.Secret {
				t.Fatalf("leaf %d: Theo %v, Mira %v, targets %v want %v", i, theo, mira, coords, wantTheo[i])
			}
			for _, budget := range []int{0, 4000} {
				out := p1Delivery(t, db, s, budget, leaf)
				if budget == 0 {
					p1Want(t, out, leaf, budget, true)
				} else if line := lineOf(out, leaf.ID); !strings.Contains(line, leaf.Body) || !out.SecretIDs[leaf.ID] ||
					strings.Contains(out.PDFBlock, leaf.Body) || !strings.Contains(out.RetainedBlock, leaf.Body) ||
					strings.Contains(line, "Theo") != (len(coords) > 0) ||
					strings.Contains(line, "Mira") != (i < 2 || i == 4) {
					t.Fatalf("leaf %d: %q", i, line)
				}
			}
		}
		for _, record := range roots.Memories[4:] {
			if a := book.PersonKnowsRecord("Theo", record.ID, AwarenessPlacement{}); a.SecretLane || a.Status != PublicDefault {
				t.Fatalf("public cycle %s: %+v", record.ID, a)
			}
			p1Want(t, p1Delivery(t, db, s, 0, record), record, 0, false)
		}
	}
	check(true, true)
	p1Knowledge(t, db, turnSource(s, 4), mids.Memories[0].ID, "")
	check(true, true)
	for i, qualification := range []string{`,"via":"guess"`, `,"extent":"partial"`, ""} {
		detailSave(t, db, turnSource(s, 5+i), fmt.Sprintf(`{"memories":[{"ref":%q,"knows":[{"who":%q%s}]}]}`,
			root.ID, people["Teo"], qualification))
		check(qualification != "", true)
	}
	p1Knowledge(t, db, turnSource(s, 8), mids.Memories[4].ID, "")
	check(false, false)
}

func TestP1EffectReentryMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, roots := detailSave(t, db, turnSource(s, 1), `{"memories":[
		{"id":"m1","kind":"event","body":"Customs ledger entries.","basis":{"from":"m2"},
			"effects":[{"value":"Outer entry"},{"value":"Inner entry"}]},
		{"id":"m2","kind":"fact","body":"Customs cross-reference.","basis":{"from":"m1.2"}},
		{"ref":"m1.2","hide_from":["Theo"]},
		{"id":"m3","kind":"event","body":"Ferry ledger entries.","basis":{"from":"m4"},
			"effects":[{"value":"Arrival entry"},{"value":"Departure entry"}]},
		{"id":"m4","kind":"fact","body":"Ferry cross-reference.","basis":{"from":"m3.2"}}]}`)
	secretEvent, publicEvent := roots.Memories[0], roots.Memories[2]
	_, leaves := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Nora","aspect":"memory","body":"Customs ledger interpretation.","basis":{"from":%q}},
		{"id":"m2","kind":"view","owner":"Nora","aspect":"memory","body":"Ferry ledger interpretation.","basis":{"from":%q}}]}`,
		secretEvent.ID+".1", publicEvent.ID+".1"))
	derived, control := leaves.Memories[0], leaves.Memories[1]
	for _, budget := range []int{0, 4000} {
		t.Run(fmt.Sprintf("budget_%d", budget), func(t *testing.T) {
			out := p1Delivery(t, db, s, budget, derived, control)
			p1Want(t, out, control, budget, false)
			p1Want(t, out, derived, budget, true)
		})
	}
	t.Run("disclosed", func(t *testing.T) {
		p1Knowledge(t, db, turnSource(s, 3), secretEvent.ID+".2", "")
		out := p1Delivery(t, db, s, 0, derived, control)
		p1Want(t, out, derived, 0, false)
		p1Want(t, out, control, 0, false)
	})
}

func TestP1RetiredAtMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, events := detailSave(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"event","body":"Market inspection."},
		{"id":"m2","kind":"fact","body":"A concealed market inventory.","at":"m1","hide_from":["Theo"]},
		{"id":"m3","kind":"event","body":"Clandestine station inspection.","hide_from":["Theo"]}]}`)
	publicEvent, sibling, secretEvent := events.Memories[0], events.Memories[1], events.Memories[2]
	src := turnSource(s, 1)
	_, facts := detailSave(t, db, src, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","body":"The market sign has fresh paint.","at":%q,"hide_from":["Theo"]},
		{"id":"m2","kind":"fact","body":"The station shutters were open.","at":%q,"hide_from":["Theo"]}]}`, publicEvent.ID, secretEvent.ID))
	publicFact, secretFact := facts.Memories[0], facts.Memories[1]
	_, views := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Nora","aspect":"memory","body":"Nora remembers the new market sign.","basis":{"from":%q}},
		{"id":"m2","kind":"view","owner":"Nora","aspect":"memory","body":"Nora recalls the station shutters.","basis":{"from":%q}}]}`, publicFact.ID, secretFact.ID))
	publicView, secretView := views.Memories[0], views.Memories[1]
	// The remake retires unmatched generated secret facts, and carries ordinary
	// referenced facts forward. Resolve each fact's own boundary before measuring
	// the audience inherited from its event.
	detailSave(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[
		{"ref":%q,"knows":[{"who":"Theo"}]},
		{"ref":%q,"knows":[{"who":"Theo"}]}]}`, publicFact.ID, secretFact.ID))
	check := func(phase string) {
		for _, budget := range []int{0, 4000} {
			t.Run(fmt.Sprintf("%s_budget_%d", phase, budget), func(t *testing.T) {
				out := p1Delivery(t, db, s, budget, publicView, secretView, sibling)
				p1Want(t, out, sibling, budget, true)
				p1Want(t, out, secretView, budget, true)
				p1Want(t, out, publicView, budget, false)
			})
		}
	}
	check("active")
	p1Remake(t, db, src, `{"memories":[{"id":"m1","kind":"fact","body":"The river gate closed at noon."}]}`)
	book := p1Book(t, db, s)
	for _, pair := range [][2]string{{publicFact.ID, publicEvent.ID}, {secretFact.ID, secretEvent.ID}} {
		fact, parent := pair[0], pair[1]
		if book.byID[fact] != nil || !slices.ContainsFunc(book.retiredLinks[fact], func(link retiredSourceLink) bool {
			return link.field == "at" && link.ref == parent
		}) {
			t.Fatalf("expected %s to be retired with at=%s, got %+v", fact, parent, book.retiredLinks[fact])
		}
	}
	check("retired")
}

func TestP1MultiHopRetiredMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	rootSource, midSource := turnSource(s, 0), turnSource(s, 1)
	rootJSON := func(body, who string) string {
		return fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"Depot","slot":"code","body":%q,"hide_from":[%q]}]}`, body, who)
	}
	_, roots := detailSave(t, db, rootSource, rootJSON("Original violet depot cipher.", "Theo"))
	root := roots.Memories[0]
	raw := fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":"Courier","slot":"route","body":"Original marsh rendezvous.","basis":{"ref":%q},"hide_from":["Mira"]},
		{"id":"m2","kind":"fact","body":"Inherited courier message.","about":%q}]}`, root.ID, root.ID)
	_, mids := detailSave(t, db, midSource, raw)
	mid, carry := mids.Memories[0], mids.Memories[1]
	leafJob, leaves := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","body":"Follow the marsh rendezvous.","basis":{"ref":%q}},
		{"id":"m2","kind":"fact","body":"Follow the courier message.","basis":{"from":%q}}]}`, mid.ID, carry.ID+".p1"))
	leaf, carriedLeaf := leaves.Memories[0], leaves.Memories[1]
	if _, err := db.SetMemoryHold(s.Key, leaf.ID, HoldPin); err != nil {
		t.Fatal(err)
	}
	checkRef := func(job int64, item, field, ref string) {
		t.Helper()
		var count int
		err := db.sql.QueryRow(`SELECT COUNT(*) FROM search_refs WHERE job_id=? AND item=? AND field=? AND ref=?`,
			job, item, field, ref).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("ref %s/%s/%s in job %d: count=%d err=%v", item, field, ref, job, count, err)
		}
	}
	checkMark := func(job int64, id, kind, who, part, ref string) {
		t.Helper()
		var count int
		err := db.sql.QueryRow(`SELECT COUNT(*) FROM awareness WHERE job_id=? AND target=? AND kind=? AND who=? AND part=? AND ref=? AND q=''`,
			job, retiredBasisPrefix+id, kind, who, part, ref).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("marker %s/%s in job %d: count=%d err=%v", id, kind, job, count, err)
		}
	}
	check := func(rootActive, midActive, theo, mira bool) {
		t.Helper()
		book := p1Book(t, db, s)
		if (book.byID[root.ID] != nil) != rootActive || (book.byID[mid.ID] != nil) != midActive || book.byID[carry.ID] == nil {
			t.Fatalf("active IDs: root %v mid %v carried %v", book.byID[root.ID] != nil, book.byID[mid.ID] != nil, book.byID[carry.ID] != nil)
		}
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, leaf, carriedLeaf)
			p1Want(t, out, carriedLeaf, budget, theo)
			if !mira || budget == 0 {
				p1Want(t, out, leaf, budget, theo || mira)
			} else if line := lineOf(out, leaf.ID); !strings.Contains(line, leaf.Body) || !out.SecretIDs[leaf.ID] ||
				!strings.Contains(line, "Mira") || strings.Contains(line, "Theo") != theo ||
				strings.Contains(out.PDFBlock, leaf.Body) || !strings.Contains(out.RetainedBlock, leaf.Body) {
				t.Fatalf("leaf with both source paths: %q", line)
			}
			for _, retired := range []struct {
				active bool
				old    StoredMemory
			}{{rootActive, root}, {midActive, mid}} {
				if !retired.active && (has(out.IDs, retired.old.ID) || strings.Contains(out.Block, retired.old.Body)) {
					t.Fatalf("retired text %s appeared: %s", retired.old.ID, out.Block)
				}
			}
		}
		checkRef(leafJob.ID, leaf.ID, "basis", mid.ID)
		checkRef(leafJob.ID, carriedLeaf.ID, "basis_from", carry.ID+".p1")
	}
	check(true, true, true, true)
	// Keep the matching boundary on the new root, then retire an intermediate
	// with both a local audience and a still independent inherited audience.
	rootJob, _ := p1Remake(t, db, rootSource, rootJSON("Second copper depot cipher.", "Theo"))
	checkMark(rootJob.ID, root.ID, retiredBasisKind, "Theo", basisSubjectKey(root.Memory), "")
	check(false, true, true, true)
	midJSON := func(body, who string) string {
		return fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"Courier","slot":"route","body":%q,"hide_from":[%q]}]}`, body, who)
	}
	midJob, _ := p1Remake(t, db, midSource, midJSON("Second hillside rendezvous.", "Mira"))
	checkMark(midJob.ID, mid.ID, retiredBasisKind, "Mira", basisSubjectKey(mid.Memory), "")
	checkMark(midJob.ID, mid.ID, retiredSourceKind, "", "basis", root.ID)
	checkRef(midJob.ID, carry.ID, "about", root.ID)
	check(false, false, true, true)
	midJob, _ = p1Remake(t, db, midSource, midJSON("Third meadow rendezvous.", "Una"))
	checkMark(midJob.ID, mid.ID, retiredSourceKind, "", "basis", root.ID)
	checkRef(midJob.ID, carry.ID, "about", root.ID)
	check(false, false, true, false)
	rootJob, _ = p1Remake(t, db, rootSource, rootJSON("Third amber depot cipher.", "Una"))
	checkMark(rootJob.ID, root.ID, retiredBasisKind, "Theo", basisSubjectKey(root.Memory), "")
	check(false, false, false, false)
	p1Remake(t, db, rootSource, rootJSON("Fourth silver depot cipher.", "Theo"))
	check(false, false, true, false)
	p1Knowledge(t, db, turnSource(s, 3), mid.ID, "")
	check(false, false, true, false)
	p1Knowledge(t, db, turnSource(s, 4), root.ID, "")
	check(false, false, false, false)
}

func TestP1MultiHopRetiredTurnMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	rootSource := turnSource(s, 1)
	_, roots := detailSave(t, db, rootSource, `{"memories":[
		{"id":"m1","kind":"fact","about":"Harbor","slot":"light","body":"Original green harbor light.","hide_from":["Theo"]}]}`)
	root := roots.Memories[0]
	job, mids := detailSave(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"fact","body":"The early harbor inference."}]}`)
	mid := mids.Memories[0]
	// Seed the forward edge as legacy data to test the reader's turn check.
	mid.About = root.ID
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	id, _ := detailID(mid.ID, 'M')
	if err := writeMemoryMirrors(tx, job.Session, job.ID, id, mid.Memory); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	_, leaves := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","body":"The final harbor inference.","about":%q},
		{"id":"m2","kind":"fact","body":"The direct harbor inference.","about":%q}]}`, mid.ID, root.ID))
	p1Remake(t, db, rootSource, `{"memories":[
		{"id":"m1","kind":"fact","about":"Harbor","slot":"light","body":"Replacement red harbor light.","hide_from":["Theo"]}]}`)
	book := p1Book(t, db, s)
	if book.byID[root.ID] != nil || len(book.retiredBases[root.ID]) == 0 || book.byID[mid.ID].About != root.ID {
		t.Fatalf("expected an early active intermediate and a matched retired source: %+v", book.retiredBases[root.ID])
	}
	for _, budget := range []int{0, 4000} {
		for i, leaf := range leaves.Memories {
			p1Want(t, p1Delivery(t, db, s, budget, leaf), leaf, budget, i == 1)
		}
	}
}

func TestP1MultiHopMuteAndContextMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, roots := detailSave(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"fact","body":"Root raven passphrase.","hide_from":["Theo"],"knows":[{"who":"Nora"}]},
		{"id":"m2","kind":"fact","body":"Public shipping schedule.","knows":[{"who":"Theo","via":"heard"},{"who":"Mira"}]}]}`)
	root, public := roots.Memories[0], roots.Memories[1]
	_, mids := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Nora","aspect":"memory","body":"Intermediate raven note.","basis":{"ref":%q},"knows":[{"who":"Theo","via":"read"}]},
		{"id":"m2","kind":"event","body":"Raven gate assembly.","about":%q},
		{"id":"m3","kind":"fact","body":"At the raven assembly.","at":"m2"},
		{"id":"m4","kind":"event","body":"Courier depot inspection."},
		{"id":"m5","kind":"fact","body":"Private inspection entry.","at":"m4","about":%q,"knows":[{"who":"Nora"}]},
		{"id":"m6","kind":"fact","body":"Nora guards the depot.","at":"m4","about":"Nora","slot":"의무"},
		{"id":"m7","kind":"fact","body":"Ordinary depot broom.","at":"m4"}]}`, root.ID, root.ID, root.ID))
	mid, at, below, obligation, control := mids.Memories[0], mids.Memories[2], mids.Memories[3], mids.Memories[5], mids.Memories[6]
	_, leaves := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Nora","aspect":"memory","body":"Leaf plans the raven gate.","basis":{"ref":%q}},
		{"id":"m2","kind":"fact","body":"Prior raven summary.","about":%q},
		{"id":"m3","kind":"fact","body":"Leaf shipping inference.","about":%q,"basis":{"ref":%q},"knows":[{"who":"Theo","via":"saw"}]},
		{"id":"m4","kind":"fact","body":"Leaf assembly inference.","about":%q},
		{"id":"m5","kind":"fact","body":"Leaf inspection inference.","about":%q},
		{"id":"m6","kind":"fact","body":"Leaf guard-duty inference.","about":%q},
		{"id":"m7","kind":"fact","body":"Earlier inspection hypothesis.","about":%q}]}`,
		mid.ID, mid.ID, mid.ID, public.ID, at.ID, below.ID, obligation.ID, below.ID))
	leaf, prior, conflict := leaves.Memories[0], leaves.Memories[1], leaves.Memories[2]
	_, update := detailSave(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","body":"Replaced planning summary.","was":[%q],"knows":[{"who":"Theo"}]},
		{"id":"m2","kind":"fact","body":"Updated inspection conclusion.","was":[%q],"basis":{"ref":%q}}]}`,
		prior.ID, leaves.Memories[6].ID, public.ID))
	current, conflictWas := update.Memories[0], update.Memories[1]
	setHold := func(m StoredMemory, hold string) {
		t.Helper()
		if _, err := db.SetMemoryHold(s.Key, m.ID, hold); err != nil {
			t.Fatal(err)
		}
	}
	setHold(leaf, HoldPin)
	check := func(muted *StoredMemory) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, leaf, conflict, current, control, conflictWas, leaves.Memories[3], leaves.Memories[4], leaves.Memories[5])
			for _, protected := range append([]StoredMemory{leaf, conflict, conflictWas}, leaves.Memories[3:6]...) {
				p1Want(t, out, protected, budget, true)
			}
			p1Want(t, out, current, budget, false)
			p1Want(t, out, control, budget, false)
			if strings.Contains(lineOf(out, current.ID), "formerly") || strings.Contains(out.Block, prior.Body) {
				t.Fatalf("formerly revealed a derived predecessor: %s", out.Block)
			}
			if muted != nil && (has(out.IDs, muted.ID) || strings.Contains(out.Block, muted.Body)) {
				t.Fatalf("muted %s appeared: %s", muted.ID, out.Block)
			}
		}
		book := p1Book(t, db, s)
		for _, omit := range []bool{false, true} {
			a := book.PersonKnowsRecord("Theo", leaf.ID, AwarenessPlacement{Pinned: true, OmitBasis: omit})
			if !a.Secret || !a.SecretLane || a.Status != HiddenOrUnaware || len(a.Unresolved) != 1 || a.Unresolved[0].Target != root.ID {
				t.Fatalf("leaf protection with OmitBasis=%v: %+v", omit, a)
			}
			shown := book.resolveRecordAwareness(leaf.ID, AwarenessPlacement{OmitBasis: omit})
			if slices.ContainsFunc(shown.rows, func(a memory.KnownAwareness) bool {
				return a.Target == mid.ID && a.Kind == "knows" && a.Who == "Theo"
			}) == omit {
				t.Fatalf("inherited-secret quote history with OmitBasis=%v: %+v", omit, shown.rows)
			}
		}
		resolved := book.resolveRecordAwareness(conflict.ID, AwarenessPlacement{})
		want := map[string]bool{"Theo/saw": false, "Mira/": false}
		for _, a := range resolved.beforeWas {
			if a.Kind != "knows" {
				continue
			}
			key := a.Who + "/" + a.Via
			if _, found := want[key]; !found {
				t.Fatalf("unrelated public history reached the line: %+v", a)
			}
			want[key] = true
		}
		if !want["Theo/saw"] || !want["Mira/"] {
			t.Fatalf("own or other-person history lost: %+v", resolved.beforeWas)
		}
		was := book.resolveRecordAwareness(conflictWas.ID, AwarenessPlacement{})
		if was.secretBeforeWas || !was.secretLane || !was.shownSecret ||
			slices.ContainsFunc(was.beforeWas, func(a memory.KnownAwareness) bool { return a.Who == "Theo" }) ||
			!slices.ContainsFunc(was.beforeWas, func(a memory.KnownAwareness) bool { return a.Who == "Mira" }) {
			t.Fatalf("was did not resolve the conflicting public label: %+v", was)
		}
	}
	check(nil)
	setHold(root, HoldMute)
	check(&root)
	setHold(root, "")
	setHold(mid, HoldMute)
	check(&mid)
	setHold(mid, "")
	p1Knowledge(t, db, turnSource(s, 4), root.ID, "")
	book := p1Book(t, db, s)
	quoted := book.resolveRecordAwareness(mid.ID, AwarenessPlacement{})
	omitted := book.resolveRecordAwareness(mid.ID, AwarenessPlacement{OmitBasis: true})
	if !quoted.secretLane || !quoted.shownSecret || len(omitted.rows) != 1 || omitted.rows[0].Target != mid.ID || omitted.secretLane || omitted.shownSecret ||
		!slices.ContainsFunc(quoted.rows, func(a memory.KnownAwareness) bool {
			return a.Target == root.ID && a.Kind == "knows" && a.Who == "Nora"
		}) {
		t.Fatalf("actual quotation lost its history or budget: shown %+v, omitted %+v", quoted, omitted)
	}
	withoutBudget := p1Delivery(t, db, s, 0, mid)
	if has(withoutBudget.IDs, mid.ID) || strings.Contains(withoutBudget.Block, root.Body) {
		t.Fatalf("Deliver showed the root quotation without a secret budget: %s", withoutBudget.Block)
	}
	withQuote := p1Delivery(t, db, s, 4000, mid)
	if !has(withQuote.IDs, mid.ID) || !withQuote.SecretIDs[mid.ID] || strings.Contains(withQuote.PDFBlock, root.Body) ||
		!strings.Contains(withQuote.RetainedBlock, root.Body) || !strings.Contains(lineOf(withQuote, mid.ID), "Nora") {
		t.Fatalf("Deliver lost the quote history or budget: %s", withQuote.Block)
	}
	setHold(root, HoldMute)
	out := p1Delivery(t, db, s, 0, mid)
	if !has(out.IDs, mid.ID) || out.SecretIDs[mid.ID] || !strings.Contains(out.PDFBlock, mid.Body) ||
		strings.Contains(out.Block, root.Body) {
		t.Fatalf("muted quotation kept its history or budget: %s", out.Block)
	}
}

func TestP1PregnancyConfirmationScopeMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, items := detailSave(t, db, turnSource(s, 0), `{
		"elapsed_days":0,
		"entities":[{"id":"n1","name":"Isol"},{"id":"n2","name":"Theo"}],
		"memories":[
			{"id":"m1","kind":"view","owner":"n1","about":"n2","aspect":"memory","body":"She recalls the broken lamp after the pregnancy news."},
			{"id":"m2","kind":"view","owner":"n1","about":"n1","aspect":"goal","body":"Repair the village clock."}],
		"body_events":[{"kind":"pregnancy_confirmed","who":"n1","visibility":"private","hide_from":["n2"]}]}`)
	view, control := items.Memories[0], items.Memories[1]
	_, people := p17Names(items)
	assertDelivery := func(protected bool) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, view, control)
			p1Want(t, out, view, budget, protected)
			p1Want(t, out, control, budget, false)
		}
	}
	event := func(fields string) string {
		return fmt.Sprintf(`{"elapsed_days":0,"body_events":[{"kind":"pregnancy_confirmed","who":%q%s}]}`, people["Isol"], fields)
	}
	assertDelivery(true)
	detailSave(t, db, turnSource(s, 1), event(fmt.Sprintf(`,"knows":[{"who":%q,"extent":"partial"}]`, people["Theo"])))
	assertDelivery(true)
	src := turnSource(s, 2)
	detailSave(t, db, src, event(`,"visibility":"public","scope":"hypothetical"`))
	assertDelivery(true)
	for _, fields := range []string{
		`,"visibility":"public","scope":"plan"`,
		`,"visibility":"public","scope":"recollection"`,
		`,"visibility":"public","scope":" "`,
		`,"visibility":"public","when":"2 days later"`,
		fmt.Sprintf(`,"scope":"hypothetical","knows":[{"who":%q}]`, people["Theo"]),
	} {
		p1Remake(t, db, src, event(fields))
		assertDelivery(true)
	}
	p1Remake(t, db, src, event(fmt.Sprintf(`,"knows":[{"who":%q}]`, people["Theo"])))
	assertDelivery(false)
	p1Remake(t, db, src, event(`,"visibility":"public","when":"2 days ago"`))
	assertDelivery(false)
}

func TestP1BasisFromSourcesMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, first := detailSave(t, db, turnSource(s, 0), `{
		"entities":[{"id":"n1","name":"Silver Lockbox","type":"object"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","slot":"contents","body":"The lockbox contains the coded receipt.","hide_from":["Theo"]},
			{"id":"m2","kind":"fact","body":"The Silver Lockbox arrived at the inn."},
			{"id":"m3","kind":"fact","about":"East Dock","slot":"signal","body":"The first signal is a red scarf.","hide_from":["Theo"]}]}`)
	object, previous := first.Memories[1], first.Memories[2]
	_, next := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":"East Dock","slot":"signal","body":"The new signal is a blue lantern.","was":[%q]}]}`, previous.ID))
	replacement := next.Memories[0]
	dotted := previous.ID + ".p1"
	_, later := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Nora","aspect":"memory","body":"Nora recalls the inn delivery.","basis":{"from":%q}},
		{"id":"m2","kind":"view","owner":"Nora","aspect":"memory","body":"Nora recalls the change of signal.","basis":{"from":%q}},
		{"id":"m3","kind":"view","owner":"Nora","aspect":"memory","body":"Nora recalls the red scarf.","basis":{"from":%q}},
		{"id":"m4","kind":"view","owner":"Nora","aspect":"memory","body":"Nora remembers the old signal cloth.","basis":{"ref":%q}},
		{"id":"m5","kind":"view","owner":"Nora","aspect":"memory","body":"Nora remembers the old signal color.","about":%q},
		{"id":"m6","kind":"view","owner":"Nora","aspect":"memory","body":"Nora recalls the horn at noon.","basis":{"ref":"m6"}}]}`,
		object.ID, replacement.ID, dotted, dotted, dotted))
	if bs := later.Memories[2].Basis; bs == nil || bs.From != dotted || bs.Ref != "" {
		t.Fatalf("expected a dotted from with no ref, got %+v", bs)
	}
	if bs := later.Memories[3].Basis; bs == nil || bs.Ref != dotted {
		t.Fatalf("expected a dotted ref, got %+v", bs)
	}
	if m := later.Memories[4]; m.About != dotted || m.Basis != nil {
		t.Fatalf("expected a dotted about without basis, got %+v", m)
	}
	if m := later.Memories[5]; m.Basis == nil || m.Basis.Ref != m.ID {
		t.Fatalf("expected a self-ref, got %+v", m)
	}
	assertDelivery := func(protected bool) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, later.Memories...)
			for i, m := range later.Memories {
				p1Want(t, out, m, budget, protected && i < 5)
			}
		}
	}
	assertDelivery(true)
	for i, qualification := range []string{`,"extent":"partial"`, ""} {
		detailSave(t, db, turnSource(s, i+3), fmt.Sprintf(`{"memories":[
			{"ref":%q,"knows":[{"who":"Theo"%s}]},
			{"ref":%q,"knows":[{"who":"Theo"%s}]},
			{"ref":%q,"knows":[{"who":"Theo"%s}]}]}`, object.ID, qualification, replacement.ID, qualification, previous.ID, qualification))
		assertDelivery(qualification != "")
	}
}

func TestP1MutedBasisMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, original := detailSave(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"fact","body":"The mock trial uses a brass seal.","hide_from":["Theo"]},
		{"id":"m2","kind":"fact","body":"The market closes early."}]}`)
	source, control := original.Memories[0], original.Memories[1]
	src := turnSource(s, 1)
	raw := fmt.Sprintf(`{"memories":[{"id":"m1","kind":"view","owner":"Nora","aspect":"memory",
		"body":"Nora remembers which seal the trial uses.","basis":{"ref":%q}}]}`, source.ID)
	before, _ := detailSave(t, db, src, raw)
	after, derived := p1Remake(t, db, src, raw)
	if before.ID == after.ID {
		t.Fatal("remake reused the view's job")
	}
	view := derived.Memories[0]
	if view.Basis == nil || view.Basis.Ref != source.ID {
		t.Fatalf("expected a quoted basis, got %+v", view.Basis)
	}
	unmuted := p1Delivery(t, db, s, 4000, view, control)
	if !strings.Contains(lineOf(unmuted, view.ID), source.Body) {
		t.Fatalf("unmuted basis missing:\n%s", unmuted.Block)
	}
	for _, hold := range []struct{ id, flag string }{{source.ID, HoldMute}, {view.ID, HoldPin}} {
		if changed, err := db.SetMemoryHold(s.Key, hold.id, hold.flag); err != nil || !changed {
			t.Fatalf("set %s on %s: changed=%t, err=%v", hold.flag, hold.id, changed, err)
		}
	}
	assertDelivery := func(protected bool) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, view, control)
			p1Want(t, out, view, budget, protected)
			p1Want(t, out, control, budget, false)
			if has(out.IDs, source.ID) || strings.Contains(out.Block, source.Body) {
				t.Fatalf("muted source was quoted:\n%s", out.Block)
			}
		}
	}
	assertDelivery(true)
	p1Knowledge(t, db, turnSource(s, 2), source.ID, `,"via":"guess"`)
	assertDelivery(true)
	p1Knowledge(t, db, turnSource(s, 3), source.ID, "")
	assertDelivery(false)
}

func TestP1RetiredAboutMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	src := turnSource(s, 0)
	fact := func(body string) string {
		return fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":"North Gate","slot":"access","body":%q,"hide_from":["Theo"]}]}`, body)
	}
	before, original := detailSave(t, db, src, fact("The violet pass opens the gate."))
	retired := original.Memories[0]
	later, derived := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Nora","aspect":"memory","about":%q,"body":"Nora remembers the gate pass."},
		{"id":"m2","kind":"view","owner":"Nora","aspect":"memory","body":"Nora remembers the spring fair."}]}`, retired.ID))
	view, control := derived.Memories[0], derived.Memories[1]
	var field string
	if err := db.sql.QueryRow(`SELECT field FROM search_refs WHERE job_id=? AND item=? AND ref=?`,
		later.ID, view.ID, retired.ID).Scan(&field); err != nil || field != "about" ||
		view.About != retired.ID || view.Basis != nil || view.At != "" {
		t.Fatalf("expected an about-only indexed edge, field=%q, err=%v, view=%+v", field, err, view)
	}
	assertDelivery := func(protected, remade bool) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, view, control)
			p1Want(t, out, view, budget, protected)
			p1Want(t, out, control, budget, false)
			if remade && (has(out.IDs, retired.ID) || strings.Contains(out.Block, retired.Body)) {
				t.Fatalf("retired source appeared in delivery:\n%s", out.Block)
			}
		}
	}
	assertDelivery(true, false)
	after, _ := p1Remake(t, db, src, fact("The square violet pass opens the gate."))
	if before.ID == after.ID {
		t.Fatal("remake reused the original job")
	}
	assertDelivery(true, true)
	p1Knowledge(t, db, turnSource(s, 2), retired.ID, `,"extent":"partial"`)
	assertDelivery(true, true)
	p1Knowledge(t, db, turnSource(s, 3), retired.ID, "")
	assertDelivery(false, true)
}

func TestP1FormerlyObjectMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, items := detailSave(t, db, turnSource(s, 0), `{
		"entities":[{"id":"n1","type":"object","name":"Silver Lockbox"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","slot":"contents","body":"A coded receipt is concealed inside.","hide_from":["Theo"]},
			{"id":"m2","kind":"fact","about":"Inn","slot":"inventory","body":"The Silver Lockbox is under the stair."},
			{"id":"m3","kind":"fact","about":"Market","slot":"timetable","body":"Market closes at dusk."}]}`)
	prior, publicPrior := items.Memories[1], items.Memories[2]
	src := turnSource(s, 1)
	raw := func(body string) string {
		return fmt.Sprintf(`{"memories":[
			{"id":"m1","kind":"fact","about":"Inn","slot":"inventory","body":%q,"was":[%q]},
			{"id":"m2","kind":"fact","about":"Market","slot":"timetable","body":"Market closes at noon.","was":[%q]}]}`, body, prior.ID, publicPrior.ID)
	}
	before, _ := detailSave(t, db, src, raw("The inn inventory was moved before noon."))
	after, remade := p1Remake(t, db, src, raw("The inn inventory was moved at noon."))
	if before.ID == after.ID {
		t.Fatal("remake reused the replacement's job")
	}
	current, control := remade.Memories[0], remade.Memories[1]
	assertDelivery := func(protected bool) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, current, control)
			p1Want(t, out, current, budget, protected)
			p1Want(t, out, control, budget, false)
			if !strings.Contains(lineOf(out, control.ID), "(formerly T1: "+publicPrior.Body+")") {
				t.Fatalf("public replacement lost its prior value:\n%s", out.Block)
			}
			if has(out.IDs, prior.ID) || strings.Contains(out.Block, prior.Body) ||
				strings.Contains(lineOf(out, current.ID), "formerly") {
				t.Fatalf("protected prior value leaked:\n%s", out.Block)
			}
		}
	}
	assertDelivery(true)
	p1Knowledge(t, db, turnSource(s, 2), current.ID, `,"extent":"partial"`)
	assertDelivery(true)
	p1Knowledge(t, db, turnSource(s, 3), current.ID, "")
	assertDelivery(false)
}

func TestP1AboutIndirectProtectionMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, first := detailSave(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"fact","about":"East Dock","slot":"signal","body":"The first signal is a red scarf.","hide_from":["Theo"]},
		{"id":"m2","kind":"fact","body":"The market opens at sunrise."}]}`)
	prior, public := first.Memories[0], first.Memories[1]
	_, second := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{
		"entities":[{"id":"n1","name":"Silver Lockbox","type":"object"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"East Dock","slot":"signal","body":"The new signal is a blue lantern.","was":[%q]},
			{"id":"m2","kind":"fact","about":"n1","slot":"contents","body":"A coded receipt is hidden inside.","hide_from":["Theo"]},
			{"id":"m3","kind":"fact","body":"The Silver Lockbox is beneath the stairs."}]}`, prior.ID))
	replacement, object := second.Memories[0], second.Memories[2]
	_, third := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Nora","aspect":"memory","about":%q,"body":"Nora remembers the blue lantern signal."},
		{"id":"m2","kind":"view","owner":"Nora","aspect":"memory","about":%q,"body":"Nora remembers where to find the box beneath the stairs."},
		{"id":"m3","kind":"view","owner":"Nora","aspect":"memory","about":%q,"body":"Nora plans to visit the market at sunrise."}]}`,
		replacement.ID, object.ID, public.ID))

	assertDelivery := func(t *testing.T, view StoredMemory, protected bool) {
		t.Helper()
		for _, budget := range []int{0, 4000} {
			p1Want(t, p1Delivery(t, db, s, budget, view), view, budget, protected)
		}
	}
	for i, source := range []StoredMemory{replacement, object, public} {
		view := third.Memories[i]
		if view.About != source.ID || view.Basis != nil || view.At != "" || view.Job == source.Job {
			t.Fatalf("expected an about-only view in a separate job: %+v", view)
		}
	}
	t.Run("was", func(t *testing.T) {
		view := third.Memories[0]
		assertDelivery(t, view, true)
		p1Knowledge(t, db, turnSource(s, 3), replacement.ID, `,"via":"추측"`)
		assertDelivery(t, view, true)
		p1Knowledge(t, db, turnSource(s, 4), replacement.ID, `,"extent":"부분"`)
		assertDelivery(t, view, true)
		p1Knowledge(t, db, turnSource(s, 5), prior.ID, "")
		assertDelivery(t, view, true)
		p1Knowledge(t, db, turnSource(s, 6), replacement.ID, "")
		assertDelivery(t, view, false)
	})
	t.Run("object", func(t *testing.T) {
		view := third.Memories[1]
		assertDelivery(t, view, true)
		p1Knowledge(t, db, turnSource(s, 7), object.ID, `,"via":"추측","extent":"부분"`)
		assertDelivery(t, view, true)
		p1Knowledge(t, db, turnSource(s, 8), object.ID, "")
		assertDelivery(t, view, false)
	})
	t.Run("public", func(t *testing.T) {
		assertDelivery(t, third.Memories[2], false)
	})
}

func p1WantNoFormerly(t *testing.T, d Delivery, prior StoredMemory, budget int, records ...StoredMemory) {
	t.Helper()
	for _, m := range records {
		if strings.Contains(lineOf(d, m.ID), "(formerly ") {
			t.Errorf("%s quoted a previous value in %q", m.ID, lineOf(d, m.ID))
		}
	}
	if has(d.IDs, prior.ID) || d.SecretIDs[prior.ID] || strings.Contains(d.PDFBlock, prior.Body) ||
		(budget == 0 && (strings.Contains(d.Block, prior.Body) || strings.Contains(d.RetainedBlock, prior.Body))) {
		t.Errorf("%s appeared after replacement:\n%s", prior.ID, d.Block)
	}
}

func TestP1RP8LocationMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, events := detailSave(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"event","body":"A clandestine handoff took place.","hide_from":["Theo"]},
		{"id":"m2","kind":"event","body":"The courier entered the warehouse.","at":"m1"}]}`)
	src := turnSource(s, 1)
	// The separate Nora boundary lets the remake retire the fact. The new
	// value explicitly resolves Nora's boundary so Theo tests the at chain.
	_, old := detailSave(t, db, src, fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":"Courier","slot":"지금/위치","body":"The courier is inside the warehouse.",
		 "at":%q,"hide_from":["Nora"]}]}`, events.Memories[1].ID))
	prior := old.Memories[0]
	t.Run("previous_location", func(t *testing.T) {
		for _, budget := range []int{0, 4000} {
			p1Want(t, p1Delivery(t, db, s, budget, prior), prior, budget, true)
		}
	})
	_, next := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"The courier joins the public dinner."},
		{"id":"m2","kind":"fact","about":"Courier","slot":"지금/위치","body":"The courier sits at the inn table.",
		 "at":"m1","was":[%q],"knows":[{"who":"Nora"}]}]}`, prior.ID))
	dinner, current := next.Memories[0], next.Memories[1]
	check := func(phase string) {
		for _, budget := range []int{0, 4000} {
			t.Run(fmt.Sprintf("%s_budget_%d", phase, budget), func(t *testing.T) {
				out := p1Delivery(t, db, s, budget, current, dinner)
				p1WantNoFormerly(t, out, prior, budget, current, dinner)
				p1Want(t, out, current, budget, false)
				p1Want(t, out, dinner, budget, false)
			})
		}
	}
	check("active")
	p1Remake(t, db, src, `{"memories":[{"id":"m1","kind":"fact","body":"A clock struck midnight."}]}`)
	book := p1Book(t, db, s)
	if book.byID[prior.ID] != nil || !slices.ContainsFunc(book.retiredLinks[prior.ID], func(link retiredSourceLink) bool {
		return link.field == "at" && link.ref == events.Memories[1].ID
	}) {
		t.Fatalf("expected retired location with an at link, got %+v", book.retiredLinks[prior.ID])
	}
	check("retired")
}

func TestP1RP3ObjectMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, old := detailSave(t, db, turnSource(s, 0), `{
		"entities":[{"id":"n1","name":"Brass Key Tag","type":"object"}],
		"memories":[
			{"id":"m1","kind":"fact","about":"n1","body":"The tag opens a hidden vault.","hide_from":["Theo"]},
			{"id":"m2","kind":"fact","about":"Courier","slot":"지금/차림·소지","body":"The Brass Key Tag is in the courier's coat."},
			{"id":"m3","kind":"event","body":"The courier crossed the bridge."},
			{"id":"m4","kind":"fact","body":"The Brass Key Tag was inside a zipped pocket.","at":"m3"}]}`)
	prior := old.Memories[1]
	t.Run("previous_possession", func(t *testing.T) {
		for _, budget := range []int{0, 4000} {
			p1Want(t, p1Delivery(t, db, s, budget, prior), prior, budget, true)
		}
	})
	t.Run("object_only_child", func(t *testing.T) {
		bridge, pocket := old.Memories[2], old.Memories[3]
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, bridge, pocket)
			p1Want(t, out, bridge, budget, false)
			p1Want(t, out, pocket, budget, true)
			if strings.Contains(out.PDFBlock, "Brass Key Tag") || strings.Contains(out.Block, "(formerly ") {
				t.Fatalf("unexpected object history:\n%s", out.Block)
			}
		}
	})
	_, next := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"The courier presents a receipt to Lena."},
		{"id":"m2","kind":"fact","about":"Courier","slot":"지금/차림·소지","body":"The courier carries a copper receipt.",
		 "at":"m1","was":[%q]}]}`, prior.ID))
	presentation, receipt := next.Memories[0], next.Memories[1]
	t.Run("public_replacement", func(t *testing.T) {
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, receipt, presentation)
			p1WantNoFormerly(t, out, prior, budget, receipt, presentation)
			p1Want(t, out, receipt, budget, false)
			p1Want(t, out, presentation, budget, false)
		}
	})
	_, repeated := detailSave(t, db, turnSource(s, 2), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":"Courier","slot":"지금/차림·소지",
		 "body":"The courier moved the Brass Key Tag into a boot.","was":[%q]}]}`, prior.ID))
	_, derived := detailSave(t, db, turnSource(s, 3), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"view","owner":"Lena","aspect":"memory",
		 "body":"Lena remembers what was moved into the boot.","basis":{"from":%q}}]}`, repeated.Memories[0].ID))
	t.Run("cross_job_remention", func(t *testing.T) {
		tag, view := repeated.Memories[0], derived.Memories[0]
		if tag.Job == prior.Job {
			t.Fatal("the remention must be in a different job")
		}
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, tag, view)
			p1Want(t, out, tag, budget, true)
			p1Want(t, out, view, budget, true)
			if strings.Contains(out.PDFBlock, "Brass Key Tag") || strings.Contains(out.PDFBlock, "(formerly ") {
				t.Fatalf("secret object history in the public block:\n%s", out.PDFBlock)
			}
		}
	})
	_, chained := detailSave(t, db, turnSource(s, 4), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"fact","about":"Courier","slot":"지금/차림·소지",
		 "body":"The Brass Key Tag is now inside the courier's glove.","was":[%q]}]}`, receipt.ID))
	t.Run("cross_job_remention_two_hops", func(t *testing.T) {
		tag := chained.Memories[0]
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, tag)
			p1Want(t, out, tag, budget, true)
			if strings.Contains(out.PDFBlock, "Brass Key Tag") || strings.Contains(out.PDFBlock, "(formerly ") {
				t.Fatalf("secret object history in the public block:\n%s", out.PDFBlock)
			}
		}
	})
}

func TestP1RP1EventMariaDB(t *testing.T) {
	db := testDB(t)
	s := p1Scene(t, db)
	_, old := detailSave(t, db, turnSource(s, 0), `{"memories":[
		{"id":"m1","kind":"fact","body":"Ian and Sera agreed on a secret signal.","hide_from":["Theo"]}]}`)
	prior := old.Memories[0]
	_, next := detailSave(t, db, turnSource(s, 1), fmt.Sprintf(`{"memories":[
		{"id":"m1","kind":"event","body":"Ian and Sera meet in the square."},
		{"id":"m2","kind":"fact","body":"Their signal has changed.","at":"m1","about":%[1]q,"was":[%[1]q]},
		{"id":"m3","kind":"event","body":"Ian enters the locked hall."},
		{"id":"m4","kind":"fact","body":"Ian pockets a concealed note.","at":"m3","hide_from":["Theo"]},
		{"id":"m5","kind":"event","body":"Sera gives an instruction at the gate."},
		{"id":"m6","kind":"fact","body":"The instruction repeats their arrangement.","at":"m5","about":%[1]q},
		{"id":"m7","kind":"event","body":"Ian posts a notice at the quay."},
		{"id":"m8","kind":"fact","body":"The notice encodes their arrangement.","at":"m7","basis":{"from":%[1]q}}]}`, prior.ID))
	meeting, replacement := next.Memories[0], next.Memories[1]
	t.Run("public_event", func(t *testing.T) {
		for _, budget := range []int{0, 4000} {
			out := p1Delivery(t, db, s, budget, meeting, replacement)
			if strings.Contains(out.PDFBlock, prior.Body) || strings.Contains(out.PDFBlock, "(formerly ") {
				t.Fatalf("secret history in the public block:\n%s", out.PDFBlock)
			}
			p1Want(t, out, meeting, budget, false)
			p1Want(t, out, replacement, budget, true)
			if budget > 0 && !strings.Contains(lineOf(out, replacement.ID), "(formerly T1: "+prior.Body+")") {
				t.Fatalf("secret replacement lost its equally protected history:\n%s", out.RetainedBlock)
			}
		}
	})
	for i, name := range []string{"direct_child", "about_child", "basis_child"} {
		t.Run(name, func(t *testing.T) {
			event, child := next.Memories[2+i*2], next.Memories[3+i*2]
			for _, budget := range []int{0, 4000} {
				out := p1Delivery(t, db, s, budget, event, child)
				p1Want(t, out, event, budget, true)
				p1Want(t, out, child, budget, true)
				if strings.Contains(lineOf(out, event.ID), "(formerly ") ||
					strings.Contains(lineOf(out, child.ID), "(formerly ") {
					t.Fatalf("unexpected history on an event or its child:\n%s", out.Block)
				}
			}
		})
	}
}
