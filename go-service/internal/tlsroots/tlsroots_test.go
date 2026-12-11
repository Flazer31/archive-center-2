package tlsroots

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigureTermuxCertFileFromPrefix(t *testing.T) {
	prefix := t.TempDir()
	certPath := filepath.Join(prefix, "etc", "tls", "cert.pem")
	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, []byte("-----BEGIN CERTIFICATE-----\nTEST\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{"PREFIX": prefix}
	got, ok := configureTermuxCertFile(
		func(k string) string { return env[k] },
		func(k, v string) error { env[k] = v; return nil },
		nil,
	)
	if !ok {
		t.Fatalf("expected Termux cert file to be configured")
	}
	if got != certPath || env["SSL_CERT_FILE"] != certPath {
		t.Fatalf("got (%q, env=%q), want %q", got, env["SSL_CERT_FILE"], certPath)
	}
}

func TestConfigureTermuxCertFilePreservesExplicitEnv(t *testing.T) {
	prefix := t.TempDir()
	certPath := filepath.Join(prefix, "etc", "tls", "cert.pem")
	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, []byte("cert"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
		env := map[string]string{"PREFIX": prefix, key: "/custom/path"}
		got, ok := configureTermuxCertFile(
			func(k string) string { return env[k] },
			func(k, v string) error { env[k] = v; return nil },
			nil,
		)
		if ok || got != "" {
			t.Fatalf("with %s set, expected no-op, got (%q, %v)", key, got, ok)
		}
		if env[key] != "/custom/path" {
			t.Fatalf("%s was unexpectedly modified to %q", key, env[key])
		}
	}
}

func TestConfigureTermuxCertFileIgnoresRelativePrefix(t *testing.T) {
	t.Chdir(t.TempDir())
	prefix := "relative-prefix"
	certPath := filepath.Join(prefix, "etc", "tls", "cert.pem")
	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, []byte("cert"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"PREFIX": prefix}
	got, ok := configureTermuxCertFile(
		func(k string) string { return env[k] },
		func(k, v string) error { env[k] = v; return nil },
		nil,
	)
	if ok || got != "" || env["SSL_CERT_FILE"] != "" {
		t.Fatalf("relative PREFIX was used: (%q, %v), env=%q", got, ok, env["SSL_CERT_FILE"])
	}
}

func TestConfigureTermuxCertFileSkipsEmptyAndMissing(t *testing.T) {
	prefix := t.TempDir()
	emptyPath := filepath.Join(prefix, "etc", "tls", "cert.pem")
	if err := os.MkdirAll(filepath.Dir(emptyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{"PREFIX": prefix}
	if got, ok := configureTermuxCertFile(
		func(k string) string { return env[k] },
		func(k, v string) error { env[k] = v; return nil },
		[]string{filepath.Join(prefix, "nonexistent.pem")},
	); ok || got != "" {
		t.Fatalf("expected empty/missing cert files to be skipped, got (%q, %v)", got, ok)
	}
}
