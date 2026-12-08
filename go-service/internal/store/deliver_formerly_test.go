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
	i := strings.Index(d.Block, "(formerly T5: ")
	if i < 0 {
		t.Fatalf("suffix missing: %q", d.Block)
	}
	rest := d.Block[i+len("(formerly T5: "):]
	shown := rest[:strings.Index(rest, ")")]
	if utf8.RuneCountInString(shown) > formerlyRunes || !strings.HasSuffix(shown, "…") || strings.Contains(shown, "\n") {
		t.Fatalf("not cut to %d runes: %q", formerlyRunes, shown)
	}
}
