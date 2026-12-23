package store

import (
	"sort"
	"strings"
	"unicode"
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

func windowInvisible(r rune) bool {
	switch r {
	case '\u200b', '\u200c', '\u2060', '\ufeff', '\u00ad':
		return true
	}
	return false
}

func windowStripInvisible(s string) string {
	return strings.Map(func(r rune) rune {
		if windowInvisible(r) {
			return -1
		}
		return r
	}, s)
}

func windowText(s string) string { return strings.Join(strings.Fields(windowStripInvisible(s)), " ") }

type windowRow struct {
	TextPrint
	whole   bool // a part left after a match inside it is no longer a whole message
	visible string
	offsets []int
	hidden  [][2]int
}

func newWindowRow(p TextPrint) windowRow {
	row := windowRow{TextPrint: p, whole: true}
	row.Text = windowText(p.Text)
	hidden, unclosed := memory.ReasoningSpans(row.Text)
	if unclosed && len(hidden) == 1 && hidden[0][0] == 0 {
		hidden = nil // a malformed merged envelope must not erase the payload
	}
	row.hidden = hidden
	if len(hidden) == 0 {
		row.visible, row.offsets = anchorNormalize(row.Text)
		return row
	}
	var visible strings.Builder
	var original []int
	start := 0
	appendSpan := func(end int) {
		visible.WriteString(row.Text[start:end])
		for i := start; i < end; i++ {
			original = append(original, i)
		}
	}
	for _, span := range hidden {
		appendSpan(span[0])
		start = span[1]
	}
	appendSpan(len(row.Text))
	row.visible, row.offsets = anchorNormalize(visible.String())
	for i, offset := range row.offsets {
		row.offsets[i] = original[offset]
	}
	return row
}

func (row windowRow) visibleAt(at int) bool {
	for _, span := range row.hidden {
		if at > span[0] && at < span[1] {
			return false
		}
	}
	return true
}

func (row *windowRow) truncate(at int) {
	row.Text = row.Text[:at]
	row.whole = false
	n := sort.SearchInts(row.offsets, at)
	for n > 0 && row.visible[n-1] == ' ' {
		n--
	}
	row.visible, row.offsets = row.visible[:n], row.offsets[:n]
}

type windowNeedle struct {
	text     string
	key      TextPrint
	partial  bool
	variants []windowNeedle // alternative readings of the same response row
	visible  string         // only the visible reply may supply approximate anchors
	prior    []windowNeedle // adjacent earlier turn, for distinguishing shared templates
	reply    bool
}

func needleOf(raw string) windowNeedle {
	text := windowText(raw)
	return windowNeedle{text: text, key: textPrint(raw), partial: utf8.RuneCountInString(text) >= windowSubstringRunes, visible: text}
}

// last is where n is found in the row: 0 for the whole message, the start
// of its last occurrence inside it, or -1.
func (row windowRow) lastExact(n windowNeedle) int {
	if n.text == "" {
		return -1
	}
	if row.whole && ((row.Text != "" && row.Text == n.text) || (n.key.H != "" && row.Len == n.key.Len && row.H == n.key.H)) {
		return 0
	}
	if n.partial && row.Text != "" {
		for end := len(row.Text); end >= len(n.text); {
			at := strings.LastIndex(row.Text[:end], n.text)
			if at < 0 || row.visibleAt(at) {
				return at
			}
			end = at + len(n.text) - 1
		}
	}
	return -1
}

// anchorNormalize keeps byte offsets into the comparison row so consumption
// never slices at an offset from the punctuation-stripped string.
func anchorNormalize(s string) (string, []int) {
	var out strings.Builder
	offsets := make([]int, 0, len(s))
	var prev rune
	space := -1
	for i, r := range s {
		if windowInvisible(r) || r == ',' {
			continue
		}
		if r == '@' || r == '/' || r == '·' {
			_, size := utf8.DecodeRuneInString(s[i:])
			var next rune
			for _, candidate := range s[i+size:] {
				if !windowInvisible(candidate) && candidate != ',' {
					next = candidate
					break
				}
			}
			// Slash and middle dot commonly split syllables in censorship
			// edits. Preserve Latin slash syntax such as and/or and A/B.
			if r == '@' && unicode.IsDigit(prev) && unicode.IsDigit(next) ||
				(r == '/' || r == '·') && unicode.IsLetter(prev) && unicode.IsLetter(next) &&
					!unicode.Is(unicode.Latin, prev) && !unicode.Is(unicode.Latin, next) {
				continue
			}
		}
		if unicode.IsSpace(r) {
			if out.Len() > 0 && space < 0 {
				space = i
			}
			prev = r
			continue
		}
		if space >= 0 {
			out.WriteByte(' ')
			offsets = append(offsets, space)
			space = -1
		}
		out.WriteRune(r)
		for j := 0; j < utf8.RuneLen(r); j++ {
			offsets = append(offsets, i)
		}
		prev = r
	}
	return out.String(), offsets
}

func windowAnchors(s string) []string {
	runes := []rune(s)
	if len(runes) < 40 {
		return nil
	}
	count, width := 3, 12
	if len(runes) >= 96 {
		count, width = min(12, len(runes)/24), 24
	}
	anchors := make([]string, count)
	for i := range anchors {
		start := i * (len(runes) - width) / (count - 1)
		if len(runes) < 96 {
			start = min(len(runes)-width, len(runes)*[]int{8, 45, 78}[i]/100)
			// At the 40-rune boundary, keep the three samples disjoint.
			start = min(start, len(runes)-(count-i)*width)
		}
		anchor := string(runes[start : start+width])
		// A template repeated throughout the same text is weak evidence.
		if strings.Index(s, anchor) == strings.LastIndex(s, anchor) {
			anchors[i] = anchor
		}
	}
	return anchors
}

func windowAnchorsInOrder(anchors []string, target string) bool {
	end := 0
	for _, anchor := range anchors {
		if anchor == "" {
			continue
		}
		if at := strings.Index(target[end:], anchor); at >= 0 {
			end += at + len(anchor)
		} else if strings.Contains(target, anchor) {
			return false
		}
	}
	return true
}

// Scan backwards from each possible final anchor. LastIndex retries a
// boilerplate occurrence closer to the end; each hit consumes its own span.
// Repeated anchor strings cannot contribute multiple votes.
func orderedWindowAnchors(anchors []string, target string, required int, spread, requireAll bool, distinct map[string]bool) (int, int) {
	best, bestHits := -1, 0
	bestFirst := -1
	present := 0
	for _, anchor := range anchors {
		if anchor != "" && strings.Contains(target, anchor) {
			present++
		}
	}
	if present < required {
		return -1, -1
	}
	for end := len(anchors) - 1; end >= required-1; end-- {
		if anchors[end] == "" {
			continue
		}
		at := strings.LastIndex(target, anchors[end])
		if at < 0 {
			continue
		}
		endAt := at + len(anchors[end])
		seen := map[string]bool{anchors[end]: true}
		first, hits := end, 1
		for j := end - 1; j >= 0; j-- {
			if anchors[j] == "" || seen[anchors[j]] {
				continue
			}
			if p := strings.LastIndex(target[:at], anchors[j]); p >= 0 {
				at, first, hits = p, j, hits+1
				seen[anchors[j]] = true
			}
		}
		if hits < required || spread && end-first < len(anchors)/2 || requireAll && hits != present {
			continue
		}
		// A present but skipped anchor inside the matched span is evidence
		// of reordering rather than a deletion.
		ordered := true
		identified := distinct == nil
		for _, anchor := range anchors {
			identified = identified || seen[anchor] && distinct[anchor]
			if anchor != "" && !seen[anchor] && strings.Contains(target[at:endAt], anchor) {
				ordered = false
				break
			}
		}
		if ordered && identified && (hits > bestHits || hits == bestHits && at > best) {
			best, bestHits, bestFirst = at, hits, first
		}
	}
	return best, bestFirst
}

// If a different earlier reply shares the template, some ordered evidence
// must distinguish this reply from it. Equal replies still consume one
// occurrence each.
func distinctWindowAnchors(anchors, prior []string) map[string]bool {
	if len(prior) == 0 {
		return nil
	}
	distinct := make(map[string]bool, len(anchors))
	for _, anchor := range anchors {
		if anchor == "" {
			continue
		}
		distinct[anchor] = true
		for _, earlier := range prior {
			if strings.Contains(earlier, anchor) {
				delete(distinct, anchor)
				break
			}
		}
	}
	return distinct
}

func (row windowRow) last(n windowNeedle) int {
	at := row.lastExact(n)
	matchedLen := len(n.text)
	// A visible variant inside an already matched raw reply belongs to that
	// same occurrence. Consume from the raw start, including its reasoning.
	for _, variant := range n.variants {
		if p := row.lastExact(variant); p >= 0 && (at < 0 || p >= at+matchedLen) {
			at, matchedLen = p, len(variant.text)
		}
	}
	if at >= 0 || row.Text == "" || utf8.RuneCountInString(n.visible) < 40 {
		return at
	}
	db, _ := anchorNormalize(n.visible)
	req, offsets := row.visible, row.offsets
	dbLen, reqLen := utf8.RuneCountInString(db), utf8.RuneCountInString(req)
	if dbLen < 40 || reqLen < 40 {
		return -1
	}
	var prior []string
	for _, older := range n.prior {
		if normalized, _ := anchorNormalize(older.visible); normalized != "" && normalized != db {
			prior = append(prior, normalized)
		}
	}
	anchors := windowAnchors(db)
	// A row comparable in size to this member must not recover via the
	// reverse tier after its surviving forward anchors prove reordering.
	if reqLen*2 <= dbLen*3 && !windowAnchorsInOrder(anchors, req) {
		return -1
	}
	k := len(anchors)
	required := 2
	if dbLen < 120 {
		required = 3
	} else if k >= 6 {
		required = max(3, (k*35+99)/100)
	} else if k >= 3 {
		required = max(2, (k+1)/2)
	}
	distinct := distinctWindowAnchors(anchors, prior)
	p, first := orderedWindowAnchors(anchors, req, required, k >= 6, reqLen*2 <= dbLen*3, distinct)
	if p >= 0 {
		if !row.visibleAt(offsets[p]) {
			return -1
		}
		// A missing leading anchor can leave part of the same turn before
		// the first hit. Reserve its possible prefix too, so a quoted older
		// member in that prefix cannot be consumed as a second turn.
		prefix := strings.Index(db, anchors[first])
		if prefix > 0 {
			// Use the shared suffix before the first hit, and recover a
			// surviving exact start even when a deletion interrupts it.
			end := p
			left := prefix
			for p > 0 && left > 0 {
				a, as := utf8.DecodeLastRuneInString(db[:left])
				b, bs := utf8.DecodeLastRuneInString(req[:p])
				if a != b {
					break
				}
				left, p = left-as, p-bs
			}
			start := []rune(db[:prefix])
			if len(start) >= windowSubstringRunes {
				probe := string(start[:windowSubstringRunes])
				if at := strings.LastIndex(req[:p], probe); at >= 0 && utf8.RuneCountInString(req[at:end]) <= len(start) {
					p = at
				}
			}
		}
		return offsets[p]
	}
	// Reverse comparison consumes the entire visible request fragment, and
	// is allowed only when it could be a shortened version of the stored reply.
	if dbLen*10 >= reqLen*9 && (row.Role != "system" || !row.whole) {
		if reqLen >= 96 {
			anchors = windowAnchors(req)
			if p, _ := orderedWindowAnchors(anchors, db, max(3, (len(anchors)*65+99)/100), false, true, distinctWindowAnchors(anchors, prior)); p >= 0 {
				return 0
			}
		} else if n.reply && row.Role == "assistant" && dbLen*2 > reqLen*3 && strings.Count(db, req) == 1 {
			if distinct := distinctWindowAnchors([]string{req}, prior); distinct == nil || distinct[req] {
				return 0
			}
		}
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
		n := needleOf(r.Data)
		n.reply = true
		plain := memory.WithoutReasoning(r.Data)
		visible := memory.WithoutReasoning(memory.FinalOutput(plain))
		bodies := []string{plain, visible}
		if clean := windowStripInvisible(r.Data); clean != r.Data {
			// Invisible characters can also have been inserted into a tag name.
			plain = memory.WithoutReasoning(clean)
			visible = memory.WithoutReasoning(memory.FinalOutput(plain))
			bodies = append(bodies, plain, visible)
		}
		n.visible = windowText(visible)
		for i, body := range bodies {
			if body == "" || body == r.Data {
				continue
			}
			variant := needleOf(body)
			if i >= 2 {
				// This reading exists only for comparison with captured text.
				if variant.text == n.text {
					continue
				}
				variant.key = TextPrint{}
			}
			duplicate := false
			for _, earlier := range n.variants {
				duplicate = duplicate || earlier.text == variant.text && (variant.key.H == "" || earlier.key == variant.key)
			}
			if !duplicate {
				n.variants = append(n.variants, variant)
			}
		}
		replies = append(replies, n)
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
		if members[k].reply && rows[i].Role == "system" && rows[i].whole {
			// A system quote by itself is no assistant turn. The supported
			// merged-history format supplies a second, earlier occurrence,
			// or has already been cut at the actual current input.
			if at <= 0 {
				continue
			}
			prefix := rows[i]
			prefix.truncate(at)
			if earlier, _ := prefix.lastMember(members[k].prior); earlier < 0 {
				continue
			}
		}
		if at == 0 {
			return rows[:i], k
		}
		rows[i].truncate(at)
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
		rows[i] = newWindowRow(p)
		if p.Role == "user" {
			current = i
		}
	}
	cut := needleOf(input)
	// Prefer the actual user row even when a trailing preset or assistant
	// prefill repeats the current input. Merged/roleless requests can still
	// identify their boundary by text.
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Role == "user" && rows[i].lastExact(cut) >= 0 {
			if current > i {
				if windowText(memory.PlainText(rows[current].Text)) == cut.text {
					break
				}
			}
			current = i
			break
		}
	}
	if current < 0 {
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].lastExact(cut) >= 0 {
				current = i
				break
			}
		}
	}
	if current >= 0 {
		// a host can put history and the current input in one message
		if at := rows[current].lastExact(cut); at > 0 {
			rows[current].truncate(at)
			rows = rows[:current+1]
		} else {
			rows = rows[:current]
		}
	}
	held := 0
	for i := len(done) - 1; i >= 0 && len(rows) > 0; i-- {
		inputs, replies := turnNeedles(done[i])
		var previous []windowNeedle
		if i > 0 {
			pi, pr := turnNeedles(done[i-1])
			previous = append(pi, pr...)
			for j := range inputs {
				inputs[j].prior = pi
			}
			for j := range replies {
				replies[j].prior = pr
			}
		}
		members := append(append([]windowNeedle{}, inputs...), replies...)
		var k int
		// the reply first: an input is often short or quoted again
		rows, k = takeWindowMember(rows, replies, nil)
		if k < 0 {
			// A repeated input alone cannot identify the newer occurrence.
			// Require a distinct reply or enough occurrences to reach it.
			var eligible []windowNeedle
			var inputPositions []int
			for position, input := range inputs {
				occurrences := 0
				for j := 0; j <= i; j++ {
					for _, member := range done[j].Source.Members {
						if windowText(member.Data) == input.text {
							occurrences++
							break
						}
					}
				}
				if occurrences > 1 {
					present := 0
					for _, row := range rows {
						for {
							at := row.last(input)
							if at < 0 {
								break
							}
							present++
							if at == 0 {
								break
							}
							row.truncate(at)
						}
					}
					if present < occurrences {
						continue
					}
				}
				eligible = append(eligible, input)
				inputPositions = append(inputPositions, position)
			}
			rows, k = takeWindowMember(rows, eligible, previous)
			if k < 0 {
				break
			}
			k = inputPositions[k]
		} else {
			k += len(inputs)
		}
		held++
		if i == 0 || k == 0 {
			continue
		}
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
