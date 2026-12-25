package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestReadTailGivesTheEndOfALineLongerThanTheLimit(t *testing.T) {
	name := filepath.Join(t.TempDir(), "some.log")
	line := strings.Repeat("plain words ", 1000)
	for _, content := range []string{line, "first line\n" + line, line + "\n"} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, limit := range []int{100, 101, 5000} {
			data, truncated, err := ReadTail(name, int64(limit))
			if err != nil || !truncated || string(data) != content[len(content)-limit:] {
				t.Fatalf("limit %d: %d bytes truncated=%v err=%v", limit, len(data), truncated, err)
			}
		}
	}
	// longer than what is looked at before the cut
	content := strings.Repeat("plain words ", TailBytes/10)
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, truncated, err := ReadTail(name, TailBytes); err != nil || !truncated || len(data) != TailBytes || !strings.HasSuffix(content, string(data)) {
		t.Fatalf("%d bytes truncated=%v err=%v", len(data), truncated, err)
	}
	// a character is not cut
	content = strings.Repeat("가나 ", 500)
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for limit := 100; limit < 107; limit++ {
		data, _, err := ReadTail(name, int64(limit))
		if err != nil || len(data) == 0 || len(data) > limit || !utf8.Valid(data) || !strings.HasSuffix(content, string(data)) {
			t.Fatalf("limit %d: %q %v", limit, data, err)
		}
	}
}

func TestReadTailInsideALineNeverStartsInsideACredential(t *testing.T) {
	name := filepath.Join(t.TempDir(), "some.log")
	spaced, solid := strings.TrimSpace(strings.Repeat(m135Mark+" ", 5)), strings.Repeat(m135Mark, 6)
	filler := strings.Repeat("word ", 200)
	for kind, secret := range map[string]string{
		"quoted": `password="` + spaced + `"`, "key": "api_key=" + solid,
		"bearer": "Authorization: Bearer " + solid, "spaced dsn": "user:" + spaced + "@tcp(localhost:1)/db",
		"dsn": "user:" + solid + "@unix(/tmp/s)/db", "word": "sk-" + solid,
		"sql": "IDENTIFIED BY '" + spaced + "'", "url": "https://user:" + solid + "@example.test/x",
		"known": "ALTER USER " + solid,
	} {
		content := filler + secret + " " + filler
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		for start := len(filler) - 3; start < len(filler)+len(secret)+3; start++ {
			data, truncated, err := ReadTail(name, int64(len(content)-start), solid)
			if err != nil || !truncated || len(data) == 0 || !strings.HasSuffix(content, string(data)) {
				t.Fatalf("%s at %d: %d bytes truncated=%v err=%v", kind, start-len(filler), len(data), truncated, err)
			}
			if got := Redact(string(data), solid); strings.Contains(got, m135Mark[:3]) || strings.Contains(got, m135Mark[1:]) {
				t.Fatalf("%s at %d: leaked: %q", kind, start-len(filler), got[:min(len(got), 200)])
			}
		}
	}
}

// A credential that began longer before the cut than what is looked at around
// it is not cut either; one that ended there leaves the text after it.
func TestCloseoutReadTailKnowsACredentialOpenedLongBefore(t *testing.T) {
	const limit = 64 << 10
	name := filepath.Join(t.TempDir(), "some.log")
	words := func(word string, n int) string { return strings.Repeat(word+" ", n/(len(word)+1)+1) }
	read := func(content string) string {
		t.Helper()
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		data, truncated, err := ReadTail(name, limit)
		if err != nil || !truncated || !strings.HasSuffix(content, string(data)) {
			t.Fatalf("%d bytes truncated=%v err=%v", len(data), truncated, err)
		}
		return string(data)
	}
	after := " after the value " + words("plain", limit-4000)
	for kind, c := range map[string]struct{ open, close string }{
		"quoted":        {`password="`, `"`},
		"single quoted": {`root_password = '`, `'`},
		"json":          {`{"api_key": "`, `"}`},
		"escaped":       {`password="` + strings.Repeat(`\" `, 30000), `"`},
		"sql":           {"IDENTIFIED BY '", "'"},
		"spaced dsn":    {"user:", "@tcp(localhost:1)/db"},
	} {
		for _, before := range []string{"", "first line\n", words("word", 100), words("word", 3*tailContext), words("word", 3*tailContext) + "\nsecond "} {
			for _, length := range []int{tailContext + limit, 2*tailContext + limit - 7, 5*tailContext + 1} {
				got := read(before + c.open + words(m135Mark, length) + c.close + after)
				if strings.Contains(got, m135Mark) {
					t.Fatalf("%s of %d after %d bytes: the end of the value is shown", kind, length, len(before))
				}
				if len(got) < limit/2 {
					t.Fatalf("%s of %d after %d bytes: only %d bytes of the text after the value", kind, length, len(before), len(got))
				}
			}
		}
		if got := read(c.open + words(m135Mark, 2*tailContext) + c.close + words(" plain", 4*tailContext)); len(got) != limit {
			t.Fatalf("%s ended long before: %d bytes", kind, len(got))
		}
		// a value never ended (a DSN is one only by its address)
		if kind != "spaced dsn" {
			if got := read(c.open + words(m135Mark, 4*tailContext)); got != "" {
				t.Fatalf("%s never ended: %d bytes shown", kind, len(got))
			}
		}
	}
}

// What stands for the beginning of a line is short however long the line is.
func TestCloseoutOpenedBeforeIsShort(t *testing.T) {
	for _, line := range []string{
		`password="` + strings.Repeat("two words ", 200000),
		"password" + strings.Repeat(" ", 2000000),
		"api_key=" + strings.Repeat("a", 2000000),
		strings.Repeat("token text: ", 200000),
	} {
		if got, err := openedBefore(strings.NewReader(line), int64(len(line))); err != nil || len(got) > 2*keptOpen {
			t.Fatalf("%.20q: %d bytes, err %v", line, len(got), err)
		}
	}
}

// However many spaces are inside IDENTIFIED BY and before its opening quote,
// and wherever the pieces of the line end, its value is not shown.
func TestCloseoutReadTailKnowsAnIdentifiedByBeforeItsQuote(t *testing.T) {
	const limit = 65536
	name := filepath.Join(t.TempDir(), "some.log")
	// what is not looked at whole ends just after the opening quote, or, with
	// one word less, just before it
	value := `"` + strings.Repeat("MYPASS! ", 16384) + `"`
	shorter := `"` + strings.Repeat("MYPASS! ", 16383) + `"`
	spaces := func(n int) string { return strings.Repeat(" ", n) }
	for kind, open := range map[string]string{
		"2000 spaces":            "IDENTIFIED BY" + spaces(2000),
		"more than a piece":      "IDENTIFIED BY" + spaces(3*tailContext),
		"before BY":              "IDENTIFIED" + spaces(3*tailContext) + "BY ",
		"both":                   "identified" + spaces(2*tailContext) + "by" + spaces(2*tailContext),
		"a piece ends inside BY": "IDENTIFIED" + spaces(tailContext-len("IDENTIFIED")-1) + "BY" + spaces(2000),
	} {
		for _, rest := range []string{value, shorter, value + " after the value"} {
			content := open + rest
			if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			data, truncated, err := ReadTail(name, limit)
			if err != nil || !truncated || !strings.HasSuffix(content, string(data)) {
				t.Fatalf("%s: %d bytes truncated=%v err=%v", kind, len(data), truncated, err)
			}
			if got := Redact(string(data)); strings.Contains(got, "MYPASS!") {
				t.Fatalf("%s: leaked: %q", kind, got[:min(len(got), 100)])
			}
		}
	}
}

func TestCloseoutOpenCredentialReadsALongNameOnce(t *testing.T) {
	name := strings.Repeat("password", 16000)
	for _, tc := range []struct {
		text         string
		start, value int
	}{
		{name + "!", -1, -1},
		{name + `="secret`, 0, len(name) + 2},
		{"a-" + name + "=secret", 2, len(name) + 3},
		// the run of letters a name is in, with the two folded ones
		{`x!Kaſ_password="a`, 2, len(`x!Kaſ_password="`)},
		{"x!" + kelvin + "a" + longS + "_password=a", 2, len("x!" + kelvin + "a" + longS + "_password=")},
		{`é_password=a`, len("é"), len("é_password=")},
		{"IDENTIFIED BY  ", 0, 15},
		{"IDENTIFIED  B", 0, 13},
		{"IDENTIFIED BYE", -1, -1},
		{"IDENTIFIED WITH ", -1, -1},
	} {
		// the best of three, so that a busy machine does not count
		best := time.Hour
		for range 3 {
			began := time.Now()
			start, value := openCredential(tc.text)
			best = min(best, time.Since(began))
			if start != tc.start || value != tc.value {
				t.Fatalf("%.20q: %d %d, want %d %d", tc.text, start, value, tc.start, tc.value)
			}
		}
		if best >= 50*time.Millisecond {
			t.Fatalf("%.20q of %d bytes took %v", tc.text, len(tc.text), best)
		}
	}
}

func TestTailStart(t *testing.T) {
	for _, tc := range []struct {
		text  string
		limit int
		want  string
	}{
		{"short\n", 6, "short\n"},
		{"first\nsecond\nthird\n", 15, "second\nthird\n"},
		{"one long line\n", 5, "line\n"},
		{"가나다", 5, "다"},
		{"", 5, ""},
	} {
		if got := tc.text[TailStart(tc.text, tc.limit):]; got != tc.want {
			t.Errorf("%q within %d: %q, want %q", tc.text, tc.limit, got, tc.want)
		}
	}
}
