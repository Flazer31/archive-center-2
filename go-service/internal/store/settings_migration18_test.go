package store

import (
	"os"
	"testing"
)

func TestDefaultMemoryBudget18(t *testing.T) {
	db := testDB(t)
	dsn := os.Getenv("AC2_TEST_MARIADB_DSN") + "ac2_test_" + t.Name() + "?parseTime=true"
	t.Cleanup(func() { db.Close() })

	reopen := func(t *testing.T) {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		next, err := Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		db = next
	}
	checkBudgets := func(t *testing.T, wantMemory, wantSecret int) {
		t.Helper()
		memory, secret, err := db.MemoryBudgets()
		if err != nil || memory != wantMemory || secret != wantSecret {
			t.Fatalf("MemoryBudgets() = %d, %d, %v; want %d, %d, nil", memory, secret, err, wantMemory, wantSecret)
		}
	}
	checkMark := func(t *testing.T) {
		t.Helper()
		var mark string
		err := db.sql.QueryRow(`SELECT value FROM settings WHERE name=?`, defaultMemoryBudget18Mark).Scan(&mark)
		if err != nil || mark != "1" {
			t.Fatalf("migration marker = %q, %v; want 1", mark, err)
		}
	}

	t.Run("fresh", func(t *testing.T) {
		checkBudgets(t, 3000, 4000)
		checkMark(t)
		var count int
		err := db.sql.QueryRow(`SELECT COUNT(*) FROM settings WHERE name IN ('memory_chars', 'secret_chars')`).Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("stored budget rows = %d, %v; want 0", count, err)
		}
	})

	for _, legacy := range []struct {
		name         string
		memory, want int
	}{
		{"legacy_default", 2000, 3000},
		{"legacy_custom", 1500, 3000},
		{"legacy_zero_preserved", 0, 0},
		{"legacy_at_default_preserved", 3000, 3000},
		{"legacy_high_preserved", 4500, 4500},
	} {
		t.Run(legacy.name, func(t *testing.T) {
			if _, err := db.sql.Exec(`DELETE FROM settings WHERE name=?`, defaultMemoryBudget18Mark); err != nil {
				t.Fatal(err)
			}
			if err := db.SetMemoryBudgets(legacy.memory, 3500); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				reopen(t)
				checkBudgets(t, legacy.want, 3500)
				checkMark(t)
			}
		})
	}

	t.Run("legacy_raw_values", func(t *testing.T) {
		for _, tc := range []struct{ raw, want string }{
			{" 2999 ", "3000"},
			{" 3000 ", " 3000 "},
			{"-1", "-1"},
			{" invalid ", " invalid "},
		} {
			if _, err := db.sql.Exec(`DELETE FROM settings WHERE name=?`, defaultMemoryBudget18Mark); err != nil {
				t.Fatal(err)
			}
			if _, err := db.sql.Exec(`UPDATE settings SET value=? WHERE name='memory_chars'`, tc.raw); err != nil {
				t.Fatal(err)
			}
			reopen(t)
			checkMark(t)
			var got string
			err := db.sql.QueryRow(`SELECT value FROM settings WHERE name='memory_chars'`).Scan(&got)
			if err != nil || got != tc.want {
				t.Fatalf("migrating %q: stored value = %q, %v; want %q", tc.raw, got, err, tc.want)
			}
		}
	})

	t.Run("legacy_unrelated_setting_preserved", func(t *testing.T) {
		if _, err := db.sql.Exec(`DELETE FROM settings WHERE name=?`, defaultMemoryBudget18Mark); err != nil {
			t.Fatal(err)
		}
		if err := db.SetMemoryBudgets(2000, 3500); err != nil {
			t.Fatal(err)
		}
		const placement = "before_latest_user"
		if _, err := db.sql.Exec(`INSERT INTO settings (name, value) VALUES ('memory_placement', ?)`, placement); err != nil {
			t.Fatal(err)
		}
		reopen(t)
		checkBudgets(t, 3000, 3500)
		checkMark(t)
		var got string
		err := db.sql.QueryRow(`SELECT value FROM settings WHERE name='memory_placement'`).Scan(&got)
		if err != nil || got != placement {
			t.Fatalf("memory_placement = %q, %v; want %q", got, err, placement)
		}
	})

	for _, custom := range []struct {
		name           string
		memory, secret int
	}{
		{"restored_old_default", 2000, 3500},
		{"custom_budget", 1800, 5000},
		{"zero_budget", 0, 4000},
	} {
		t.Run(custom.name, func(t *testing.T) {
			if err := db.SetMemoryBudgets(custom.memory, custom.secret); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				reopen(t)
				checkBudgets(t, custom.memory, custom.secret)
				checkMark(t)
			}
			if err := db.ResetData(t.Context()); err != nil {
				t.Fatal(err)
			}
			checkMark(t)
			reopen(t)
			checkBudgets(t, custom.memory, custom.secret)
		})
	}
}
