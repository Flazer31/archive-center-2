package store

import (
	"os"
	"strconv"
	"testing"
)

func TestDefaultMemoryBudget19PreservesUserSetting(t *testing.T) {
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
	checkSetting := func(t *testing.T, name, want string) {
		t.Helper()
		var got string
		err := db.sql.QueryRow(`SELECT value FROM settings WHERE name=?`, name).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	reset := func(t *testing.T) {
		t.Helper()
		if err := db.ResetData(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	setBudgets := func(t *testing.T, memory, secret int) {
		t.Helper()
		if err := db.SetMemoryBudgets(memory, secret); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("fresh", func(t *testing.T) {
		checkDefaults := func() {
			t.Helper()
			checkBudgets(t, 3000, 4000)
			var count int
			err := db.sql.QueryRow(`SELECT COUNT(*) FROM settings WHERE name IN ('memory_chars', 'secret_chars', 'memory_chars_default_18_migrated')`).Scan(&count)
			if err != nil || count != 0 {
				t.Fatalf("stored budget or migration rows = %d, %v; want 0", count, err)
			}
		}
		checkDefaults()
		reset(t)
		reopen(t)
		checkDefaults()
	})

	for _, budget := range []int{0, 1200, 2000, 3000, 5000} {
		raw := strconv.Itoa(budget)
		t.Run(raw, func(t *testing.T) {
			setBudgets(t, budget, 3500)
			for range 2 {
				reopen(t)
				checkBudgets(t, budget, 3500)
				checkSetting(t, "memory_chars", raw)
			}
			reset(t)
			checkBudgets(t, budget, 3500)
			checkSetting(t, "memory_chars", raw)
			reopen(t)
			checkBudgets(t, budget, 3500)
			checkSetting(t, "memory_chars", raw)
		})
	}

	t.Run("legacy_raw_values", func(t *testing.T) {
		for _, raw := range []string{" 2999 ", " 3000 ", "-1", " invalid "} {
			if _, err := db.sql.Exec(`UPDATE settings SET value=? WHERE name='memory_chars'`, raw); err != nil {
				t.Fatal(err)
			}
			reopen(t)
			checkSetting(t, "memory_chars", raw)
			reset(t)
			checkSetting(t, "memory_chars", raw)
		}
	})

	t.Run("leftover_migration_marker", func(t *testing.T) {
		const marker = "memory_chars_default_18_migrated"
		setBudgets(t, 2000, 3500)
		if _, err := db.sql.Exec(`INSERT INTO settings (name, value) VALUES (?, '1')`, marker); err != nil {
			t.Fatal(err)
		}
		reopen(t)
		checkBudgets(t, 2000, 3500)
		setBudgets(t, 1200, 4500)
		reset(t)
		checkBudgets(t, 1200, 4500)
		reopen(t)
		checkBudgets(t, 1200, 4500)
		checkSetting(t, "memory_chars", "1200")
		checkSetting(t, marker, "1")
	})
}
