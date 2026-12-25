package store

import (
	"errors"
	"path/filepath"
	"testing"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
)

func TestModelSettingsConcurrencyLanes(t *testing.T) {
	db := testDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := db.ModelSettings(box); err != nil || s.CriticConcurrency != 0 || s.EmbedConcurrency != 0 {
		t.Fatalf("not set yet: %d %d %v", s.CriticConcurrency, s.EmbedConcurrency, err)
	}
	for _, lanes := range [][2]int{{2, 8}, {provider.MaxRequestLanes, 1}, {0, 0}, {5, 7}} {
		if err := db.SetModelSettings(box, ModelSettings{CriticConcurrency: lanes[0], EmbedConcurrency: lanes[1]}); err != nil {
			t.Fatal(err)
		}
		if s, err := db.ModelSettings(box); err != nil || s.CriticConcurrency != lanes[0] || s.EmbedConcurrency != lanes[1] {
			t.Fatalf("stored %v, read %d %d %v", lanes, s.CriticConcurrency, s.EmbedConcurrency, err)
		}
	}
	for _, n := range []int{-1, provider.MaxRequestLanes + 1} {
		for _, s := range []ModelSettings{{CriticConcurrency: n}, {EmbedConcurrency: n}} {
			if err := db.SetModelSettings(box, s); !errors.Is(err, ErrBadConcurrencyLanes) {
				t.Fatalf("%d lanes: %v", n, err)
			}
		}
	}
	if s, err := db.ModelSettings(box); err != nil || s.CriticConcurrency != 5 || s.EmbedConcurrency != 7 {
		t.Fatalf("a refused count changed the settings: %d %d %v", s.CriticConcurrency, s.EmbedConcurrency, err)
	}
	// a stored value that is no lane count is automatic
	for _, value := range []string{"", "many", "-3", "65", "2.5"} {
		if _, err := db.sql.Exec(`UPDATE settings SET value=? WHERE name IN ('critic_concurrency','embed_concurrency')`, value); err != nil {
			t.Fatal(err)
		}
		if s, err := db.ModelSettings(box); err != nil || s.CriticConcurrency != 0 || s.EmbedConcurrency != 0 {
			t.Fatalf("%q read as %d %d %v", value, s.CriticConcurrency, s.EmbedConcurrency, err)
		}
	}
}

func TestModelPresetConcurrency(t *testing.T) {
	db := testDB(t)
	box, err := secret.LoadBox(filepath.Join(t.TempDir(), "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	for id, lanes := range map[string]int{"own": 6, "automatic": 0} {
		if err := db.SetModelPreset(box, ModelPreset{ID: id, Name: id, Kind: PresetKindChat, Provider: "ollama", Model: "fixture", Concurrency: lanes}); err != nil {
			t.Fatal(err)
		}
		if p, err := db.ModelPreset(box, id); err != nil || p.Concurrency != lanes || p.Model != "fixture" {
			t.Fatalf("%s: %+v %v", id, p, err)
		}
	}
	// a preset saved before lane counts has none and stays readable
	sealed, err := box.Seal(`{"ID":"old","Name":"old","Provider":"ollama","Model":"fixture","Kind":"chat"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO settings(name,value) VALUES (?,?)`, modelRow(presetPrefix, "old"), sealed); err != nil {
		t.Fatal(err)
	}
	if p, err := db.ModelPreset(box, "old"); err != nil || p.Concurrency != 0 || p.Name != "old" {
		t.Fatalf("older preset: %+v %v", p, err)
	}
}
