package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/provider"
)

// The instructions of a run reach generation through the store it is given.
var (
	_ generate.Store = promptStore{}
	_ interface {
		CriticPrompt() (string, error)
	} = promptStore{}
)

func TestM77InstructionsAreOfThisRunOnly(t *testing.T) {
	// no database behind it: the text is not read from (or saved to) one
	got, err := promptStore{instructions: "instructions of an earlier version"}.CriticPrompt()
	if err != nil || got != "instructions of an earlier version" {
		t.Fatalf("%q, %v", got, err)
	}
}

// m77Model answers "answer 1", "answer 2"... and counts its calls.
type m77Model struct{ calls int }

func (m *m77Model) Chat(context.Context, string) (provider.Result, error) {
	m.calls++
	return provider.Result{Content: fmt.Sprintf("answer %d", m.calls), PromptTokens: m.calls}, nil
}

func m77Ask(t *testing.T, c *cachedProvider, prompt, want string) {
	t.Helper()
	r, err := c.Chat(t.Context(), prompt)
	if err != nil {
		t.Fatalf("%s: %v", prompt, err)
	}
	if r.Content != want {
		t.Fatalf("%s: got %q, want %q", prompt, r.Content, want)
	}
}

// m77Save writes an answer named as before the calls were told apart, saved
// at a given time.
func m77Save(t *testing.T, dir, name, content string, at time.Time) {
	t.Helper()
	b, _ := json.Marshal(cached{Content: content})
	f := filepath.Join(dir, name)
	if err := os.WriteFile(f, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f, at, at); err != nil {
		t.Fatal(err)
	}
}

// Two chats of one file are two sessions: neither their turns nor their
// saved answers mix. One chat keeps the name and folder it always had.
func TestM77SessionsAreReplayedApart(t *testing.T) {
	write := func(rows []logRow) string {
		b, _ := json.Marshal(rows)
		f := filepath.Join(t.TempDir(), "logs.json")
		if err := os.WriteFile(f, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	row := func(session, turn, role string) logRow {
		return logRow{ID: session + turn + role, Session: session, TurnIndex: turn, Role: role, Content: session + " " + role + " " + turn}
	}
	a := []logRow{row("A", "2", "assistant"), row("A", "1", "assistant"), row("A", "1", "user"), row("A", "2", "user")}

	one, err := readLogs(write(a))
	if err != nil || len(one) != 1 {
		t.Fatalf("%d sessions, %v", len(one), err)
	}
	if one[0].key != "chat:replay" || one[0].dir != "" {
		t.Fatalf("a single chat is replayed as %q in %q", one[0].key, one[0].dir)
	}

	two, err := readLogs(write([]logRow{a[0], row("B", "1", "user"), a[1], row("B", "1", "assistant"), a[2], a[3]}))
	if err != nil || len(two) != 2 {
		t.Fatalf("%d sessions, %v", len(two), err)
	}
	if two[0].key == two[1].key || two[0].dir == two[1].dir || two[0].dir == "" || two[1].dir == "" {
		t.Fatalf("sessions share a name: %q %q, %q %q", two[0].key, two[1].key, two[0].dir, two[1].dir)
	}
	for i, want := range []struct {
		id    string
		turns int
	}{{"A", 2}, {"B", 1}} {
		l := two[i]
		sess, turnOf := l.session()
		if l.id != want.id || sess.Key != l.key || len(turnOf) != want.turns {
			t.Fatalf("session %d: %q as %q with %d turns", i, l.id, sess.Key, len(turnOf))
		}
		for n, r := range l.rows {
			if !strings.HasPrefix(r.Content, want.id+" ") || r.TurnIndex != fmt.Sprint(n/2+1) || (r.Role == "user") != (n%2 == 0) {
				t.Errorf("%s row %d: %+v", want.id, n, r)
			}
		}
	}

	for name, text := range map[string]string{"broken": "[{", "empty": "[]"} {
		f := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readLogs(f); err == nil {
			t.Errorf("a %s log was read", name)
		}
	}
	if _, err := readLogs(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing log was read")
	}
}

// A long reply is read in several calls: each gets its own answer again,
// by its prompt and by -answers-by-turn.
func TestM77SplitTurnReplaysEachCall(t *testing.T) {
	model := &m77Model{}
	c := &cachedProvider{inner: model, model: "m", dir: filepath.Join(t.TempDir(), "m")}
	c.begin(7, 3)
	m77Ask(t, c, "part 1", "answer 1")
	m77Ask(t, c, "part 2", "answer 2")
	m77Ask(t, c, "part 2", "answer 3") // its answer came broken: asked again
	m77Ask(t, c, "part 3", "answer 4")

	c.begin(7, 3)
	for i, prompt := range []string{"part 1", "part 2", "part 2", "part 3"} {
		m77Ask(t, c, prompt, fmt.Sprintf("answer %d", i+1))
	}
	if model.calls != 4 {
		t.Fatalf("a replay called the model: %d calls", model.calls)
	}

	byTurn := &cachedProvider{inner: model, model: "m", dir: c.dir, byTurn: true, replayOnly: true}
	byTurn.begin(7, 3)
	for i := range 4 {
		m77Ask(t, byTurn, fmt.Sprintf("other prompt %d", i), fmt.Sprintf("answer %d", i+1))
	}
	if _, err := byTurn.Chat(t.Context(), "a fifth call"); err == nil {
		t.Fatal("a call without a saved answer got one")
	}
	if model.calls != 4 {
		t.Fatalf("-answers-by-turn called the model: %d calls", model.calls)
	}
}

// Answers saved before the calls were told apart are still used, one per
// call, and never one for several parts.
func TestM77OlderSavedAnswers(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	byTurn := func(dir string, turn, parts int) *cachedProvider {
		c := &cachedProvider{dir: dir, byTurn: true, replayOnly: true}
		c.begin(turn, parts)
		return c
	}

	// a turn of one call: its newest answer
	dir := t.TempDir()
	m77Save(t, dir, "T001-ffff.json", "older", at)
	m77Save(t, dir, "T001-0000.json", "newer", at.Add(time.Minute))
	m77Ask(t, byTurn(dir, 1, 1), "x", "newer")

	// a long reply of two parts: one answer each, in the order they came
	m77Save(t, dir, "T002-ffff.json", "first part", at)
	m77Save(t, dir, "T002-0000.json", "second part", at.Add(time.Minute))
	c := byTurn(dir, 2, 2)
	m77Ask(t, c, "x", "first part")
	if _, err := c.Chat(t.Context(), "x"); err == nil {
		t.Fatal("the same prompt again got the next part's answer")
	}
	c = byTurn(dir, 2, 2)
	m77Ask(t, c, "x", "first part")
	m77Ask(t, c, "y", "second part")

	// another number of answers than parts: whose they are is not known
	if _, err := byTurn(dir, 2, 3).Chat(t.Context(), "x"); err == nil {
		t.Fatal("two answers were used for three parts")
	}

	// by prompt: a later call finds its answer under the older name, once
	split := &cachedProvider{model: "m", dir: filepath.Join(dir, "split"), inner: &m77Model{}}
	split.begin(3, 1)
	m77Ask(t, split, "part 2", "answer 1") // saved under the older name
	split.replayOnly = true
	split.begin(3, 2)
	if _, err := split.Chat(t.Context(), "part 1"); err == nil {
		t.Fatal("a prompt without a saved answer got one")
	}
	m77Ask(t, split, "part 2", "answer 1")
	if _, err := split.Chat(t.Context(), "part 2"); err == nil {
		t.Fatal("one saved answer served two calls")
	}
}
