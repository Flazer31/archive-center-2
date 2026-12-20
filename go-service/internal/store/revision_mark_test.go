package store

import (
	"context"
	"strings"
	"testing"
)

func TestBodySettingsRevisionMark(t *testing.T) {
	db := testDB(t)
	const chat = "chat:revision"
	mark := func() string {
		t.Helper()
		value, err := db.BodySettingsRevisionMark(context.Background(), chat, nil)
		if err != nil || len(value) != 64 {
			t.Fatalf("body revision mark %q: %v", value, err)
		}
		return value
	}
	large := strings.Repeat("body <detail> & value ", 4096)
	previous := mark()
	for _, step := range []struct {
		name, query string
		args        []any
	}{
		{"insert setting", "INSERT INTO body_settings (session_key, who, spec) VALUES (?,?,?)", []any{chat, "N1", large}},
		{"change spec", "UPDATE body_settings SET spec=? WHERE session_key=?", []any{large + "!", chat}},
		{"change settings owner", "UPDATE body_settings SET who='N2' WHERE session_key=?", []any{chat}},
		{"insert event", "INSERT INTO body_events (session_key, job_id, pos, kind, who, detail) VALUES (?,0,0,'profile','N2',?)", []any{chat, large}},
		{"change detail", "UPDATE body_events SET detail=? WHERE session_key=?", []any{large + "!", chat}},
		{"set result", "UPDATE body_events SET result=? WHERE session_key=?", []any{large, chat}},
		{"change result", "UPDATE body_events SET result=? WHERE session_key=?", []any{large + "!", chat}},
		{"change kind", "UPDATE body_events SET kind='constitution' WHERE session_key=?", []any{chat}},
		{"change who", "UPDATE body_events SET who='N3' WHERE session_key=?", []any{chat}},
		{"change day", "UPDATE body_events SET day_text='day 1' WHERE session_key=?", []any{chat}},
		{"change job", "UPDATE body_events SET job_id=1 WHERE session_key=?", []any{chat}},
		{"change position", "UPDATE body_events SET pos=1 WHERE session_key=?", []any{chat}},
		{"delete event", "DELETE FROM body_events WHERE session_key=?", []any{chat}},
		{"delete setting", "DELETE FROM body_settings WHERE session_key=?", []any{chat}},
	} {
		t.Run(step.name, func(t *testing.T) {
			if _, err := db.sql.Exec(step.query, step.args...); err != nil {
				t.Fatal(err)
			}
			current := mark()
			if current == previous || current != mark() {
				t.Fatalf("mark did not change deterministically after %s", step.name)
			}
			previous = current
		})
	}
}
