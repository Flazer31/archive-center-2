package lifecycle

import (
	"fmt"
	"hash/fnv"
	"testing"
)

func TestWave4ARowKeys(t *testing.T) {
	rows := []Row{
		{Role: "user", Time: -9, Data: "같은 본문"},
		{Role: "user", Time: -9, Data: "같은 본문", ChatID: "stable"},
		{Role: "user", Time: -9, Data: "같은 본문"},
		{Role: "char", Time: -9, Data: "같은 본문"},
		{Role: "user:other", Time: 11, Data: ""},
		{Role: "user", Time: -8, Data: "같은 본문"},
	}
	occurrences := map[string]int{}
	got := rowKeys(rows)
	for i, row := range rows {
		hash := fnv.New32a()
		hash.Write([]byte(row.Data))
		base := fmt.Sprintf("f:%s:%d:%x", row.Role, row.Time, hash.Sum32())
		occurrences[base]++
		fallback := fmt.Sprintf("%s#%d", base, occurrences[base])
		key := fallback
		if row.ChatID != "" {
			key = "c:" + row.ChatID
		}
		if got[i].fallback != fallback || got[i].key != key || got[i].stable != (row.ChatID != "") {
			t.Fatalf("row %d: %+v, want key %q and fallback %q", i, got[i], key, fallback)
		}
	}
}
