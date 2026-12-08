package main

import (
	"fmt"
	"testing"
)

func TestGemma4SettingsSave(t *testing.T) {
	h := hudFixture(t, "", 0)
	for _, path := range []string{"/settings/models", "/settings/narrative", "/settings/preprocess"} {
		hd := h.st.mods.handler()
		field := "critic"
		if path == "/settings/narrative" {
			hd, field = narrativeHandler(h.st.mods), "ai"
		} else if path == "/settings/preprocess" {
			hd, field = preprocessHandler(h.st.mods), "ai"
		}
		for _, level := range []string{"on", "off"} {
			body := fmt.Sprintf(`{"ai_own":true,%q:{"provider":"custom","model":"gemma4:31b-cloud","url":"https://example.invalid/v1","reasoning":%q}}`, field, level)
			if a := callMem(t, hd, "POST", path, body); a.Code != 200 {
				t.Fatalf("%s/%s: %d %s", path, level, a.Code, a.Raw)
			}
			a := callMem(t, hd, "GET", path, "")
			if a.Code != 200 || a.V[field].(map[string]any)["reasoning"] != level {
				t.Fatalf("%s/%s read: %s", path, level, a.Raw)
			}
		}
	}
}
