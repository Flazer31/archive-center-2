package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/packageupdate"
)

// backendFlagSet mirrors the backend flags runBackend defines (names and
// defaults); TestCLIModelFlagNamesMatchBackend keeps the names in step.
func backendFlagSet() (*flag.FlagSet, map[string]*string) {
	fs := flag.NewFlagSet("ac2", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	v := map[string]*string{}
	v["gen-model"] = fs.String("gen-model", "", "")
	v["gen-ollama"] = fs.String("gen-ollama", "http://127.0.0.1:11434", "")
	v["gen-think"] = fs.String("gen-think", "low", "")
	retries := fs.Int("gen-retries", 3, "")
	v["embed-model"] = fs.String("embed-model", "voyage-context-4", "")
	fs.Bool("managed", false, "")
	fs.Bool("update-managed", false, "")
	fs.Int("port", 0, "")
	for _, name := range []string{"data", "listen", "update-repo", "update-api", "tls-cert", "tls-key"} {
		fs.String(name, "", "")
	}
	_ = retries
	return fs, v
}

func visited(fs *flag.FlagSet) map[string]string {
	out := map[string]string{}
	fs.Visit(func(f *flag.Flag) { out[f.Name] = f.Value.String() })
	return out
}

// M-134: model flags given to the launcher reach the backend it starts,
// explicit empty values included; flags not given are not invented.
func TestCLIModelFlagsForwardedToManagedChild(t *testing.T) {
	launcher, _ := backendFlagSet()
	if err := launcher.Parse([]string{"-managed", "-gen-model=", "-embed-model=", "-gen-think", "high", "-gen-retries", "0", "-port", "28080"}); err != nil {
		t.Fatal(err)
	}
	got := explicitModelArgs(launcher)
	want := []string{"-embed-model=", "-gen-model=", "-gen-retries=0", "-gen-think=high"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("forwarded model args: got %q want %q", got, want)
	}
	childArgs := managedChildArgs("D", installConfig{BackendPort: 28080}, "all", "", "", "", "", true, got)
	child, values := backendFlagSet()
	if err := child.Parse(childArgs); err != nil {
		t.Fatal(err)
	}
	if len(child.Args()) != 0 {
		t.Fatalf("child arguments left unparsed: %q", child.Args())
	}
	seen := visited(child)
	for name, value := range map[string]string{"gen-model": "", "embed-model": "", "gen-think": "high", "gen-retries": "0", "data": "D", "port": "28080", "update-managed": "true"} {
		if v, ok := seen[name]; !ok || v != value {
			t.Fatalf("child -%s: got %q (set=%v), want explicit %q", name, v, ok, value)
		}
	}
	if _, ok := seen["gen-ollama"]; ok || *values["gen-ollama"] != "http://127.0.0.1:11434" {
		t.Fatal("unset -gen-ollama was forwarded or changed")
	}
	if *values["embed-model"] != "" {
		t.Fatal("explicit empty -embed-model fell back to the default model")
	}

	// nothing given: the child gets no model flag and keeps its own defaults
	plain, _ := backendFlagSet()
	if err := plain.Parse([]string{"-managed"}); err != nil {
		t.Fatal(err)
	}
	if args := explicitModelArgs(plain); len(args) != 0 {
		t.Fatalf("model args invented: %q", args)
	}
	for _, arg := range managedChildArgs("D", installConfig{BackendPort: 1}, "all", "", "", "", "", false, explicitModelArgs(plain)) {
		for _, name := range managedModelFlags {
			if strings.HasPrefix(arg, "-"+name) {
				t.Fatalf("unexpected model flag %q", arg)
			}
		}
	}

	// a value that starts with "-" stays a value
	dashed, _ := backendFlagSet()
	if err := dashed.Parse([]string{"-gen-model", "-odd-model"}); err != nil {
		t.Fatal(err)
	}
	again, v := backendFlagSet()
	if err := again.Parse(explicitModelArgs(dashed)); err != nil || *v["gen-model"] != "-odd-model" {
		t.Fatalf("dash value not preserved: %q %v", *v["gen-model"], err)
	}
}

func TestCLIModelFlagNamesMatchBackend(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range managedModelFlags {
		if !bytes.Contains(src, []byte(`("`+name+`",`)) {
			t.Fatalf("backend flag %q not defined in main.go", name)
		}
	}
}

// M-134: both layouts resolve to one install root, so launcher.lock and
// backend.lock never split between root/bin and root/versions/<ver>/bin.
func TestManagedInstallRootSharedAcrossLayouts(t *testing.T) {
	root := t.TempDir()
	name := "ac2"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	flat := filepath.Join(root, "bin", name)
	versioned := filepath.Join(root, "versions", "1.2.0", "bin", name)
	for _, p := range []string{flat, versioned} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("synthetic"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "current"), []byte("versions/1.2.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := packageupdate.ResolveInstallRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := installRootOf(flat); got != want {
		t.Fatalf("root/bin: %q want %q", got, want)
	}
	if got := installRootOf(versioned); got != want {
		t.Fatalf("root/versions/<ver>/bin: %q want %q", got, want)
	}
	// a development build outside bin keeps the earlier parent-of-parent root
	dev := filepath.Join(root, "dev", "build", name)
	if got := installRootOf(dev); got != filepath.Join(root, "dev") {
		t.Fatalf("development layout changed: %q", got)
	}
}

// M-132: mariadb-install-db is required only to initialize a new DB folder.
func TestManagedInitToolOnlyForFreshDB(t *testing.T) {
	look := func(have ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			for _, h := range have {
				if h == name {
					return "/usr/sbin/" + name, nil
				}
			}
			return "", fmt.Errorf("%s: not found", name)
		}
	}
	if d, i, err := posixMariaDBTools(look("mariadbd"), false); err != nil || d == "" || i != "" {
		t.Fatalf("existing DB with server only: %q %q %v", d, i, err)
	}
	if _, _, err := posixMariaDBTools(look("mariadbd"), true); err == nil || !strings.Contains(err.Error(), "mariadb-install-db") {
		t.Fatalf("fresh DB without install-db accepted: %v", err)
	}
	if d, i, err := posixMariaDBTools(look("mariadbd", "mariadb-install-db"), true); err != nil || d == "" || i == "" {
		t.Fatalf("fresh DB with both tools: %q %q %v", d, i, err)
	}
	if _, _, err := posixMariaDBTools(look("mariadb-install-db"), false); err == nil {
		t.Fatal("missing server accepted")
	}

	fresh := filepath.Join(t.TempDir(), "mariadb")
	if need, err := mariaDBNeedsInit(fresh); err != nil || !need {
		t.Fatalf("fresh folder: need=%v %v", need, err)
	}
	// no tool for a fresh folder: an error before staging or the folder is made
	if err := initializeMariaDB(context.Background(), fresh, "", installConfig{}); err == nil || !strings.Contains(err.Error(), "mariadb-install-db") {
		t.Fatalf("fresh init without tool: %v", err)
	}
	for _, p := range []string{fresh, fresh + ".init"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s created without an init tool: %v", p, err)
		}
	}
	existing := filepath.Join(t.TempDir(), "mariadb")
	if err := os.MkdirAll(filepath.Join(existing, "mysql"), 0o700); err != nil {
		t.Fatal(err)
	}
	if need, err := mariaDBNeedsInit(existing); err != nil || need {
		t.Fatalf("initialized folder: need=%v %v", need, err)
	}
	if err := initializeMariaDB(context.Background(), existing, "", installConfig{}); err != nil {
		t.Fatalf("initialized DB required the init tool: %v", err)
	}
}

type zipEntry struct {
	name string
	body string
	mode os.FileMode
	// raw: written as-is with this declared uncompressed size (stored)
	declared uint64
}

func buildZip(t *testing.T, entries []zipEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, e := range entries {
		if e.declared != 0 {
			h := &zip.FileHeader{Name: e.name, Method: zip.Store, CRC32: crc32.ChecksumIEEE([]byte(e.body)),
				CompressedSize64: uint64(len(e.body)), UncompressedSize64: e.declared}
			w, err := z.CreateRaw(h)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			h.SetMode(e.mode)
		}
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func extractZipBytes(t *testing.T, data []byte) (string, error) {
	t.Helper()
	dir := t.TempDir()
	name := filepath.Join(dir, "maria.zip")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "stage")
	return dest, extractMariaZip(name, dest)
}

func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = ""
		} else {
			b, _ := os.ReadFile(p)
			out[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return out
}

// C-ZIP: the MariaDB archive is unpacked under the shared safe-ZIP policy.
func TestZipMariaSafeExtraction(t *testing.T) {
	const gib4 = uint64(4) << 30
	t.Run("official_layout", func(t *testing.T) {
		dest, err := extractZipBytes(t, buildZip(t, []zipEntry{
			{name: "README.top", body: "top-level file is not part of the runtime"},
			{name: "mariadb-13.0.2-winx64/bin/mariadbd.exe", body: "server"},
			{name: "mariadb-13.0.2-winx64/bin/mariadb-install-db.exe", body: "bootstrap"},
		}))
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"bin/": "", "bin/mariadbd.exe": "server", "bin/mariadb-install-db.exe": "bootstrap"}
		if got := treeOf(t, dest); !reflect.DeepEqual(got, want) {
			t.Fatalf("extracted tree %v", got)
		}
	})
	for name, entries := range map[string][]zipEntry{
		"traversal":  {{name: "release/../../outside", body: "x"}},
		"absolute":   {{name: "/abs/outside", body: "x"}},
		"drive":      {{name: "C:/outside", body: "x"}},
		"symlink":    {{name: "release/bin/link", body: "/etc/passwd", mode: os.ModeSymlink | 0o777}},
		"duplicate":  {{name: "release/bin/a", body: "1"}, {name: "release/bin/A", body: "2"}},
		"over_total": {{name: "release/huge", body: "x", declared: gib4 + 1}},
		// declared smaller than the data written: exact written-byte check
		"size_lie": {{name: "release/lie", body: "0123456789", declared: 3}},
	} {
		t.Run(name, func(t *testing.T) {
			dest, err := extractZipBytes(t, buildZip(t, entries))
			if err == nil {
				t.Fatal("unsafe archive accepted")
			}
			parent := filepath.Dir(dest)
			for _, outside := range []string{"outside", "abs", filepath.Join("..", "outside")} {
				if _, statErr := os.Stat(filepath.Join(parent, outside)); !os.IsNotExist(statErr) {
					t.Fatalf("wrote outside the staging folder: %s", outside)
				}
			}
		})
	}
	t.Run("cumulative_boundary", func(t *testing.T) {
		// 10 real bytes, then an entry declaring exactly the rest of 4 GiB:
		// not rejected by the limit (it fails later only because its data is short)
		_, err := extractZipBytes(t, buildZip(t, []zipEntry{
			{name: "release/a", body: "0123456789"},
			{name: "release/b", body: "x", declared: gib4 - 10},
		}))
		if err == nil || strings.Contains(err.Error(), "exceeds limit") {
			t.Fatalf("exact cumulative limit treated as overflow: %v", err)
		}
		// one byte more overflows the cumulative 4 GiB limit
		_, err = extractZipBytes(t, buildZip(t, []zipEntry{
			{name: "release/a", body: "0123456789"},
			{name: "release/b", body: "x", declared: gib4 - 9},
		}))
		if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
			t.Fatalf("cumulative overflow not rejected by the limit: %v", err)
		}
	})
	t.Run("entry_count", func(t *testing.T) {
		entries := make([]zipEntry, 0, 20001)
		for i := 0; i < 20001; i++ {
			entries = append(entries, zipEntry{name: fmt.Sprintf("release/d%05d/", i)})
		}
		dest, err := extractZipBytes(t, buildZip(t, entries))
		if err == nil || !strings.Contains(err.Error(), "too many entries") {
			t.Fatalf("20,001 entries accepted: %v", err)
		}
		if got := treeOf(t, dest); len(got) != 0 {
			t.Fatalf("entries written before the count check: %d", len(got))
		}
	})
}

// mariaDownload serves archive bytes for the official URL and counts requests.
func mariaDownload(t *testing.T, archive []byte) *int {
	t.Helper()
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	n := 0
	http.DefaultTransport = installDownloadTransport(func(r *http.Request) (*http.Response, error) {
		n++
		if r.URL.String() != mariaWindowsURL {
			return nil, errors.New("unexpected request " + r.URL.String())
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archive)), ContentLength: int64(len(archive))}, nil
	})
	return &n
}

func digestOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func onlyEntry(t *testing.T, dir, want string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want == "" && len(names) == 0 {
		return
	}
	if len(names) != 1 || names[0] != want {
		t.Fatalf("runtime folder holds %v, want only %q", names, want)
	}
}

// M-132 (Windows runtime) and C-ZIP partial failure: a daemon-only shared
// cache serves an initialized DB but is not accepted for a fresh one.
func TestManagedWindowsRuntimeDaemonOnlyCache(t *testing.T) {
	complete := buildZip(t, []zipEntry{
		{name: "mariadb-13/bin/mariadbd.exe", body: "new server"},
		{name: "mariadb-13/bin/mariadb-install-db.exe", body: "new bootstrap"},
	})
	daemonOnly := func(t *testing.T) (string, string) {
		runtimeDir := filepath.Join(t.TempDir(), "runtime", "mariadb")
		dest := filepath.Join(runtimeDir, "13.0.2")
		if err := os.MkdirAll(filepath.Join(dest, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, "bin", "mariadbd.exe"), []byte("old server"), 0o600); err != nil {
			t.Fatal(err)
		}
		return runtimeDir, dest
	}
	t.Run("existing_db_reuses", func(t *testing.T) {
		_, dest := daemonOnly(t)
		n := mariaDownload(t, complete)
		if got, err := prepareWindowsMariaDB(context.Background(), dest, mariaWindowsURL, digestOf(complete), false); err != nil || got != dest || *n != 0 {
			t.Fatalf("daemon-only cache not reused for an initialized DB: %q %v downloads=%d", got, err, *n)
		}
	})
	t.Run("fresh_db_replaces", func(t *testing.T) {
		runtimeDir, dest := daemonOnly(t)
		n := mariaDownload(t, complete)
		got, err := prepareWindowsMariaDB(context.Background(), dest, mariaWindowsURL, digestOf(complete), true)
		if err != nil || got != dest || *n != 1 {
			t.Fatalf("fresh DB with daemon-only cache: %q %v downloads=%d", got, err, *n)
		}
		if !windowsMariaReady(dest, true) {
			t.Fatal("shared runtime still lacks the init tool")
		}
		if b, _ := os.ReadFile(filepath.Join(dest, "bin", "mariadbd.exe")); string(b) != "new server" {
			t.Fatalf("incomplete runtime merged instead of replaced: %q", b)
		}
		onlyEntry(t, runtimeDir, filepath.Base(dest))
	})
	t.Run("fresh_db_archive_without_tool", func(t *testing.T) {
		runtimeDir, dest := daemonOnly(t)
		serverOnly := buildZip(t, []zipEntry{{name: "mariadb-13/bin/mariadbd.exe", body: "new server"}})
		mariaDownload(t, serverOnly)
		if _, err := prepareWindowsMariaDB(context.Background(), dest, mariaWindowsURL, digestOf(serverOnly), true); err == nil {
			t.Fatal("archive without install-db accepted for a fresh DB")
		}
		if b, _ := os.ReadFile(filepath.Join(dest, "bin", "mariadbd.exe")); string(b) != "old server" {
			t.Fatal("existing runtime changed by a rejected download")
		}
		onlyEntry(t, runtimeDir, filepath.Base(dest))
	})
	t.Run("partial_extract_failure_discarded", func(t *testing.T) {
		runtimeDir := filepath.Join(t.TempDir(), "runtime", "mariadb")
		dest := filepath.Join(runtimeDir, "13.0.2")
		bad := buildZip(t, []zipEntry{
			{name: "mariadb-13/bin/mariadbd.exe", body: "server"},
			{name: "mariadb-13/../../escape", body: "x"},
		})
		mariaDownload(t, bad)
		if _, err := prepareWindowsMariaDB(context.Background(), dest, mariaWindowsURL, digestOf(bad), true); err == nil {
			t.Fatal("unsafe archive installed")
		}
		onlyEntry(t, runtimeDir, "")
		if _, err := os.Stat(filepath.Join(filepath.Dir(runtimeDir), "escape")); !os.IsNotExist(err) {
			t.Fatal("entry escaped the runtime folder")
		}
	})
}
