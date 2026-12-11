// Package tlsroots configures TLS root CA discovery for Termux/Android and
// registers Go's embedded Mozilla fallback root bundle so modern HTTPS APIs
// (such as SubQ) do not fail with x509 unknown authority errors when a device's
// system CA store is outdated or SSL_CERT_FILE is unset.
package tlsroots

import (
	"os"
	"path/filepath"
	"strings"

	_ "golang.org/x/crypto/x509roots/fallback"
)

const defaultTermuxCertFile = "/data/data/com.termux/files/usr/etc/tls/cert.pem"

// ConfigureTermuxCertFile sets SSL_CERT_FILE to Termux's ca-certificates bundle
// when neither SSL_CERT_FILE nor SSL_CERT_DIR is already configured and the
// Termux bundle exists and is readable. Call before outbound HTTPS requests.
func ConfigureTermuxCertFile() (string, bool) {
	return configureTermuxCertFile(os.Getenv, os.Setenv, []string{defaultTermuxCertFile})
}

func configureTermuxCertFile(
	getenv func(string) string,
	setenv func(string, string) error,
	fallbackCandidates []string,
) (string, bool) {
	if strings.TrimSpace(getenv("SSL_CERT_FILE")) != "" || strings.TrimSpace(getenv("SSL_CERT_DIR")) != "" {
		return "", false
	}
	var candidates []string
	if prefix := strings.TrimSpace(getenv("PREFIX")); filepath.IsAbs(prefix) {
		candidates = append(candidates, filepath.Join(prefix, "etc", "tls", "cert.pem"))
	}
	for _, c := range fallbackCandidates {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		dup := false
		for _, existing := range candidates {
			if existing == c {
				dup = true
				break
			}
		}
		if !dup {
			candidates = append(candidates, c)
		}
	}
	for _, path := range candidates {
		if !isReadableNonEmptyFile(path) {
			continue
		}
		if err := setenv("SSL_CERT_FILE", path); err != nil {
			return "", false
		}
		return path, true
	}
	return "", false
}

func isReadableNonEmptyFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}
