package generate

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// langStore is the part of the store turn uses, in memory: it hands out
// one job, the KNOWN given, and an optional saved critic prompt. Methods
// turn must not reach fail the test.
type langStore struct {
	t      *testing.T
	known  memory.Known
	critic string
	saved  int
}

func (s *langStore) JobFor(src memory.Source) (store.Job, error) {
	return store.Job{ID: 1, Session: src.Session, Turn: src.Turn, State: "pending"}, nil
}
func (s *langStore) KnownFor([]memory.Source) (memory.Known, error) { return s.known, nil }
func (s *langStore) StartAttempt(store.Job) error                   { return nil }
func (s *langStore) KeepResponse(store.Job, string, string, string, string) error {
	return nil
}
func (s *langStore) SaveGeneration(store.Job, store.Generation) ([]string, error) {
	s.saved++
	return nil, nil
}
func (s *langStore) CriticPrompt() (string, error) { return s.critic, nil }
func (s *langStore) FailJob(_ store.Job, _, _, _, reason string, _ time.Time) error {
	s.t.Fatalf("unexpected FailJob: %s", reason)
	return nil
}
func (s *langStore) KeepUnreadable(store.Job, string, string, string, string, []string, time.Time) error {
	s.t.Fatalf("unexpected KeepUnreadable")
	return nil
}
func (s *langStore) CurrentJobs([]memory.Source) ([]int64, error)         { panic("unused") }
func (s *langStore) DoneKeys(string) (map[string]bool, error)             { panic("unused") }
func (s *langStore) LoadSession(string) (*lifecycle.Session, bool, error) { panic("unused") }
func (s *langStore) SessionKeys() ([]string, error)                       { panic("unused") }
func (s *langStore) Grant(string, []memory.Source) error                  { panic("unused") }
func (s *langStore) Grants(string) (map[int]bool, error)                  { panic("unused") }
func (s *langStore) Ungrant(string, memory.Source) error                  { panic("unused") }
func (s *langStore) RearmFailedJobs() (int64, error)                      { panic("unused") }

// langModel records every prompt and answers one readable fact.
type langModel struct {
	mu      sync.Mutex
	prompts []string
}

func (m *langModel) Chat(_ context.Context, prompt string) (provider.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompts = append(m.prompts, prompt)
	return provider.Result{Content: `{"memories":[{"id":"m1","kind":"fact","body":"x"}]}`}, nil
}

func langTurn(t *testing.T, st *langStore, user, reply string, knownMax int) (*langModel, Report) {
	t.Helper()
	st.t = t
	m := &langModel{}
	src := memory.Source{Session: "chat:L", Turn: 2,
		Members:   []memory.SourceMember{{Key: "u", Data: user}},
		Responses: []memory.SourceResponse{{Key: "a", Data: reply}}}
	r, err := turn(context.Background(), st, m, "fake", nil, 0, src, nil, nil, knownMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.prompts) == 0 || st.saved != 1 {
		t.Fatalf("calls %d, saved %d", len(m.prompts), st.saved)
	}
	return m, r
}

const (
	langKoUser  = "리나에게 오늘 밤 성문 앞에서 기다리라고 말한다."
	langKoReply = "리나는 고개를 끄덕이고 성문 쪽으로 걸어갔다."
	langEnReply = "Lena nods and walks toward the gate. The wind is cold tonight."
)

func reminderOf(prompt string) string {
	i := strings.LastIndex(prompt, "\nLANGUAGE:")
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(prompt[i:])
}

// The default prompt, Korean USER and English REPLY: the reminder comes
// after THIS TURN, outside the turn text Select reads.
func TestLanguageReminderAfterThisTurn(t *testing.T) {
	st := &langStore{}
	m, r := langTurn(t, st, langKoUser, langEnReply, 0)
	p := m.prompts[0]
	rem := reminderOf(p)
	if !strings.HasPrefix(rem, "LANGUAGE: The REPLY lines are not Korean.") || strings.Contains(rem, "English") {
		t.Fatalf("reminder %q in:\n%s", rem, p)
	}
	if !strings.HasSuffix(p, "\n"+rem+"\n") || strings.Index(p, "\nTHIS TURN") > strings.Index(p, rem) {
		t.Fatalf("the reminder must end the request, after THIS TURN:\n%s", p)
	}
	// the request is the turn text Select read, then the reminder
	turnText := memory.TurnText(memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(memory.Source{
		Members:   []memory.SourceMember{{Data: langKoUser}},
		Responses: []memory.SourceResponse{{Data: langEnReply}}})))
	if !strings.HasSuffix(strings.TrimSuffix(p, "\n"+rem+"\n"), turnText) || strings.Contains(turnText, "LANGUAGE:") {
		t.Fatalf("THIS TURN text changed:\n%s", p)
	}
	if r.Prompt != p {
		t.Fatalf("report prompt differs from the sent one")
	}
}

func TestNoLanguageReminderForKoreanChat(t *testing.T) {
	m, _ := langTurn(t, &langStore{}, langKoUser, langKoReply, 0)
	if strings.Contains(m.prompts[0], "LANGUAGE:") {
		t.Fatalf("KO-KO request carries a reminder:\n%s", m.prompts[0])
	}
}

func TestLanguageReminderForNonKoreanChat(t *testing.T) {
	m, _ := langTurn(t, &langStore{}, "I tell Lena to wait at the gate.", langEnReply, 0)
	if rem := reminderOf(m.prompts[0]); !strings.HasPrefix(rem, "LANGUAGE: The REPLY lines are not Korean.") {
		t.Fatalf("EN-EN reminder %q", rem)
	}
}

// An edited critic prompt keeps its own language rule: no reminder.
func TestNoLanguageReminderUnderCustomPrompt(t *testing.T) {
	m, _ := langTurn(t, &langStore{critic: "My own rules. Write memories in Korean."}, langKoUser, langEnReply, 0)
	p := m.prompts[0]
	if !strings.HasPrefix(p, "My own rules.") || strings.Contains(p, "LANGUAGE:") {
		t.Fatalf("custom prompt request:\n%s", p)
	}
}

// A long English reply after Korean USER: every part's request ends with
// the same reminder.
func TestLanguageReminderOnEveryPart(t *testing.T) {
	var b strings.Builder
	for i := 0; b.Len() < memory.PartChars*2+500; i++ {
		fmt.Fprintf(&b, "Line %d: Lena walks along the wall and looks at the dark forest.\n", i)
	}
	m, _ := langTurn(t, &langStore{}, langKoUser, b.String(), 0)
	if len(m.prompts) < 3 {
		t.Fatalf("parts %d", len(m.prompts))
	}
	first := reminderOf(m.prompts[0])
	if !strings.HasPrefix(first, "LANGUAGE: The REPLY lines are not Korean.") {
		t.Fatalf("part 1 reminder %q", first)
	}
	for k, p := range m.prompts {
		if reminderOf(p) != first || !strings.HasSuffix(p, "\n"+first+"\n") {
			t.Fatalf("part %d reminder differs: %q", k+1, reminderOf(p))
		}
	}
}

// The ceiling on the whole request counts the reminder: at the request's own
// size every record is shown; one char less and the request still keeps
// within the ceiling (a record goes), not over by the reminder's length.
func TestLanguageReminderWithinCeiling(t *testing.T) {
	var k memory.Known
	k.Names = []memory.KnownName{{ID: "N1", Name: "Lena", Type: "person", Turn: 1}}
	for i := 1; i <= 3; i++ {
		km := memory.KnownMemory{ID: fmt.Sprintf("M%d", i), Turn: 1}
		km.Kind, km.About = "fact", "N1"
		km.Body = fmt.Sprintf("Lena gate fact %d %s", i, strings.Repeat("watch ", 40))
		k.Memories = append(k.Memories, km)
	}
	size := func(p string) int { return len([]rune(p)) }
	mAll, _ := langTurn(t, &langStore{known: k}, langKoUser, langEnReply, 0)
	all := mAll.prompts[0]
	rem := reminderOf(all)
	if rem == "" || !strings.Contains(all, "Lena gate fact 1") || !strings.Contains(all, "Lena gate fact 3") {
		t.Fatalf("fixture: reminder and all records expected:\n%s", all)
	}
	mFit, _ := langTurn(t, &langStore{known: k}, langKoUser, langEnReply, size(all))
	if mFit.prompts[0] != all {
		t.Fatalf("at its own size the request is unchanged: %d vs %d", size(mFit.prompts[0]), size(all))
	}
	ceiling := size(all) - 1
	mCut, _ := langTurn(t, &langStore{known: k}, langKoUser, langEnReply, ceiling)
	cut := mCut.prompts[0]
	if size(cut) > ceiling || reminderOf(cut) != rem {
		t.Fatalf("request %d chars over ceiling %d (reminder %d chars)", size(cut), ceiling, size(rem))
	}
}
