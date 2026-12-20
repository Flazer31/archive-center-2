package store

import (
	"fmt"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

func TestDeliverTemporal111ControlledSlotsStayEnglish(t *testing.T) {
	for _, tc := range []struct{ slot, label string }{
		{"내용", "content"}, {"몸", "body"}, {"차림·소지", "gear"},
	} {
		t.Run(tc.slot, func(t *testing.T) {
			db := fixtureDB(t, &contrastFixture{memories: []memory.Memory{
				{Kind: "fact", Mode: "상태", Slot: tc.slot, Body: "Alice is ready."},
			}})
			scope := append(syntheticScope(), memory.ScopedTurn{Source: memory.Source{
				Session: "synthetic", Turn: 3, Dates: map[string]string{"clock": "2028-03-18"},
			}})
			req := DeliveryRequest{Input: "Is Alice ready?", Payload: []TextPrint{{Role: "user"}}, Chars: 1000}
			got := bundleDelivery(t, db, scope, req)
			if len(got.IDs) != 1 || !strings.Contains(got.Block, "Current date: 2028/03/18") ||
				!strings.Contains(got.Block, tc.label+": Alice is ready.") {
				t.Fatalf("expected an English delivery, got %+v", got)
			}
		})
	}
}

func TestTemporal111CalendarOverlap(t *testing.T) {
	for _, tc := range []struct {
		date, recordTime string
		want, absent     []string
	}{
		{"2023/05/08", "last week", []string{"2023-05", "may", "5월"}, []string{"2023-04", "2023-06"}},
		{"2023/05/05", "last week", []string{"2023-04", "april", "4월", "2023-05", "may"}, []string{"2023-03"}},
		{"2023/01/05", "last week", []string{"2022", "2022-12", "december", "2023", "2023-01", "january"}, []string{"2022-11", "2023-02"}},
		{"2023/05/14", "two weekends ago", []string{"2023-04", "2023-05"}, []string{"2023-03"}},
		{"2023/05/18", "two weeks ago", []string{"2023-05", "may"}, []string{"2023-04"}},
		{"2023/05/18", "last summer", []string{"2022-06", "2022-07", "2022-08", "2022", "june", "july", "august"}, []string{"2022-05", "2022-09"}},
		{"2023/03/18", "last winter", []string{"2022-12", "2023-01", "2023-02", "2023-03"}, []string{"2022-11"}},
		{"2023/03/15", "last december", []string{"2022-12", "2022", "december"}, []string{"2023-12"}},
		{"2023/05/18", "two years ago", []string{"2021", "2023-05"}, []string{"2021-01", "2021-05", "2021-12", "january"}},
		{"2023/05/18", "recently", []string{"2023-05"}, []string{"2023-04", "2023-06"}},
		{"Day 4", "last week", nil, []string{"2023", "may"}},
		{"", "2023/05/04", []string{"2023-05", "may"}, []string{"2023-04"}},
		{"", "2023-05-04", []string{"2023-05", "may"}, []string{"2023-04"}},
		{"", "2023/05", []string{"2023-05", "may"}, []string{"2023-04"}},
	} {
		t.Run(tc.date+"/"+tc.recordTime, func(t *testing.T) {
			got := map[string]bool{}
			addCalendarWords(tc.recordTime, []string{tc.date}, func(w string) { got[w] = true })
			for _, w := range tc.want {
				if !got[w] {
					t.Errorf("missing %q in %v", w, got)
				}
			}
			for _, w := range tc.absent {
				if got[w] {
					t.Errorf("unexpected %q in %v", w, got)
				}
			}
		})
	}
}

func TestTemporal111SharesWords(t *testing.T) {
	var k memory.Known
	for i := 0; i < 10; i++ {
		m := memory.KnownMemory{ID: fmt.Sprintf("M%d", i), Date: "2023/06/05", Memory: memory.Memory{Body: "Routine parcel arrived"}}
		switch i {
		case 0:
			m.Date, m.Time = "2023/05/18", "two weeks ago"
		case 1:
			m.Time = "two years ago"
		case 2:
			m.Date, m.Time = "2023/06/02", "last week"
		case 3:
			m.Date = "2023/06/06"
			m.Body = "Rare telescope arrived"
		}
		k.Memories = append(k.Memories, m)
	}
	for _, tc := range []struct {
		query string
		want  map[int]bool
	}{
		{"May", map[int]bool{0: true, 2: true}},
		{"5월", map[int]bool{0: true, 2: true}},
		{"2023-05", map[int]bool{0: true, 2: true}},
		{"2023/05/04", map[int]bool{0: true, 2: true}},
		{"2023", nil},
		{"June", nil},
		{"2021", map[int]bool{1: true}},
		{"telescope 2023", map[int]bool{3: true}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			l := newLexicon(k, tc.query, "")
			a := sceneAnchors{lex: l, saidWords: l.words}
			for i, m := range k.Memories {
				if got := a.sharesWords(&m); got != tc.want[i] {
					t.Errorf("%s sharesWords = %v, want %v (DF %v)", m.ID, got, tc.want[i], l.df)
				}
				if got := a.byNameOnly(&m, 0); got == tc.want[i] {
					t.Errorf("%s byNameOnly = %v", m.ID, got)
				}
			}
		})
	}
	// The month exception keeps tiny synthetic corpora useful; a rare year
	// still satisfies the stricter 30% threshold with one record out of four.
	k.Memories = k.Memories[:4]
	for _, tc := range []struct {
		query string
		index int
	}{{"June", 2}, {"2021", 1}} {
		l := newLexicon(k, tc.query, "")
		a := sceneAnchors{lex: l, saidWords: l.words}
		if !a.sharesWords(&k.Memories[tc.index]) {
			t.Errorf("small corpus failed %q", tc.query)
		}
	}
}
