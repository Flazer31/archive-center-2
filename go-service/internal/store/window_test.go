package store

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"archivecenter2/goservice/internal/memory"
)

func TestWave2B2RequestWindowOccurrenceRolePosition(t *testing.T) {
	turn := func(input, reply string) memory.ScopedTurn {
		return memory.ScopedTurn{Source: memory.Source{
			Members: []memory.SourceMember{{Data: input}}, Responses: []memory.SourceResponse{{Data: reply}},
		}}
	}
	history := []memory.ScopedTurn{turn("계속", "A"), turn("계속", "B")}
	if got, _ := requestWindow(history, []TextPrint{{Role: "user", Text: "계속"}, {Role: "assistant", Text: "A"}, {Role: "user", Text: "새 입력"}}, "새 입력"); got != 0 {
		t.Fatalf("older occurrence anchored to latest: %d", got)
	}
	if got, _ := requestWindow(history, []TextPrint{{Role: "user", Text: "계속"}, {Role: "assistant", Text: "A"}, {Role: "user", Text: "계속"}, {Role: "assistant", Text: "B"}, {Role: "user", Text: "<u>계속</u>"}}, "계속"); got != 2 {
		t.Fatalf("wrapped current input cut history: %d", got)
	}
	excerpt := strings.Repeat("The witness recalls an unfamiliar face and a silver key. ", 3)
	reply := "A night at the gate. " + excerpt + " The witness then left."
	if got, _ := requestWindow([]memory.ScopedTurn{turn("old input", reply)}, []TextPrint{{Role: "system", Text: excerpt}, {Role: "user", Text: "current"}}, "current"); got != 0 {
		t.Fatalf("system quote anchored to assistant: %d", got)
	}
	longSystemQuote := strings.Repeat("Instruction text. ", 80) + reply
	if got, _ := requestWindow([]memory.ScopedTurn{turn("old input", reply)}, []TextPrint{{Role: "system", Text: longSystemQuote}, {Role: "user", Text: "current"}}, "current"); got != 0 {
		t.Fatalf("system preset containing a full reply anchored to assistant: %d", got)
	}
}

func TestPhase6WindowHardening(t *testing.T) {
	turn := func(reply string) memory.ScopedTurn {
		return memory.ScopedTurn{Source: memory.Source{Members: []memory.SourceMember{{Data: "absent input"}}, Responses: []memory.SourceResponse{{Data: reply}}}}
	}
	check := func(role, wire string, history []memory.ScopedTurn, want int) {
		t.Helper()
		rows := []TextPrint{{Role: role, Text: wire}, {Role: "user", Text: "current input"}}
		if got, from := requestWindow(history, rows, "current input"); got != want {
			t.Fatalf("%s: window %d (%s), want %d", role, got, from, want)
		}
	}
	prefix, suffix := "The door opens", "the door shuts"
	a := prefix + " before Alice reveals her hidden map. " + suffix
	b := prefix + " while Bob destroys the broken wagon. " + suffix
	check("assistant", b, []memory.ScopedTurn{turn(a)}, 0)
	// Four anchors in a 96–119 rune reply: the shared 24-rune wrappers
	// cannot establish a match without evidence from the interior.
	prefix, suffix = "abcdefghijklmnopqrstuvwx", "zyxwvutsrqponmlkjihgfedc"
	for _, length := range []int{96, 108, 119} {
		interior := length - len(prefix) - len(suffix)
		a = prefix + strings.Repeat("A", interior) + suffix
		b = prefix + strings.Repeat("B", interior) + suffix
		check("assistant", b, []memory.ScopedTurn{turn(a)}, 0)
		check("assistant", a, []memory.ScopedTurn{turn(a)}, 1)
	}
	excerpt := "The witness reveals the northern gate was locked at midnight."
	long := strings.Repeat("Unrelated surrounding material. ", 40) + excerpt + strings.Repeat("More surrounding reply. ", 20)
	for _, role := range []string{"system", "lorebook", "user", ""} {
		check(role, excerpt, []memory.ScopedTurn{turn(long)}, 0)
	}
	check("assistant", excerpt, []memory.ScopedTurn{turn(long)}, 1)
	earlier := "The silver key was found beneath an overturned wooden crate."
	later := "An officer arrived at the eastern courtyard just before sunrise."
	check("system", "<thinking> unfinished tag "+earlier+" "+later, []memory.ScopedTurn{turn(earlier), turn(later)}, 2)
	check("assistant", "<thinking>"+later+"</thinking> unrelated visible response", []memory.ScopedTurn{turn(later)}, 0)
}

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

func TestRequestWindowEditprocess(t *testing.T) {
	turn := func(input, reply string) memory.ScopedTurn {
		return memory.ScopedTurn{Source: memory.Source{Members: []memory.SourceMember{{Data: input}}, Responses: []memory.SourceResponse{{Data: reply}}}}
	}
	msg := func(role, text string) TextPrint {
		p := textPrint(text)
		p.Role, p.Text = role, text
		return p
	}
	const current = "Where are we meeting tomorrow?"
	check := func(t *testing.T, history []memory.ScopedTurn, rows []TextPrint, held int) {
		t.Helper()
		rows = append(append([]TextPrint(nil), rows...), msg("user", current))
		got, from := requestWindow(history, rows, current)
		want := "history_unmatched"
		if held > 0 {
			want = "payload"
		}
		if got != held || from != want {
			t.Fatalf("window=%d from=%s, want %d %s", got, from, held, want)
		}
	}
	const reply = "The lantern is still burning by the northern gate."
	for _, invisible := range []rune{'\u200b', '\u200c', '\u2060', '\ufeff', '\u00ad'} {
		altered := reply[:5] + string(invisible) + reply[5:]
		t.Run(fmt.Sprintf("payload_%U", invisible), func(t *testing.T) {
			check(t, []memory.ScopedTurn{turn("old", reply)}, []TextPrint{msg("assistant", altered)}, 1)
		})
		t.Run(fmt.Sprintf("stored_%U", invisible), func(t *testing.T) {
			history := []memory.ScopedTurn{turn("old", altered)}
			key := history[0].Source.Key()
			check(t, history, []TextPrint{msg("assistant", reply)}, 1)
			if history[0].Source.Key() != key || history[0].Source.Responses[0].Data != altered || key == turn("old", reply).Source.Key() {
				t.Fatal("raw source identity changed")
			}
		})
		t.Run(fmt.Sprintf("current_%U", invisible), func(t *testing.T) {
			cut := current[:5] + string(invisible) + current[5:]
			// Only the latest finished turn precedes the current input; an
			// assistant prefill after it must never be counted as history.
			history := []memory.ScopedTurn{turn("old", reply), turn("latest", "A different completed response.")}
			rows := []TextPrint{msg("system", history[1].Source.Responses[0].Data+"\n"+cut), msg("assistant", reply)}
			if got, from := requestWindow(history, rows, current); got != 1 || from != "payload" {
				t.Fatalf("current input boundary: %d %s", got, from)
			}
		})
	}
	t.Run("ZWJ_preserved", func(t *testing.T) {
		const joined = "👩\u200d🚀"
		if windowText(joined) != joined {
			t.Fatal("ZWJ removed")
		}
		check(t, []memory.ScopedTurn{turn("old", joined)}, []TextPrint{msg("assistant", "👩\u200b\u200d🚀")}, 1)
		check(t, []memory.ScopedTurn{turn("old", joined)}, []TextPrint{msg("assistant", "👩🚀")}, 0)
		normalized, _ := anchorNormalize(windowText("1@2@3 병/신 단·어, 👩\u200d🚀"))
		if normalized != "123 병신 단어 👩\u200d🚀" {
			t.Fatalf("anchor normalization: %q", normalized)
		}
	})

	// Distinct rune-safe passages make the anchor positions reproducible
	// without sharing a fixed template across different turns.
	passage := func(seed int64, length int) string {
		rng := rand.New(rand.NewSource(seed))
		alphabet := []rune("가나다라마바사아자차카타파하abcdefghijklmnopqrstuvwxyz ")
		var b strings.Builder
		for i := 0; i < length; i++ {
			b.WriteRune(alphabet[rng.Intn(len(alphabet))])
		}
		return b.String()
	}
	var history []memory.ScopedTurn
	var rows []TextPrint
	for i := int64(0); i < 6; i++ {
		first, middle, last := passage(i*3+1, 165), passage(i*3+2, 165), passage(i*3+3, 165)
		body := first + " [STATUS_HUD] normal <img=castle> |NuTODO| " + middle + ", 123 병신 " + last
		stored := "<Thoughts>" + passage(i+70, 800) + "</Thoughts><think>" + passage(i+90, 120) + "</think>" + body
		history = append(history, turn(fmt.Sprintf("question %d", i), stored))
		rows = append(rows, msg("assistant", first+" "+middle+" 1@2@3 병/신 "+last))
	}
	t.Run("six_edited_turns", func(t *testing.T) { check(t, history, rows, 6) })
	t.Run("two_dropped", func(t *testing.T) { check(t, history, rows[2:], 4) })
	t.Run("noncontiguous", func(t *testing.T) { check(t, history, append(append([]TextPrint{}, rows[:3]...), rows[4:]...), 2) })
	t.Run("merged_edited_rows", func(t *testing.T) {
		check(t, history, []TextPrint{msg("system", rows[3].Text+"\n"+rows[4].Text+"\n"+rows[5].Text)}, 3)
	})
	t.Run("reasoning_variants", func(t *testing.T) {
		stored := "<Thoughts>" + passage(101, 800) + "</Thoughts><think>private reasoning</think><ACFinal>" + reply + "</ACFinal>"
		h := []memory.ScopedTurn{turn("old", stored)}
		check(t, h, []TextPrint{msg("assistant", reply)}, 1)
		check(t, h, []TextPrint{msg("assistant", "<ACFinal>"+reply+"</ACFinal>")}, 1)
		check(t, h, []TextPrint{msg("assistant", "<Thoughts>"+passage(101, 800)+"</Thoughts>")}, 0)
		check(t, h, []TextPrint{msg("assistant", "<think>"+reply+"</think>unrelated visible response")}, 0)
		check(t, append(h, h[0]), []TextPrint{msg("assistant", stored)}, 1)
		for _, invisible := range []string{"\u200b", "\u200c", "\u2060", "\ufeff", "\u00ad"} {
			altered := strings.ReplaceAll(stored, "Thoughts", "Tho"+invisible+"ughts")
			check(t, []memory.ScopedTurn{turn("old", altered)}, []TextPrint{msg("assistant", reply)}, 1)
			check(t, []memory.ScopedTurn{turn("old", altered)}, []TextPrint{msg("assistant", passage(101, 800))}, 0)
		}
		long := passage(105, 500)
		first := windowAnchors(long)[0]
		check(t, []memory.ScopedTurn{turn("missing", long)}, []TextPrint{msg("assistant", first+" <think>"+long+"</think> "+passage(106, 100))}, 0)
	})
	t.Run("reverse_short_dialogue", func(t *testing.T) {
		dialogue := passage(110, 65)
		check(t, []memory.ScopedTurn{turn("old", "<Thoughts>"+passage(111, 800)+"</Thoughts>"+dialogue)}, []TextPrint{msg("assistant", dialogue)}, 1)
		// Untagged discarded sections require the reverse substring tier.
		check(t, []memory.ScopedTurn{turn("old", passage(112, 800)+" "+dialogue+" "+passage(113, 80))}, []TextPrint{msg("assistant", dialogue)}, 1)
	})
	t.Run("reverse_long_dialogue", func(t *testing.T) {
		dialogue := passage(114, 170)
		check(t, []memory.ScopedTurn{turn("old", passage(115, 800)+" "+dialogue+" "+passage(116, 800))}, []TextPrint{msg("assistant", dialogue)}, 1)
	})
	t.Run("quoted_history", func(t *testing.T) {
		older := passage(120, 480)
		quote := string([]rune(older)[150:215])
		newer := passage(121, 250) + " remembered: " + quote + " " + passage(122, 250)
		h := []memory.ScopedTurn{turn("missing old input", older), turn("missing new input", newer)}
		check(t, h, []TextPrint{msg("assistant", newer)}, 1)
		check(t, h, []TextPrint{msg("assistant", passage(123, 100)+quote+" inner comment"), msg("assistant", newer)}, 1)
		// The edit removed the first anchor of the latest response, but its
		// surviving prefix still quotes an older short reply.
		body := "The door [STATUS_HUD] " + passage(124, 420)
		check(t, []memory.ScopedTurn{turn("absent", "The door"), turn("missing", body)},
			[]TextPrint{msg("assistant", strings.Replace(body, " [STATUS_HUD]", "", 1))}, 1)
	})
	t.Run("short_overlap", func(t *testing.T) {
		check(t, []memory.ScopedTurn{turn("missing", "The door"), turn("also missing", "The door opens to a long abandoned hallway.")}, []TextPrint{msg("assistant", "The door opens to a long abandoned hallway.")}, 1)
	})
	t.Run("reversed_fragments", func(t *testing.T) {
		for _, size := range []int{65, 120, 480} {
			body := passage(int64(size), size)
			anchors := windowAnchors(body)
			for l, r := 0, len(anchors)-1; l < r; l, r = l+1, r-1 {
				anchors[l], anchors[r] = anchors[r], anchors[l]
			}
			check(t, []memory.ScopedTurn{turn("missing", body)}, []TextPrint{msg("assistant", strings.Join(anchors, " | "))}, 0)
		}
		body := passage(130, 480)
		anchors := windowAnchors(body)
		anchors[0], anchors[1] = anchors[1], anchors[0]
		check(t, []memory.ScopedTurn{turn("missing", body)}, []TextPrint{msg("assistant", strings.Join(anchors, " | "))}, 0)
	})
	t.Run("repeated_boilerplate", func(t *testing.T) {
		body := strings.Repeat("A repeated status template. ", 30)
		check(t, []memory.ScopedTurn{turn("missing", body)}, []TextPrint{msg("assistant", "A repeated status template. A repeated status template.")}, 0)
		prefix, suffix := passage(140, 300), passage(141, 300)
		old, newer := prefix+" red lantern "+suffix, prefix+" blue lantern "+suffix
		check(t, []memory.ScopedTurn{turn("old", old), turn("missing", newer)}, []TextPrint{msg("assistant", old)}, 0)
		check(t, []memory.ScopedTurn{turn("old", old), turn("missing", newer)}, []TextPrint{msg("assistant", strings.Replace(old, "red lantern", "red, lantern", 1))}, 0)
	})
	t.Run("medium_input_and_reply", func(t *testing.T) {
		body := "123 병신 단어 " + passage(142, 45) + " 456 병신 단어"
		edited := strings.NewReplacer("123", "1@2@3", "456", "4@5@6", "병신", "병/신", "단어", "단·어").Replace(body)
		check(t, []memory.ScopedTurn{turn("missing", body)}, []TextPrint{msg("assistant", edited)}, 1)
		check(t, []memory.ScopedTurn{turn(body, "missing")}, []TextPrint{msg("system", edited)}, 1)
	})
	t.Run("duplicate_edited_replies", func(t *testing.T) {
		h := []memory.ScopedTurn{history[5], history[5]}
		check(t, h, rows[5:], 1)
		check(t, h, []TextPrint{msg("assistant", rows[5].Text+"\n"+rows[5].Text)}, 2)
	})
	t.Run("start_anchor_retry", func(t *testing.T) {
		body := passage(143, 220) + " [HUD] " + passage(144, 220)
		first := windowAnchors(body)[0]
		actual := strings.Replace(body, " [HUD] ", " ", 1)
		h := []memory.ScopedTurn{turn("missing", body), turn("missing", body)}
		check(t, h, []TextPrint{msg("assistant", first+" boilerplate prefix "+actual)}, 1)
	})
	t.Run("short_no_anchors", func(t *testing.T) {
		check(t, []memory.ScopedTurn{turn("missing", "This is still under forty runes.")}, []TextPrint{msg("assistant", "This is, still under forty runes.")}, 0)
	})
	t.Run("large_six_turns", func(t *testing.T) {
		var h []memory.ScopedTurn
		var payload []TextPrint
		for i := int64(0); i < 6; i++ {
			a, b := passage(i+150, 10000), passage(i+160, 10000)
			h = append(h, turn("missing", a+" [HUD] "+b))
			payload = append(payload, msg("assistant", a+" "+b))
		}
		start := time.Now()
		check(t, h, payload, 6)
		elapsed := time.Since(start)
		t.Logf("6 x 20,000 runes: %s", elapsed)
		if elapsed > 3*time.Second {
			t.Fatalf("window latency exceeded sanity ceiling: %s", elapsed)
		}
	})
}
