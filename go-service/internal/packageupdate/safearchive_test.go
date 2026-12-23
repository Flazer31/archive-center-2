package packageupdate

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSafeZIPSharedExtraction(t *testing.T) {
	old := archiveLimits
	t.Cleanup(func() { archiveLimits = old })
	archiveLimits = extractionLimits{Files: 2, Bytes: 8}
	archive := filepath.Join(t.TempDir(), "maria.zip")
	build := func(name, body string) {
		t.Helper()
		f, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		for _, entry := range [][2]string{{"maria/bin/server", "abcd"}, {name, body}} {
			w, err := z.Create(entry[0])
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(entry[1])); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(z.Close(), f.Close()); err != nil {
			t.Fatal(err)
		}
	}
	build("maria/bin/init", "efgh")
	dest := t.TempDir()
	if err := ExtractSafeZIP(archive, dest, true); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dest, "bin/server"), "abcd")
	assertFile(t, filepath.Join(dest, "bin/init"), "efgh")
	build("maria/bin/init", "extra")
	if err := ExtractSafeZIP(archive, t.TempDir(), true); err == nil {
		t.Fatal("accepted 9 bytes above ceiling")
	}
	build("maria/../escape", "x")
	if err := ExtractSafeZIP(archive, t.TempDir(), true); err == nil {
		t.Fatal("accepted traversal before stripping prefix")
	}
	build("maria/bin/init", "efgh")
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	// A central-directory entry claims fewer output bytes than actually exist.
	for i := 0; i+46 < len(raw); i++ {
		if binary.LittleEndian.Uint32(raw[i:i+4]) == 0x02014b50 {
			binary.LittleEndian.PutUint32(raw[i+24:i+28], 3)
			break
		}
	}
	if err := os.WriteFile(archive, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	if _, err := extractVerifiedArchive(archive, staging); err == nil {
		t.Fatal("accepted incorrect actual size")
	}
	if entries, err := os.ReadDir(staging); err != nil || len(entries) != 0 {
		t.Fatalf("partial extraction leaked: %v %v", entries, err)
	}
}

func TestArtifactOwnersAndExplicitCleanup(t *testing.T) {
	root := newFixture(t, map[string]string{"bin/app.exe": "old"}, map[string]string{"bin/app.exe": "new"}, nil)
	orphan := filepath.Join(root, ".updates", "backups", "orphan", "data")
	mustWrite(t, orphan, "123456")
	artifacts, err := InspectArtifacts(root)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]Artifact{}
	for _, a := range artifacts {
		found[a.Path] = a
	}
	pending := found[".updates/staged-2.zip"]
	if !pending.Active || pending.Owner != "pending:2" || pending.Bytes == 0 {
		t.Fatalf("pending=%+v", pending)
	}
	a := found[".updates/backups/orphan"]
	if a.Active || a.Bytes != 6 {
		t.Fatalf("orphan=%+v", a)
	}
	if err := CleanupArtifact(root, pending.Path); err == nil {
		t.Fatal("deleted pending archive")
	}
	if err := CleanupArtifact(root, a.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan remains: %v", err)
	}
	if _, err := ApplyPending(root); err != nil {
		t.Fatal(err)
	}
	artifacts, err = InspectArtifacts(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, artifact := range artifacts {
		if artifact.Active {
			if err := CleanupArtifact(root, artifact.Path); err == nil {
				t.Fatalf("deleted active artifact %+v", artifact)
			}
		}
	}
}
