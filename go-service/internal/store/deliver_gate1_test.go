package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

const account = "작업실 통장"

func accountEffect(before, value, delta string) memory.Effect {
	return memory.Effect{About: account, Slot: "잔액", Before: before, Value: value, Delta: delta}
}

func TestNamedBoundaryConflictAfterUnion(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{
			{ID: "N1", Name: "Mina"}, {ID: "N2", Name: "Ara"}, {ID: "N3", Name: "Raven"}, {ID: "N4", Name: "Jin"},
		},
		Memories: []memory.KnownMemory{
			ledgerEvent("M1", 1, "A public meeting."),
			{ID: "M2", Turn: 2, Memory: memory.Memory{Kind: "view", At: "M1", Body: "Raven wrote the report.", Basis: &memory.Basis{Ref: "M3"}}},
			{ID: "M3", Turn: 1, Memory: memory.Memory{Kind: "fact", Body: "The protected report.", Basis: &memory.Basis{Ref: "M4"}}},
			{ID: "M4", Turn: 1, Memory: memory.Memory{Kind: "fact", Body: "The original."}},
		},
		Awareness: []memory.KnownAwareness{
			{Target: "M1", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N1", Via: "meeting"}},
			{Target: "M2", Kind: "knows", Turn: 2, Knows: memory.Knows{Who: "N1", Via: "own report"}},
			hiddenFrom("M4", "N4", 1),
			{Target: "M3", Kind: "knows", Turn: 1, Knows: memory.Knows{Who: "N1", Via: "reading"}},
			hiddenFrom("N3", "N1", 1),
		},
	}
	conflict := k.Awareness[0]
	own := k.Awareness[1]
	quoteHistory := k.Awareness[3]
	nameBoundary := k.Awareness[4]
	k.Awareness = append(k.Awareness, hiddenFrom("M2", "N4", 2))
	for _, tc := range []struct {
		name  string
		alias bool
		dual  bool
	}{
		{name: "single"},
		{name: "full alias", alias: true},
		{name: "filtered and full alias", alias: true, dual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			full := k
			if tc.alias {
				full.Relations = []memory.KnownRelation{{ID: "R1", Name: "N1", SameAs: "N2", Turn: 1, How: "alias"}}
			}
			book := NewAwarenessBook(full)
			if tc.dual {
				book = NewAwarenessBook(k)
				book.full = NewAwarenessBook(full)
				if book.whoKey("N1") == book.whoKey("N2") || book.full.whoKey("N1") != book.full.whoKey("N2") {
					t.Fatal("fixture must have different aliases in the two books")
				}
			}
			// In the alias case the new reader is named using the other alias.
			boundary := nameBoundary
			if tc.alias {
				boundary.Who = "N2"
			}
			lookup := protectedNameLookup(memory.Known{Names: k.Names}, book, awarenessNames(k), nil)
			names := nameProtector(func(m *memory.KnownMemory, rows []memory.KnownAwareness) []memory.KnownAwareness {
				if found := lookup.boundaries(m, rows); !slices.Contains(found, nameBoundary) {
					t.Fatalf("fixture did not find Raven's boundary: %+v", found)
				}
				return []memory.KnownAwareness{boundary}
			})
			for _, omit := range []bool{true, false} {
				m := &k.Memories[1]
				placement := AwarenessPlacement{Pinned: true, OmitBasis: omit}
				originalProtection, original := book.deliveryRecordProtection(m.ID, placement)
				if !omit && !tc.dual && (!slices.Contains(originalProtection.Unresolved, hiddenFrom("M2", "N4", 2)) ||
					!slices.Contains(originalProtection.Unresolved, hiddenFrom("M4", "N4", 1)) || len(originalProtection.Unresolved) != 2) {
					t.Fatalf("fixture must carry two raw boundaries for Jin: %+v", originalProtection)
				}
				savedRows, savedBefore := slices.Clone(original.rows), slices.Clone(original.beforeWas)
				if !slices.Contains(savedRows, conflict) || !slices.Contains(savedBefore, conflict) {
					t.Fatalf("fixture must carry public knowledge before named expansion: %+v", original)
				}
				p, line := recordProtectionWithNames(m, book, names, placement)
				if !p.Retained || !slices.Contains(p.Unresolved, boundary) {
					t.Fatalf("missing named boundary: %+v", p)
				}
				for _, rows := range [][]memory.KnownAwareness{line.rows, line.beforeWas} {
					if slices.Contains(rows, conflict) || !slices.Contains(rows, own) || slices.Contains(rows, quoteHistory) == omit {
						t.Fatalf("omitBasis=%t: incorrect knowledge rows: %+v", omit, rows)
					}
				}
				if !slices.Equal(original.rows, savedRows) || !slices.Equal(original.beforeWas, savedBefore) {
					t.Fatal("filter mutated original rows")
				}
				conflicts := book.conflictingKnowledge(m.ID, placement, p.Unresolved, nil)
				secretHistory := memory.KnownAwareness{Kind: "knows", Target: "M4", Knows: memory.Knows{Who: boundary.Who}}
				if conflicts(secretHistory) || conflicts(quoteHistory) != omit {
					t.Fatalf("omitBasis=%t: wrong protection for secret or quoted history", omit)
				}
			}
		})
	}
}

func TestNumericContinuityEdges(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*memory.Known)
		want bool
	}{
		{name: "matching won", want: true},
		{name: "matching dollars", want: true, edit: func(k *memory.Known) {
			k.Memories[0].Effects[0].Value = "$450"
			k.Memories[1].Effects[1] = accountEffect("$450", "$410", "-$40")
		}},
		{name: "comma and whitespace", want: true, edit: func(k *memory.Known) {
			k.Memories[0].Effects[0].Value = "4,500 만 원"
			k.Memories[1].Effects[1] = accountEffect("4500만원", "4,100만 원", "-400만원")
		}},
		{name: "wrong predecessor unit", edit: func(k *memory.Known) { k.Memories[0].Effects[0].Value = "450원" }},
		{name: "wrong delta unit", edit: func(k *memory.Known) { k.Memories[1].Effects[1].Delta = "-40원" }},
		{name: "wrong result unit", edit: func(k *memory.Known) { k.Memories[1].Effects[1].Value = "$410" }},
		{name: "space separates unit symbols", edit: func(k *memory.Known) {
			k.Memories[0].Effects[0].Value = "450 m s"
			k.Memories[1].Effects[1] = accountEffect("450 ms", "410 ms", "-40 ms")
		}},
		{name: "wrong subject", edit: func(k *memory.Known) { k.Memories[1].Effects[1].About = "비상금 통장" }},
		{name: "different slot", edit: func(k *memory.Known) { k.Memories[0].Effects[0].Slot = "지금/소지" }},
		{name: "same turn", edit: func(k *memory.Known) { k.Memories[0].Turn = k.Memories[1].Turn }},
		{name: "scoped", edit: func(k *memory.Known) { k.Memories[1].Scope = " 가정 " }},
		{name: "ambiguous predecessor", edit: func(k *memory.Known) {
			k.Memories[0].Effects = append(k.Memories[0].Effects, accountEffect("", "450만 원", ""))
		}},
		{name: "intervening conflicting value", edit: func(k *memory.Known) {
			k.Memories = append(k.Memories, ledgerEvent("M85", 2, "다시 확인했다", accountEffect("", "440만 원", "")))
		}},
		{name: "missing total", edit: func(k *memory.Known) { k.Memories[1].Effects[1].Value = "" }},
		{name: "valid explicit effect", want: true, edit: func(k *memory.Known) {
			k.Memories[1].Effects[1].Was = memory.Refs{"M84.1"}
		}},
		{name: "conflicting explicit effect", edit: func(k *memory.Known) {
			k.Memories[1].Effects[1].Was = memory.Refs{"M84.2"}
		}},
		{name: "forward explicit effect", edit: func(k *memory.Known) {
			k.Memories[1].Effects[1].Was = memory.Refs{"M105.1"}
			k.Memories = append(k.Memories, ledgerEvent("M105", 4, "추후 기록", memory.Effect{About: "N2", Slot: "수령", Value: "40만 원"}))
		}},
		{name: "wrong sign", edit: func(k *memory.Known) { k.Memories[1].Effects[1].Delta = "+40만 원" }},
		{name: "unsigned", edit: func(k *memory.Known) { k.Memories[1].Effects[1].Delta = "40만 원" }},
		{name: "zero change", edit: func(k *memory.Known) { k.Memories[1].Effects[1].Value = "450만 원" }},
		{name: "stored total is authoritative", want: true, edit: func(k *memory.Known) {
			k.Memories[1].Effects[1].Delta = "-30만 원"
		}},
		{name: "unknown intervening value", edit: func(k *memory.Known) {
			k.Memories = append(k.Memories, ledgerEvent("M85", 2, "잔액 미확인", accountEffect("", "", "")))
		}},
		{name: "two verified edges", want: true, edit: func(k *memory.Known) {
			k.Memories = append(k.Memories, ledgerEvent("M85", 2, "첫 이체", accountEffect("450만 원", "430만 원", "-20만 원")))
			k.Memories[1].Effects[1] = accountEffect("430만 원", "410만 원", "-20만 원")
		}},
		{name: "broken first edge", edit: func(k *memory.Known) {
			k.Memories = append(k.Memories, ledgerEvent("M85", 2, "첫 이체", accountEffect("460만 원", "430만 원", "-30만 원")))
			k.Memories[1].Effects[1] = accountEffect("430만 원", "410만 원", "-20만 원")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{Memories: []memory.KnownMemory{
				ledgerEvent("M84", 1, "통장을 확인했다", accountEffect("", "450만 원", ""), memory.Effect{About: "N2", Slot: "소지", Value: "계산기"}),
				ledgerEvent("M98", 3, "돈을 보냈다", memory.Effect{About: "N2", Slot: "수령", Value: "40만 원"}, accountEffect("450만 원", "410만 원", "-40만 원")),
			}}
			if tc.edit != nil {
				tc.edit(&k)
			}
			before := memory.Superseded(k)
			entries := ledgerOf(k, 1, "작업실 통장에서 보냈다.", nil)
			for _, e := range entries {
				if !e.missingResult || !slices.Contains(e.pastEffects, "M84.1") || slices.Contains(e.pastEffects, "M84.2") || slices.Contains(e.pastEffects, "M98.1") ||
					strings.Contains(e.text[0], "수령") {
					t.Fatalf("unexpected transition: %+v", e)
				}
			}
			if (len(entries) == 1) != tc.want || !reflect.DeepEqual(memory.Superseded(k), before) || before["M98.1"] {
				t.Fatalf("entries=%+v, supersession=%v, want bridge=%t", entries, before, tc.want)
			}
		})
	}
}

func TestNumericBridgeAudienceIsolation(t *testing.T) {
	mems, scope, req := accountDeliveryFixture()
	scope = append(scope, ledgerScope(3)[2])
	// Both recent turns are in the request, including the literal mention.
	req.Payload = append(printsOf(scope[1].Source), printsOf(scope[2].Source)...)
	for _, tc := range []struct {
		name     string
		append   []memory.Memory
		cast     []string
		names    []memory.KnownAwareness
		rels     []memory.KnownRelation
		secret   string
		noLedger bool
	}{
		{name: "protected numeric update", append: []memory.Memory{
			{Kind: "event", Body: "숨겨진 출금.", Awareness: memory.Awareness{HideFrom: memory.Who{"N2"}}, Effects: []memory.Effect{accountEffect("410만 원", "390만 원", "-20만 원")}},
		}, cast: []string{"미나"}, secret: "390만 원", noLedger: true},
		{name: "protected literal name", append: []memory.Memory{
			{Kind: "event", Body: "Raven의 장부를 옮겼다.", Effects: []memory.Effect{{About: "Raven", Slot: "잔액", Before: "500만 원", Value: "480만 원", Delta: "-20만 원"}}},
		}, cast: []string{"미나", "Raven"}, names: []memory.KnownAwareness{hiddenFrom("N3", "N2", 1)}, secret: "Raven", noLedger: true},
		{name: "concealed alias", append: []memory.Memory{
			{Kind: "event", Body: "Raven의 별도 입금.", Effects: []memory.Effect{{About: "N3", Slot: "잔액", Before: "390만 원", Value: "400만 원", Delta: "+10만 원"}}},
		}, cast: []string{"미나", "Raven"}, names: []memory.KnownAwareness{hiddenFrom("N3", "N2", 1)},
			rels: []memory.KnownRelation{{ID: "R1", Name: "N3", SameAs: "N1", Turn: 1, How: "alias"}}, secret: "400만 원", noLedger: true},
		{name: "different hidden readers", append: []memory.Memory{
			{Kind: "event", Body: "비공개 장부를 작성했다.", Awareness: memory.Awareness{HideFrom: memory.Who{"N2"}}, Effects: []memory.Effect{accountEffect("", "700만 원", "")}},
			{Kind: "event", Body: "다른 비공개 수입.", Awareness: memory.Awareness{HideFrom: memory.Who{"N3"}}, Effects: []memory.Effect{accountEffect("", "900만 원", "")}},
			{Kind: "event", Body: "비공개 장부를 갱신했다.", Awareness: memory.Awareness{HideFrom: memory.Who{"N2"}}, Effects: []memory.Effect{accountEffect("700만 원", "680만 원", "-20만 원")}},
		}, cast: []string{"미나", "아라"}, secret: "680만 원"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := slices.Clone(mems)
			jobs := []int64{1, 2}
			for i, m := range tc.append {
				job := int64(3)
				if len(tc.append) > 1 && i == 0 {
					job = 1
				}
				// Place the retained baseline before the shown window.
				if job == 1 {
					history = slices.Insert(history, 1, m)
					jobs = slices.Insert(jobs, 1, job)
				} else {
					history, jobs = append(history, m), append(jobs, job)
				}
			}
			baseline := castFixtureDB(t, castConnector{
				contrastConnector: contrastConnector{&contrastFixture{memories: mems, jobs: []int64{1, 2}}},
				cast:              tc.cast,
			})
			db := castFixtureDB(t, castConnector{
				contrastConnector: contrastConnector{&contrastFixture{memories: history, jobs: jobs}},
				cast:              tc.cast, nameAwareness: tc.names, relations: tc.rels,
			})
			plain := bundleDelivery(t, baseline, scope, req)
			public := bundleDelivery(t, db, scope, req)
			if public.Window != 2 || len(plain.Ledger) != 1 || len(public.Ledger) != 1 ||
				plain.Block != public.Block || plain.PDFBlock != public.PDFBlock ||
				!slices.Equal(plain.IDs, public.IDs) || plain.Chars != public.Chars || !slices.Equal(plain.Ledger, public.Ledger) ||
				public.SecretChars != 0 || len(public.SecretLedger) != 0 {
				t.Fatalf("public output differs: before %q (%v/%d), after %q (%v/%d), retained %q",
					plain.Block, plain.IDs, plain.Chars, public.Block, public.IDs, public.Chars, public.SecretLedger)
			}
			retainedReq := req
			retainedReq.Secret = 2500
			both := bundleDelivery(t, db, scope, retainedReq)
			publicIDs := slices.DeleteFunc(slices.Clone(both.IDs), func(id string) bool { return both.SecretIDs[id] })
			if both.PDFBlock != plain.PDFBlock || both.Chars != plain.Chars || !slices.Equal(publicIDs, plain.IDs) ||
				!slices.Equal(both.Ledger, plain.Ledger) || strings.Contains(both.PDFBlock, tc.secret) {
				t.Fatalf("retained output changed public delivery: public %q, retained %q", both.PDFBlock, both.RetainedBlock)
			}
			if tc.noLedger {
				if len(both.SecretLedger) != 0 {
					t.Fatalf("protected update has no same-audience baseline: %q", both.SecretLedger)
				}
			} else if both.SecretChars <= 0 || len(both.SecretLedger) != 1 ||
				!strings.Contains(both.SecretLedger[0], tc.secret) || strings.Contains(both.SecretLedger[0], "900만 원") ||
				!strings.Contains(both.RetainedBlock, tc.secret) {
				t.Fatalf("broken retained chain: chars %d, ledger %q, retained %q", both.SecretChars, both.SecretLedger, both.RetainedBlock)
			}
		})
	}
	t.Run("protected surface inside a literal subject", func(t *testing.T) {
		history, scope, req := accountDeliveryFixture()
		history[0].Effects[0].About = "Raven 개인 통장"
		history[1].Effects[1].About = "Raven 개인 통장"
		scope[1].Source.Responses[0].Data = "Raven 개인 통장에서 돈을 보냈다."
		req.Payload = printsOf(scope[1].Source)
		req.Secret = 2500
		db := castFixtureDB(t, castConnector{
			contrastConnector: contrastConnector{&contrastFixture{memories: history, jobs: []int64{1, 2}}},
			cast:              []string{"미나", "Raven"},
			nameAwareness:     []memory.KnownAwareness{hiddenFrom("N3", "N2", 1)},
		})
		got := bundleDelivery(t, db, scope, req)
		if len(got.Ledger) != 0 || strings.Contains(got.PDFBlock, "Raven") || strings.Contains(got.PDFBlock, "450만 원") ||
			len(got.SecretLedger) != 1 || !strings.Contains(got.SecretLedger[0], "Raven 개인 통장") ||
			!strings.Contains(got.RetainedBlock, "410만 원") || got.SecretChars <= 0 {
			t.Fatalf("protected literal left its audience: public %q, retained %q, ledgers %q/%q",
				got.PDFBlock, got.RetainedBlock, got.Ledger, got.SecretLedger)
		}
	})
}

func TestNumericBridgeReservation(t *testing.T) {
	for _, core := range []bool{false, true} {
		name := "retry keeps base and writes result"
		if core {
			name = "rollback keeps open obligation"
		}
		t.Run(name, func(t *testing.T) {
			mems, _, _ := accountDeliveryFixture()
			scope := ledgerScope(3)
			scope[2].Source.Responses[0].Data = "작업실 통장에서 이체를 마쳤다."
			mems[0].Body += strings.Repeat(" 회의 기록을 확인했다.", 35)
			extra := memory.Memory{Kind: "event", Body: "회의실에서 " + strings.Repeat("회의 자료를 하나씩 챙겼다. ", 5)}
			if core {
				extra.Kind, extra.Mode, extra.About = "fact", "의무", "N1"
				extra.Body = "대상이 " + strings.Repeat("자료를 모두 보관하기로 약속했다. ", 4)
			}
			mems = slices.Insert(mems, 1, extra)
			run := func(chars int, transition bool) Delivery {
				t.Helper()
				history := slices.Clone(mems)
				if !transition {
					history[2].Effects = slices.Clone(history[2].Effects)
					history[2].Effects[1].Delta = ""
				}
				db := fixtureDB(t, &contrastFixture{memories: history, jobs: []int64{1, 2, 3}, holds: map[int64]string{1: HoldPin}})
				return bundleDelivery(t, db, scope, DeliveryRequest{
					Input: "대상과 회의 자료를 확인해 줘.", Payload: printsOf(scope[2].Source),
					Chars: chars, Only: map[string]bool{"M1": true, "M2": true},
				})
			}
			plain := run(3000, false)
			roomy := run(3000, true)
			extraSize := 0
			for _, row := range plain.Trace {
				if row.ID == "M2" {
					extraSize = row.Size
				}
			}
			if plain.Window != 1 || len(plain.IDs) != 2 || len(plain.Ledger) != 0 || len(roomy.Ledger) != 1 ||
				extraSize > plain.Chars/heldLedgerShare || extraSize < lineSize(roomy.Ledger[0]) {
				t.Fatalf("invalid reservation fixture: sizes %d/%d, extra %d, IDs %v, ledger %q", plain.Chars, roomy.Chars, extraSize, plain.IDs, roomy.Ledger)
			}
			tight := run(plain.Chars, true)
			if tight.Chars > plain.Chars || !slices.Contains(tight.IDs, "M1") {
				t.Fatalf("retry exceeded the ceiling or lost the base: %d/%d, IDs %v", tight.Chars, plain.Chars, tight.IDs)
			}
			if core {
				if len(tight.Ledger) != 0 || tight.Block != plain.Block || !slices.Equal(tight.IDs, plain.IDs) {
					t.Fatalf("rollback lost its obligation: %v, %q", tight.IDs, tight.Block)
				}
			} else if len(tight.IDs) != 1 || !slices.Equal(tight.Ledger, roomy.Ledger) || strings.Count(tight.Block, "410만 원") != 1 {
				t.Fatalf("retry failed to release room: %v, %q", tight.IDs, tight.Block)
			}
		})
	}
}

func TestPublicProjectionReleasedAfterSelect(t *testing.T) {
	k := memory.Known{
		Names: []memory.KnownName{{ID: "N1", Name: "Mina"}},
		Memories: []memory.KnownMemory{
			ledgerEvent("M1", 1, "Mina went to the harbour.", memory.Effect{About: "N1", Slot: "지금/위치", Value: "harbour"}),
			ledgerEvent("M2", 2, "Mina went to the market.", memory.Effect{About: "N1", Slot: "지금/위치", Value: "market"}),
			{ID: "M3", Turn: 2, Memory: memory.Memory{Kind: "fact", Mode: "의무", About: "N1", Body: "Return the book."}},
			ledgerEvent("M4", 3, "Mina returned the book.", memory.Effect{About: "M3", Status: "fulfilled"}),
			ledgerEvent("M5", 4, "Mina went to the safe house.", memory.Effect{About: "N1", Slot: "지금/위치", Value: "safe house"}),
		},
	}
	check := func(k memory.Known, cached bool) {
		t.Helper()
		book := NewAwarenessBook(k)
		all := replacedValues{sup: memory.Superseded(k)}
		r := supersededForAudience(k, all, book, func(m *memory.KnownMemory) RecordProtection {
			return book.RecordProtection(m.ID, AwarenessPlacement{})
		})
		if r.hasPublicProjection != cached || !r.publicValues.sup["M1.1"] || r.publicClosed["M3"].Status != "fulfilled" {
			t.Fatalf("invalid projection fixture: cached=%t, publicValues=%+v, publicClosed=%+v", r.hasPublicProjection, r.publicValues, r.publicClosed)
		}
		if !cached {
			if r.publicValues.sup["M2.1"] != all.sup["M2.1"] || &r.public.Memories[0] != &k.Memories[0] ||
				!reflect.DeepEqual(r.publicProjection, memory.KnownProjection{}) {
				t.Fatal("public-only projection should use the unallocated cache path")
			}
			return
		}
		want := memory.ProjectKnown(r.public, r.publicClosed).Select("Mina and the market", nil)
		got := r.selectPublic("Mina and the market", nil)
		if !reflect.DeepEqual(got, want) || r.hasPublicProjection || !reflect.DeepEqual(r.publicProjection, memory.KnownProjection{}) ||
			!r.publicValues.sup["M1.1"] || r.publicValues.sup["M2.1"] || r.publicClosed["M3"].Status != "fulfilled" ||
			!reflect.DeepEqual(got, r.selectPublic("Mina and the market", nil)) {
			t.Fatalf("release changed projection selection or the public indexes: %+v", got)
		}
	}
	check(k, false)
	k.Awareness = []memory.KnownAwareness{hiddenFrom("M5", "N1", 4)}
	check(k, true)
}

func TestSiblingBoundariesRemainIndependent(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "event", Body: "은비가 모임을 열었다."},
		{Kind: "fact", At: "M1", About: "N1", Slot: "위치", Body: "은비의 카페"},
		{Kind: "fact", At: "M1", About: "N1", Slot: "상태", Body: "개인 사정으로 날짜를 바꾼다.", Awareness: memory.Awareness{HideFrom: memory.Who{"N2"}}},
		{Kind: "fact", At: "M1", About: "N2", Slot: "소지", Body: "초록색 우산을 챙겼다."},
	}
	db := castFixtureDB(t, castConnector{
		contrastConnector: contrastConnector{&contrastFixture{memories: mems, holds: map[int64]string{2: HoldPin, 3: HoldPin, 4: HoldPin}}},
		firstName:         "은비", cast: []string{"지민"},
	})
	out := bundleDelivery(t, db, ledgerScope(1), DeliveryRequest{Input: "은비와 지민의 모임은?", Chars: 2500, Secret: 2500})
	if !strings.Contains(out.PDFBlock, "은비의 카페") || !strings.Contains(out.PDFBlock, "초록색 우산") ||
		strings.Contains(out.PDFBlock, "개인 사정") || !strings.Contains(out.RetainedBlock, "개인 사정") ||
		out.SecretIDs["M2"] || !out.SecretIDs["M3"] || out.SecretIDs["M4"] {
		t.Fatalf("sibling protection crossed records: public %q, retained %q, IDs %v", out.PDFBlock, out.RetainedBlock, out.SecretIDs)
	}
}

func accountDeliveryFixture() ([]memory.Memory, []memory.ScopedTurn, DeliveryRequest) {
	mems := []memory.Memory{
		{Kind: "event", Body: "대상이 정산 장부를 펼쳤다.", Effects: []memory.Effect{
			accountEffect("", "450만 원", ""), {About: "N1", Slot: "소지", Value: "계산기"},
		}},
		{Kind: "event", Body: "이체를 마쳤다.", Time: "T33", Effects: []memory.Effect{
			{About: "N2", Slot: "수령", Value: "40만 원"}, accountEffect("450만 원", "410만 원", "-40만 원"),
		}},
	}
	scope := ledgerScope(2)
	scope[1].Source.Responses[0].Data = "작업실 통장에서 돈을 보냈다."
	req := DeliveryRequest{Input: "대상, 장부를 확인해 줘.", Payload: printsOf(scope[1].Source), Chars: 2500}
	return mems, scope, req
}

func TestLiteralNumericBridgeDeliveredBase(t *testing.T) {
	mems, scope, req := accountDeliveryFixture()
	db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2}})
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range k.Names {
		if n.Name == account {
			t.Fatal("fixture account has a stored name")
		}
	}
	out := bundleDelivery(t, db, scope, req)
	base := lineWith(out.Block, "정산 장부를 펼쳤다")
	if out.Window != 1 || !slices.Contains(out.IDs, "M1") || strings.Count(out.Block, "410만 원") != 1 ||
		len(out.Ledger) != 1 || !strings.Contains(out.Ledger[0], "T1") || strings.Contains(out.Ledger[0], "T33") ||
		!strings.Contains(base, "450만 원 (지난 값)") || !strings.Contains(base, "계산기") || strings.Count(base, "지난 값") != 1 {
		t.Fatalf("window %d, ids %v, ledger %q, block %q", out.Window, out.IDs, out.Ledger, out.Block)
	}
}

func TestNumericBridgeSuppression(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		muted      string
		only       map[string]bool
		pin, want  bool
	}{
		{name: "shown result", text: "작업실 통장에서 보냈고 410만원이 남았다."},
		{name: "shown balance", text: "작업실 통장에서 보냈고 잔액은 410만 원이다."},
		{name: "hyphen separator", text: "작업실 통장에서 보냈고 잔액 - 410만 원이다."},
		{name: "decimal fraction", text: "작업실 통장에서 보냈고 0.410만 원은 별도다.", want: true},
		{name: "negative amount", text: "작업실 통장에서 보냈고 -410만 원이 빠졌다.", want: true},
		{name: "explicit positive sign", text: "작업실 통장에서 보냈고 +410만 원이 들어왔다.", want: true},
		{name: "larger number", text: "작업실 통장에서 보냈고 1410만 원은 별도다.", want: true},
		{name: "larger grouped number", text: "작업실 통장에서 보냈고 1,410만 원은 별도다.", want: true},
		{name: "muted base", muted: "M1"},
		{name: "muted intermediate", muted: "M2"},
		{name: "muted latest", muted: "M3"},
		{name: "Only excludes base", only: map[string]bool{"M2": true}},
		{name: "base pin", only: map[string]bool{"M2": true}, pin: true, want: true},
		{name: "unmentioned literal", text: "다른 통장에서 돈을 보냈다."},
		{name: "longer subject", text: "작업실 통장부에서 확인했다."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{Memories: []memory.KnownMemory{
				ledgerEvent("M1", 1, "기록", accountEffect("", "450만 원", "")),
				ledgerEvent("M2", 2, "첫 이체", accountEffect("450만 원", "430만 원", "-20만 원")),
				ledgerEvent("M3", 3, "둘째 이체", accountEffect("430만 원", "410만 원", "-20만 원")),
			}}
			holds := map[string]string{tc.muted: HoldMute}
			if tc.pin {
				holds["M1"] = HoldPin
			}
			shown := tc.text
			if shown == "" {
				shown = "작업실 통장에서 보냈다."
			}
			entries := ledgerOf(k, 1, shown, holds)
			got := len(entries) == 1 && entries[0].wanted(map[string]bool{"M1": true}, nil, nil, tc.only, holds)
			if got != tc.want {
				t.Fatalf("bridge wanted=%t, want %t, ledger %+v", got, tc.want, entries)
			}
			if got {
				e := entries[0]
				for _, id := range []string{"M1", "M2", "M3"} {
					r := deliveryRendering{contrasted: true, removed: func(record string) bool { return record == id }}
					if e.wanted(nil, map[string]string{id: "contrast_removed"}, nil, nil, nil) ||
						r.ledgerWanted(e, DeliveryRequest{}, nil, nil, nil) {
						t.Fatalf("contrast removal of %s must suppress bridge", id)
					}
				}
			}
		})
	}
	for _, tc := range []struct {
		name, text           string
		before, value, delta string
		want                 bool
	}{
		{"trailing decimal", "작업실 통장 별도 비용 $410.50", "$450", "$410", "-$40", true},
		{"sentence-ending period", "작업실 통장 잔액은 $410. 다음 주 정산", "$450", "$410", "-$40", false},
		{"Unicode minus", "작업실 통장에서 −410만 원이 빠졌다.", "450만 원", "410만 원", "-40만 원", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := memory.Known{Memories: []memory.KnownMemory{
				ledgerEvent("M1", 1, "기록", accountEffect("", tc.before, "")),
				ledgerEvent("M2", 2, "이체", accountEffect(tc.before, tc.value, tc.delta)),
			}}
			entries := ledgerOf(k, 1, tc.text, nil)
			if tc.want && (len(entries) != 1 || !entries[0].wanted(map[string]bool{"M1": true}, nil, nil, nil, nil)) ||
				!tc.want && len(entries) != 0 {
				t.Fatalf("want bridge %t, ledger %+v", tc.want, entries)
			}
		})
	}
	for _, subject := range []struct {
		text string
		want bool
	}{
		{text: ""}, {text: "N12"}, {text: "M12"}, {text: "m12"}, {text: "세아"},
		{text: "A/B"}, {text: "A & B"}, {text: "A+B"}, {text: "A·B"}, {text: "A; B"},
		{text: "한서, 예린"}, {text: "한서 및 예린"}, {text: "한서 하고 예린"}, {text: "한서 이랑 예린"},
		{text: "통장 와 금고"}, {text: "통장 과 금고"}, {text: "A or B"}, {text: "A AND B"},
		{text: "작업실 통장", want: true}, {text: "사과 판매대", want: true}, {text: "사과 농장 통장", want: true},
		{text: "학과 예산", want: true}, {text: "결과 보고 건수", want: true},
	} {
		k := memory.Known{Memories: []memory.KnownMemory{
			ledgerEvent("M1", 1, "기록", memory.Effect{About: subject.text, Slot: "잔액", Value: "450만 원"}),
			ledgerEvent("M2", 2, "이체", memory.Effect{About: subject.text, Slot: "잔액", Before: "450만 원", Value: "410만 원", Delta: "-40만 원"}),
		}}
		if got := ledgerOf(k, 1, subject.text+" 이체 확인", nil); (len(got) == 1) != subject.want || len(got) > 1 {
			t.Errorf("subject %q: want bridge %t, ledger %+v", subject.text, subject.want, got)
		}
	}
}
