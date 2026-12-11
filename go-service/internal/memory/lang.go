package memory

import (
	"strings"
	"unicode"
)

// script is a broad writing-system family of a text's letters. It tells
// scripts apart, not languages: Latin letters are English, French,
// Spanish, romanized Korean and more, so no language is named from them.
type script int

const (
	scriptNone script = iota // no letters, or no script holds a majority
	scriptHangul
	scriptLatin
	scriptJapanese // kana, or Han written with kana
	scriptHan      // Han without kana
	scriptCyrillic
	scriptOther
)

// dominantScript is the script of more than half of the text's letters;
// digits, punctuation, symbols and spaces are not counted.
func dominantScript(text string) script {
	var n [scriptOther + 1]int
	total := 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		total++
		switch {
		case unicode.Is(unicode.Hangul, r):
			n[scriptHangul]++
		case unicode.Is(unicode.Latin, r):
			n[scriptLatin]++
		case unicode.Is(unicode.Hiragana, r), unicode.Is(unicode.Katakana, r):
			n[scriptJapanese]++
		case unicode.Is(unicode.Han, r):
			n[scriptHan]++
		case unicode.Is(unicode.Cyrillic, r):
			n[scriptCyrillic]++
		default:
			n[scriptOther]++
		}
	}
	if total == 0 {
		return scriptNone
	}
	if n[scriptJapanese] > 0 {
		// Han beside kana is Japanese writing
		n[scriptJapanese] += n[scriptHan]
		n[scriptHan] = 0
	}
	for s := scriptHangul; s <= scriptOther; s++ {
		if n[s]*2 > total {
			return s
		}
	}
	return scriptNone
}

// KnownProse is the stored prose of a chat's memory, as written by the
// critic: memory bodies and entity names, without the schema labels
// RenderKnown adds (English field names, Korean mode tags), which every
// chat shows whatever its language.
func KnownProse(k Known) string {
	var b strings.Builder
	for _, n := range k.Names {
		b.WriteString(n.Name + "\n")
	}
	for _, m := range k.Memories {
		b.WriteString(m.Body + "\n")
	}
	return b.String()
}

const (
	reminderKeep      = " Keep schema literals (mode, slot, via, entities.how), field formats, source names, and exact quotes q as given."
	reminderNotKorean = "LANGUAGE: The REPLY lines are not Korean. Write new prose (body, descriptive names, boundaries.what, closed.how) in the language of REPLY, even when USER or KNOWN uses Korean." + reminderKeep
	reminderKorean    = "LANGUAGE: The REPLY lines are Korean. Write new prose (body, descriptive names, boundaries.what, closed.how) in Korean, even when USER or KNOWN uses another language." + reminderKeep
	reminderOther     = "LANGUAGE: Write new prose (body, descriptive names, boundaries.what, closed.how) in the language of REPLY, even when USER or KNOWN uses another language." + reminderKeep
)

// ReplyLanguageReminder is a short reminder of the REPLY's language for the
// end of a generation request, given only when the USER lines or the stored
// prose (known: KnownProse) are mostly in another script than the REPLY
// lines; otherwise "" and the request is unchanged. It reads every reply
// of the turn, so each part of a long reply gets the same reminder. It is
// a reminder in the request only: nothing is rejected or retried by it.
func ReplyLanguageReminder(replySrc Source, known string) string {
	var reply, user strings.Builder
	for _, r := range replySrc.Responses {
		reply.WriteString(r.Data + "\n")
	}
	for _, m := range replySrc.Members {
		user.WriteString(m.Data + "\n")
	}
	rs := dominantScript(reply.String())
	if rs == scriptNone {
		return ""
	}
	us, ks := dominantScript(user.String()), dominantScript(known)
	differs := func(s script) bool { return s != scriptNone && s != rs }
	switch {
	case rs != scriptHangul && (us == scriptHangul || ks == scriptHangul):
		return reminderNotKorean
	case rs == scriptHangul && (differs(us) || differs(ks)):
		return reminderKorean
	case differs(us) || differs(ks):
		return reminderOther
	}
	return ""
}
