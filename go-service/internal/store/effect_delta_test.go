package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"

	"github.com/go-sql-driver/mysql"
)

func TestFitRunesKeepsShortAndCutsByCharacter(t *testing.T) {
	const displayRunes = 500
	for _, s := range []string{"", "event", strings.Repeat("가😀", 250), strings.Repeat("가😀", 250) + "Ω"} {
		want := []rune(s)
		if len(want) > displayRunes {
			want = want[:displayRunes]
		}
		if got := fitRunes(s, displayRunes); got != string(want) || !utf8.ValidString(got) {
			t.Fatalf("fitRunes = %q, want %q", got, string(want))
		}
	}
	if got := fitRunes(strings.Repeat("가", 20), 16); got != strings.Repeat("가", 16) {
		t.Fatalf("cut by bytes: %q", got)
	}
}

func TestDataErrorWrappedMySQLValues(t *testing.T) {
	for _, code := range []uint16{1048, 1264, 1265, 1292, 1366, 1406, 1020, 1213, 2006} {
		err := fmt.Errorf("save: %w", &mysql.MySQLError{Number: code})
		want := code != 1020 && code != 1213 && code != 2006
		if DataError(err) != want {
			t.Errorf("code %d: DataError = %v", code, DataError(err))
		}
	}
	if DataError(nil) || DataError(fmt.Errorf("Error 1406")) {
		t.Fatal("non-MySQL error treated as a data error")
	}
}

func TestEffectDeltaGenerationPreservesDetail(t *testing.T) { checkLongEffectDelta(t, "generation") }
func TestEffectDeltaChatRemapPreservesDetail(t *testing.T)  { checkLongEffectDelta(t, "chat") }
func TestEffectDeltaNameMirrorsPreserveDetail(t *testing.T) { checkLongEffectDelta(t, "names") }

// Each route executes its production SQL against the canonical detail.
func checkLongEffectDelta(t *testing.T, route string) {
	t.Helper()
	db := testDB(t)
	delta := strings.Repeat("한글😀", 80)
	raw := `{"memories":[{"id":"m1","kind":"event","body":"원문 보존","effects":[{"slot":"상태","delta":"` + delta + `"}]}]}`
	// Seed non-generation routes with a short effect, then put the historical
	// long value into detail to exercise each independent write path.
	seed := raw
	if route != "generation" {
		seed = strings.Replace(raw, delta, "짧음", 1)
	}
	j, _, _ := a24Save(t, db, turnSource(twoTurnSession(), 0), seed)
	var id int64
	var detail string
	if err := db.sql.QueryRow(`SELECT id,detail FROM memories WHERE job_id=?`, j.ID).Scan(&id, &detail); err != nil {
		t.Fatal(err)
	}
	if route != "generation" {
		var m memory.Memory
		if err := json.Unmarshal([]byte(detail), &m); err != nil {
			t.Fatal(err)
		}
		m.Effects[0].Delta = delta
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.sql.Exec(`UPDATE memories SET detail=? WHERE id=?`, string(b), id); err != nil {
			t.Fatal(err)
		}
		tx, err := db.sql.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if route == "chat" {
			err = remapChatReferences(tx, j.Session, &resolver{ids: map[string]string{}})
		} else {
			err = writeMemoryMirrors(tx, j.Session, j.ID, id, m)
		}
		if err != nil {
			t.Fatalf("%s write: %v", route, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var got string
	if err := db.sql.QueryRow(`SELECT delta FROM `+canonicalEffectsSQL+` effects WHERE memory_id=?`, id).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := delta; got != want || !utf8.ValidString(got) {
		t.Fatalf("delta = %q, want %q", got, want)
	}
	if err := db.sql.QueryRow(`SELECT detail FROM memories WHERE id=?`, id).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	var m memory.Memory
	if err := json.Unmarshal([]byte(detail), &m); err != nil {
		t.Fatal(err)
	}
	if m.Effects[0].Delta != delta {
		t.Fatal("detail delta was truncated")
	}
	var response string
	if err := db.sql.QueryRow(`SELECT response FROM gen_job_payloads WHERE job_id=?`, j.ID).Scan(&response); err != nil {
		t.Fatal(err)
	}
	if response != seed {
		t.Fatal("original response was changed")
	}
}
