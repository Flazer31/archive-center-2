package store

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// GroupAwareness writes who knows, does not know or must not be told once
// for the lines that share it (1.3, 11-16 user: the same boundary repeated
// on every line). Lines whose shown awareness is the same are put together
// under one header line at the place of the first of them, without it on
// each line; a line no other shares keeps it on its line, each kind written
// once with its people listed. It only changes how the selected lines are
// written: selection and the counted chars are as before, and the text sent
// is never longer than the lines counted.
var GroupAwareness = true

// awarenessText is how a line shows its awareness (deliveryLine's suffix).
func awarenessText(aware []memory.KnownAwareness, names map[string]string) string {
	var b strings.Builder
	for _, a := range aware {
		b.WriteString(" | ")
		writeAwareness(&b, a, names, false)
	}
	return b.String()
}

func writeAwareness(b *strings.Builder, a memory.KnownAwareness, names map[string]string, dated bool) {
	b.WriteString(strings.ReplaceAll(a.Kind, "_", " "))
	if dated {
		fmt.Fprintf(b, " at T%d", a.Turn)
	}
	b.WriteString(": " + nameOf(names, a.Who))
	if a.Via != "" || (dated && a.From != "") {
		var origin []string
		if a.Via != "" {
			origin = append(origin, a.Via)
		}
		if a.From != "" {
			origin = append(origin, "from "+nameOf(names, a.From))
		}
		b.WriteString(" (" + strings.Join(origin, ", ") + ")")
	}
	if a.Extent != "" {
		fmt.Fprintf(b, " %s", a.Extent)
	}
	if a.Part != "" {
		fmt.Fprintf(b, " %q", a.Part)
	}
}

func nameOf(names map[string]string, id string) string {
	if n, ok := names[id]; ok {
		return n
	}
	return id
}

func qualifiedAwareness(a memory.KnownAwareness) bool {
	return a.Via != "" || a.From != "" || a.Extent != "" || a.Part != ""
}

// awarenessGroup is the compact text of a line's awareness, people of one
// kind together ("unaware: A, B | hide from: C"), and whether it can stand
// apart from the line (no via, from, extent or part: those belong to one
// record's knowing).
func awarenessGroup(aware []memory.KnownAwareness, names map[string]string) (string, bool) {
	return awarenessGroupSep(aware, names, " | ")
}

// awarenessGroupSep is awarenessGroup with its kinds joined by sep: "; "
// binds the kinds of one secret subject together (1.11 F2), " | " keeps an
// ordinary line's awareness as before.
func awarenessGroupSep(aware []memory.KnownAwareness, names map[string]string, sep string) (string, bool) {
	order := []string{"knows", "unaware", "hide_from", "allow_to"}
	label := map[string]string{"knows": "knows", "unaware": "unaware", "hide_from": "hide from", "allow_to": "allow to"}
	who := map[string][]string{}
	for _, a := range aware {
		if qualifiedAwareness(a) {
			return "", false
		}
		if _, ok := label[a.Kind]; !ok {
			return "", false
		}
		n := nameOf(names, a.Who)
		dup := false
		for _, x := range who[a.Kind] {
			dup = dup || x == n
		}
		if !dup {
			who[a.Kind] = append(who[a.Kind], n)
		}
	}
	// a person who does not know it and must not be told it is named once,
	// under both kinds
	hidden := map[string]bool{}
	for _, n := range who["hide_from"] {
		hidden[n] = true
	}
	var both, unaware, hide []string
	inBoth := map[string]bool{}
	for _, n := range who["unaware"] {
		if hidden[n] {
			both, inBoth[n] = append(both, n), true
		} else {
			unaware = append(unaware, n)
		}
	}
	for _, n := range who["hide_from"] {
		if !inBoth[n] {
			hide = append(hide, n)
		}
	}
	who["unaware"], who["hide_from"] = unaware, hide
	var parts []string
	for _, k := range order {
		if k == "unaware" && len(both) > 0 {
			parts = append(parts, "unaware, hide from: "+strings.Join(both, ", "))
		}
		if len(who[k]) > 0 {
			parts = append(parts, label[k]+": "+strings.Join(who[k], ", "))
		}
	}
	return strings.Join(parts, sep), len(parts) > 0
}

// boundaryOf is a line's boundary label with its clauses joined by sep. The
// suffix always starts with one " | ", the line's field separator.
func boundaryOf(aware []memory.KnownAwareness, names map[string]string, sep string) boundaryLabel {
	compact, _ := awarenessGroupSep(aware, names, sep)
	var entries []string
	for _, a := range aware {
		var b strings.Builder
		writeAwareness(&b, a, names, false)
		entries = append(entries, b.String())
	}
	suffix := ""
	if len(entries) > 0 {
		suffix = " | " + strings.Join(entries, sep)
	}
	return boundaryLabel{boundaryKey: boundaryKey{header: compact}, suffix: suffix, compact: compact}
}

type boundaryKey struct {
	targets string // stored IDs, even when the visible descriptions match
	header  string
}

type boundaryLabel struct {
	boundaryKey
	suffix, compact string
	record          string
	subjects        []boundarySubject
}

type boundarySubject struct {
	record, people, full string
}

func (label boundaryLabel) groupHeader(present map[string]bool) string {
	if len(label.subjects) == 0 {
		return label.header
	}
	var parts []string
	for _, s := range label.subjects {
		part := s.full
		if present[s.record] {
			part = s.people
		}
		if !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " | ")
}

func plainBoundary(aware []memory.KnownAwareness, names map[string]string) boundaryLabel {
	return boundaryOf(aware, names, " | ")
}

// The caller supplies one target's stored rows before display deduplication.
// Date only states for which this person's earlier ignorance and later
// knowledge are both recorded. Keep the instruction to hide it independent.
func knowledgeBoundary(aware []memory.KnownAwareness, names map[string]string, whoKey func(string) string) boundaryLabel {
	return knowledgeBoundarySep(aware, names, whoKey, " | ")
}

// knowledgeBoundarySep is knowledgeBoundary with the target's own clauses
// joined by sep (see namedBoundary).
func knowledgeBoundarySep(aware []memory.KnownAwareness, names map[string]string, whoKey func(string) string, sep string) boundaryLabel {
	firstUnaware := map[string]int{}
	for _, a := range aware {
		key := whoKey(a.Who)
		if a.Kind == "unaware" && a.Turn > 0 && (firstUnaware[key] == 0 || a.Turn < firstUnaware[key]) {
			firstUnaware[key] = a.Turn
		}
	}
	lastKnows := fullKnowledgeTurns(aware, whoKey)
	var ordinary, dated []memory.KnownAwareness
	for _, a := range aware {
		key := whoKey(a.Who)
		earlier := firstUnaware[key]
		if (IsFullKnowledge(a) && earlier > 0 && earlier < a.Turn) ||
			(a.Kind == "unaware" && a.Turn > 0 && a.Turn < lastKnows[knowledgeCoordinate{a.Target, key}]) {
			dated = append(dated, a)
		} else {
			ordinary = append(ordinary, a)
		}
	}
	label := boundaryOf(distinctAwareness(ordinary), names, sep)
	if len(dated) == 0 {
		return label
	}
	sort.SliceStable(dated, func(i, j int) bool { return dated[i].Turn < dated[j].Turn })
	groupable := len(ordinary) == 0 || label.header != ""
	var entries []string
	for _, a := range dated {
		groupable = groupable && !qualifiedAwareness(a)
		var b strings.Builder
		writeAwareness(&b, a, names, true)
		if entry := b.String(); !slices.Contains(entries, entry) {
			entries = append(entries, entry)
		}
	}
	history := strings.Join(entries, sep)
	if label.suffix == "" {
		label.suffix = " | " + history
	} else {
		label.suffix += sep + history
	}
	if groupable {
		if label.compact == "" {
			label.compact = history
		} else {
			label.compact += sep + history
		}
		label.header = label.compact
	} else {
		label.header, label.compact = "", ""
	}
	return label
}

// Keep each boundary's people and qualifiers with its own subject. On
// the source line the body already states it. An inherited boundary must
// still name its subject when the basis is rendered as a shared B mark.
func namedBoundary(r renderedRecord, names map[string]string, secret map[string]bool, bodies map[string]string, personKey ...func(string) string) boundaryLabel {
	whoKey := strings.TrimSpace
	if len(personKey) > 0 {
		whoKey = personKey[0]
	}
	byTarget := map[string][]memory.KnownAwareness{}
	var targets []string
	for _, a := range r.carried {
		target := a.Target
		if !secret[target] {
			target = "" // ordinary awareness has no secret subject
		}
		if _, ok := byTarget[target]; !ok {
			targets = append(targets, target)
		}
		byTarget[target] = append(byTarget[target], a)
	}
	label := boundaryLabel{record: r.memory.ID}
	var suffixes, inline, headers []string
	groupable := true
	for _, target := range targets {
		// 1.11 F2: " | " separates a line's fields. One secret subject's own
		// clauses (who knows, who must not be told, dated history) are joined
		// by "; ", so each stays bound to that subject's (what: ...) and is
		// never read as the line's own awareness or another subject's.
		sep := " | "
		if target != "" {
			sep = "; "
		}
		part := knowledgeBoundarySep(byTarget[target], names, whoKey, sep)
		if part.header == "" {
			groupable = false
		}
		what := bodies[target] // excludes muted records
		record, _, _ := strings.Cut(target, ".")
		people := part.header
		if what != "" {
			subject := " (what: " + what + ")"
			part.header += subject
			// the record's own line, or its at parent's delivered line,
			// already shows the subject
			if record != r.memory.ID && record != r.parentShown && what != r.memory.Body {
				part.suffix += subject
				part.compact += subject
			}
		}
		label.subjects = append(label.subjects, boundarySubject{record, people, part.header})
		if !slices.Contains(suffixes, part.suffix) {
			suffixes = append(suffixes, part.suffix)
		}
		if !slices.Contains(inline, part.compact) {
			inline = append(inline, part.compact)
		}
		if !slices.Contains(headers, part.header) {
			headers = append(headers, part.header)
		}
	}
	label.suffix = strings.Join(suffixes, "")
	label.targets = strings.Join(targets, ",")
	if groupable {
		label.compact = strings.Join(inline, " | ")
		label.header = strings.Join(headers, " | ")
	}
	return label
}

// datedLine is what date grouping knows of a delivered line: the date its
// stamp shows ("" for a line never grouped: a secret or awareness line, or
// one without a date) and its turn.
type datedLine struct {
	header string
	turn   int
}

func deliveryDatePrefix(turn int, header string) string {
	return fmt.Sprintf("- (T%d, %s) ", turn, header)
}

// deliveryGroupDate is header when line opens with the stamp of that turn
// and date, so the line can be written under the date ("" otherwise).
func deliveryGroupDate(line string, turn int, header string) string {
	if header == "" || !strings.HasPrefix(line, deliveryDatePrefix(turn, header)) {
		return ""
	}
	return header
}

// dateShortLine is a dated line with only its turn in its stamp, as it is
// written under its date header.
func dateShortLine(line string, d datedLine) (string, bool) {
	if d.header == "" {
		return line, false
	}
	rest, ok := strings.CutPrefix(line, deliveryDatePrefix(d.turn, d.header))
	if !ok {
		return line, false
	}
	return fmt.Sprintf("- (T%d) ", d.turn) + rest, true
}

func dateHeaderLine(header string) string {
	return "[" + header + "]"
}

// dateGrouping counts the general lines taken per date while they are
// selected. A date's first line is charged as written; the second is
// charged its line less what the pair saves under one header (each line
// drops ", <date>", L+2 chars, and the header "[<date>]" costs L+3), L+1;
// every further line saves its whole L+2. So the chars counted are exactly
// those the grouped lines are written in, for every non-empty date.
type dateGrouping map[string]int

func (g dateGrouping) discount(header string) int {
	if header == "" {
		return 0
	}
	n := len([]rune(header))
	switch g[header] {
	case 0:
		return 0
	case 1:
		return n + 1
	default:
		return n + 2
	}
}

func (g dateGrouping) add(header string) {
	if header != "" {
		g[header]++
	}
}

// dateGroupedLines writes the lines at the given positions as
// deliveryLinesAt does, except that a date shown on two or more of them
// (unrestricted general lines only, see datedLine) is written once:
// "[<date>]" at the place of its first line, then each of its lines with
// its turn only, in turn order (selection order among the same turn), or
// in transport order when a member participates in a contradiction. A
// date left with one line keeps that line whole. Awareness groups are
// written as before and never hold a date group.
func dateGroupedLines(lines []string, labels []boundaryLabel, order []int, dated []datedLine, keepOrder ...map[int]bool) []string {
	members := map[string][]int{}
	for _, i := range order {
		if i >= len(dated) || i >= len(labels) || labels[i].header != "" {
			continue
		}
		if _, ok := dateShortLine(lines[i], dated[i]); ok {
			members[dated[i].header] = append(members[dated[i].header], i)
		}
	}
	grouped := map[int]string{}
	for header, at := range members {
		if len(at) >= 2 {
			for _, i := range at {
				grouped[i] = header
			}
		}
	}
	if len(grouped) == 0 {
		return deliveryLinesAt(lines, labels, order)
	}
	// each date group holds its place among the other lines by its first
	// line, replaced by a mark no line can equal
	marked := slices.Clone(lines)
	mark := map[string]string{}
	var rest []int
	for _, i := range order {
		header, ok := grouped[i]
		if !ok {
			rest = append(rest, i)
			continue
		}
		if _, placed := mark["\x00date\x00"+header]; placed {
			continue
		}
		marked[i] = "\x00date\x00" + header
		mark[marked[i]] = header
		rest = append(rest, i)
	}
	var out []string
	for _, line := range deliveryLinesAt(marked, labels, rest) {
		header, ok := mark[line]
		if !ok {
			out = append(out, line)
			continue
		}
		at := slices.Clone(members[header])
		if len(keepOrder) == 0 || !slices.ContainsFunc(at, func(i int) bool { return keepOrder[0][i] }) {
			sort.SliceStable(at, func(a, b int) bool {
				if dated[at[a]].turn != dated[at[b]].turn {
					return dated[at[a]].turn < dated[at[b]].turn
				}
				return at[a] < at[b]
			})
		}
		out = append(out, dateHeaderLine(header))
		for _, i := range at {
			short, _ := dateShortLine(lines[i], dated[i])
			out = append(out, short)
		}
	}
	return out
}

// groupLines writes the lines at the given positions with their shared
// awareness grouped (see GroupAwareness).
func groupLines(lines []string, labels []boundaryLabel, at []int) []string {
	key := make([]boundaryKey, len(at))
	bare := make([]string, len(at))
	members := map[boundaryKey][]int{}
	for j, i := range at {
		label := labels[i]
		if label.header == "" || !strings.HasSuffix(lines[i], label.suffix) {
			continue
		}
		key[j], bare[j] = label.boundaryKey, strings.TrimSuffix(lines[i], label.suffix)
		members[key[j]] = append(members[key[j]], j)
	}
	// a group is written together only when that is shorter than its lines
	// as they were; otherwise each line keeps its own (compact) text
	size := func(l string) int { return len([]rune(l)) + 1 }
	const prefix = "- [for the lines below] "
	headers := map[boundaryKey]string{}
	for k, positions := range members {
		if len(positions) < 2 {
			continue
		}
		before, after := 0, size(prefix+k.header)
		present := map[string]bool{}
		for _, j := range positions {
			i := at[j]
			before += size(lines[i])
			after += size("  " + bare[j])
			present[labels[i].record] = true
		}
		if after < before {
			headers[k] = prefix + labels[at[positions[0]]].groupHeader(present)
		}
	}
	var out []string
	done := map[boundaryKey]bool{}
	for j, i := range at {
		k := key[j]
		switch {
		case k.header == "":
			out = append(out, lines[i])
		case headers[k] == "":
			if c := bare[j] + " | " + labels[i].compact; size(c) <= size(lines[i]) {
				out = append(out, c)
			} else {
				out = append(out, lines[i])
			}
		case !done[k]:
			done[k] = true
			out = append(out, headers[k])
			for _, jj := range members[k] {
				out = append(out, "  "+bare[jj])
			}
		}
	}
	return out
}
