package store

import (
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// Memory budgets: ceilings of the memory a request gets. The user changes
// them in the settings screen (step 9); the backend owns them.
const (
	DefaultMemoryChars   = 3000
	DefaultSecretChars   = 4000
	DefaultBodyChars     = 3000
	DefaultTendencyChars = 3000
)

var settingsSchema = []string{
	`CREATE TABLE IF NOT EXISTS settings (
		name VARCHAR(64) PRIMARY KEY,
		value TEXT NOT NULL
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`,
}

func init() { schemaV20 = append(schemaV20, settingsSchema...) }

// CacheTTLSettings uses seconds. A zero guard disables bypass.
type CacheTTLSettings struct {
	Guard  int `json:"cache_ttl_guard_seconds"`
	Window int `json:"cache_ttl_window_seconds"`
}

const ttlGuardSetting = "cache_ttl_guard_seconds"
const ttlWindowSetting = "cache_ttl_window_seconds"

func (d *DB) CacheTTLSettings() (CacheTTLSettings, error) {
	var settings CacheTTLSettings
	rows, err := d.sql.Query("SELECT name,value FROM settings WHERE name IN (?,?)", ttlGuardSetting, ttlWindowSetting)
	if err != nil {
		return settings, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return settings, err
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			return settings, err
		}
		if name == ttlGuardSetting {
			settings.Guard = n
		} else {
			settings.Window = n
		}
	}
	if settings.Guard > 0 && settings.Window == 0 {
		settings.Window = 300
	}
	return settings, rows.Err()
}

var ErrCacheTTL = errors.New("cache TTL seconds must be nonnegative")

// SaveMemorySettings saves a settings-screen update in one transaction.
func (d *DB) SaveMemorySettings(chars, secret int, mode, marker string, transport *string, guard, window *int) error {
	return d.SaveMemorySettingsWithBody(chars, secret, nil, nil, mode, marker, transport, guard, window)
}

// SaveMemorySettingsWithBody saves all supplied ceilings in the same transaction.
func (d *DB) SaveMemorySettingsWithBody(chars, secret int, bodyChars, tendencyChars *int, mode, marker string, transport *string, guard, window *int) error {
	if chars < 0 || secret < 0 {
		return ErrNegativeBudget
	}
	values := map[string]string{"memory_chars": strconv.Itoa(chars), "secret_chars": strconv.Itoa(secret), "memory_placement": memory.PlacementMode(mode), "memory_anchor": strings.TrimSpace(marker)}
	for name, value := range map[string]*int{"body_chars": bodyChars, "tendency_chars": tendencyChars} {
		if value != nil {
			if *value < 0 {
				return ErrNegativeBudget
			}
			values[name] = strconv.Itoa(*value)
		}
	}
	if transport != nil {
		values["memory_transport_mode"] = MemoryTransportMode(*transport)
	}
	for name, value := range map[string]*int{ttlGuardSetting: guard, ttlWindowSetting: window} {
		if value != nil {
			if *value < 0 {
				return ErrCacheTTL
			}
			values[name] = strconv.Itoa(*value)
		}
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeSettings(tx, values); err != nil {
		return err
	}
	return tx.Commit()
}

func writeSettings(tx *sql.Tx, values map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if _, err := tx.Exec("INSERT INTO settings (name,value) VALUES (?,?) ON DUPLICATE KEY UPDATE value=VALUES(value)", name, values[name]); err != nil {
			return err
		}
	}
	return nil
}

// MemoryBudgets reads the memory ceilings (defaults when not set).
func (d *DB) MemoryBudgets() (chars, secret int, err error) {
	chars, secret = DefaultMemoryChars, DefaultSecretChars
	for name, v := range map[string]*int{"memory_chars": &chars, "secret_chars": &secret} {
		var s string
		switch err := d.sql.QueryRow(`SELECT value FROM settings WHERE name=?`, name).Scan(&s); {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return 0, 0, err
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, 0, err
		}
		*v = n
	}
	return chars, secret, nil
}

// BodyBudgets reads the independent body and tendency ceilings, with defaults
// for settings that have never been saved.
func (d *DB) BodyBudgets() (bodyChars, tendencyChars int, err error) {
	bodyChars, tendencyChars = DefaultBodyChars, DefaultTendencyChars
	rows, err := d.sql.Query("SELECT name,value FROM settings WHERE name IN (?,?)", "body_chars", "tendency_chars")
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return 0, 0, err
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			return 0, 0, err
		}
		if name == "body_chars" {
			bodyChars = n
		} else {
			tendencyChars = n
		}
	}
	return bodyChars, tendencyChars, rows.Err()
}

// ErrNegativeBudget is SetMemoryBudgets' answer to a negative ceiling.
var ErrNegativeBudget = errors.New("a memory ceiling cannot be negative")

// SetMemoryBudgets stores the memory ceilings.
func (d *DB) SetMemoryBudgets(chars, secret int) error {
	if chars < 0 || secret < 0 {
		return ErrNegativeBudget
	}
	for name, v := range map[string]int{"memory_chars": chars, "secret_chars": secret} {
		if _, err := d.sql.Exec(`INSERT INTO settings (name, value) VALUES (?, ?) ON DUPLICATE KEY UPDATE value=VALUES(value)`, name, strconv.Itoa(v)); err != nil {
			return err
		}
	}
	return nil
}
