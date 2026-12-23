package generate

import (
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
}

func (s *cachePromptStore) KeepResponse(_ store.Job, _, request, _, response string) error {
	s.request, s.response = request, response
	s.hash = sha256.Sum256([]byte(request))
	return nil
}

func (s *cachePromptStore) SameRequestAnswer(_ string, _ int, request string, _ int64) (string, string, bool, error) {
	s.lookups++
	return "fake", s.response, s.response != "" && sha256.Sum256([]byte(request)) == s.hash, nil
}

func TestCriticCachePrefixIntegration(t *testing.T) {
	const answer = `{"memories":[{"id":"m1","kind":"fact","body":"A fact."}]}`
	for _, tc := range []struct {
		name, critic, reply string
		on                  body.Toggles
		multipart           bool
	}{
		{name: "default single", reply: langEnReply},
		{name: "custom body single", critic: "Custom critic instructions.\n고정 지시", reply: langEnReply, on: body.Toggles{Cycle: true}},
		{name: "default body multipart", reply: longText(), on: body.Toggles{Pregnancy: true}, multipart: true},
		{name: "custom body multipart", critic: "Custom critic instructions.\n고정 지시", reply: longText(), on: body.Toggles{Cycle: true, Pregnancy: true}, multipart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &cachePromptStore{bodyPromptStore: bodyPromptStore{langStore: langStore{t: t, critic: tc.critic}, on: tc.on}}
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
				wantPrefix += "\n" + memory.StructureRules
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
			}
		})
	}
}
