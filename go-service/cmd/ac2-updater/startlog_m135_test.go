package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
)

// m135Mark makes up every synthetic secret here: no part of one may be logged.
const m135Mark = "Qz7k"

// m135File stands in for the log file and measures the writes.
type m135File struct {
	text            bytes.Buffer
	writes, largest int
}

func (f *m135File) Write(p []byte) (int, error) {
	f.writes++
	f.largest = max(f.largest, len(p))
	return f.text.Write(p)
}

func (f *m135File) Close() error   { return nil }
func (f *m135File) String() string { return f.text.String() }
func (f *m135File) Len() int       { return f.text.Len() }

func m135Book(t *testing.T, screen io.Writer) (*startupLog, *m135File) {
	t.Helper()
	b, err := openStartupLog(filepath.Join(t.TempDir(), "start-m135.log"), screen, screen)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.file.Close(); err != nil {
		t.Fatal(err)
	}
	file := &m135File{}
	b.file = file
	return b, file
}

func m135Write(t *testing.T, s *startupStream, text string, step int) {
	t.Helper()
	for len(text) > 0 {
		n := min(step, len(text))
		if _, err := io.WriteString(s, text[:n]); err != nil {
			t.Fatal(err)
		}
		text = text[n:]
		if len(s.pending) > startLineHold+startLineStep {
			t.Fatalf("%d bytes are buffered", len(s.pending))
		}
	}
}

func TestM135HugeUnterminatedLineIsWrittenInBoundedChunks(t *testing.T) {
	var screen bytes.Buffer
	b, file := m135Book(t, &screen)
	text := strings.Repeat("plain text ", (3<<20)/len("plain text "))
	m135Write(t, b.out, text, 32<<10) // as exec copies a child's output
	if file.Len() < len(text)-startLineLimit-startLineStep {
		t.Fatalf("only %d of %d bytes written before the line ended", file.Len(), len(text))
	}
	m135Write(t, b.out, "end\nnext line\n", 32<<10)
	text += "end\nnext line\n"
	if file.largest > startLineHold || file.writes < 20 {
		t.Fatalf("%d writes, largest %d", file.writes, file.largest)
	}
	if strings.ReplaceAll(file.String(), "\n"+longLineIndent, "") != text {
		t.Fatal("the pieces do not make up the line")
	}
	if screen.String() != text {
		t.Fatal("console changed")
	}
	if b.out.pending != nil && cap(b.out.pending) > startLineKeep {
		t.Fatalf("a %d byte buffer is kept after the line", cap(b.out.pending))
	}
}

func TestM135LongLineWithoutSpacesKeepsCharacters(t *testing.T) {
	b, file := m135Book(t, io.Discard)
	text := strings.Repeat("가나다", 20<<10) + "\n"
	m135Write(t, b.err, text, 1000) // cuts characters
	if file.writes < 2 || strings.ReplaceAll(file.String(), "\n"+longLineIndent, "") != text {
		t.Fatalf("%d writes, %d of %d bytes", file.writes, file.Len(), len(text))
	}
}

func TestM135SecretAcrossAChunkBoundaryIsMasked(t *testing.T) {
	spaced, solid := strings.TrimSpace(strings.Repeat(m135Mark+" ", 6)), strings.Repeat(m135Mark, 7)
	const step = 4 << 10
	// the first cut is looked for once pending exceeds the limit
	const boundary = startLineLimit + step - startLineCarry
	filler := strings.Repeat("word ", 20<<10)
	for name, secret := range map[string]string{
		"quoted": `password="` + spaced + `"`, "key": "api_key=" + solid,
		"dsn": "user:" + spaced + "@tcp(localhost:1)/db", "word": "sk-" + solid,
	} {
		for _, shift := range []int{-len(secret), -len(secret) / 2, -10, -4, 0, 2} {
			b, file := m135Book(t, io.Discard)
			m135Write(t, b.err, filler[:boundary+shift]+" "+secret+" "+filler[:24<<10]+"AFTER\nnext\n", step)
			got := file.String()
			if file.writes < 3 {
				t.Fatalf("%s %d: the line was not split", name, shift)
			}
			if strings.Contains(got, m135Mark[:3]) || !strings.Contains(got, "가림]") || !strings.HasSuffix(got, "AFTER\nnext\n") {
				at := max(0, strings.Index(got, m135Mark[:3])-100)
				t.Fatalf("%s %d: leaked or incomplete: %q", name, shift, got[at:min(len(got), at+300)])
			}
		}
	}
}

func TestM135CredentialLongerThanTheBufferIsOmitted(t *testing.T) {
	b, file := m135Book(t, io.Discard)
	m135Write(t, b.err, `before api_key="`+strings.Repeat(m135Mark+" ", 60<<10)+"\nnext record\n", 32<<10)
	got := file.String()
	if strings.Contains(got, m135Mark[:3]) || !strings.HasPrefix(got, "before\n") || !strings.Contains(got, "나머지는 시작 로그에 기록하지 않습니다") || !strings.HasSuffix(got, "\nnext record\n") || len(got) > 1000 {
		t.Fatalf("log %q", got[:min(len(got), 1000)])
	}
}

func TestM135LongTokenRecordsStayOutOfTheLog(t *testing.T) {
	b, file := m135Book(t, io.Discard)
	long := strings.Repeat("path ", 30<<10)
	m135Write(t, b.err, "access token: "+long+"token.txt (ends with "+m135Mark+")\n", 32<<10)
	m135Write(t, b.err, "새 접속 토큰이 만들어졌습니다. "+long+m135Mark+"\n    "+long+m135Mark+"\n(파일: token.txt)\nnext record\n", 32<<10)
	got := file.String()
	if strings.Contains(got, m135Mark[:3]) || strings.Contains(got, "path") || strings.Count(got, "기록하지 않습니다") != 2 || !strings.HasSuffix(got, "(파일: token.txt)\nnext record\n") {
		t.Fatalf("log %q", got[:min(len(got), 1000)])
	}
}

func TestM135HeartbeatMasksACredentialInTheStage(t *testing.T) {
	b, file := m135Book(t, io.Discard)
	m135Write(t, b.err, "[시작] check password="+m135Mark+"\n", 100)
	b.heartbeat()
	if got := file.String(); strings.Contains(got, m135Mark) || !strings.Contains(got, "아직 진행 중입니다: check password=") {
		t.Fatalf("log %q", got)
	}
}

func m135Lines(from, to int) string {
	var out strings.Builder
	for i := from; i < to; i++ {
		fmt.Fprintf(&out, "line %04d of the log\n", i)
	}
	return out.String()
}

func m135Read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestM135StartLogRotatesAtTheLimitAndAppendsAfterRestart(t *testing.T) {
	name := filepath.Join(t.TempDir(), "start-rotate.log")
	const limit = 1000
	l, err := openRotatingLog(name, limit)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := io.WriteString(l, m135Lines(i, i+1)); err != nil {
			t.Fatal(err)
		}
	}
	previous, current := m135Read(t, name+diagnostics.PreviousLogSuffix), m135Read(t, name)
	if len(previous) > limit || len(current) > limit || current == "" || previous == "" {
		t.Fatalf("unbounded: previous %d current %d", len(previous), len(current))
	}
	if !strings.HasSuffix(m135Lines(0, 200), previous+current) || !strings.HasPrefix(previous, "line ") {
		t.Fatalf("lines lost or split at the rotation:\n%s---\n%s", previous, current)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(l, "late\n"); err == nil {
		t.Fatal("a closed log was written")
	}
	if l, err = openRotatingLog(name, limit); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := io.WriteString(l, "restarted\n"); err != nil {
		t.Fatal(err)
	}
	if both := m135Read(t, name+diagnostics.PreviousLogSuffix) + m135Read(t, name); !strings.HasSuffix(both, m135Lines(199, 200)+"restarted\n") {
		t.Fatalf("restart did not append: %s", both)
	}
}

func TestM135ExistingLargeLogIsBoundedWhenReopened(t *testing.T) {
	name := filepath.Join(t.TempDir(), "start-large.log")
	const limit = 1000
	old := m135Lines(0, 5000)
	if err := os.WriteFile(name, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := openRotatingLog(name, limit)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := io.WriteString(l, "new\n"); err != nil {
		t.Fatal(err)
	}
	previous := m135Read(t, name+diagnostics.PreviousLogSuffix)
	if previous == "" || len(previous) > limit || !strings.HasPrefix(previous, "line ") || !strings.HasSuffix(old, previous) {
		t.Fatalf("previous file: %d bytes %q", len(previous), previous)
	}
	if got := m135Read(t, name); got != "new\n" {
		t.Fatalf("current file: %d bytes", len(got))
	}
}

func TestM135RotationWhileAReaderHoldsTheLogKeepsBothParts(t *testing.T) {
	name := filepath.Join(t.TempDir(), "start-held.log")
	old := m135Lines(0, 40)
	l, err := openRotatingLog(name, int64(len(old)))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := io.WriteString(l, old); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(name) // Windows refuses to rename the file now
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := io.WriteString(l, "newest\n"); err != nil {
		t.Fatal(err)
	}
	if previous, current := m135Read(t, name+diagnostics.PreviousLogSuffix), m135Read(t, name); previous != old || current != "newest\n" {
		t.Fatalf("previous %d bytes, current %q", len(previous), current)
	}
}

func TestM135FailedRotationKeepsWritingWithinABound(t *testing.T) {
	name := filepath.Join(t.TempDir(), "start-blocked.log")
	// a folder in the previous file's place: neither rename nor copy can work
	if err := os.MkdirAll(filepath.Join(name+diagnostics.PreviousLogSuffix, "occupied"), 0o700); err != nil {
		t.Fatal(err)
	}
	const limit = 1000
	l, err := openRotatingLog(name, limit)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for i := 0; i < 500; i++ {
		line := m135Lines(i, i+1)
		if n, err := io.WriteString(l, line); err != nil || n != len(line) {
			t.Fatalf("line %d: %d %v", i, n, err)
		}
		if got := m135Read(t, name); !strings.HasSuffix(got, line) || len(got) > 3*limit {
			t.Fatalf("line %d: lost, or the log has %d bytes", i, len(got))
		}
	}
}

func TestM135OrphanedPreviousFilesAreRemoved(t *testing.T) {
	dir := t.TempDir()
	hour := time.Now().Add(-time.Hour)
	for name, old := range map[string]bool{"start-20261224-010203-77.log.1": true, "start-kept.log": true, "start-kept.log.1": true, "start-moving.log.1": false, "other.log.1": true} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if old {
			if err := os.Chtimes(path, hour, hour); err != nil {
				t.Fatal(err)
			}
		}
	}
	b, err := openStartupLog(filepath.Join(dir, "start-kept.log"), io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b.close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if got := strings.Join(names, " "); got != "other.log.1 start-kept.log start-kept.log.1 start-moving.log.1" {
		t.Fatalf("left: %s", got)
	}
}

func TestM135ProgressReaderDoesNotBufferAHugeLine(t *testing.T) {
	p := newReadinessProgress()
	w := p.observe(io.Discard).(*progressStream)
	piece := strings.Repeat("x", 32<<10)
	for i := 0; i < 64; i++ {
		if _, err := io.WriteString(w, piece); err != nil {
			t.Fatal(err)
		}
		if cap(w.pending) > 2*progressLineLimit {
			t.Fatalf("%d bytes are buffered", cap(w.pending))
		}
	}
	for _, text := range []string{" AC2_PROGRESS migration 9\nAC2_PROGRESS migration 1\nAC2_PRO", "GRESS migration 2\n"} {
		if _, err := io.WriteString(w, text); err != nil {
			t.Fatal(err)
		}
	}
	if got := p.sequence(); got != 2 {
		t.Fatalf("progress count %d", got)
	}
}
