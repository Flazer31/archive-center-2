package diagnostics

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// m135Mark makes up every synthetic secret here: no part of one may remain.
const m135Mark = "Qz7k"

func TestM135RedactedPrefixNeverSplitsACredential(t *testing.T) {
	const carry, size = 128, 400
	spaced, solid := strings.TrimSpace(strings.Repeat(m135Mark+" ", 5)), strings.Repeat(m135Mark, 6)
	for name, secret := range map[string]string{
		"quoted": `password="` + spaced + `"`, "key": "api_key=" + solid,
		"bearer": "Authorization: Bearer " + solid, "spaced dsn": "user:" + spaced + "@tcp(localhost:1)/db",
		"dsn": "user:" + solid + "@unix(/tmp/s)/db", "word": "sk-" + solid,
		"sql": "IDENTIFIED BY '" + spaced + "'", "url": "https://user:" + solid + "@example.test/x",
	} {
		for _, filler := range []string{"word ", "가나 ", "x"} {
			long := strings.Repeat(filler, size)
			for before := size - carry - len(secret) - 4; before < size-carry+4; before++ {
				text := strings.ToValidUTF8(long[:before], "") + " " + secret + " " + strings.ToValidUTF8(long[:size-before-len(secret)-2], "")
				head, cut := RedactedPrefix(text, carry)
				rest := Redact(text[cut:])
				if cut <= 0 || len(text)-cut < carry {
					t.Fatalf("%s/%q at %d: cut %d of %d", name, filler, before, cut, len(text))
				}
				if head+rest != Redact(text) || !utf8.ValidString(head) {
					t.Fatalf("%s/%q at %d: the pieces differ from the whole:\n%q\n%q", name, filler, before, head, rest)
				}
				if strings.Contains(head+"\n"+rest, m135Mark[:3]) {
					t.Fatalf("%s/%q at %d: leaked:\n%q\n%q", name, filler, before, head, rest)
				}
			}
		}
	}
}

func TestM135RedactedPrefixHoldsAnUnfinishedCredential(t *testing.T) {
	text := `start token="` + strings.Repeat(m135Mark+" ", 500) // its closing quote has not arrived
	head, cut := RedactedPrefix(text, 128)
	if head != "start" || cut != len("start") {
		t.Fatalf("head %q cut %d", head, cut)
	}
	if head, cut = RedactedPrefix(text[cut:], 128); cut != 0 || head != "" {
		t.Fatalf("cut inside an unfinished credential: %q %d", head, cut)
	}
}

func TestM135ReadTailIsBoundedAndStartsAtACompleteLine(t *testing.T) {
	name := filepath.Join(t.TempDir(), "some.log")
	const line = "가나다라\n" // 13 bytes
	content := strings.Repeat(line, 100)
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for limit := int64(30); limit < 30+int64(len(line)); limit++ {
		data, truncated, err := ReadTail(name, limit)
		if err != nil || !truncated || int64(len(data)) > limit || len(data) == 0 || len(data)%len(line) != 0 || !strings.HasSuffix(content, string(data)) || !utf8.Valid(data) {
			t.Fatalf("limit %d: %q truncated=%v err=%v", limit, data, truncated, err)
		}
	}
	if data, truncated, err := ReadTail(name, int64(len(content))); err != nil || truncated || string(data) != content {
		t.Fatalf("a file within the limit was not read whole: %d %v %v", len(data), truncated, err)
	}
	// one unterminated line longer than the tail: nothing of it is safe to show
	if err := os.WriteFile(name, []byte("password="+strings.Repeat(m135Mark, 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, truncated, err := ReadTail(name, 100); err != nil || !truncated || len(data) != 0 {
		t.Fatalf("giant line: %q %v %v", data, truncated, err)
	}
	if _, _, err := ReadTail(name+".missing", 100); !os.IsNotExist(err) {
		t.Fatalf("missing file: %v", err)
	}
}

func TestM135ReportIncludesTheRotatedFileAfterARotation(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(logs, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const current = "NEWEST_LINE\n"
	room := TailBytes - len(current) - 1
	// the tail of the previous file starts inside the secret of its first line
	previous := "x password=" + strings.Repeat(m135Mark, 1000) + "\n" + strings.Repeat("older line\n", (room-2000)/len("older line\n")) + "OLDER_END"
	write("start-a.log", current)
	write("start-a.log"+PreviousLogSuffix, previous)
	files := CollectLogs(dir)
	if len(files) != 2 || files[0].Name != "logs/start-a.log" || files[0].Error != "" {
		t.Fatalf("the rotated file must not be a log of its own: %d files, %q %q", len(files), files[0].Name, files[0].Error)
	}
	if got := files[0]; !got.Truncated || len(got.Text) > TailBytes || strings.Contains(got.Text, m135Mark[:3]) || !strings.HasPrefix(got.Text, "older line\n") || !strings.HasSuffix(got.Text, "OLDER_END\nNEWEST_LINE\n") {
		t.Fatalf("rotated tail: truncated=%v len=%d", got.Truncated, len(got.Text))
	}
	// a short previous file is shown whole
	write("start-a.log"+PreviousLogSuffix, "OLDER_ONLY\n")
	if got := CollectLogs(dir)[0]; got.Truncated || got.Text != "OLDER_ONLY\nNEWEST_LINE\n" {
		t.Fatalf("short previous file: %q truncated=%v", got.Text, got.Truncated)
	}
	// a giant unterminated current line shows nothing instead of a cut secret
	write("start-a.log", "password="+strings.Repeat(m135Mark, TailBytes/len(m135Mark)))
	if got := CollectLogs(dir)[0]; !got.Truncated || got.Text != "" || got.Error != "" {
		t.Fatalf("giant line: len=%d truncated=%v error=%q", len(got.Text), got.Truncated, got.Error)
	}
}
