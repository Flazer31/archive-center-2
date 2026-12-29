package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestProtectedNamesAfterConcealedAliasFixpoint(t *testing.T) {
	fixture := castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", Body: "VaultKey opens the north door."},
				{Kind: "fact", Body: "ArchiveSeal closes the west door."},
			},
			jobs:  []int64{1, 2},
			holds: map[int64]string{1: HoldPin, 2: HoldPin},
		}},
		cast: []string{"Alice", "Bob", "Raven", "VaultKey", "Dana", "Eli", "ArchiveSeal"},
		relations: []memory.KnownRelation{
			{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1},
			{ID: "R2", Name: "N6", SameAs: "N7", How: "alias", Turn: 1},
		},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("N4", "visitor", 1), hiddenFrom("N5", "N2", 1), hiddenFrom("N8", "N6", 1),
			{Target: "N5", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N3", Extent: "full"}},
			{Target: "N8", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N7", Extent: "full"}},
			{Target: "R1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N3", Via: "message from Raven"}},
			{Target: "R2", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N7", Via: "message about VaultKey"}},
		},
	}
	d := bundleDelivery(t, castFixtureDB(t, fixture), ledgerScope(2), DeliveryRequest{Input: "What opens the door?", Chars: 3000, Secret: 3000})
	for _, fact := range fixture.f.memories {
		if strings.Contains(d.PDFBlock, fact.Body) || !strings.Contains(d.RetainedBlock, fact.Body) {
			t.Errorf("%q escaped the retained lane: public %q, retained %q", fact.Body, d.PDFBlock, d.RetainedBlock)
		}
	}
}

func TestDeliverTransitiveProtectedNameBoundary(t *testing.T) {
	const fact = "Raven opens the north door."
	fixture := castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{{Kind: "fact", Body: fact}},
			holds:    map[int64]string{1: HoldPin},
		}},
		firstName: "Raven",
		cast:      []string{"Mina", "Guard"},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("N1", "N2", 1), hiddenFrom("N2", "N3", 1),
		},
	}
	d := bundleDelivery(t, castFixtureDB(t, fixture), ledgerScope(2), DeliveryRequest{Input: "What opens the door?", Chars: 3000, Secret: 3000})
	line := lineWith(d.RetainedBlock, fact)
	if !strings.Contains(line, "hide from: Mina") || !strings.Contains(line, "hide from: Guard") ||
		strings.Contains(d.PDFBlock, "Raven") || strings.Contains(d.PDFBlock, "Mina") || strings.Contains(d.PDFBlock, "Guard") {
		t.Fatalf("expected both name boundaries in the retained lane: public %q, retained %q", d.PDFBlock, d.RetainedBlock)
	}
}

func TestProtectedObjectIndexAfterConcealedAliasFixpoint(t *testing.T) {
	fixture := castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", About: "N5", Body: "The combination is written on a card.", Awareness: memory.Awareness{
					HideFrom: memory.Who{"N2"}, Knows: []memory.Knows{{Who: "N3", Extent: "full"}},
				}},
				{Kind: "fact", About: "N5", Body: "The spare key is under the mat."},
			},
			holds: map[int64]string{1: HoldPin, 2: HoldPin},
		}},
		cast:      []string{"Alice", "Bob", "Raven", "Vault"},
		nameTypes: map[string]string{"Vault": "object"},
		relations: []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1}},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("N4", "visitor", 1),
			{Target: "R1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N3", Via: "message from Raven"}},
		},
	}
	d := bundleDelivery(t, castFixtureDB(t, fixture), ledgerScope(1), DeliveryRequest{Input: "How does the vault open?", Chars: 3000, Secret: 3000})
	for _, fact := range fixture.f.memories {
		if strings.Contains(d.PDFBlock, fact.Body) || !strings.Contains(d.RetainedBlock, fact.Body) {
			t.Errorf("%q must be retained: public %q, retained %q", fact.Body, d.PDFBlock, d.RetainedBlock)
		}
	}
}

func TestDeliverObligationInheritsSecretAcrossProtectedNameAlias(t *testing.T) {
	const obligation = "Return the stolen ledger to the vault"
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", About: "N2", Body: "Courier stole the ledger from the vault",
					Awareness: memory.Awareness{HideFrom: memory.Who{"guard"}}},
				{Kind: "fact", Mode: "의무", About: "N1", To: memory.Who{"N3"}, Body: obligation},
			},
			holds: map[int64]string{2: HoldPin},
		}},
		firstName:     "Mina",
		cast:          []string{"Courier", "Other"},
		relations:     []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1}},
		nameAwareness: []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
	})
	scope := ledgerScope(1)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	book, names, _, _ := deliveryAwarenessBook(k, awarenessNames(k), nil)
	if book.full == nil || book.whoKey("N2") == book.whoKey("N3") || book.full.whoKey("N2") != book.full.whoKey("N3") {
		t.Fatal("fixture must split the concealed alias in the delivery book")
	}
	m := &k.Memories[1]
	if p := book.RecordProtection(m.ID, AwarenessPlacement{}); p.Retained {
		t.Fatalf("fixture must lose the obligation boundary in the filtered book alone: %+v", p)
	}
	p, _ := recordProtectionWithNames(m, book, names, AwarenessPlacement{})
	if !slices.ContainsFunc(p.Unresolved, func(a memory.KnownAwareness) bool {
		return a.Target == "M1" && a.Kind == "hide_from" && a.Who == "guard"
	}) {
		t.Fatalf("the obligation lost M1's guard boundary: %+v", p)
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{Input: "What must Mina do about the ledger?", Chars: 3000, Secret: 3000})
	line := lineWith(d.RetainedBlock, obligation)
	const header = "- [for the lines below] hide from: guard | hide from: visitor\n"
	if strings.Contains(d.PDFBlock, obligation) || !d.SecretIDs["M2"] || !strings.HasPrefix(line, "  - ") ||
		!strings.Contains(d.RetainedBlock, header+line+"\n") {
		t.Fatalf("obligation must carry both boundaries in the retained group: public %q, retained %q", d.PDFBlock, d.RetainedBlock)
	}
	t.Run("inherited_boundary_what", func(t *testing.T) {
		d := bundleDelivery(t, db, scope, DeliveryRequest{
			Input: "What must Mina do about the ledger?", Chars: 3000, Secret: 3000, Only: map[string]bool{"M2": true},
		})
		line := lineWith(d.RetainedBlock, obligation)
		if !slices.Equal(d.IDs, []string{"M2"}) || !d.SecretIDs["M2"] || strings.Contains(d.PDFBlock, "Courier") ||
			!strings.Contains(line, "(what: Courier stole the ledger from the vault)") ||
			!strings.Contains(line, "hide from: guard") || !strings.Contains(line, "hide from: visitor") {
			t.Fatalf("M2's inherited description must carry both boundaries: public %q, retained %q, IDs %v", d.PDFBlock, d.RetainedBlock, d.IDs)
		}
	})
}

func TestDeliverEchoIgnoresMetadataProtectedAlias(t *testing.T) {
	fixture := castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{{Kind: "fact", About: "N3", Slot: "work", Body: "Edward files the papers."}},
			holds:    map[int64]string{1: HoldPin},
		}},
		cast:          []string{"Edward", "Edward Vale", "Raven"},
		nameAwareness: []memory.KnownAwareness{hiddenFrom("N4", "visitor", 1)},
	}
	req := DeliveryRequest{Input: "Who files the papers?", Chars: 3000, Secret: 3000}
	scope := ledgerScope(1)
	before := bundleDelivery(t, castFixtureDB(t, fixture), scope, req)
	if !strings.Contains(before.PDFBlock, "Edward Vale") || !strings.Contains(before.PDFBlock, "Edward files the papers.") {
		t.Fatalf("control must show both the subject and its body: %q", before.PDFBlock)
	}
	fixture.relations = []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1}}
	fixture.nameAwareness = append(fixture.nameAwareness, memory.KnownAwareness{
		Target: "R1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N3", Via: "message from Raven"},
	})
	after := bundleDelivery(t, castFixtureDB(t, fixture), scope, req)
	if after.PDFBlock != before.PDFBlock {
		t.Fatalf("concealed alias changed the public subject: before %q, after %q", before.PDFBlock, after.PDFBlock)
	}
	fixture.nameAwareness = fixture.nameAwareness[:1]
	visible := bundleDelivery(t, castFixtureDB(t, fixture), scope, req)
	if line := lineWith(visible.PDFBlock, "Edward files the papers."); line == "" || strings.Contains(line, "Edward Vale") {
		t.Fatalf("a public alias should elide the subject label: %q", visible.PDFBlock)
	}
}

func TestDeliverBasisRefInheritsProtectedSourceMetadata(t *testing.T) {
	const source = "Transfer the documents"
	const first, second = "The transfer looks necessary.", "The timing looks good."
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{
			memories: []memory.Memory{
				{Kind: "fact", Body: source, Basis: &memory.Basis{Via: "message from Raven"}},
				{Kind: "view", Owner: "N1", Body: first, Basis: &memory.Basis{Ref: "M1"}},
				{Kind: "view", Owner: "N1", Body: second, Basis: &memory.Basis{Ref: "M2"}},
			},
			jobs:  []int64{1, 2, 3},
			holds: map[int64]string{2: HoldPin, 3: HoldPin},
		}},
		cast:          []string{"Raven"},
		nameAwareness: []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
	})
	req := DeliveryRequest{Input: "What about the transfer?", Chars: 3000}
	for _, secret := range []int{0, 3000} {
		req.Secret = secret
		d := bundleDelivery(t, db, ledgerScope(3), req)
		for _, text := range []string{source, first, second} {
			if strings.Contains(d.PDFBlock, text) || strings.Contains(d.RetainedBlock, text) != (secret > 0) {
				t.Errorf("secret=%d, %q: public %q, retained %q", secret, text, d.PDFBlock, d.RetainedBlock)
			}
		}
	}
}

func TestDeliverAliasLinesProtectedKnowledgeSource(t *testing.T) {
	const alias = "Masked Knight = Edward"
	fixture := castConnector{
		contrastConnector: contrastConnector{&contrastFixture{}},
		cast:              []string{"Masked Knight", "Edward", "Raven"},
		relations:         []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1}},
		nameAwareness:     []memory.KnownAwareness{hiddenFrom("N4", "visitor", 1)},
	}
	scope := ledgerScope(1)
	req := DeliveryRequest{Input: "Masked Knight", Chars: 3000, Secret: 3000}
	control := bundleDelivery(t, castFixtureDB(t, fixture), scope, req)
	if len(control.Names) != 1 || !strings.Contains(control.PDFBlock, alias) {
		t.Fatalf("unprotected alias fixture: names %q, block %q", control.Names, control.PDFBlock)
	}
	fixture.nameAwareness = append(fixture.nameAwareness, memory.KnownAwareness{
		Target: "R1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N3", Via: "message from Raven"},
	})
	db := castFixtureDB(t, fixture)
	for _, budget := range []int{3000, 0} {
		req.Secret = budget
		d := bundleDelivery(t, db, scope, req)
		if len(d.Names) != 0 || strings.Contains(d.PDFBlock, alias) {
			t.Fatalf("secret=%d exposed the alias: names %q, block %q", budget, d.Names, d.PDFBlock)
		}
		if budget == 0 {
			if len(d.SecretNames) != 0 || d.RetainedBlock != "" {
				t.Fatalf("alias reached the retained block without a budget: %q", d.RetainedBlock)
			}
		} else if len(d.SecretNames) != 1 || !strings.Contains(d.SecretNames[0], alias) ||
			!strings.Contains(d.SecretNames[0], "hide from: visitor") || !strings.Contains(d.RetainedBlock, d.SecretNames[0]) {
			t.Fatalf("alias or Raven's boundary missing: names %q, retained %q", d.SecretNames, d.RetainedBlock)
		}
	}
}

func TestDeliverAliasLinesResolvedRetainedEndpointStaysSecret(t *testing.T) {
	const alias = "Courier = Other"
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{}},
		cast:              []string{"Courier", "Other"},
		relations:         []memory.KnownRelation{{ID: "R1", Name: "N2", SameAs: "N3", How: "alias", Turn: 1}},
		nameAwareness: []memory.KnownAwareness{
			hiddenFrom("N2", "visitor", 1),
			{Target: "N2", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "visitor", Extent: "full"}},
		},
	})
	scope := ledgerScope(1)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	book, names, _, _ := deliveryAwarenessBook(k, awarenessNames(k), nil)
	if p := book.RecordProtection("N2", AwarenessPlacement{}); !p.Retained || p.Protected() {
		t.Fatalf("fixture must have a resolved but retained endpoint: %+v", p)
	}
	if book.full == nil || book.whoKey("N2") == book.whoKey("N3") || book.full.whoKey("N2") != book.full.whoKey("N3") {
		t.Fatal("delivery book must exclude the alias from public identity")
	}
	if replaced := pinReplacements(k, book, names); !replaced.protected["R1"] || len(replaced.public.Relations) != 0 {
		t.Fatalf("audience projection kept the retained alias public: %+v", replaced.public.Relations)
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{Input: "Courier", Chars: 3000, Secret: 3000})
	if len(d.Names) != 0 || strings.Contains(d.PDFBlock, alias) ||
		len(d.SecretNames) != 1 || !strings.Contains(d.SecretNames[0], alias) || !strings.Contains(d.RetainedBlock, alias) {
		t.Fatalf("alias must be retained: names %q, secret names %q, public %q, retained %q", d.Names, d.SecretNames, d.PDFBlock, d.RetainedBlock)
	}
}

func TestDeliverBasisLowercaseProtectedSource(t *testing.T) {
	const body = "The dock seems safe."
	f := &contrastFixture{
		memories: []memory.Memory{{Kind: "view", Owner: "N1", Body: body, Basis: &memory.Basis{Via: "report", From: "n2"}}},
		holds:    map[int64]string{1: HoldPin},
	}
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{f},
		cast:              []string{"Raven"},
		nameAwareness:     []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
	})
	d := bundleDelivery(t, db, ledgerScope(1), DeliveryRequest{Input: "Is the dock safe?", Chars: 3000, Secret: 3000})
	if strings.Contains(d.PDFBlock, body) || strings.Contains(d.PDFBlock, "Raven") ||
		!strings.Contains(d.RetainedBlock, body) || !strings.Contains(d.RetainedBlock, "Raven") ||
		!strings.Contains(d.RetainedBlock, "hide from: visitor") {
		t.Fatalf("lowercase basis source escaped or lost its boundary: public %q, retained %q", d.PDFBlock, d.RetainedBlock)
	}

	k := memory.Known{
		Names:     []memory.KnownName{{ID: "N2", Name: "Raven"}},
		Awareness: []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
	}
	protect := protectedNameLookup(k, NewAwarenessBook(k), map[string]string{"N2": "Raven"}, nil)
	m := memory.KnownMemory{Memory: memory.Memory{Kind: "fact", Body: "The dock is open."}}
	for _, knows := range []memory.Knows{{Who: "n2"}, {Who: "N1", From: "n2"}} {
		rows := []memory.KnownAwareness{{Kind: "knows", Knows: knows}}
		if got := protect.boundaries(&m, rows); !sameBoundary(got, k.Awareness) {
			t.Errorf("lowercase awareness reference %+v lost its boundary: %+v", knows, got)
		}
	}
}

func TestDeliverLedgerInLeftoverRoomKeepsPublicObligation(t *testing.T) {
	const obligation = "File the signed papers by Friday."
	public := []memory.Memory{
		{Kind: "event", Scene: "S1", Body: strings.Repeat("The negotiations continued. ", 11) + "We briefly paused."},
		{Kind: "fact", Scene: "S1", Mode: "의무", Body: obligation},
		{Kind: "event", Scene: "S1", Body: strings.Repeat("The accountants conferred. ", 40), Effects: []memory.Effect{
			{About: "N1", Slot: "fees", Value: "90", Delta: "+2"},
		}},
	}
	closing := memory.Memory{Kind: "event", Scene: "S1", Body: "The papers were filed.", Effects: []memory.Effect{
		{About: "M2", Status: "fulfilled", How: "via Raven"},
	}}
	req := DeliveryRequest{Input: "대상 fees", Chars: 400}
	deliver := func(mems []memory.Memory) Delivery {
		t.Helper()
		db := castFixtureDB(t, castConnector{
			contrastConnector: contrastConnector{&contrastFixture{
				memories: mems, jobs: []int64{1, 2, 3, 4}[:len(mems)], holds: map[int64]string{1: HoldPin},
			}},
			cast:          []string{"Raven"},
			nameAwareness: []memory.KnownAwareness{hiddenFrom("N2", "visitor", 1)},
		})
		return bundleDelivery(t, db, ledgerScope(4), req)
	}
	before := deliver(public)
	if !slices.Equal(before.IDs, []string{"M1", "M2"}) || !strings.Contains(before.PDFBlock, obligation) ||
		!slices.ContainsFunc(before.Trace, func(row TraceRow) bool {
			return row.ID == "M2" && row.Result == "taken" && row.Why != WhyInputFact && row.Size <= req.Chars/heldLedgerShare
		}) || len(before.Ledger) != 0 {
		t.Fatalf("fixture must fit the pin and open obligation with no room for the ledger: IDs %v, trace %+v, ledger %q",
			before.IDs, before.Trace, before.Ledger)
	}
	req.Chars = 600
	if roomy := deliver(public); len(roomy.Ledger) != 1 || !strings.Contains(roomy.Ledger[0], "fees: 90 (+2)") {
		t.Fatalf("fixture must request the fees ledger line: %q", roomy.Ledger)
	}
	req.Chars = 400
	after := deliver(append(slices.Clone(public), closing))
	if after.PDFBlock != before.PDFBlock || !slices.Equal(after.IDs, before.IDs) {
		t.Fatalf("protected closure changed public delivery: before %v %q, after %v %q",
			before.IDs, before.PDFBlock, after.IDs, after.PDFBlock)
	}
}

func TestDeliverBasisViaAndMetadataProtectedNameStaysSecret(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:protected-metadata", "old scene", "new scene")
	_, it := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Raven","hide_from":["visitor"]}],
		"memories":[
			{"id":"m1","kind":"view","body":"The dock seems safe","basis":{"via":"message from Raven"}},
			{"id":"m2","kind":"event","body":"The door opened","setting":"Raven's hall"},
			{"id":"m3","kind":"fact","body":"The agreement stands","terms":"never tell Raven"},
			{"id":"m4","kind":"event","body":"The tide changed","effects":[{"slot":"tide","value":"high","how":"via Raven"}]},
			{"id":"m5","kind":"fact","body":"The street is empty"}
		]}`)
	for _, m := range it.Memories {
		if ok, err := db.SetMemoryHold(s.Key, m.ID, HoldPin); err != nil || !ok {
			t.Fatalf("pin %s: %t, %v", m.ID, ok, err)
		}
	}
	d := bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{
		Input: "What changed?", Payload: printsOf(turnSource(s, 1)), Chars: 3000, Secret: 3000,
	})
	if strings.Contains(d.PDFBlock, "Raven") || !strings.Contains(d.PDFBlock, "The street is empty") {
		t.Fatalf("unexpected public output: %q", d.PDFBlock)
	}
	for _, body := range []string{"The dock seems safe", "The door opened", "The agreement stands", "The tide changed"} {
		if strings.Contains(d.PDFBlock, body) || !strings.Contains(d.RetainedBlock, body) {
			t.Errorf("%q escaped the retained lane: public %q, retained %q", body, d.PDFBlock, d.RetainedBlock)
		}
	}
}

func TestDeliverProtectedLinkDoesNotKeepEndingPublicEventOrReorderPublicLines(t *testing.T) {
	t.Run("ending event", func(t *testing.T) {
		db := testDB(t)
		s := u2Session(t, db, "chat:ending-event", "opening", "later", "breakfast")
		_, first := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Ara","type":"person"}],
			"memories":[{"id":"m1","kind":"event","body":"Repaired the windmill gears","roles":{"actor":["n1"]}}]}`)
		person, old := first.Names[0].ID, first.Memories[0].ID
		_, second := u2Save(t, db, s, 1, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","about":%q,"body":"Runs a bakery"}],
			"links":[{"from":%q,"to":"m1","rel":"causes","hide_from":["visitor"]}]}`, person, old))
		u2Save(t, db, s, 2, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":"Ordered soup","roles":{"actor":[%q]}}]}`, person))
		req := DeliveryRequest{Input: "Ara ordered soup", Payload: printsOf(turnSource(s, 2)), Chars: 3000}
		deliver := func() Delivery { return bundleDelivery(t, db, memory.ScopeOf(s), req) }
		if d := deliver(); !has(d.IDs, second.Memories[0].ID) || has(d.IDs, old) {
			t.Fatalf("hidden cause kept an ending event or lost its current fact: %q", d.PDFBlock)
		}
		if _, err := db.sql.Exec("DELETE FROM awareness WHERE target=?", second.Links[0].ID); err != nil {
			t.Fatal(err)
		}
		db.invalidateKnown()
		if d := deliver(); !has(d.IDs, old) {
			t.Fatalf("public cause did not keep the event: %q", d.PDFBlock)
		}
	})
	t.Run("pinned order", func(t *testing.T) {
		db := testDB(t)
		s := u2Session(t, db, "chat:contradiction-order", "first", "second", "third", "new scene")
		_, first := u2Save(t, db, s, 0, `{"memories":[{"id":"m1","kind":"event","body":"Harbor report"}]}`)
		_, second := u2Save(t, db, s, 1, `{"memories":[{"id":"m1","kind":"event","body":"Market inspection"}]}`)
		_, third := u2Save(t, db, s, 2, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":"Station report"}],
			"links":[{"from":%q,"to":"m1","rel":"contradicts","hide_from":["visitor"]}]}`, first.Memories[0].ID))
		for _, id := range []string{first.Memories[0].ID, second.Memories[0].ID, third.Memories[0].ID} {
			if ok, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil || !ok {
				t.Fatalf("pin %s: %t, %v", id, ok, err)
			}
		}
		req := DeliveryRequest{Input: "What happened?", Payload: printsOf(turnSource(s, 3)), Chars: 3000}
		scope := memory.ScopeOf(s)
		for i := range scope {
			scope[i].Source.Dates = map[string]string{"clock": fmt.Sprintf("2026/04/%02d", i+1)}
		}
		deliver := func() string { return bundleDelivery(t, db, scope, req).PDFBlock }
		hidden := deliver()
		if _, err := db.sql.Exec("DELETE FROM awareness WHERE target=?", third.Links[0].ID); err != nil {
			t.Fatal(err)
		}
		db.invalidateKnown()
		public := deliver()
		if _, err := db.sql.Exec("DELETE FROM links WHERE job_id=?", third.Links[0].Job); err != nil {
			t.Fatal(err)
		}
		db.invalidateKnown()
		baseline := deliver()
		lastPos, middlePos, firstPos := strings.Index(baseline, "Station report"), strings.Index(baseline, "Market inspection"), strings.Index(baseline, "Harbor report")
		if lastPos < 0 || lastPos >= middlePos || middlePos >= firstPos || public == baseline || hidden != baseline {
			t.Fatalf("unexpected transport ordering: baseline %q, public link %q, hidden link %q", baseline, public, hidden)
		}
	})
}

func TestDeliverCauseTurnsIgnoresNameProtectedLink(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:name-protected-cause", "first", "second", "new scene")
	_, older := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Raven","hide_from":["visitor"]}],
		"memories":[{"id":"m1","kind":"event","body":"The alarm rang"}]}`)
	_, later := u2Save(t, db, s, 1, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"event","body":"The gate opened"}],
		"links":[{"from":%q,"to":"m1","rel":"causes","knows":[{"who":"guard","via":"message from Raven"}]}]}`, older.Memories[0].ID))
	for _, id := range []string{older.Memories[0].ID, later.Memories[0].ID} {
		if ok, err := db.SetMemoryHold(s.Key, id, HoldPin); err != nil || !ok {
			t.Fatalf("pin %s: %t, %v", id, ok, err)
		}
	}
	req := DeliveryRequest{Input: "What happened?", Payload: printsOf(turnSource(s, 2)), Chars: 3000}
	deliver := func() string { return bundleDelivery(t, db, memory.ScopeOf(s), req).PDFBlock }
	if block := deliver(); strings.Contains(block, "← T1") || !strings.Contains(block, "The gate opened") || !strings.Contains(block, "The alarm rang") {
		t.Fatalf("name-protected cause affected the public block: %q", block)
	}
	if _, err := db.sql.Exec("DELETE FROM awareness WHERE target=?", later.Links[0].ID); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	if block := deliver(); !strings.Contains(block, "← T1") {
		t.Fatalf("public cause annotation missing: %q", block)
	}
}

func TestDeliverFormerlyProtectedNameInPriorBody(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:formerly-protected-name", "old courier", "new courier")
	job, first := u2Save(t, db, s, 0, `{"entities":[{"id":"n1","name":"Raven","type":"person"}],
		"scenes":[{"id":"s1","change":"open"}],"memories":[{"id":"m1","kind":"fact","scene":"s1","slot":"courier","body":"Raven carries the parcel"}]}`)
	u2Save(t, db, s, 1, fmt.Sprintf(`{"memories":[{"id":"m1","kind":"fact","scene":"S1","slot":"courier",
		"body":"A new courier carries the parcel","was":%q}]}`, first.Memories[0].ID))
	deliver := func() Delivery {
		return bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: "Who carries the parcel?", Chars: 2000})
	}
	if before := deliver(); !strings.Contains(before.PDFBlock, "formerly T1: Raven") {
		t.Fatalf("public predecessor fixture: %q", before.PDFBlock)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := db.saveAwareness(tx, job, first.Names[0].ID, memory.Awareness{HideFrom: memory.Who{"visitor"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	if after := deliver(); !strings.Contains(after.PDFBlock, "A new courier") || strings.Contains(after.PDFBlock, "Raven") {
		t.Fatalf("formerly divulged a protected name: %q", after.PDFBlock)
	}
}

func TestDeliverSecretSameAsDoesNotExpandPublicLedger(t *testing.T) {
	db := testDB(t)
	s := u2Session(t, db, "chat:protected-ledger-alias", "opening", "later")
	job, _ := u2Save(t, db, s, 0, fmt.Sprintf(`{"entities":[{"id":"n1","name":"Mina","type":"person"},{"id":"n2","name":"Ara","type":"person"}],
		"scenes":[{"id":"s1","change":"open"}],"memories":[{"id":"m1","kind":"event","scene":"s1","body":%q,
		"effects":[{"about":"n2","slot":"balance","value":"90","delta":"-10"}]}]}`, strings.Repeat("The long negotiations continued. ", 100)))
	deliver := func(input string) Delivery {
		return bundleDelivery(t, db, memory.ScopeOf(s), DeliveryRequest{Input: input, Chars: 300})
	}
	before := deliver("Mina balance")
	if control := deliver("Ara balance"); len(control.Ledger) != 1 || len(before.Ledger) != 0 {
		t.Fatalf("expected a ledger for Ara only: Mina %q, Ara %q", before.Ledger, control.Ledger)
	}
	tx, err := db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	relation, err := tx.Exec(`INSERT INTO name_relations(session_key,job_id,name_ref,same_as,how,q) VALUES (?,?,'N2','N1','alias','')`, s.Key, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := relation.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.saveAwareness(tx, job, fmt.Sprintf("R%d", id), memory.Awareness{HideFrom: memory.Who{"visitor"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.invalidateKnown()
	if after := deliver("Mina balance"); after.PDFBlock != before.PDFBlock || !slices.Equal(after.Ledger, before.Ledger) {
		t.Fatalf("secret identity expanded public anchors: before %q, after %q", before.PDFBlock, after.PDFBlock)
	}
}

func TestDeliverSecretSecondSlotDoesNotResurrectPublicFact(t *testing.T) {
	public := []memory.Memory{
		{Kind: "fact", Scene: "S1", About: "N1", Slot: "account", Body: "The original contract"},
		{Kind: "event", Scene: "S1", Body: "The fee changed", Effects: []memory.Effect{
			{About: "N1", Slot: "fee", Value: "100", Was: memory.Refs{"M1"}},
		}},
	}
	secret := memory.Memory{Kind: "event", Scene: "S1", Body: "The date changed",
		Effects:   []memory.Effect{{About: "N1", Slot: "date", Value: "Friday", Was: memory.Refs{"M1"}}},
		Awareness: memory.Awareness{HideFrom: memory.Who{"visitor"}}}
	deliver := func(mems []memory.Memory) Delivery {
		db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2, 3}[:len(mems)], holds: map[int64]string{1: HoldPin}})
		return bundleDelivery(t, db, ledgerScope(3), DeliveryRequest{Input: "대상 계약", Chars: 1000, Secret: 1000})
	}
	before := deliver(public)
	after := deliver(append(slices.Clone(public), secret))
	if slices.Contains(before.IDs, "M1") || slices.Contains(after.IDs, "M1") ||
		before.PDFBlock != after.PDFBlock || !after.SecretIDs["M3"] {
		t.Fatalf("secret second slot changed public supersession: before %q, after %q, IDs %v", before.PDFBlock, after.PDFBlock, after.IDs)
	}
}

func TestDeliverSecretSceneTransitionDoesNotChangePublicSelection(t *testing.T) {
	public := memory.Memory{Kind: "event", Scene: "S1", Body: "A lantern went out at the dock."}
	secret := memory.Memory{Kind: "event", Scene: "S2", Body: "A hidden passage opened.",
		Awareness: memory.Awareness{HideFrom: memory.Who{"visitor"}}}
	scope := ledgerScope(3)
	deliver := func(t *testing.T, scope []memory.ScopedTurn, mems []memory.Memory, scenes []memory.KnownScene) Delivery {
		t.Helper()
		req := DeliveryRequest{Input: "Where are my gloves?", Payload: printsOf(scope[len(scope)-1].Source), Chars: 3000, Secret: 3000}
		db := castFixtureDB(t, castConnector{
			contrastConnector: contrastConnector{&contrastFixture{memories: mems, jobs: []int64{1, 2, 3}[:len(mems)]}},
			scenes:            scenes,
		})
		d := bundleDelivery(t, db, scope, req)
		if d.Window != 1 {
			t.Fatalf("fixture: expected a one-turn request window, got %d", d.Window)
		}
		return d
	}
	s1 := memory.KnownScene{ID: "S1", Change: "open", Turn: 1}
	s2 := memory.KnownScene{ID: "S2", Change: "open", Turn: 2}
	before := deliver(t, scope, []memory.Memory{public}, []memory.KnownScene{s1})
	after := deliver(t, scope, []memory.Memory{public, secret}, []memory.KnownScene{s1, s2})
	publicIDs := slices.DeleteFunc(slices.Clone(after.IDs), func(id string) bool { return after.SecretIDs[id] })
	if !strings.Contains(before.PDFBlock, public.Body) || !slices.Equal(before.IDs, []string{"M1"}) || !after.SecretIDs["M2"] {
		t.Fatalf("fixture: expected a public S1 event and a retained S2 event: before %q, IDs %v, retained %q", before.PDFBlock, before.IDs, after.RetainedBlock)
	}
	if before.PDFBlock != after.PDFBlock || !slices.Equal(before.IDs, publicIDs) {
		t.Fatalf("protected scene changed public selection: before %q %v, after %q %v", before.PDFBlock, before.IDs, after.PDFBlock, publicIDs)
	}
	t.Run("implicit", func(t *testing.T) {
		implicit := secret
		implicit.Scene = ""
		after := deliver(t, scope, []memory.Memory{public, implicit}, []memory.KnownScene{s1, s2})
		publicIDs := slices.DeleteFunc(slices.Clone(after.IDs), func(id string) bool { return after.SecretIDs[id] })
		if !after.SecretIDs["M2"] || !strings.Contains(after.RetainedBlock, implicit.Body) {
			t.Fatalf("fixture must deliver M2 as an implicitly assigned retained event: %q", after.RetainedBlock)
		}
		if before.PDFBlock != after.PDFBlock || !slices.Equal(before.IDs, publicIDs) {
			t.Fatalf("implicit protected scene changed public selection: before %q %v, after %q %v", before.PDFBlock, before.IDs, after.PDFBlock, publicIDs)
		}
	})
	t.Run("reopened", func(t *testing.T) {
		scope := ledgerScope(4)
		second := memory.Memory{Kind: "event", Scene: "S2", Body: "A bell rang in the courtyard."}
		s1Reopened := memory.KnownScene{ID: "S1", Change: "open", Turn: 3}
		before := deliver(t, scope, []memory.Memory{public, second}, []memory.KnownScene{s1, s2})
		if !slices.Equal(before.IDs, []string{"M2"}) || !strings.Contains(before.PDFBlock, second.Body) {
			t.Fatalf("fixture must select the current public S2 event: %q, IDs %v", before.PDFBlock, before.IDs)
		}
		for _, tc := range []struct{ name, scene string }{{"explicit", "S1"}, {"implicit", ""}} {
			t.Run(tc.name, func(t *testing.T) {
				reopened := secret
				reopened.Scene = tc.scene
				after := deliver(t, scope, []memory.Memory{public, second, reopened}, []memory.KnownScene{s1, s2, s1Reopened})
				publicIDs := slices.DeleteFunc(slices.Clone(after.IDs), func(id string) bool { return after.SecretIDs[id] })
				if !after.SecretIDs["M3"] || !strings.Contains(after.RetainedBlock, reopened.Body) {
					t.Fatalf("fixture must deliver M3 as a retained event: %q", after.RetainedBlock)
				}
				if before.PDFBlock != after.PDFBlock || !slices.Equal(before.IDs, publicIDs) {
					t.Fatalf("protected reopening changed public selection: before %q %v, after %q %v", before.PDFBlock, before.IDs, after.PDFBlock, publicIDs)
				}
			})
		}
	})
	t.Run("untagged_public_keeps_scene", func(t *testing.T) {
		protected := memory.KnownMemory{ID: "M1", Turn: 2, Memory: secret}
		untagged := ledgerEvent("M2", 3, "A traveler walked past.")
		closeS2 := memory.KnownScene{ID: "S2", Change: "close", Turn: 4}
		k := memory.Known{
			Memories:  []memory.KnownMemory{protected},
			Awareness: []memory.KnownAwareness{hiddenFrom("M1", "visitor", 2)},
			Scenes:    []memory.KnownScene{s1, closeS2, s2},
		}
		publicScenes := func(k memory.Known) []memory.KnownScene {
			book := NewAwarenessBook(k)
			return supersededForAudience(k, replacedValues{}, book, func(m *memory.KnownMemory) RecordProtection {
				return book.RecordProtection(m.ID, AwarenessPlacement{})
			}).public.Scenes
		}
		if got := publicScenes(k); !slices.Equal(got, []memory.KnownScene{s1}) {
			t.Fatalf("fixture must remove the protected-only segment: %+v", got)
		}
		k.Memories = append(k.Memories, untagged)
		if got := publicScenes(k); !slices.Equal(got, k.Scenes) {
			t.Fatalf("untagged public record must keep the segment's marks in their original order: %+v", got)
		}
	})
}

func TestDeliverSecretGoalStatusDoesNotChangePublicGoal(t *testing.T) {
	goal := memory.Memory{Kind: "view", Scene: "S1", Owner: "N1", Aspect: "goal", Body: "계약을 마무리할 생각이다"}
	change := func(status string, hidden bool) memory.Memory {
		m := memory.Memory{Kind: "event", Scene: "S0", Body: "서명했다", Effects: []memory.Effect{{About: "M1", Status: status}}}
		if hidden {
			m.HideFrom = memory.Who{"visitor"}
		}
		return m
	}
	for _, tc := range []struct {
		name      string
		before    []memory.Memory
		add       memory.Memory
		holds     map[int64]string
		fulfilled bool
	}{
		{"secret reopening", []memory.Memory{goal, change("fulfilled", false)}, change("active", true), map[int64]string{1: HoldPin}, true},
		{"secret closing", []memory.Memory{goal}, change("fulfilled", true), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deliver := func(mems []memory.Memory) Delivery {
				db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2, 3}[:len(mems)], holds: tc.holds})
				return bundleDelivery(t, db, ledgerScope(3), DeliveryRequest{Input: "어떻게 됐어?", Chars: 1500})
			}
			before := deliver(tc.before)
			after := deliver(append(slices.Clone(tc.before), tc.add))
			if !strings.Contains(before.PDFBlock, goal.Body) || strings.Contains(before.PDFBlock, "fulfilled") != tc.fulfilled ||
				after.PDFBlock != before.PDFBlock {
				t.Fatalf("secret status changed the goal: before %q, after %q", before.PDFBlock, after.PDFBlock)
			}
		})
	}
}

func TestDeliverDatesLedgerOnlyTightWithSecret(t *testing.T) {
	public := memory.Memory{Kind: "event", Scene: "S1", Body: strings.Repeat("긴 협상이 이어졌다. ", 100),
		Effects: []memory.Effect{{About: "N1", Slot: "고료", Value: "380만 원", Delta: "-40만 원"}}}
	secret := memory.Memory{Kind: "event", Scene: "S1", Body: "비밀 서명", Awareness: memory.Awareness{HideFrom: memory.Who{"visitor"}}}
	scope := append(ledgerScope(2), memory.ScopedTurn{Source: memory.Source{Dates: map[string]string{"clock": "2028/03/18"}}})
	req := DeliveryRequest{Input: "대상 고료", Chars: 400, Secret: 400}
	deliver := func(mems ...memory.Memory) Delivery {
		db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2}[:len(mems)]})
		return bundleDelivery(t, db, scope, req)
	}
	wide := deliver(public)
	if len(wide.Ledger) != 1 || len(wide.IDs) != 0 {
		t.Fatalf("expected a ledger-only public delivery: %+v", wide)
	}
	req.Chars = lineSize(wide.Ledger[0])
	if req.Chars < lineSize(deliveryDateLine(calDay(2028, 3, 18), 0, false, false)) {
		t.Fatalf("ledger fixture cannot reserve a date at %d chars", req.Chars)
	}
	before, after := deliver(public), deliver(public, secret)
	if len(before.Ledger) != 1 || !after.SecretIDs["M2"] || before.PDFBlock != after.PDFBlock || !slices.Equal(before.Ledger, after.Ledger) {
		t.Fatalf("fitting secret displaced public ledger: before %q, after %q, IDs %v", before.PDFBlock, after.PDFBlock, after.IDs)
	}
}

func TestDeliverDatesSecretBasisDoesNotBreakPublicGrouping(t *testing.T) {
	scope := ledgerScope(3)
	scope[0].Source.Dates = map[string]string{"clock": "2028/03/16"}
	scope[1].Source.Dates = scope[0].Source.Dates
	scope[2].Source.Dates = map[string]string{"clock": "2028/03/18"}
	first := memory.Memory{Kind: "event", Scene: "S1", Body: "문이 열렸다"}
	second := memory.Memory{Kind: "event", Scene: "S1", Body: "종이 울렸다"}
	secret := memory.Memory{Kind: "view", Scene: "S1", Owner: "N1", Body: "비밀 해석", Basis: &memory.Basis{Ref: "M1"},
		Awareness: memory.Awareness{HideFrom: memory.Who{"visitor"}}}
	deliver := func(mems ...memory.Memory) Delivery {
		db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2, 3}[:len(mems)]})
		return bundleDelivery(t, db, scope, DeliveryRequest{Input: "무슨 일이 있었어?", Chars: 1000})
	}
	before, after := deliver(first, second), deliver(first, second, secret)
	if len(before.IDs) != 2 || strings.Count(before.PDFBlock, "2028/03/16") != 1 ||
		before.PDFBlock != after.PDFBlock || before.Chars != after.Chars {
		t.Fatalf("secret cross-date basis altered public grouping: before %q (%d), after %q (%d)", before.PDFBlock, before.Chars, after.PDFBlock, after.Chars)
	}
}

func TestDeliverSecretHangulDoesNotRestoreOverflowingEnglishSlot(t *testing.T) {
	pub := memory.Memory{Kind: "fact", Scene: "S1", About: "Mina", Body: "Dock", Slot: memory.PlaceStateSlot}
	secret := memory.Memory{Kind: "event", Scene: "S1", Body: "비밀", Awareness: memory.Awareness{HideFrom: memory.Who{"visitor"}}}
	req := DeliveryRequest{Input: "Inspect", Chars: 300, Secret: 300}
	deliver := func(mems ...memory.Memory) Delivery {
		db := fixtureDB(t, &contrastFixture{memories: mems})
		return bundleDelivery(t, db, ledgerScope(1), req)
	}
	wide := deliver(pub)
	if !strings.Contains(wide.PDFBlock, "now/location") {
		t.Fatalf("control did not localize the public slot: %q", wide.PDFBlock)
	}
	req.Chars = wide.Chars - 1
	req.Input = "확인"
	if korean := deliver(pub); !strings.Contains(korean.PDFBlock, memory.PlaceStateSlot) {
		t.Fatalf("controlled slot must still fit in Korean: %q", korean.PDFBlock)
	}
	req.Input = "Inspect"
	before, after := deliver(pub), deliver(pub, secret)
	if before.PDFBlock != "" || before.PDFBlock != after.PDFBlock || !after.SecretIDs["M2"] {
		t.Fatalf("Hangul secret restored a public slot over its English ceiling: before %q, after %q, IDs %v", before.PDFBlock, after.PDFBlock, after.IDs)
	}
}
