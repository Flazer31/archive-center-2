package store

import (
	"fmt"
	"testing"

	"archivecenter2/goservice/internal/memory"
)

// 1.6 (REQ-v2 7.4): the window by the turns' own texts. Table from the R3
// window fix (7b140d5, 20261126-ac2-r3/wire/window/REPORT.md), on the 1.5.0
// scope: replies first, short texts only as whole messages, no count of the
// request's messages, hash-only requests said apart.
func TestRequestWindowByOriginalText(t *testing.T) {
	makeTurn := func(input, reply string) memory.ScopedTurn {
		return memory.ScopedTurn{Source: memory.Source{Members: []memory.SourceMember{{Data: input}}, Responses: []memory.SourceResponse{{Data: reply}}}}
	}
	msg := func(role, text string) TextPrint {
		p := textPrint(text)
		p.Role, p.Text = role, text
		return p
	}
	const current = "지금 어떤 기억이 있나요"
	var history []memory.ScopedTurn
	var wrapped []TextPrint
	for i := 0; i < 4; i++ {
		u, a := fmt.Sprintf("오래 전 %d번째 질문입니다", i), fmt.Sprintf("오래 전 %d번째 대답입니다", i)
		history = append(history, makeTurn(u, a))
		wrapped = append(wrapped, msg("user", "{{user}}: "+u), msg("assistant", "<turn>"+a+"</turn>"))
	}
	reply := func(i int) string { return history[i].Source.Responses[0].Data }
	repeated := []memory.ScopedTurn{history[0], history[0]}
	pair := wrapped[:2:2]
	currentMsg := msg("user", current)
	type tc struct {
		name    string
		turns   []memory.ScopedTurn
		prior   []TextPrint
		current TextPrint
		held    int
	}
	tests := []tc{
		{"preset_four", history, []TextPrint{msg("user", "가"), msg("user", "나"), msg("user", "다"), msg("user", "라")}, currentMsg, 0},
		{"wrapped", history, wrapped, currentMsg, 4},
		{"last_three", history, wrapped[2:], currentMsg, 3},
		{"repeated_two", repeated, append(append([]TextPrint{}, pair...), pair...), currentMsg, 2},
		{"repeated_one", repeated, pair, currentMsg, 1},
		{"rewritten", history, []TextPrint{msg("user", "돌려 쓴 질문"), msg("assistant", "다른 답")}, currentMsg, 0},
		{"short_exact", []memory.ScopedTurn{makeTurn("응", "다른 답")}, []TextPrint{msg("user", "  응  ")}, currentMsg, 1},
		{"roleless_current", history, nil, msg("", current), 0},
		{"roleless_history", history, []TextPrint{msg("", "<a>"+reply(3)+"</a>")}, msg("", current), 1},
		{"reply_first", []memory.ScopedTurn{history[0], history[1]}, []TextPrint{wrapped[1], wrapped[3], wrapped[0], wrapped[2]}, currentMsg, 2},
		{"missing_newest", history, wrapped[:6], currentMsg, 0},
		{"white_space", []memory.ScopedTurn{makeTurn("다른 질문", "달빛 아래에서 오래 기다렸다")}, []TextPrint{msg("assistant", "<a>달빛\n 아래에서\t오래 기다렸다</a>")}, currentMsg, 1},
		{"same_message", history, []TextPrint{msg("system", reply(2)+" / "+reply(3))}, currentMsg, 2},
		{"seven_embedded", []memory.ScopedTurn{makeTurn("가나다라마바사", "응")}, []TextPrint{msg("user", "(가나다라마바사)")}, currentMsg, 0},
		{"eight_embedded", []memory.ScopedTurn{makeTurn("가나다라마바사아", "응")}, []TextPrint{msg("user", "(가나다라마바사아)")}, currentMsg, 1},
		{"history_and_input_in_one", history, []TextPrint{msg("user", reply(3)+"\n"+current)}, msg("", "다른 것"), 1},
	}
	for _, short := range []string{"응", "...", "계속"} {
		tests = append(tests, tc{"short_inside_" + short, []memory.ScopedTurn{makeTurn(short, "별도 답")}, []TextPrint{msg("user", "다른 문장 안의 "+short+" 표시")}, currentMsg, 0})
	}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			payload := append(append([]TextPrint{}, c.prior...), c.current)
			if c.name == "history_and_input_in_one" {
				payload = c.prior
			}
			n, from := requestWindow(c.turns, payload, current)
			want := "payload"
			if c.held == 0 {
				want = "history_unmatched"
			}
			if n != c.held || from != want {
				t.Fatalf("window=%d from=%s, want %d %s", n, from, c.held, want)
			}
		})
	}
	// hash-only capture: a whole message still matches by its fingerprint;
	// a wrapped one cannot, and the reason says the texts were not sent
	for _, c := range []struct {
		name, wire string
		want       int
		from       string
	}{{"whole_hash_only", reply(3), 1, "payload"}, {"wrapped_hash_only", "<" + reply(3) + ">", 0, "hash_only_unmatched"}} {
		t.Run(c.name, func(t *testing.T) {
			printed := msg("assistant", c.wire)
			cur := currentMsg
			printed.Text, cur.Text = "", ""
			n, from := requestWindow(history, []TextPrint{printed, cur}, current)
			if n != c.want || from != c.from {
				t.Fatalf("hash-only window %d %s, want %d %s", n, from, c.want, c.from)
			}
		})
	}
	if n, from := requestWindow(nil, []TextPrint{currentMsg}, current); n != 0 || from != "no_history" {
		t.Fatalf("no history: %d %s", n, from)
	}
}
