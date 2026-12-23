package main

import (
	"strings"
	"testing"

	"archivecenter2/goservice/internal/store"
)

func TestMemoryMatchesQuery(t *testing.T) {
	m := store.ListedMemory{Turn: 10, About: "예린", Body: "찻잔을 들었다", Date: "12월 23일"}
	shown := m.About + "\n" + m.Body + "\n" + m.Date
	for _, q := range []string{"", "예린", "예린 찻잔", "10턴", "예린 10턴", "23일 찻잔"} {
		if !memoryMatchesQuery(m, shown, strings.Fields(q)) {
			t.Errorf("should match %q", q)
		}
	}
	for _, q := range []string{"예린 사과", "110턴", "찻잔 11턴"} {
		if memoryMatchesQuery(m, shown, strings.Fields(q)) {
			t.Errorf("should not match %q", q)
		}
	}
	m.Turn = 110
	if memoryMatchesQuery(m, shown, strings.Fields("10턴")) {
		t.Fatal("turn 110 matched turn 10")
	}
	if !memoryMatchesQuery(m, shown+" 10턴", strings.Fields("10턴")) {
		t.Fatal("literal turn text did not match")
	}
}
