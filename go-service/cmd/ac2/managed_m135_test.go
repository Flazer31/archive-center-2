package main

import (
	"strings"
	"testing"
)

func TestM135HelperOutputKeepsABoundedEndWithoutACutSecret(t *testing.T) {
	c := installConfig{RootPassword: strings.Repeat("Qz7k", 16), AppPassword: "synthetic-app"}
	short := &helperOutput{}
	if _, err := short.Write([]byte("only line")); err != nil || short.String() != "only line" {
		t.Fatalf("short output changed: %q %v", short.String(), err)
	}
	// every line holds the password, so any cut falls into one or beside it
	for step := 1000; step < 1100; step += 7 {
		out := &helperOutput{}
		text := strings.Repeat("ALTER USER "+c.RootPassword+"\n", 5000) + "the last error\n"
		for len(text) > 0 {
			n := min(step, len(text))
			if _, err := out.Write([]byte(text[:n])); err != nil {
				t.Fatal(err)
			}
			text = text[n:]
			if len(out.kept) > 2*helperOutputLimit {
				t.Fatalf("%d bytes are kept", len(out.kept))
			}
		}
		if got := scrubInstallLog(out.String(), c); strings.Contains(got, "Qz7") || !strings.HasSuffix(got, "the last error\n") {
			t.Fatalf("step %d: secret left or end lost", step)
		}
	}
	giant := &helperOutput{}
	if _, err := giant.Write([]byte(strings.Repeat("Qz7k", helperOutputLimit))); err != nil || giant.String() != "" {
		t.Fatalf("a cut unterminated line is shown: %d bytes", len(giant.String()))
	}
}
