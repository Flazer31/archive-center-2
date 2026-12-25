package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
)

// openedBefore are the turns of a chat of n turns an opened range showed
// before M-53: every turn of the range was walked, those past the chat's last
// turn too. Only for ranges it can walk to the end.
func openedBefore(open string, n int) map[int]bool {
	shown := map[int]bool{}
	a, b, ok := strings.Cut(open, "-")
	if !ok {
		return shown
	}
	lo, err1 := strconv.Atoi(a)
	hi, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil {
		return shown
	}
	for i := max(lo, hi-worldlineOpenMax+1); i <= hi; i++ {
		if i >= 1 && i <= n {
			shown[i] = true
		}
	}
	return shown
}

// openedNow are the turns the handler's own loop shows for the range.
func openedNow(t *testing.T, open string, n int) map[int]bool {
	t.Helper()
	shown := map[int]bool{}
	lo, hi := parseOpen(open)
	for i, last := openedTurns(lo, hi, n); i <= last; i++ {
		if len(shown) == worldlineOpenMax {
			t.Fatalf("open=%s of %d turns walks past %d turns", open, n, worldlineOpenMax)
		}
		if i < 1 || i > n {
			t.Fatalf("open=%s of %d turns shows turn %d", open, n, i)
		}
		shown[i] = true
	}
	return shown
}

// An opened range shows the turns it showed before (M-53).
func TestM53OpenedRangesShowTheSameTurns(t *testing.T) {
	check := func(open string, n int) {
		t.Helper()
		want, got := openedBefore(open, n), openedNow(t, open, n)
		if len(got) != len(want) {
			t.Fatalf("open=%s of %d turns: %d turns shown, want %d", open, n, len(got), len(want))
		}
		for i := range want {
			if !got[i] {
				t.Fatalf("open=%s of %d turns: turn %d is not shown", open, n, i)
			}
		}
	}
	for _, n := range []int{0, 1, 60, 120} {
		for lo := 0; lo <= 125; lo++ {
			for hi := 0; hi <= 125; hi++ {
				check(fmt.Sprintf("%d-%d", lo, hi), n)
			}
		}
		for _, open := range []string{"", "-", "5", "5-", "-5", "a-b", "1-b", "a-9", "9-2", "2-39,42-100", "3--1", "1-170", "119-169", "119-170",
			"1-99999999999999999999", "99999999999999999999-5"} {
			check(open, n)
		}
	}
}

// A range as wide as a number goes is not walked, and its ends do not wrap
// round to turns the chat has.
func TestM53ExtremeRangesEndAtOnce(t *testing.T) {
	const n = 100
	for _, open := range []string{
		fmt.Sprintf("1-%d", math.MaxInt),
		fmt.Sprintf("0-%d", math.MaxInt),
		fmt.Sprintf("%d-%d", math.MaxInt, math.MaxInt),
		fmt.Sprintf("%d-1", math.MaxInt),
		fmt.Sprintf("1-%d", math.MinInt),
		fmt.Sprintf("50-%d", math.MinInt+10),
	} {
		if got := openedNow(t, open, n); len(got) != 0 {
			t.Fatalf("open=%s shows %d turns", open, len(got))
		}
	}
	for _, r := range [][2]int{{math.MinInt, math.MinInt}, {math.MinInt, math.MinInt + 10}, {math.MinInt, 0}, {math.MinInt, math.MaxInt}} {
		if first, last := openedTurns(r[0], r[1], n); first <= last {
			t.Fatalf("%v shows turns %d to %d", r, first, last)
		}
	}
	if first, last := openedTurns(math.MinInt, 30, n); first != 1 || last != 30 {
		t.Fatalf("a range from far below shows turns %d to %d", first, last)
	}
	if first, last := openedTurns(math.MinInt, 80, n); first != 31 || last != 80 {
		t.Fatalf("a long range shows turns %d to %d", first, last)
	}
}
