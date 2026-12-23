package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

func basisGroupingScope(dates ...string) []memory.ScopedTurn {
	var scope []memory.ScopedTurn
	for i, date := range dates {
		turn := syntheticScope()[0]
		turn.Source.Turn = i + 1
		turn.Source.Dates = map[string]string{"date": date}
		scope = append(scope, turn)
	}
	return scope
}

func basisGroupingView(body, ref string) memory.Memory {
	return memory.Memory{Kind: "view", Scene: "S1", Aspect: "belief", Body: body, Basis: &memory.Basis{Via: "추론", Ref: ref}}
}

func basisGroupingRequest() DeliveryRequest {
	req := syntheticRequest()
	req.Query = nil
	return req
}

func assertBasisGroupingChars(t *testing.T, d Delivery, req DeliveryRequest) {
	t.Helper()
	chars := 0
	for _, line := range p8Contents(d.PDFBlock) {
		chars += utf8.RuneCountInString(line) + 1
	}
	if d.Chars != chars || d.Chars > req.Chars || d.SecretChars > req.Secret {
		t.Fatalf("general chars %d, rendered %d, ceiling %d, secret %d/%d:\n%s", d.Chars, chars, req.Chars, d.SecretChars, req.Secret, d.Block)
	}
}

// Check that each named record is shortened only under its own header.
func assertBasisDateGroup(t *testing.T, d Delivery, ids ...string) {
	t.Helper()
	lines := p8Contents(d.PDFBlock)
	var header string
	var short []string
	for _, id := range ids {
		line := lineOf(d, id)
		turn, rest, ok := strings.Cut(line, ", ")
		date, body, found := strings.Cut(rest, ") ")
		if !ok || !found || date == "" || (header != "" && header != date) {
			t.Fatalf("invalid shared stamp for %s: %q (header %q)", id, line, header)
		}
		header = date
		short = append(short, turn+") "+body)
	}
	at := slices.Index(lines, "["+header+"]")
	if at < 0 || strings.Count(d.PDFBlock, "["+header+"]\n") != 1 || at+len(short) >= len(lines) {
		t.Fatalf("missing unique date group %q:\n%s", header, d.PDFBlock)
	}
	for _, line := range short {
		if !slices.Contains(lines[at+1:at+1+len(short)], line) {
			t.Fatalf("missing grouped line %q:\n%s", line, d.PDFBlock)
		}
	}
}

func assertBasisStandalone(t *testing.T, d Delivery, ids ...string) {
	t.Helper()
	for _, id := range ids {
		line := lineOf(d, id)
		if line == "" || !slices.Contains(p8Contents(d.PDFBlock), line) {
			t.Fatalf("%s must keep its whole stamp %q:\n%s", id, line, d.PDFBlock)
		}
	}
}

func TestBasisGroupingViaOnlyCeiling(t *testing.T) {
	f := &contrastFixture{jobs: []int64{1, 1, 2}, memories: []memory.Memory{
		basisGroupingView("문이 잠겼다고 생각한다", ""),
		basisGroupingView("열쇠가 필요하다고 믿는다", ""),
		basisGroupingView("다른 길을 찾아야 한다 🌙", ""),
	}}
	db := fixtureDB(t, f)
	scope := basisGroupingScope("2025/04/22", "2025/04/23")
	req := basisGroupingRequest()
	wide := bundleDelivery(t, db, scope, req)
	if len(wide.IDs) != 3 {
		t.Fatalf("want three views: %+v", wide.Trace)
	}
	assertBasisDateGroup(t, wide, "M1", "M2")
	assertBasisStandalone(t, wide, "M3")
	assertBasisGroupingChars(t, wide, req)
	_, dateSize := p8WithoutDateLine(p8Contents(wide.PDFBlock))
	standalone := p8Size(wide.Lines) + dateSize
	const ceiling = 185
	if wide.Chars != ceiling || standalone != 202 {
		t.Fatalf("fixture costs changed: standalone=%d (want 202), grouped=%d (want %d)", standalone, wide.Chars, ceiling)
	}
	for _, delta := range []int{-1, 0, 1} {
		t.Run(fmt.Sprintf("ceiling%+d", delta), func(t *testing.T) {
			req.Chars = ceiling + delta
			got := bundleDelivery(t, db, scope, req)
			assertBasisGroupingChars(t, got, req)
			if delta < 0 {
				if len(got.IDs) != 2 {
					t.Fatalf("one char short: %+v", got)
				}
			} else if len(got.IDs) != 3 || got.PDFBlock != wide.PDFBlock || got.Chars != wide.Chars {
				t.Fatalf("all three views must fit (unshared cost %d): %+v", standalone, got)
			}
			t.Logf("ceiling=%d selected=%d chars=%d standalone(all)=%d", req.Chars, len(got.IDs), got.Chars, standalone)
		})
	}
}

func TestBasisGroupingGenuineCrossDate(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%t", shared), func(t *testing.T) {
			mems := []memory.Memory{
				{Kind: "event", Scene: "S1", Body: "문"},
				basisGroupingView("첫째 관찰", ""),
				basisGroupingView("둘째 관찰", ""),
				basisGroupingView("문에 대한 생각", "M1"),
				basisGroupingView("셋째 관찰", ""),
				basisGroupingView("넷째 관찰", ""),
			}
			jobs := []int64{1, 1, 1, 2, 2, 2}
			if shared {
				mems = append(mems, basisGroupingView("문에 대한 다른 생각", "M1"))
				jobs = append(jobs, 1)
			}
			req := basisGroupingRequest()
			d := bundleDelivery(t, fixtureDB(t, &contrastFixture{memories: mems, jobs: jobs}), basisGroupingScope("2025/04/22", "2025/04/23"), req)
			if len(d.IDs) != len(mems) {
				t.Fatalf("want all records: %+v", d.Trace)
			}
			assertBasisDateGroup(t, d, "M2", "M3")
			assertBasisDateGroup(t, d, "M5", "M6")
			assertBasisStandalone(t, d, "M1", "M4")
			definition := strings.Index(d.PDFBlock, `based on B1 "문"`)
			if definition < 0 {
				t.Fatalf("missing basis definition: %s", d.PDFBlock)
			}
			if shared {
				assertBasisStandalone(t, d, "M7")
				if ref := strings.Index(d.PDFBlock, "based on B1\n"); ref <= definition {
					t.Fatalf("basis reference must follow definition: %s", d.PDFBlock)
				}
			}
			assertBasisGroupingChars(t, d, req)
		})
	}
}

func TestBasisGroupingUnresolvable(t *testing.T) {
	for _, muted := range []bool{false, true} {
		t.Run(fmt.Sprintf("muted=%t", muted), func(t *testing.T) {
			ref := "M99"
			if muted {
				ref = "M4"
			}
			f := &contrastFixture{jobs: []int64{1, 1, 2}, memories: []memory.Memory{
				basisGroupingView("첫째 생각", ref), basisGroupingView("둘째 생각", ref), basisGroupingView("셋째 생각", ref),
			}}
			if muted {
				f.memories = append(f.memories, memory.Memory{Kind: "event", Body: "muted body"})
				f.jobs = append(f.jobs, 2)
				f.holds = map[int64]string{4: HoldMute}
			}
			req := basisGroupingRequest()
			d := bundleDelivery(t, fixtureDB(t, f), basisGroupingScope("2025/04/22", "2025/04/23"), req)
			if len(d.IDs) != 3 || strings.Contains(d.Block, "based on B") || strings.Contains(d.Block, "muted body") {
				t.Fatalf("unresolvable basis rendered: %+v", d)
			}
			assertBasisDateGroup(t, d, "M1", "M2")
			assertBasisStandalone(t, d, "M3")
			assertBasisGroupingChars(t, d, req)
		})
	}
}

func TestBasisGroupingRetained(t *testing.T) {
	mems := []memory.Memory{
		basisGroupingView("첫째 생각", ""), basisGroupingView("둘째 생각", ""), basisGroupingView("셋째 생각", ""),
		basisGroupingView("감춰야 할 생각", ""),
	}
	mems[3].Awareness = memory.Awareness{HideFrom: memory.Who{"N1"}}
	mems[3].Owner = "N1"
	db := fixtureDB(t, &contrastFixture{memories: mems, jobs: []int64{1, 1, 2, 1}})
	scope := basisGroupingScope("2025/04/22", "2025/04/23")
	req := basisGroupingRequest()
	d := bundleDelivery(t, db, scope, req)
	assertBasisDateGroup(t, d, "M1", "M2")
	assertBasisStandalone(t, d, "M3")
	assertBasisGroupingChars(t, d, req)
	secret := lineOf(d, "M4")
	if len(d.IDs) != 4 || len(d.SecretIDs) != 1 || !d.SecretIDs["M4"] || d.SecretChars == 0 ||
		!strings.Contains(secret, "(T1, 2025/04/22") || !strings.Contains(secret, "hide from: 대상") ||
		!strings.Contains(d.RetainedBlock, secret) || strings.Contains(d.PDFBlock, mems[3].Body) {
		t.Fatalf("retained view lost protection or date: %+v", d)
	}
	only := req
	only.Only = map[string]bool{"M4": true}
	isolated := bundleDelivery(t, db, scope, only)
	if d.SecretChars != isolated.SecretChars || d.RetainedBlock != isolated.RetainedBlock {
		t.Fatalf("general grouping changed retained text or charge: %+v / %+v", d, isolated)
	}
	req.Secret = 0
	zero := bundleDelivery(t, db, scope, req)
	if zero.SecretChars != 0 || zero.RetainedBlock != "" || zero.PDFBlock != d.PDFBlock || strings.Contains(zero.Block, mems[3].Body) {
		t.Fatalf("zero retained ceiling leaked or changed general text: %+v", zero)
	}
}

func TestBasisGroupingDistinctClocks(t *testing.T) {
	f := &contrastFixture{jobs: []int64{1, 1, 2, 2}, memories: []memory.Memory{
		basisGroupingView("첫째 생각", ""), basisGroupingView("둘째 생각", ""),
		basisGroupingView("셋째 생각", ""), basisGroupingView("넷째 생각", ""),
	}}
	req := basisGroupingRequest()
	d := bundleDelivery(t, fixtureDB(t, f), basisGroupingScope("2025/04/22 09:00", "2025/04/22 17:30"), req)
	assertBasisDateGroup(t, d, "M1", "M2")
	assertBasisDateGroup(t, d, "M3", "M4")
	if len(d.IDs) != 4 || !strings.Contains(d.PDFBlock, "[2025/04/22 09:00,") || !strings.Contains(d.PDFBlock, "[2025/04/22 17:30,") {
		t.Fatalf("distinct clock headers lost: %s", d.PDFBlock)
	}
	assertBasisGroupingChars(t, d, req)
}

func TestBasisGroupingMixedContrastRetake(t *testing.T) {
	f := &contrastFixture{jobs: []int64{1, 1, 1, 2, 2, 3, 3}, memories: []memory.Memory{
		{Kind: "event", Scene: "S1", Body: "문"},
		basisGroupingView("문이 잠겼다고 믿는다", ""),
		{Kind: "view", Scene: "S1", Body: "열쇠가 필요하다고 생각한다"},
		basisGroupingView("문의 상태가 걱정된다", "M1"),
		basisGroupingView("다른 길을 찾기로 했다", ""),
		basisGroupingView("다음 날의 소감", ""),
		basisGroupingView("관련 없는 소감", ""),
	}, vectors: map[int64][]float32{
		1: {1, 0}, 2: {1, 0}, 3: {1, 0}, 4: {1, 0}, 5: {1, 0}, 6: {1, 0}, 7: {-1, 0},
	}}
	db := fixtureDB(t, f)
	scope := basisGroupingScope("2025/04/22", "2025/04/23", "2025/04/24")
	req := basisGroupingRequest()
	wide := bundleDelivery(t, db, scope, req)
	if len(wide.IDs) != 7 {
		t.Fatalf("non-contrast fixture must select all seven: %+v", wide.Trace)
	}
	assertBasisGroupingChars(t, wide, req)
	assertBasisDateGroup(t, wide, "M2", "M3")
	assertBasisDateGroup(t, wide, "M6", "M7")
	assertBasisStandalone(t, wide, "M1", "M4", "M5")
	req.Query = syntheticRequest().Query
	req.Chars = wide.Chars
	got := bundleDelivery(t, db, scope, req)
	if len(got.IDs) != 6 || !slices.ContainsFunc(got.Trace, func(row TraceRow) bool {
		return row.ID == "M7" && row.Result == "contrast_removed"
	}) || slices.Contains(got.IDs, "M7") {
		t.Fatalf("contrast must remove one previously selected view: %+v", got.Trace)
	}
	assertBasisGroupingChars(t, got, req)
	assertBasisDateGroup(t, got, "M2", "M3")
	assertBasisStandalone(t, got, "M1", "M4", "M5", "M6")
	if got.Chars >= wide.Chars {
		t.Fatalf("retake did not release removed record's charge: %d >= %d", got.Chars, wide.Chars)
	}
	t.Logf("mixed block: initial=%d chars, retake=%d chars, retained=%d records", wide.Chars, got.Chars, len(got.IDs))
}
