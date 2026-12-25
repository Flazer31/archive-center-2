package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/secret"
)

// ModelSettings are the critic's (memory generation) and the embedding's
// connections as the settings screen saves them. Keys are sealed in the
// database and plain only in memory.
type ModelSettings struct {
	provider.Options
	RequestConcurrency string
	// CriticSet: the settings screen saved a critic choice ("사용 안 함"
	// included); until then the -gen-* flags serve
	CriticSet bool
	Provider  string // "" = none: generation waits
	Model     string
	URL       string
	Reasoning string
	Retries   int // more calls after a failed one (user setting, default 3)
	// KnownChars is the ceiling on a generation call's whole request, in
	// chars (0 = none; user setting, default DefaultKnownChars); the stored
	// memory it reads gets what the rest leaves (generate.turn)
	KnownChars     int
	Key            string
	CriticPresetID string
	// how many requests each connection may have in flight (0 = automatic, by
	// RequestConcurrency; user setting, to provider.MaxRequestLanes)
	CriticConcurrency int
	EmbedConcurrency  int

	EmbedProvider   string // "" = not set (Voyage, with the -embed-model default)
	EmbedModel      string // "" = not set (the provider's default model)
	EmbedURL        string // "" = the provider's default address
	EmbedKey        string
	EmbedDeployment string
}

// DefaultRetries is the retry count before the user changes it (10-23).
const DefaultRetries = 3

// DefaultKnownChars is the ceiling on the whole generation request (chars)
// before the user changes it. With the ceiling on
// the whole request, 50,000 kept all 21 stored scenes under 35,000 actual
// tokens with 34 of the critic's 41 references still shown (the earlier
// 40,000 on stored memory alone: 7 scenes over, 35 shown). A value saved
// earlier is kept.
const DefaultKnownChars = 50000

var modelSettingNames = []string{"request_concurrency", "critic_options", "critic_provider", "critic_model", "critic_url", "critic_reasoning", "critic_retries", "critic_known_chars", "critic_key", "critic_preset_id", "embed_provider", "embed_model", "embed_url", "embed_key", "embed_deployment", "critic_concurrency", "embed_concurrency"}

// ModelSettings reads the saved connections; keys are opened with box.
func (d *DB) ModelSettings(box *secret.Box) (ModelSettings, error) {
	m := ModelSettings{RequestConcurrency: provider.ConcurrencyAuto, Retries: DefaultRetries, KnownChars: DefaultKnownChars}
	args := make([]any, len(modelSettingNames))
	for i, n := range modelSettingNames {
		args[i] = n
	}
	rows, err := d.sql.Query(`SELECT name, value FROM settings WHERE name IN (`+strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")+`)`, args...)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return m, err
		}
		switch name {
		case "request_concurrency":
			if mode, ok := provider.NormalizeConcurrency(value); ok {
				m.RequestConcurrency = mode
			}
		case "critic_options":
			if err := json.Unmarshal([]byte(value), &m.Options); err != nil {
				return m, err
			}
		case "critic_provider":
			m.Provider, m.CriticSet = value, true
		case "critic_model":
			m.Model = value
		case "critic_url":
			m.URL = value
		case "critic_reasoning":
			m.Reasoning = value
		case "critic_retries":
			if n, err := strconv.Atoi(value); err == nil {
				m.Retries = n
			}
		case "critic_known_chars":
			if n, err := strconv.Atoi(value); err == nil {
				m.KnownChars = n
			}
		case "critic_preset_id":
			m.CriticPresetID = value
		case "critic_key", "embed_key":
			if value == "" {
				continue
			}
			plain, err := box.Open(value)
			if err != nil {
				return m, err
			}
			if name == "critic_key" {
				m.Key = plain
			} else {
				m.EmbedKey = plain
			}
		case "embed_provider":
			m.EmbedProvider = value
		case "embed_model":
			m.EmbedModel = value
		case "embed_url":
			m.EmbedURL = value
		case "embed_deployment":
			m.EmbedDeployment = value
		case "critic_concurrency":
			m.CriticConcurrency = savedLanes(value)
		case "embed_concurrency":
			m.EmbedConcurrency = savedLanes(value)
		}
	}
	return m, rows.Err()
}

// savedLanes reads a stored lane count; one that cannot be read is automatic.
func savedLanes(value string) int {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0
	}
	n, _ = provider.NormalizeLanes(n)
	return n
}

// ErrBadConcurrencyLanes is SetModelSettings' answer to a lane count outside
// 0 to provider.MaxRequestLanes.
var ErrBadConcurrencyLanes = errors.New("concurrency lanes must be 0 to 64")

// ErrBadRetries is SetModelSettings' answer to a retry count outside 0-10.
var ErrBadRetries = errors.New("retries must be 0 to 10")

// ErrBadKnownChars is SetModelSettings' answer to a negative reading ceiling.
var ErrBadKnownChars = errors.New("known chars must not be negative")

// SetModelSettings saves the connections at once (all or none); keys are
// sealed with box.
func (d *DB) SetModelSettings(box *secret.Box, m ModelSettings) error {
	return d.SetModelSettingsWithVault(box, m, nil)
}

// SetModelSettingsWithVault updates the active settings and any ordinary
// provider credentials in the same transaction. Preset keys stay separate.
func (d *DB) SetModelSettingsWithVault(box *secret.Box, m ModelSettings, vault []VaultCredential) error {
	mode, ok := provider.NormalizeConcurrency(m.RequestConcurrency)
	if !ok {
		return errors.New("bad_request_concurrency")
	}
	if err := m.Options.Check(); err != nil {
		return err
	}
	if m.Retries < 0 || m.Retries > 10 {
		return ErrBadRetries
	}
	if m.KnownChars < 0 {
		return ErrBadKnownChars
	}
	for _, n := range []int{m.CriticConcurrency, m.EmbedConcurrency} {
		if _, ok := provider.NormalizeLanes(n); !ok {
			return ErrBadConcurrencyLanes
		}
	}
	seal := func(k string) (string, error) {
		if strings.TrimSpace(k) == "" {
			return "", nil
		}
		return box.Seal(k)
	}
	ck, err := seal(m.Key)
	if err != nil {
		return err
	}
	ek, err := seal(m.EmbedKey)
	if err != nil {
		return err
	}
	options, err := json.Marshal(m.Options)
	if err != nil {
		return err
	}
	values := map[string]string{
		"request_concurrency": mode,
		"critic_preset_id":    m.CriticPresetID,
		"critic_options":      string(options),
		"critic_provider":     m.Provider, "critic_model": strings.TrimSpace(m.Model), "critic_url": strings.TrimSpace(m.URL),
		"critic_reasoning": m.Reasoning, "critic_retries": strconv.Itoa(m.Retries), "critic_known_chars": strconv.Itoa(m.KnownChars), "critic_key": ck,
		"embed_provider": m.EmbedProvider, "embed_model": m.EmbedModel, "embed_url": strings.TrimSpace(m.EmbedURL), "embed_key": ek,
		"embed_deployment":   strings.TrimSpace(m.EmbedDeployment),
		"critic_concurrency": strconv.Itoa(m.CriticConcurrency), "embed_concurrency": strconv.Itoa(m.EmbedConcurrency),
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := captureLegacyEmbedProvenanceIfPresent(context.Background(), tx); err != nil {
		return err
	}
	if !m.CriticSet {
		delete(values, "critic_provider")
		if _, err := tx.Exec(`DELETE FROM settings WHERE name='critic_provider'`); err != nil {
			return err
		}
	}
	for _, credential := range vault {
		name := modelRow(vaultPrefix, credential.Provider+"\x00"+credential.Origin)
		if credential.Key == "" {
			if _, err := tx.Exec("DELETE FROM settings WHERE name=?", name); err != nil {
				return err
			}
			continue
		}
		sealed, err := sealModelRecord(box, credential)
		if err != nil {
			return err
		}
		values[name] = sealed
	}
	if err := writeSettings(tx, values); err != nil {
		return err
	}
	return tx.Commit()
}

// SetDecisionConnection saves the same role rows read by DecisionSettings
// together with the preset's connection options.
func (d *DB) SetDecisionConnection(box *secret.Box, s DecisionSettings, o provider.Options, reasoning string) error {
	if err := o.Check(); err != nil {
		return err
	}
	key := ""
	if k := strings.TrimSpace(s.Key); k != "" {
		var err error
		if key, err = box.Seal(k); err != nil {
			return err
		}
	}
	options, err := json.Marshal(o)
	if err != nil {
		return err
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeSettings(tx, map[string]string{
		"decision_provider": s.Provider, "decision_model": strings.TrimSpace(s.Model),
		"decision_url": strings.TrimSpace(s.URL), "decision_key": key,
		"decision_options": string(options), "decision_reasoning": reasoning,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// DecisionOptions reads options only for the corresponding saved connection.
func (d *DB) DecisionOptions(id, model string) (provider.Options, string, error) {
	var options provider.Options
	var raw, reasoning string
	err := d.sql.QueryRow(`SELECT o.value, COALESCE(r.value,'')
		FROM settings p JOIN settings m ON m.name='decision_model'
		JOIN settings o ON o.name='decision_options'
		LEFT JOIN settings r ON r.name='decision_reasoning'
		WHERE p.name='decision_provider' AND p.value=? AND m.value=?`, id, model).Scan(&raw, &reasoning)
	if errors.Is(err, sql.ErrNoRows) {
		return options, "", nil
	}
	if err != nil {
		return options, "", err
	}
	if err := json.Unmarshal([]byte(raw), &options); err != nil {
		return provider.Options{}, "", err
	}
	return options, reasoning, nil
}

const presetPrefix = "model.preset."
const vaultPrefix = "model.vault."

const (
	PresetKindChat      = "chat"
	PresetKindDecision  = "decision"
	PresetKindEmbedding = "embedding"
)

// ModelPreset is the encrypted record; HTTP handlers return a key-free view.
type ModelPreset struct {
	ID, Name, Provider, Model, URL, Origin, Reasoning, Key string
	Kind                                                   string
	Options                                                provider.Options
	Concurrency                                            int `json:"concurrency,omitempty"` // requests in flight (0 = automatic)
}

type VaultCredential struct {
	Provider, Origin, Key string
}

func modelRow(prefix, id string) string {
	hash := sha256.Sum256([]byte(id))
	return prefix + base64.RawURLEncoding.EncodeToString(hash[:])
}

func sealModelRecord(box *secret.Box, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return box.Seal(string(b))
}

func openModelRecord(box *secret.Box, sealed string, out any) error {
	s, err := box.Open(sealed)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(s), out)
}

var ErrModelPresetNotFound = errors.New("preset_not_found")

func (d *DB) ModelPreset(box *secret.Box, id string) (ModelPreset, error) {
	var result ModelPreset
	var sealed string
	err := d.sql.QueryRow("SELECT value FROM settings WHERE name=?", modelRow(presetPrefix, id)).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return result, ErrModelPresetNotFound
	}
	if err != nil {
		return result, err
	}
	if err := openModelRecord(box, sealed, &result); err != nil {
		return result, err
	}
	if result.ID != id {
		return result, errors.New("preset identity mismatch")
	}
	return result, nil
}

func (d *DB) SetModelPreset(box *secret.Box, p ModelPreset) error {
	sealed, err := sealModelRecord(box, p)
	if err != nil {
		return err
	}
	_, err = d.sql.Exec("INSERT INTO settings (name,value) VALUES (?,?) ON DUPLICATE KEY UPDATE value=VALUES(value)", modelRow(presetPrefix, p.ID), sealed)
	return err
}

func (d *DB) DeleteModelPreset(id string) error {
	res, err := d.sql.Exec("DELETE FROM settings WHERE name=?", modelRow(presetPrefix, id))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrModelPresetNotFound
	}
	return err
}

func (d *DB) VaultKey(box *secret.Box, provider, origin string) (string, error) {
	var sealed string
	err := d.sql.QueryRow("SELECT value FROM settings WHERE name=?", modelRow(vaultPrefix, provider+"\x00"+origin)).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var result VaultCredential
	if err := openModelRecord(box, sealed, &result); err != nil {
		return "", err
	}
	if result.Provider != provider || result.Origin != origin {
		return "", errors.New("vault identity mismatch")
	}
	return result.Key, nil
}

type VaultPresence struct {
	Provider string `json:"provider"`
	Origin   string `json:"origin"`
	HasKey   bool   `json:"has_key"`
}

func (d *DB) ModelCatalog(box *secret.Box) ([]ModelPreset, []VaultPresence, error) {
	rows, err := d.sql.Query("SELECT name,value FROM settings WHERE name LIKE ? OR name LIKE ? ORDER BY name", presetPrefix+"%", vaultPrefix+"%")
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	presets := []ModelPreset{}
	vault := []VaultPresence{}
	for rows.Next() {
		var name, sealed string
		if err := rows.Scan(&name, &sealed); err != nil {
			return nil, nil, err
		}
		if strings.HasPrefix(name, presetPrefix) {
			var p ModelPreset
			if err := openModelRecord(box, sealed, &p); err != nil {
				return nil, nil, err
			}
			if name != modelRow(presetPrefix, p.ID) {
				return nil, nil, errors.New("preset identity mismatch")
			}
			presets = append(presets, p)
		} else {
			var c VaultCredential
			if err := openModelRecord(box, sealed, &c); err != nil {
				return nil, nil, err
			}
			if name != modelRow(vaultPrefix, c.Provider+"\x00"+c.Origin) {
				return nil, nil, errors.New("vault identity mismatch")
			}
			vault = append(vault, VaultPresence{Provider: c.Provider, Origin: c.Origin, HasKey: c.Key != ""})
		}
	}
	return presets, vault, rows.Err()
}
