package generate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/body"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// Capture the exact request passed to the store, and emulate the same-request
// lookup using its SHA-256 key so the integration runs without MariaDB.
type cachePromptStore struct {
	bodyPromptStore
	request, response string
	hash              [32]byte
	lookups           int
	saved             store.Job // as its answer was kept or saved
}

func (s *cachePromptStore) SaveGeneration(job store.Job, g store.Generation) ([]string, error) {
	if job.PromptTokenDelta != nil {
		s.saved = job
	}
	return s.langStore.SaveGeneration(job, g)
}

func (s *cachePromptStore) KeepResponse(job store.Job, _, request, _, response string) error {
	s.saved = job
	s.request, s.response = request, response
	s.hash = sha256.Sum256([]byte(request))
	return nil
}

func (s *cachePromptStore) SameRequestAnswer(_ string, _ int, request string, _ int64) (string, string, bool, error) {
	s.lookups++
	return "fake", s.response, s.response != "" && sha256.Sum256([]byte(request)) == s.hash, nil
}

// prefixModel records what each call names as its reusable prefix.
type prefixModel struct{ prefixes, prompts []string }

func (m *prefixModel) Chat(ctx context.Context, prompt string) (provider.Result, error) {
	m.prefixes = append(m.prefixes, provider.CachePrefixOf(ctx))
	m.prompts = append(m.prompts, prompt)
	return provider.Result{Content: `{"memories":[{"id":"m1","kind":"fact","body":"A fact."}]}`}, nil
}

// 2.2 B3: a provider's cache is hit only by the same bytes, so the critic's
// prefix is the same for a turn asked again and for other turns, chats, dates
// and languages, and every prompt begins with it.
func TestCriticCachePrefixIsDeterministic(t *testing.T) {
	for _, tc := range []struct {
		name, critic string
		on           body.Toggles
	}{
		{name: "default"},
		{name: "default with body", on: body.Toggles{Cycle: true, Pregnancy: true}},
		{name: "custom", critic: "Custom critic instructions.\n고정 지시"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &prefixModel{}
			for i, src := range []memory.Source{
				{Session: "chat:one", Turn: 1, Dates: map[string]string{"date": "2026-12-21"}, Members: []memory.SourceMember{{Key: "u", Data: langKoUser}}, Responses: []memory.SourceResponse{{Key: "a", Data: langKoReply, Seq: 1}}},
				{Session: "chat:one", Turn: 1, Dates: map[string]string{"date": "2026-12-21"}, Members: []memory.SourceMember{{Key: "u", Data: langKoUser}}, Responses: []memory.SourceResponse{{Key: "a", Data: langKoReply, Seq: 1}}},
				{Session: "chat:one", Turn: 2, Dates: map[string]string{"date": "2026-12-22"}, Members: []memory.SourceMember{{Key: "u2", Data: "Lena waits."}}, Responses: []memory.SourceResponse{{Key: "a2", Data: langEnReply, Seq: 2}}},
				{Session: "chat:two", Turn: 9, Members: []memory.SourceMember{{Key: "u", Data: "Another chat."}}, Responses: []memory.SourceResponse{{Key: "a", Data: langKoReply, Seq: 1}}},
			} {
				// a new store each time: nothing is reused, every turn calls
				st := &bodyPromptStore{langStore: langStore{t: t, critic: tc.critic}, on: tc.on}
				if i > 1 {
					st.known = memory.Known{Names: []memory.KnownName{{ID: "N1", Name: "Lena", Type: "person", Turn: 1}}}
				}
				if _, err := Turn(t.Context(), st, m, "fake", nil, src); err != nil {
					t.Fatal(err)
				}
			}
			if len(m.prefixes) != 4 || m.prefixes[0] == "" {
				t.Fatalf("calls %d, or a call without a prefix", len(m.prefixes))
			}
			for i, prefix := range m.prefixes {
				if prefix != m.prefixes[0] {
					t.Fatalf("call %d has another prefix", i+1)
				}
				if !strings.HasPrefix(m.prompts[i], prefix) || len(m.prompts[i]) <= len(prefix) {
					t.Fatalf("call %d does not begin with the prefix", i+1)
				}
			}
			if m.prompts[0] != m.prompts[1] || m.prompts[1] == m.prompts[2] || m.prompts[2] == m.prompts[3] {
				t.Fatal("the fixtures do not cover a repeated and distinct turns")
			}
		})
	}
}

// 2.2 B3: the prompt-cache counts are added up as reported; a count no
// provider reported stays unknown.
func TestAddUsageCountsCacheTokens(t *testing.T) {
	n := func(v int) *int { return &v }
	var job store.Job
	addUsage(&job, provider.Result{PromptTokens: 9, PromptTokenCount: n(9)})
	if job.CacheReadTokenDelta != nil || job.CacheWriteTokenDelta != nil || *job.PromptTokenDelta != 9 {
		t.Fatalf("unreported: %+v", job)
	}
	addUsage(&job, provider.Result{CacheReadTokenCount: n(0), CacheWriteTokens: 40, CacheWriteTokenCount: n(40)})
	if job.CacheReadTokenDelta == nil || *job.CacheReadTokenDelta != 0 || *job.CacheWriteTokenDelta != 40 {
		t.Fatalf("explicit zero: %+v", job)
	}
	addUsage(&job, provider.Result{CacheReadTokens: 30, CacheReadTokenCount: n(30), CacheWriteTokenCount: n(0)})
	addUsage(&job, provider.Result{CacheReadTokens: 5})
	if *job.CacheReadTokenDelta != 35 || *job.CacheWriteTokenDelta != 40 || *job.PromptTokenDelta != 9 {
		t.Fatalf("sums: %d %d", *job.CacheReadTokenDelta, *job.CacheWriteTokenDelta)
	}
	held := answerOf(job, "m", Report{})
	if held.CacheReadTokenDelta != job.CacheReadTokenDelta || held.CacheWriteTokenDelta != job.CacheWriteTokenDelta {
		t.Fatal("an answer in hand lost its cache counts")
	}
	if clearUsage(&job); job.PromptTokenDelta != nil || job.OutputTokenDelta != nil || job.CacheReadTokenDelta != nil || job.CacheWriteTokenDelta != nil {
		t.Fatalf("stored usage would be added again: %+v", job)
	}
}

func TestCriticCachePrefixIntegration(t *testing.T) {
	const answer = `{"memories":[{"id":"m1","kind":"fact","body":"A fact."}]}`
	for _, tc := range []struct {
		name, critic, reply string
		on                  body.Toggles
		multipart           bool
		checkPairs          bool
	}{
		{name: "default single", reply: langEnReply},
		{name: "default single with check pair", reply: "Lena says the quota changed.", checkPairs: true},
		{name: "custom body single", critic: "Custom critic instructions.\n고정 지시", reply: langEnReply, on: body.Toggles{Cycle: true}},
		{name: "default body multipart", reply: longText(), on: body.Toggles{Pregnancy: true}, multipart: true},
		{name: "custom body multipart", critic: "Custom critic instructions.\n고정 지시", reply: longText(), on: body.Toggles{Cycle: true, Pregnancy: true}, multipart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &cachePromptStore{bodyPromptStore: bodyPromptStore{langStore: langStore{t: t, critic: tc.critic}, on: tc.on}}
			if tc.checkPairs {
				st.known = memory.Known{
					Names: []memory.KnownName{{ID: "N1", Name: "Lena"}},
					Memories: []memory.KnownMemory{{ID: "M1", Turn: 1, Memory: memory.Memory{
						Kind: "fact", About: "N1", Mode: "상태", Slot: "quota", Body: "The quota is ten.",
					}}},
				}
			}
			src := memory.Source{Session: "chat:cache", Turn: 2, Dates: map[string]string{"date": "2026-12-21"},
				Members:   []memory.SourceMember{{Key: "u", Data: langKoUser}},
				Responses: []memory.SourceResponse{{Key: "a", Data: tc.reply, Seq: 1}}}
			wantPrefix := memory.Instructions
			if tc.critic != "" {
				wantPrefix = tc.critic
			}
			if tc.on.Any() {
				wantPrefix += "\n" + memory.BodyRules
			}
			if Structure {
				appendix := memory.StructureRules
				if tc.critic != "" {
					appendix = memory.CustomPromptStructureRules
				}
				wantPrefix += "\n" + appendix
			}
			var prompts []string
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var wire struct {
					CacheControl json.RawMessage `json:"cache_control"`
					Messages     []struct {
						Role    string `json:"role"`
						Content []struct {
							Type         string            `json:"type"`
							Text         string            `json:"text"`
							CacheControl map[string]string `json:"cache_control"`
						} `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || len(wire.Messages) != 1 || len(wire.Messages[0].Content) != 2 {
					t.Errorf("invalid split wire: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				m := wire.Messages[0]
				first, second := m.Content[0], m.Content[1]
				if m.Role != "user" || first.Type != "text" || second.Type != "text" || first.Text != wantPrefix || first.CacheControl["type"] != "ephemeral" || second.CacheControl != nil || wire.CacheControl != nil || !strings.HasPrefix(second.Text, "\n\nKNOWN:\n") {
					t.Error("incorrect critic cache breakpoint")
				}
				if strings.Contains(second.Text, "CHECK AGAINST THIS TURN") != tc.checkPairs {
					t.Error("incorrect dynamic check-pair section on the wire")
				}
				prompts = append(prompts, first.Text+second.Text)
				fmt.Fprintf(w, `{"content":[{"type":"text","text":%q}]}`, answer)
			}))
			defer s.Close()
			timeout := int64(10000)
			chat, err := provider.New(provider.Config{Provider: "claude", Model: "claude-sonnet-4-6", URL: s.URL, Key: "synthetic", Options: provider.Options{ClaudePromptCache: "ephemeral_5m", TimeoutMS: &timeout}})
			if err != nil {
				t.Fatal(err)
			}
			p := timedProvider{provider.WrapChat(chat, provider.NewLLMGate(), provider.PriorityBackground), time.Minute}
			r, err := Turn(t.Context(), st, p, "fake", nil, src)
			if err != nil {
				t.Fatal(err)
			}
			read := memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(src))
			parts := memory.ReplyParts(read)
			if (len(parts) > 1) != tc.multipart || len(prompts) != len(parts) {
				t.Fatalf("parts %d, calls %d", len(parts), len(prompts))
			}
			a, err := newPromptAssembler(st, 0)
			if err != nil {
				t.Fatal(err)
			}
			reminder := a.reminder(read, "")
			known := strings.Split(r.Known, partSeparator)
			var outs []memory.Output
			for k, prompt := range prompts {
				turnText := memory.TurnText(read)
				if tc.multipart {
					turnText = memory.PartText(read, parts, k, memory.MergeParts(outs))
				}
				want := memory.PromptWithReminder(read, known[k], wantPrefix, turnText, reminder)
				if prompt != want || prompt != a.assemble(read, known[k], turnText, reminder) {
					t.Fatalf("part %d changed assembled bytes", k+1)
				}
				out, _ := memory.Parse(answer)
				outs = append(outs, memory.Renumber(out, k+1))
			}
			if r.Prompt != st.request || sha256.Sum256([]byte(r.Prompt)) != st.hash {
				t.Fatal("stored request changed bytes or hash")
			}
			if tc.multipart {
				asked, _, ok := strings.Cut(r.Prompt, partAnswers)
				if !ok || asked != strings.Join(prompts, partSeparator) || st.lookups != 0 {
					t.Fatal("multipart record changed")
				}
			} else {
				if r.Prompt != prompts[0] {
					t.Fatal("wire differs from stored prompt")
				}
				reused, err := Turn(t.Context(), st, p, "fake", nil, src)
				if err != nil || !reused.Reused || reused.Prompt != r.Prompt || len(prompts) != 1 || st.lookups != 2 {
					t.Fatalf("same request reuse: reused=%v calls=%d lookups=%d err=%v", reused.Reused, len(prompts), st.lookups, err)
				}
				// no call was made: 0 tokens, and no cache count told
				if j := st.saved; j.PromptTokenDelta == nil || *j.PromptTokenDelta != 0 || j.CacheReadTokenDelta != nil || j.CacheWriteTokenDelta != nil {
					t.Fatalf("a reused answer told a cache count: %+v", j)
				}
			}
		})
	}
}
