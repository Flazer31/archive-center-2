package memory

import "strings"

// Words are the distinct words of a text as the reading range compares
// them: without their particles, two letters or more. Names are not left
// out here (which words are names depends on the names a read sees).
func Words(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range wordPattern.FindAllString(text, -1) {
		s := stem(w)
		if len([]rune(s)) < 2 || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// IndexEntry is one word or one reference of a stored item, with the field
// it is in.
type IndexEntry struct{ Field, Value string }

// MemoryWords are the words of a memory by field, for the search index.
func MemoryWords(m Memory) []IndexEntry {
	var out []IndexEntry
	eachMemoryWord(m, func(field, word string) {
		out = append(out, IndexEntry{field, word})
	})
	return out
}

// MemoryWordValues gives the same ordered occurrences without the field labels.
func MemoryWordValues(m Memory) []string {
	var out []string
	eachMemoryWord(m, func(_, word string) {
		out = append(out, word)
	})
	return out
}

func eachMemoryWord(m Memory, emit func(field, word string)) {
	add := func(field, text string) {
		for _, w := range Words(text) {
			emit(field, w)
		}
	}
	// a slot is also kept whole: it names what a value is ("돈", "호감"),
	// often one word too short to be a word here
	whole := func(field, text string) {
		if t := strings.TrimSpace(text); t != "" {
			emit(field, t)
		}
	}
	add("body", m.Body)
	add("q", m.Q)
	whole("slot", m.Slot)
	add("slot", m.Slot)
	add("setting", m.Setting)
	add("scope", m.Scope)
	add("terms", m.Terms)
	add("time", m.Time)
	for _, e := range m.Effects {
		whole("effect_slot", e.Slot)
		add("effect", e.Slot+" "+e.Before+" "+e.Value)
	}
}

// MemoryRefs are the ids a memory refers to by field (names, records,
// effects), for the reverse lookup of who and what involves it and of the
// later records that replaced an earlier one (was).
func MemoryRefs(m Memory) []IndexEntry {
	var out []IndexEntry
	seenAbout := map[string]bool{}
	ReferenceSlots(&m, func(path string, ref *string) {
		if *ref == "" {
			return
		}
		parts := strings.Split(path, ".")
		field := parts[0]
		switch field {
		case "roles":
			field = parts[1]
		case "effects":
			field = "effect"
			if parts[2] == "was" {
				field = "effect_was"
			}
		case "basis":
			if parts[1] == "from" {
				field = "basis_from"
			}
		case "knows":
			field = "knows_" + parts[2]
		}
		if field == "about" || field == "effect" {
			key := field + "\x00" + *ref
			if field == "effect" {
				key = parts[1] + "\x00" + key
			}
			if seenAbout[key] {
				return
			}
			seenAbout[key] = true
		}
		out = append(out, IndexEntry{field, *ref})
	})
	return out
}
