package provider

import (
	"errors"
	"testing"
)

func TestGemma4SettingsValidation(t *testing.T) {
	for _, model := range []string{"gemma4:31b-cloud", "gemma-4-31b-it", "google/GEMMA_4-26b-a4b"} {
		for _, p := range Providers {
			for _, level := range []string{"", "off", "on", "low", "medium", "high"} {
				c := Config{Provider: p.ID, Model: model, Reasoning: level, URL: "https://example.invalid", Key: "key"}
				if err := c.Check(); err != nil {
					t.Fatalf("%s/%s/%s: %v", model, p.ID, level, err)
				}
				c.Reasoning = "invalid"
				if !errors.Is(c.Check(), ErrBadReasoning) {
					t.Fatalf("unknown reasoning accepted: %+v", c)
				}
			}
		}
	}
	for _, model := range []string{"gemma3:27b", "gemini-4", "gpt-oss"} {
		c := Config{Provider: "ollama", Model: model, Reasoning: "on"}
		if isGemma4(model) || !errors.Is(c.Check(), ErrBadReasoning) {
			t.Fatalf("non-Gemma 4 validation changed: %s", model)
		}
	}
}

func TestGemma4Requests(t *testing.T) {
	s, got := fake(t)
	for _, p := range []string{"ollama", "custom", "openai", "openrouter", "vercel", "llmgateway", "nanogpt", "neuralwatt", "gemini", "opencode", "opencode-go"} {
		for _, suffix := range []string{"", "/v1", "/v1/chat/completions", "/v1/responses"} {
			if (p != "ollama" && suffix != "" && !(p == "custom" && suffix == "/v1/responses")) || (p == "ollama" && suffix == "/v1/responses") {
				continue
			}
			for _, level := range []string{"", "off", "on", "low", "medium", "high"} {
				t.Run(p+suffix+"/"+level, func(t *testing.T) {
					chat(t, Config{Provider: p, Model: "gemma4:31b-cloud", URL: s.URL + suffix, Key: "key", Reasoning: level})
					r := got()[len(got())-1]
					var value any
					var want any
					switch {
					case p == "ollama" && suffix == "":
						value = r.body["think"]
						if level != "" {
							want = level != "off"
						}
					case p == "gemini":
						gc, _ := r.body["generationConfig"].(map[string]any)
						tc, _ := gc["thinkingConfig"].(map[string]any)
						value = tc["thinkingLevel"]
						if level != "" {
							want = "high"
							if level == "off" {
								want = "minimal"
							}
						}
					default:
						value = r.body["reasoning_effort"]
						if p == "openrouter" || p == "vercel" || suffix == "/v1/responses" {
							reasoning, _ := r.body["reasoning"].(map[string]any)
							value = reasoning["effort"]
						}
						if level != "" {
							want = "high"
							if level == "off" {
								want = "none"
							}
						}
					}
					if value != want {
						t.Fatalf("got %#v, want %#v; request: %#v", value, want, r.body)
					}
				})
			}
		}
	}
}
