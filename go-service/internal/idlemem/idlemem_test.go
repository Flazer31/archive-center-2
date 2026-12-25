package idlemem

import (
	"runtime/debug"
	"testing"
)

func TestIdleTrimIsRepeatableAndKeepsLiveMemory(t *testing.T) {
	previous := debug.SetGCPercent(100)
	t.Cleanup(func() { debug.SetGCPercent(previous) })
	live := make([]byte, 1<<20)
	for i := range live {
		live[i] = byte(i)
	}
	for round := 0; round < 2; round++ {
		Trim()
		if got := debug.SetGCPercent(25); got != 25 {
			t.Fatalf("round %d: GC percent %d", round, got)
		}
		for i := range live {
			if live[i] != byte(i) {
				t.Fatalf("round %d: live memory changed at %d", round, i)
			}
		}
	}
}
