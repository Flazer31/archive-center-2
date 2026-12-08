package store

import (
	"strings"
	"unicode/utf8"

	"archivecenter2/goservice/internal/memory"
)

// The request's window (1.6, REQ-v2 7.4): how many of the latest finished
// turns the request already holds, so their memory is not delivered again.
// It is read from the request's messages only, by the turns' own texts:
// each turn's reply is looked for first, then its input. A text of
// windowSubstringRunes or more (whitespace folded, Unicode characters) may
// sit inside a longer message (a host template wrapped it); a shorter one
// ("응", "...", "계속") counts only as a whole message. Without the texts
// (hash-only capture) only whole messages can be matched, by fingerprint.
// The window is never guessed from how many messages the request has (a
// preset's user fragments are not turns): no turn found is a window of 0,
// with the reason said.
//
// windowFrom values:
//   - "payload": turns found in the request's messages
//   - "no_history": the chat has no finished turn before this input
//   - "history_unmatched": finished turns exist; none found in the request
//   - "hash_only_unmatched": the same, and the request carried fingerprints
//     only (no original text to look for inside wrapped messages)
const windowSubstringRunes = 8

func windowText(s string) string { return strings.Join(strings.Fields(s), " ") }

type windowRow struct {
	TextPrint
	whole bool // a part left after a match inside it is no longer a whole message
}

type windowNeedle struct {
	text    string
	key     TextPrint
	partial bool
}

func needleOf(raw string) windowNeedle {
	text := windowText(raw)
	return windowNeedle{text, textPrint(raw), utf8.RuneCountInString(text) >= windowSubstringRunes}
}

// last is where n is found in the row: 0 for the whole message, the start
// of its last occurrence inside it, or -1.
func (row windowRow) last(n windowNeedle) int {
	if n.text == "" {
		return -1
	}
	if row.whole && ((row.Text != "" && row.Text == n.text) || (row.Len == n.key.Len && row.H == n.key.H)) {
		return 0
	}
	if n.partial && row.Text != "" {
		return strings.LastIndex(row.Text, n.text)
	}
	return -1
}

func (row windowRow) lastMember(members []windowNeedle) (int, int) {
	best, member := -1, -1
	for k := len(members) - 1; k >= 0; k-- {
		if at := row.last(members[k]); at > best {
			best, member = at, k
		}
	}
	return best, member
}

func turnNeedles(t memory.ScopedTurn) (inputs, replies []windowNeedle) {
	for _, m := range t.Source.Members {
		inputs = append(inputs, needleOf(m.Data))
	}
	for _, r := range t.Source.Responses {
		replies = append(replies, needleOf(r.Data))
	}
	return inputs, replies
}

// takeWindowMember uses one occurrence of a member, from the end. Gathering
// the rest of one turn stops where the previous turn shows, so that turn's
// reply stays to be found even when the host left out an input. Messages
// of any role may stand between.
func takeWindowMember(rows []windowRow, members, previous []windowNeedle) ([]windowRow, int) {
	for i := len(rows) - 1; i >= 0 && len(members) > 0; i-- {
		at, k := rows[i].lastMember(members)
		if older, _ := rows[i].lastMember(previous); older > at {
			break
		}
		if k < 0 {
			continue
		}
		if at == 0 {
			return rows[:i], k
		}
		rows[i].Text = rows[i].Text[:at]
		rows[i].whole = false
		return rows[:i+1], k
	}
	return rows, -1
}

// requestWindow counts the latest finished turns of done the request's
// payload holds (see above). input is this request's input: the messages
// from it on are not earlier turns.
func requestWindow(done []memory.ScopedTurn, payload []TextPrint, input string) (int, string) {
	if len(done) == 0 {
		return 0, "no_history"
	}
	rows := make([]windowRow, len(payload))
	current := -1
	texts := false
	for i, p := range payload {
		texts = texts || p.Text != ""
		p.Text = windowText(p.Text)
		rows[i] = windowRow{p, true}
		if p.Role == "user" {
			current = i
		}
	}
	cut := needleOf(input)
	if current < 0 {
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].last(cut) >= 0 {
				current = i
				break
			}
		}
	}
	if current >= 0 {
		// a host can put history and the current input in one message
		if at := rows[current].last(cut); at > 0 {
			rows[current].Text = rows[current].Text[:at]
			rows[current].whole = false
			rows = rows[:current+1]
		} else {
			rows = rows[:current]
		}
	}
	held := 0
	for i := len(done) - 1; i >= 0 && len(rows) > 0; i-- {
		inputs, replies := turnNeedles(done[i])
		members := append(append([]windowNeedle{}, inputs...), replies...)
		var k int
		// the reply first: an input is often short or quoted again
		rows, k = takeWindowMember(rows, replies, nil)
		if k < 0 {
			rows, k = takeWindowMember(rows, inputs, nil)
			if k < 0 {
				break
			}
		} else {
			k += len(inputs)
		}
		held++
		if i == 0 || k == 0 {
			continue
		}
		pi, pr := turnNeedles(done[i-1])
		previous := append(pi, pr...)
		for k > 0 && len(rows) > 0 {
			left, j := takeWindowMember(rows, members[:k], previous)
			if j < 0 {
				break
			}
			rows, k = left, j
		}
	}
	switch {
	case held > 0:
		return held, "payload"
	case !texts && len(payload) > 0:
		return 0, "hash_only_unmatched"
	}
	return 0, "history_unmatched"
}
