package store

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// formerlyChat stores a relation fact at T5 and a fact replacing it by was at
// T40 (each with the given extra JSON, e.g. a hide_from), and delivers with
// the given ceilings. n3 is 앨리스, n4 is 밥.
func formerlyChat(t *testing.T, priorBody, priorExtra, curBody, curExtra string, chars, secret int) (Delivery, string, string) {
	t.Helper()
	db := testDB(t)
	var pairs [][2]string
	for i := 1; i <= 41; i++ {
		pairs = append(pairs, [2]string{"장면 " + strconv.Itoa(i), "답 " + strconv.Itoa(i)})
	}
	input := "리나와 서진의 관계는?"
	s := chatOf(t, pairs, input)
	_, it1, _ := a24Save(t, db, turnSource(s, 4), `{"entities":[{"id":"n1","name":"리나","type":"person"},{"id":"n2","name":"서진","type":"person"},{"id":"n3","name":"앨리스","type":"person"},{"id":"n4","name":"밥","type":"person"}],
	 "memories":[{"id":"m1","kind":"fact","about":"n1","slot":"관계","body":"`+priorBody+`"`+priorExtra+`}]}`)
	ids := map[string]string{}
	for i, n := range it1.Names {
		ids["n"+strconv.Itoa(i+1)] = n.ID
	}
	ref := func(s string) string {
		for k, v := range ids {
			s = strings.ReplaceAll(s, `"`+k+`"`, `"`+v+`"`)
		}
		return s
	}
	prior := it1.Memories[0].ID
	_, it2, _ := a24Save(t, db, turnSource(s, 39), ref(`{"memories":[{"id":"m1","kind":"fact","about":"n1","slot":"관계","body":"`+curBody+`","was":["`+prior+`"]`+curExtra+`}]}`))
	cur := it2.Memories[0].ID
	d, err := db.Deliver(memory.ScopeOf(s), DeliveryRequest{Input: input, Payload: printsOf(turnSource(s, 40)), Chars: chars, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if !has(d.IDs, cur) {
		t.Fatalf("fixture: the current fact is not delivered: %+v", d.Trace)
	}
	if has(d.IDs, prior) {
		t.Fatalf("fixture: the replaced fact was delivered: %v", d.IDs)
	}
	if d.Chars > chars || d.SecretChars > secret {
		t.Fatalf("ceiling exceeded: %d/%d %d/%d", d.Chars, chars, d.SecretChars, secret)
	}
	return d, prior, cur
}

func TestDeliverFormerlyPublic(t *testing.T) {
	d, _, _ := formerlyChat(t, "서진의 라이벌", "", "서진의 연인", "", 2000, 4000)
	if !strings.Contains(d.Block, "서진의 연인 (formerly T5: 서진의 라이벌)") || len(d.Lines) != 1 {
		t.Fatalf("suffix missing: %q", d.Block)
	}
}

func TestDeliverFormerlySecretPriorOnPublicLine(t *testing.T) {
	d, _, _ := formerlyChat(t, "서진의 라이벌", `,"hide_from":["n3"]`, "서진의 연인", "", 2000, 4000)
	if strings.Contains(d.Block, "formerly") || strings.Contains(d.Block, "라이벌") {
		t.Fatalf("secret earlier value leaked: %q", d.Block)
	}
}

func TestDeliverFormerlyDifferentBoundary(t *testing.T) {
	d, _, cur := formerlyChat(t, "서진의 라이벌", `,"hide_from":["n4"]`, "서진의 연인", `,"hide_from":["n3"]`, 2000, 4000)
	if !d.SecretIDs[cur] || !strings.Contains(d.Block, "hide from: 앨리스") {
		t.Fatalf("fixture: current line not protected from 앨리스: %q", d.Block)
	}
	if strings.Contains(d.Block, "formerly") || strings.Contains(d.Block, "라이벌") {
		t.Fatalf("earlier value kept from 밥 shown on a line kept from 앨리스: %q", d.Block)
	}
}

func TestDeliverFormerlySameBoundary(t *testing.T) {
	d, _, cur := formerlyChat(t, "서진의 라이벌", `,"hide_from":["n3"]`, "서진의 연인", `,"hide_from":["n3"]`, 2000, 4000)
	if !d.SecretIDs[cur] || !strings.Contains(d.Block, "서진의 연인 (formerly T5: 서진의 라이벌)") {
		t.Fatalf("same protection: suffix expected: %q", d.Block)
	}
}

func TestDeliverFormerlyTightCeiling(t *testing.T) {
	const suffix = " (formerly T5: 서진의 라이벌)"
	wide, _, _ := formerlyChat(t, "서진의 라이벌", "", "서진의 연인", "", 2000, 4000)
	if !strings.Contains(wide.Block, suffix) {
		t.Fatalf("fixture: %q", wide.Block)
	}
	ceiling := wide.Chars - utf8.RuneCountInString(suffix) // the line alone, without the suffix
	// (each formerlyChat call recreates the test's database)
	d, _, _ := formerlyChat(t, "서진의 라이벌", "", "서진의 연인", "", ceiling, 4000)
	if strings.Contains(d.Block, "formerly") || d.Chars != ceiling {
		t.Fatalf("line without the suffix expected at %d: %d %q", ceiling, d.Chars, d.Block)
	}
}

func TestDeliverFormerlyTightSecretCeiling(t *testing.T) {
	const suffix = " (formerly T5: 서진의 라이벌)"
	{
		ws, _, cur := formerlyChat(t, "서진의 라이벌", `,"hide_from":["n3"]`, "서진의 연인", `,"hide_from":["n3"]`, 2000, 4000)
		if !strings.Contains(ws.Block, suffix) || !ws.SecretIDs[cur] {
			t.Fatalf("fixture: %q", ws.Block)
		}
		d, _, _ := formerlyChat(t, "서진의 라이벌", `,"hide_from":["n3"]`, "서진의 연인", `,"hide_from":["n3"]`, 2000, ws.SecretChars-1)
		if strings.Contains(d.Block, "formerly") {
			t.Fatalf("secret lane: line without the suffix expected: %q", d.Block)
		}
	}
}

func TestDeliverFormerlyAlreadyContained(t *testing.T) {
	d, _, _ := formerlyChat(t, "서진의 라이벌", "", "서진의  라이벌이었다가 이제 연인", "", 2000, 4000)
	if strings.Contains(d.Block, "formerly") {
		t.Fatalf("text already in the body repeated: %q", d.Block)
	}
}

func TestDeliverFormerlyTruncated(t *testing.T) {
	long := strings.Repeat("가", 30) + " " + strings.Repeat("나", 30)
	d, _, _ := formerlyChat(t, long, "", "서진의 연인", "", 2000, 4000)
	if strings.Contains(d.Block, "formerly") || strings.Contains(d.Block, "…") || !strings.Contains(d.Block, "서진의 연인") {
		t.Fatalf("want current text with the long predecessor omitted: %q", d.Block)
	}
	exact := strings.Repeat("가", 19) + " " + strings.Repeat("나", 20)
	d, _, _ = formerlyChat(t, exact, "", "서진의 연인", "", 2000, 4000)
	if !strings.Contains(d.Block, "(formerly T5: "+exact+")") {
		t.Fatalf("want the full 40-rune predecessor: %q", d.Block)
	}
}

func TestFormerlyDatedPredecessor(t *testing.T) {
	prior := memory.KnownMemory{ID: "M1", Turn: 5, Memory: memory.Memory{Kind: "fact", Body: "A witness"}}
	cur := memory.KnownMemory{ID: "M2", Turn: 40, Memory: memory.Memory{Kind: "fact", Body: "An archivist", Was: []string{"M1"}}}
	byID := map[string]*memory.KnownMemory{"M1": &prior, "M2": &cur}
	sup := map[string]bool{"M1": true}
	public := func(string) ([]memory.KnownAwareness, bool) { return nil, false }
	for _, tc := range []struct{ date, want string }{
		{"date = 2025/04/22 18:30", " (formerly T5, 2025/04/22: A witness)"},
		{"", " (formerly T5: A witness)"},
		{"Day 4", " (formerly T5: A witness)"},
	} {
		prior.Date = tc.date
		if got := formerlyText(cur, nil, byID, sup, nil, public, nil); got != tc.want {
			t.Fatalf("date %q: %q, want %q", tc.date, got, tc.want)
		}
	}
	prior.Date = "date = 2025/04/22"
	aware := []memory.KnownAwareness{{Kind: "hide_from", Knows: memory.Knows{Who: "N1"}}}
	protected := func(string) ([]memory.KnownAwareness, bool) { return aware, true }
	if got := formerlyText(cur, nil, byID, sup, nil, protected, nil); got != "" {
		t.Fatalf("secret predecessor leaked to general line: %q", got)
	}
	if got := formerlyText(cur, aware, byID, sup, nil, protected, nil); got != " (formerly T5, 2025/04/22: A witness)" {
		t.Fatalf("same boundary lost dated suffix: %q", got)
	}
}

func TestFormerlyDatedBudget(t *testing.T) {
	prior := memory.Memory{Kind: "fact", About: "N1", Slot: "identity", Body: "A witness"}
	cur := memory.Memory{Kind: "fact", About: "N1", Slot: "identity", Body: "An archivist", Was: []string{"M1"}}
	db := fixtureDB(t, &contrastFixture{memories: []memory.Memory{prior, cur}})
	scope := syntheticScope()
	scope[0].Source.Dates = map[string]string{"date": "2025/04/22"}
	req := DeliveryRequest{Input: "대상", Payload: []TextPrint{{Role: "user"}}, Chars: 2000, Secret: 4000}
	wide := bundleDelivery(t, db, scope, req)
	const suffix = " (formerly T1, 2025/04/22: A witness)"
	if !strings.Contains(wide.Block, suffix) || has(wide.IDs, "M1") || !has(wide.IDs, "M2") {
		t.Fatalf("dated fixture: IDs %v, block %q", wide.IDs, wide.Block)
	}
	req.Chars = wide.Chars - 1
	tight := bundleDelivery(t, db, scope, req)
	if strings.Contains(tight.Block, "formerly") || tight.Chars > req.Chars || has(tight.IDs, "M1") || !has(tight.IDs, "M2") {
		t.Fatalf("dated budget: IDs %v, chars %d/%d, block %q", tight.IDs, tight.Chars, req.Chars, tight.Block)
	}
}

func TestFormerlyIgnoresForwardWas(t *testing.T) {
	mems := []memory.Memory{
		{Kind: "fact", About: "N1", Slot: "identity", Body: "The clerk is a witness.", Was: memory.Refs{"M2"}},
		{Kind: "fact", About: "N1", Slot: "identity", Body: "The clerk is an archivist."},
		{Kind: "fact", About: "N1", Slot: "identity", Body: "The clerk is a historian.", Was: memory.Refs{"M2"}},
	}
	db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 2, 3}, holds: map[int64]string{1: HoldPin}})
	scope := ledgerScope(3)
	k, _, err := db.knownScope(scope, true)
	if err != nil {
		t.Fatal(err)
	}
	byID := NewAwarenessBook(k).byID
	sup := memory.Superseded(k)
	if byID["M1"] == nil || byID["M2"] == nil || !sup["M2"] {
		t.Fatal("fixture must have a replaced T2 record as the forward reference")
	}
	public := func(string) ([]memory.KnownAwareness, bool) { return nil, false }
	if got := formerlyText(*byID["M1"], nil, byID, sup, nil, public, nil); got != "" {
		t.Errorf("forward was rendered as an earlier value: %q", got)
	}
	d := bundleDelivery(t, db, scope, DeliveryRequest{Input: "대상", Chars: 3000})
	for _, line := range strings.Split(d.PDFBlock, "\n") {
		if strings.Contains(line, mems[0].Body) {
			if strings.Contains(line, "(formerly") {
				t.Errorf("T1 delivery showed a forward predecessor: %q", line)
			}
			return
		}
	}
	t.Fatalf("fixture must deliver T1: %q", d.PDFBlock)
}
