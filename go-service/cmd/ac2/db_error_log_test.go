package main

import (
	"errors"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/store"
)

// A DSN missing '@' fails to parse, and the driver error quotes the
// "user:password" piece, which the full DSN does not match: the log line
// must carry no driver error at all.
func TestDatabaseOpenErrorLineMalformedDSNHidesPassword(t *testing.T) {
	const dsn = "alice:example123/ac2"
	_, err := store.Open(dsn)
	if err == nil {
		t.Fatal("malformed DSN opened")
	}
	if !strings.Contains(err.Error(), "example123") {
		t.Fatalf("fixture: driver error no longer quotes the password: %v", err)
	}
	line := databaseOpenErrorLine(dsn, err)
	if strings.Contains(line, "example123") || strings.Contains(line, "alice:example123") {
		t.Fatalf("password leaked: %q", line)
	}
	if !strings.HasPrefix(line, "DB 열기 실패 원인: ") {
		t.Fatalf("line: %q", line)
	}
}

// A parsable DSN keeps the cause, with the password hidden.
func TestDatabaseOpenErrorLineValidDSNKeepsCause(t *testing.T) {
	const dsn = "alice:example123@tcp(127.0.0.1:1)/ac2"
	err := errors.New("dial alice:example123@tcp(127.0.0.1:1): password example123: connection refused")
	line := databaseOpenErrorLine(dsn, err)
	if strings.Contains(line, "example123") {
		t.Fatalf("password leaked: %q", line)
	}
	if !strings.Contains(line, "connection refused") {
		t.Fatalf("cause lost: %q", line)
	}
}
