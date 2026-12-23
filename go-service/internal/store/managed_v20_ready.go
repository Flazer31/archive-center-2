package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"archivecenter2/goservice/internal/osfile"
)

const ManagedV20ReadyFile = "schema-v20.ready"
const ManagedV20DBIDFile = "ac2-v20-id"
const ManagedFreshOwnerFile = "ac2-fresh-owner"
const FreshDBOwnerEnv = "AC2_FRESH_DB_OWNER"

type managedV20Marker struct {
	SchemaVersion int    `json:"schema_version"`
	DBID          string `json:"db_id"`
}

func writeFileDurable(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ac2-marker-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := osfile.Rename(f.Name(), path); err != nil {
		return err
	}
	return SyncDatabaseDirectory(filepath.Dir(path))
}

func readRegularFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	return os.ReadFile(path)
}

func readManagedV20Marker(dataDir string) (managedV20Marker, bool) {
	var marker managedV20Marker
	raw, err := readRegularFile(filepath.Join(dataDir, ManagedV20ReadyFile))
	if err != nil || json.Unmarshal(raw, &marker) != nil || marker.SchemaVersion != SchemaVersionV20 || len(marker.DBID) != 64 {
		return marker, false
	}
	_, err = hex.DecodeString(marker.DBID)
	return marker, err == nil
}

func managedV20IdentityMatches(dbDir, dbID string) bool {
	raw, err := readRegularFile(filepath.Join(dbDir, ManagedV20DBIDFile))
	return err == nil && strings.TrimSpace(string(raw)) == dbID
}

// WriteManagedFreshOwner records the update transaction in a newly initialized datadir.
func WriteManagedFreshOwner(dbDir, owner string) error {
	return writeFileDurable(filepath.Join(dbDir, ManagedFreshOwnerFile), []byte(owner))
}

func HasManagedFreshOwner(dbDir, owner string) (bool, error) {
	if owner == "" {
		return false, nil
	}
	path := filepath.Join(dbDir, ManagedFreshOwnerFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return string(raw) == owner, nil
}

// WriteManagedV20Ready records a successful v20 open of the managed database.
// Callers must have completed the schema migration before calling it.
func WriteManagedV20Ready(dataDir string) error {
	dbDir := filepath.Join(dataDir, "mariadb")
	info, err := os.Lstat(dbDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed MariaDB path is not a real directory")
	}
	info, err = os.Lstat(filepath.Join(dbDir, "ac2"))
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed MariaDB schema path is not a real directory")
	}
	if marker, valid := readManagedV20Marker(dataDir); valid && managedV20IdentityMatches(dbDir, marker.DBID) {
		return nil
	}
	var id [32]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	dbID := hex.EncodeToString(id[:])
	if err := writeFileDurable(filepath.Join(dbDir, ManagedV20DBIDFile), []byte(dbID)); err != nil {
		return err
	}
	raw, err := json.Marshal(managedV20Marker{SchemaVersion: SchemaVersionV20, DBID: dbID})
	if err != nil {
		return err
	}
	return writeFileDurable(filepath.Join(dataDir, ManagedV20ReadyFile), raw)
}

// IsManagedV20ReadyOffline checks the completion marker against the table
// files left by the completed conversion without opening MariaDB.
func IsManagedV20ReadyOffline(dataDir string) bool {
	marker, valid := readManagedV20Marker(dataDir)
	if !valid {
		return false
	}
	dbDir := filepath.Join(dataDir, "mariadb")
	if info, err := os.Lstat(dbDir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	dir := filepath.Join(dbDir, "ac2")
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !managedV20IdentityMatches(dbDir, marker.DBID) {
		return false
	}
	for _, name := range []string{"ac2_schema_meta.ibd", "gen_job_payloads.ibd", "delivery_trace_details.ibd"} {
		if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	_, err := os.Lstat(filepath.Join(dir, "effects.ibd"))
	return errors.Is(err, os.ErrNotExist)
}
